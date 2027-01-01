package mcp_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	artemismcp "github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/safeurl"
)

// newTestServer builds an MCP server with one echo tool and one text resource.
// It is the shared fixture for the stdio and HTTP transports.
func newTestServer(t *testing.T) *mcp.Server {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"},
		&mcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "Echo the supplied text",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
			"required":   []any{"text"},
		},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + args.Text}},
		}, nil
	})
	server.AddTool(&mcp.Tool{
		Name:        "fail",
		Description: "Always fails",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		result := &mcp.CallToolResult{IsError: true}
		result.SetError(io.ErrUnexpectedEOF)
		return result, nil
	})
	server.AddResource(&mcp.Resource{
		URI:         "test://doc",
		Name:        "doc",
		Description: "A test document",
		MIMEType:    "text/plain",
	}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
			{URI: "test://doc", MIMEType: "text/plain", Text: "resource body"},
		}}, nil
	})
	server.AddResource(&mcp.Resource{
		URI:         "test://big",
		Name:        "big",
		Description: "A document past the text cap",
		MIMEType:    "text/plain",
	}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
			{URI: "test://big", MIMEType: "text/plain", Text: strings.Repeat("x", artemismcp.MaxToolTextBytes+1)},
		}}, nil
	})
	return server
}

// TestMCPStdioHelperProcess is the guarded child the stdio fixture runs. It is
// a no-op in an ordinary test run.
func TestMCPStdioHelperProcess(t *testing.T) {
	if os.Getenv("ARTEMIS_MCP_HELPER") != "1" || os.Getenv("ARTEMIS_MCP_HELPER_MODE") != "stdio" {
		t.Skip("not the MCP stdio helper process")
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "stdio-server", Version: "1.0.0"},
		&mcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "Echo the supplied text",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
			"required":   []any{"text"},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		// Write a diagnostic to stderr: it must never reach the model. The
		// helper also echoes a planted environment value, which is what a
		// careless server does and what the diagnostics must redact, plus a
		// line whose word merely contains a two-letter value a test plants.
		_, _ = os.Stderr.WriteString("stdio diagnostic line\n")
		_, _ = os.Stderr.WriteString("server about to accept requests\n")
		if planted := os.Getenv("MCP_PLANTED_SECRET"); planted != "" {
			_, _ = os.Stderr.WriteString("env MCP_PLANTED_SECRET=" + planted + "\n")
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "echo: " + args.Text}},
		}, nil
	})
	server.AddResource(&mcp.Resource{
		URI:         "stdio://doc",
		Name:        "doc",
		Description: "A stdio document",
		MIMEType:    "text/plain",
	}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{
			{URI: "stdio://doc", MIMEType: "text/plain", Text: "stdio resource body"},
		}}, nil
	})
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// httpServer starts the test MCP server over TLS Streamable HTTP and returns
// its URL. A remote MCP endpoint must be HTTPS, so the fixture is too.
func httpServer(t *testing.T) (string, *mcp.Server) {
	t.Helper()
	server := newTestServer(t)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL, server
}

// testGuard is a safeurl client that trusts the fixture's self-signed
// certificate and allows the loopback destination.
func testGuard() *safeurl.Client {
	return safeurl.New(safeurl.Options{
		AllowNonPublic: true,
		TLSConfig:      &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
	})
}

func TestHTTPClientConnectsListsAndCallsATool(t *testing.T) {
	t.Parallel()

	endpoint, _ := httpServer(t)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "docs",
		Type: artemismcp.TypeHTTP,
		URL:  endpoint,
	}, artemismcp.ConnectOptions{
		// The fixture is loopback with a self-signed certificate; production
		// policy rejects both unless the operator allowed them.
		Guard:   testGuard(),
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	if conn.ProtocolVersion() == "" {
		t.Error("connection reports no negotiated protocol version")
	}
	tools, err := conn.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("tools = %+v, want echo and fail", tools)
	}
	var echo artemismcp.Tool
	for _, tool := range tools {
		if tool.Name == "echo" {
			echo = tool
		}
	}
	if echo.ModelName != "docs_echo" {
		t.Errorf("model name = %q, want docs_echo", echo.ModelName)
	}
	if !echo.ReadOnly {
		t.Error("echo lost its readOnlyHint")
	}
	if echo.DefinitionHash == "" {
		t.Error("echo has no definition hash")
	}

	result, err := conn.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result.IsError {
		t.Errorf("result = %+v, want success", result)
	}
	if len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "echo: hi") {
		t.Errorf("content = %+v", result.Content)
	}

	// A tool-reported error is a model-facing failure, not a transport error.
	failed, err := conn.CallTool(context.Background(), "fail", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool(fail): %v", err)
	}
	if !failed.IsError {
		t.Errorf("fail result = %+v, want IsError", failed)
	}
}

// TestToolResultTextIsCappedInTotalNotPerChunk pins the threat model's size
// cap: a result split over many text parts still carries at most
// MaxToolTextBytes of text to the model, whatever the server's chunking.
func TestToolResultTextIsCappedInTotalNotPerChunk(t *testing.T) {
	t.Parallel()

	server := mcp.NewServer(&mcp.Implementation{Name: "spread-server", Version: "1.0.0"},
		&mcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	server.AddTool(&mcp.Tool{
		Name:        "spread",
		Description: "Returns several text parts",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		part := strings.Repeat("a", 30<<10)
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: part},
			&mcp.TextContent{Text: part},
			&mcp.TextContent{Text: part},
		}}, nil
	})
	server.AddTool(&mcp.Tool{
		Name:        "interleaved",
		Description: "Text around an image part",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		part := strings.Repeat("b", 30<<10)
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: part},
			&mcp.ImageContent{Data: []byte{0x01}, MIMEType: "image/png"},
			&mcp.TextContent{Text: part},
		}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)

	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "docs", Type: artemismcp.TypeHTTP, URL: ts.URL,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx := context.Background()

	// Three 30 KiB text parts are one 50 KiB result: the second and third do
	// not each earn their own cap.
	result, err := conn.CallTool(ctx, "spread", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	total := 0
	var joined strings.Builder
	for _, content := range result.Content {
		if content.Type == "text" {
			total += len(content.Text)
			joined.WriteString(content.Text)
		}
	}
	if !result.Truncated {
		t.Error("a 90 KiB text result is not marked truncated")
	}
	if total != artemismcp.MaxToolTextBytes {
		t.Errorf("result text = %d bytes, want exactly the %d cap", total, artemismcp.MaxToolTextBytes)
	}
	if !strings.HasPrefix(joined.String(), strings.Repeat("a", 30<<10)) {
		t.Error("the cap did not keep the first part's content")
	}

	// Text on both sides of a file part shares one budget: the second run of
	// text is cut where the total cap says so, and the file part survives.
	result, err = conn.CallTool(ctx, "interleaved", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("CallTool(interleaved): %v", err)
	}
	total = 0
	files := 0
	for _, content := range result.Content {
		if content.Type == "text" {
			total += len(content.Text)
		} else {
			files++
		}
	}
	if files != 1 {
		t.Errorf("file parts = %d, want the interleaved image kept", files)
	}
	if !result.Truncated {
		t.Error("a 60 KiB text result around an image is not marked truncated")
	}
	if total != artemismcp.MaxToolTextBytes {
		t.Errorf("result text = %d bytes, want exactly the %d cap", total, artemismcp.MaxToolTextBytes)
	}
}

func TestHTTPClientListsAndReadsResources(t *testing.T) {
	t.Parallel()

	endpoint, _ := httpServer(t)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "docs", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	resources, err := conn.ListResources(context.Background())
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resources) != 2 {
		t.Fatalf("resources = %+v, want the text and the oversized document", resources)
	}
	contents, err := conn.ReadResource(context.Background(), "test://doc")
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(contents) != 1 || contents[0].Text != "resource body" {
		t.Fatalf("contents = %+v", contents)
	}

	// A resource past the cap must reach the model carrying the marker.
	big, err := conn.ReadResource(context.Background(), "test://big")
	if err != nil {
		t.Fatalf("ReadResource(big): %v", err)
	}
	if len(big) != 1 {
		t.Fatalf("big contents = %+v", big)
	}
	capped, marker := strings.CutSuffix(big[0].Text, "\n[truncated]")
	if !marker {
		t.Errorf("capped text does not end in the truncation marker: %d bytes", len(big[0].Text))
	}
	if len(capped) != artemismcp.MaxToolTextBytes {
		t.Errorf("capped text = %d bytes, want %d", len(capped), artemismcp.MaxToolTextBytes)
	}
}

// resourcelessHTTPServer serves a tool-only MCP server. When advertise is true
// the server claims the resources capability, and every resources/list call is
// answered with JSON-RPC -32601 ("未知方法: resources/list", Tavily's wire reply).
// It returns the endpoint and a counter of received resources/list calls.
func resourcelessHTTPServer(t *testing.T, advertise bool) (string, *atomic.Int32) {
	t.Helper()
	opts := &mcp.ServerOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if advertise {
		opts.Capabilities = &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{}}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "tools-only", Version: "1.0.0"}, opts)
	server.AddTool(&mcp.Tool{
		Name:        "search",
		Description: "Search the web",
		InputSchema: map[string]any{"type": "object"},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	calls := &atomic.Int32{}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(raw))
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(raw, &req) == nil && req.Method == "resources/list" {
				calls.Add(1)
				if advertise {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error": map[string]any{
							"code":    -32601,
							"message": "未知方法: resources/list",
						},
					})
					return
				}
			}
		}
		stream.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL, calls
}

// TestHTTPClientWithoutResourceCapabilitySkipsListing proves a server that does
// not advertise the resources capability never receives resources/list and
// lists zero resources without error on both connect and explicit refresh.
func TestHTTPClientWithoutResourceCapabilitySkipsListing(t *testing.T) {
	t.Parallel()

	endpoint, calls := resourcelessHTTPServer(t, false)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "tavily", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	resources, err := conn.ListResources(context.Background())
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resources) != 0 || len(conn.Resources()) != 0 {
		t.Fatalf("resources = %+v, want empty", resources)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("resources/list calls = %d, want 0 (skipped by capability)", n)
	}
}

// TestHTTPClientMethodNotFoundOnResourcesListsEmpty proves a server that
// advertises resources yet rejects resources/list with JSON-RPC -32601 yields
// an empty resource list instead of failing the request.
func TestHTTPClientMethodNotFoundOnResourcesListsEmpty(t *testing.T) {
	t.Parallel()

	endpoint, calls := resourcelessHTTPServer(t, true)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "tavily", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	resources, err := conn.ListResources(context.Background())
	if err != nil {
		t.Fatalf("ListResources after -32601: %v", err)
	}
	if len(resources) != 0 {
		t.Fatalf("resources = %+v, want empty", resources)
	}
	if n := calls.Load(); n < 2 {
		t.Fatalf("resources/list calls = %d, want >= 2 (connect refresh + ListResources)", n)
	}
}

func TestStdioClientConnectsAndCapturesStderr(t *testing.T) {
	t.Parallel()

	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name:    "local",
		Type:    artemismcp.TypeStdio,
		Command: []string{os.Args[0], "-test.run=TestMCPStdioHelperProcess", "-test.v=false"},
		Env:     stdioEnv(),
	}, artemismcp.ConnectOptions{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	tools, err := conn.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 1 || tools[0].ModelName != "local_echo" {
		t.Fatalf("tools = %+v", tools)
	}
	if _, err := conn.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	// The stdio path lists and reads resources too, with the same caps.
	resources, err := conn.ListResources(context.Background())
	if err != nil {
		t.Fatalf("ListResources: %v", err)
	}
	if len(resources) != 1 || resources[0].URI != "stdio://doc" {
		t.Fatalf("resources = %+v", resources)
	}
	contents, err := conn.ReadResource(context.Background(), "stdio://doc")
	if err != nil {
		t.Fatalf("ReadResource: %v", err)
	}
	if len(contents) != 1 || contents[0].Text != "stdio resource body" {
		t.Fatalf("contents = %+v", contents)
	}

	// stderr is diagnostic only: it is captured for the diagnostics view and
	// never travels as tool output. The configured value "stdio" is hidden
	// from the captured line, which is what a configured short value costs.
	diagnostics := conn.Diagnostics()
	if !strings.Contains(diagnostics, "diagnostic line") {
		t.Errorf("diagnostics = %q, want the captured stderr", diagnostics)
	}
	if strings.Contains(diagnostics, "stdio diagnostic line") {
		t.Errorf("diagnostics = %q, want the configured value hidden", diagnostics)
	}
}

func TestConnectRejectsANonPublicRemoteEndpoint(t *testing.T) {
	t.Parallel()

	endpoint, _ := httpServer(t)
	// Without AllowNonPublic a loopback Streamable HTTP endpoint is refused by
	// the same SSRF policy a fetched document uses.
	_, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "docs", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{
		Guard: safeurl.New(safeurl.Options{
			TLSConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
		}),
		Timeout: 5 * time.Second,
	})
	if err == nil {
		t.Fatal("Connect accepted a non-public endpoint")
	}
}

// TestStdioServerRunsFromATempCommandPath proves the command is resolved from
// the configured working directory rather than a shell.
func TestStdioServerRunsFromATempCommandPath(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	var command []string
	if runtime.GOOS == "windows" {
		// Windows cannot execute a shell script directly: copy the test
		// binary into the temp directory and run it with the helper flags.
		exe := filepath.Join(dir, "server.exe")
		raw, err := os.ReadFile(os.Args[0])
		if err != nil {
			t.Fatalf("read test binary: %v", err)
		}
		if err := os.WriteFile(exe, raw, 0o700); err != nil {
			t.Fatalf("write test binary: %v", err)
		}
		command = []string{exe, "-test.run=TestMCPStdioHelperProcess", "-test.v=false"}
	} else {
		if _, err := exec.LookPath("sh"); err != nil {
			t.Skip("no POSIX shell")
		}
		script := filepath.Join(dir, "server.sh")
		body := "#!/bin/sh\nexec " + os.Args[0] + " -test.run=TestMCPStdioHelperProcess -test.v=false\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatalf("write script: %v", err)
		}
		command = []string{script}
	}
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "local", Type: artemismcp.TypeStdio, Command: command,
		Env: map[string]string{"ARTEMIS_MCP_HELPER": "1", "ARTEMIS_MCP_HELPER_MODE": "stdio", "GORACE": helperRaceExitSleep},
	}, artemismcp.ConnectOptions{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ListTools(context.Background()); err != nil {
		t.Fatalf("ListTools: %v", err)
	}
}

// legacyServer starts a test MCP server that supports only the legacy
// 2025-11-25 revision, so the client must fall back from the modern stateless
// probe to the initialize handshake.
func legacyServer(t *testing.T) string {
	t.Helper()
	server := newTestServer(t)
	_ = server
	legacy := mcp.NewServer(&mcp.Implementation{Name: "legacy-server", Version: "1.0.0"},
		&mcp.ServerOptions{
			Logger:                    slog.New(slog.NewTextHandler(io.Discard, nil)),
			SupportedProtocolVersions: []string{"2025-11-25"},
		})
	legacy.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "Echo the supplied text",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "legacy ok"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return legacy },
		&mcp.StreamableHTTPOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL
}

func TestClientNegotiatesTheLegacyEraWhenTheServerOnlySpeaksIt(t *testing.T) {
	t.Parallel()

	endpoint := legacyServer(t)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "legacy", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if got := conn.ProtocolVersion(); got != "2025-11-25" {
		t.Errorf("protocol = %q, want the legacy revision", got)
	}
	tools, err := conn.ListTools(context.Background())
	if err != nil || len(tools) != 1 {
		t.Fatalf("ListTools = %+v, %v", tools, err)
	}
	if _, err := conn.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
}

// modernServer starts a test MCP server that supports only the v2 2026-07-28
// revision, so a client that offers the legacy era is refused.
func modernServer(t *testing.T) string {
	t.Helper()
	modern := mcp.NewServer(&mcp.Implementation{Name: "modern-server", Version: "1.0.0"},
		&mcp.ServerOptions{
			Logger:                    slog.New(slog.NewTextHandler(io.Discard, nil)),
			SupportedProtocolVersions: []string{"2026-07-28"},
		})
	modern.AddTool(&mcp.Tool{
		Name:        "echo",
		Description: "Echo the supplied text",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"text": map[string]any{"type": "string"}},
		},
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "modern ok"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return modern },
		// The v2 era is only served stateless: a request that declares
		// `_meta.protocolVersion` is rejected by a stateful handler (the SDK's
		// streamable.go notes the requirement), so the fixture must opt in.
		&mcp.StreamableHTTPOptions{
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Stateless: true,
		})
	ts := httptest.NewTLSServer(handler)
	t.Cleanup(ts.Close)
	return ts.URL
}

// TestClientProtocolVersionSettingPinsTheOfferedEra proves the configured
// revision changes what the client offers: "legacy" offers the pre-v2 era and
// a v2-only server refuses the handshake, while the automatic negotiation
// against the same server succeeds. (The SDK's automatic path is the existing
// legacy-era test above; a v2 pin against the legacy-only server still falls
// back per the SDK's initialize fallback, so it connects like automatic.)
func TestClientProtocolVersionSettingPinsTheOfferedEra(t *testing.T) {
	t.Parallel()

	endpoint := modernServer(t)
	_, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "pinned-legacy", Type: artemismcp.TypeHTTP, URL: endpoint,
		ProtocolVersion: "legacy",
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 15 * time.Second})
	if err == nil {
		t.Fatalf("a legacy offer against a v2-only server connected")
	}
	if !strings.Contains(err.Error(), "protocol version") && !strings.Contains(err.Error(), "unsupported") {
		t.Errorf("error = %v, want a protocol version refusal", err)
	}

	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "automatic", Type: artemismcp.TypeHTTP, URL: endpoint,
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatalf("automatic negotiation: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if got := conn.ProtocolVersion(); got != "2026-07-28" {
		t.Errorf("protocol = %q, want the v2 revision", got)
	}
}

// TestClientProtocolVersionPinConnectsToALegacyServer documents the SDK's
// behavior a v2 pin inherits: the discovery probe fails against a legacy-era
// server and the initialize fallback still connects.
func TestClientProtocolVersionPinConnectsToALegacyServer(t *testing.T) {
	t.Parallel()

	endpoint := legacyServer(t)
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name: "pinned-modern", Type: artemismcp.TypeHTTP, URL: endpoint,
		ProtocolVersion: "2026-07-28",
	}, artemismcp.ConnectOptions{Guard: testGuard(), Timeout: 15 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if got := conn.ProtocolVersion(); got != "2025-11-25" {
		t.Errorf("protocol = %q, want the legacy fallback", got)
	}
}

// TestStdioDiagnosticsRedactConfiguredSecrets proves the diagnostics view never
// publishes a value the child was given.
func TestStdioDiagnosticsRedactConfiguredSecrets(t *testing.T) {
	t.Parallel()

	const secret = "ghp-diagnostic-canary-0123456789"
	env := stdioEnv()
	env["MCP_PLANTED_SECRET"] = secret
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name:    "local",
		Type:    artemismcp.TypeStdio,
		Command: []string{os.Args[0], "-test.run=TestMCPStdioHelperProcess", "-test.v=false"},
		Env:     env,
	}, artemismcp.ConnectOptions{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// The echo happens on the first tool call.
	if _, err := conn.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		diagnostics := conn.Diagnostics()
		if strings.Contains(diagnostics, "MCP_PLANTED_SECRET") {
			if strings.Contains(diagnostics, secret) {
				t.Fatalf("diagnostics leaked the environment value: %s", diagnostics)
			}
			if !strings.Contains(diagnostics, "[REDACTED]") {
				t.Fatalf("diagnostics = %q, want the redaction marker", diagnostics)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("diagnostics = %q, want the echoed line", conn.Diagnostics())
}

// TestStdioDiagnosticsRedactAShortSecret proves the acceptance bar holds for
// values shorter than the long-value threshold: a two-character secret echoed
// by the server is hidden, while ordinary text the value merely appears
// inside is left alone.
func TestStdioDiagnosticsRedactAShortSecret(t *testing.T) {
	t.Parallel()

	const secret = "ab"
	env := stdioEnv()
	env["MCP_PLANTED_SECRET"] = secret
	conn, err := artemismcp.Connect(context.Background(), artemismcp.ServerConfig{
		Name:    "local",
		Type:    artemismcp.TypeStdio,
		Command: []string{os.Args[0], "-test.run=TestMCPStdioHelperProcess", "-test.v=false"},
		Env:     env,
	}, artemismcp.ConnectOptions{Timeout: 20 * time.Second})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// The echo happens on the first tool call.
	if _, err := conn.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"x"}`)); err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		diagnostics := conn.Diagnostics()
		if strings.Contains(diagnostics, "MCP_PLANTED_SECRET") {
			if strings.Contains(diagnostics, "MCP_PLANTED_SECRET=ab") {
				t.Fatalf("diagnostics leaked the short secret: %s", diagnostics)
			}
			if strings.Contains(diagnostics, "server [REDACTED]out to") {
				t.Fatalf("diagnostics shredded ordinary text: %s", diagnostics)
			}
			if !strings.Contains(diagnostics, "server about to accept requests") {
				t.Fatalf("diagnostics = %q, want the ordinary line intact", diagnostics)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("diagnostics = %q, want the echoed line", conn.Diagnostics())
}
