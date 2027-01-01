package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yosida95/uritemplate/v3"

	"github.com/ijkzen/artemis/internal/childenv"
	"github.com/ijkzen/artemis/internal/procgroup"
	"github.com/ijkzen/artemis/internal/ringbuf"
	"github.com/ijkzen/artemis/internal/safeurl"
)

// Transport type names, matching the configuration's `type` values.
const (
	TypeStdio = "stdio"
	TypeHTTP  = "http"
)

// Documented limits.
const (
	// DefaultStartupTimeout bounds connecting and the initial listing.
	DefaultStartupTimeout = 30 * time.Second
	// DefaultExecutionTimeout bounds one tool call.
	DefaultExecutionTimeout = 60 * time.Second
	// MaxFrameBytes bounds one stdio frame or one HTTP response body.
	MaxFrameBytes = 20 << 20
	// MaxStderrBytes is the diagnostic ring kept per stdio server.
	MaxStderrBytes = 64 << 10
	// MaxSchemaBytes bounds one tool's input schema. A larger or malformed
	// schema suspends the whole server: a broken definition is a trust signal.
	MaxSchemaBytes = 256 << 10
	// MaxToolsPerServer bounds the tools one server may expose.
	MaxToolsPerServer = 64
	// MaxResourcesPerServer bounds the entries one resource listing returns.
	MaxResourcesPerServer = 200
	// MaxToolTextBytes bounds the text of one tool result.
	MaxToolTextBytes = 50 << 10
	// clientName and clientVersion identify this client to a server.
	clientName    = "artemis"
	clientVersion = "1.0.0"
)

// Errors, matched with errors.Is.
var (
	// ErrServerLost reports that an established connection dropped. The call
	// that observes it fails and is never retried automatically.
	ErrServerLost = errors.New("mcp: server connection lost")
	// ErrNotConnected reports a call on a connection that was never opened or
	// was closed.
	ErrNotConnected = errors.New("mcp: not connected")
	// ErrInputUnsupported reports a server result that asks the client for
	// input. V1 offers no elicitation, sampling, or roots, so the call fails.
	ErrInputUnsupported = errors.New("mcp: server asked for client input")
	// ErrResponseTooLarge reports a result over the transport or text cap.
	ErrResponseTooLarge = errors.New("mcp: response exceeds the size cap")
	// ErrInvalidSchema reports a tool input schema that is not valid JSON or
	// is over the cap. It suspends the whole server.
	ErrInvalidSchema = errors.New("mcp: invalid tool input schema")
	// ErrUnknownTool reports a call naming a tool the server does not expose.
	ErrUnknownTool = errors.New("mcp: unknown tool")
	// ErrUnknownResource reports a read naming a URI the server does not list.
	ErrUnknownResource = errors.New("mcp: unknown resource")
	// ErrConnect reports a connection that never reached the ready state.
	ErrConnect = errors.New("mcp: cannot connect")
)

// ServerConfig is one server's resolved connection settings. It is built from
// configuration and the credential store; it never carries a loggable secret.
type ServerConfig struct {
	// Name is the configured server name.
	Name string
	// Type is TypeStdio or TypeHTTP.
	Type string
	// Command is the stdio argv. It is executed directly, never through a
	// shell.
	Command []string
	// URL is the Streamable HTTP endpoint.
	URL string
	// Env is merged into the sanitized child environment. Stdio only.
	Env map[string]string
	// Headers are the static HTTP headers. HTTP only.
	Headers map[string]string
	// Workdir is the stdio working directory. Empty uses the process working
	// directory; the manager always resolves it to the workspace root.
	Workdir string
	// Disabled is a declaration's `enabled: false` (or `disabled: true`), for
	// either global or project servers. Automatic connect cycles skip it; an
	// explicit manual Connect may override it for this process.
	Disabled bool
	// ProtocolVersion is the configured MCP protocol revision: empty
	// negotiates the newest era the server accepts, "legacy" speaks the
	// pre-v2 era, "2026-07-28" pins that revision.
	ProtocolVersion string
	// Isolation is the configured process sharing: "workspace" shares one
	// stdio process across the workspace's sessions, empty keeps one per
	// session.
	Isolation string
	// StartupTimeout, CatalogTimeout, and ExecutionTimeout override the
	// shared defaults when non-zero.
	StartupTimeout   time.Duration
	CatalogTimeout   time.Duration
	ExecutionTimeout time.Duration
}

func (c ServerConfig) startup() time.Duration {
	if c.StartupTimeout > 0 {
		return c.StartupTimeout
	}
	return DefaultStartupTimeout
}

func (c ServerConfig) catalog() time.Duration {
	if c.CatalogTimeout > 0 {
		return c.CatalogTimeout
	}
	return DefaultStartupTimeout
}

func (c ServerConfig) execution() time.Duration {
	if c.ExecutionTimeout > 0 {
		return c.ExecutionTimeout
	}
	return DefaultExecutionTimeout
}

// ConnectOptions configures one connection.
type ConnectOptions struct {
	// Logger receives lifecycle messages. Nil means slog.Default. A message
	// never carries a header value, an environment value, or a credential.
	Logger *slog.Logger
	// Guard supplies the Streamable HTTP SSRF policy. Nil builds one from
	// AllowNonPublic. Tests inject a permissive one.
	Guard *safeurl.Client
	// AllowNonPublic permits a loopback or private HTTP endpoint. It is the
	// caller's configuration decision; a project-declared remote server never
	// gets it.
	AllowNonPublic bool
	// Timeout overrides the startup timeout.
	Timeout time.Duration
	// BaseEnv is the parent environment the sanitized child environment is
	// built from. Nil uses os.Environ.
	BaseEnv []string
}

// protocolVersionLegacy is the newest pre-v2 revision the SDK supports.
// Offering it skips the v2 discovery probe and negotiates the legacy era
// directly; the server may answer with an older one.
const protocolVersionLegacy = "2025-11-25"

// sessionOptions maps the configured protocol revision onto the SDK's
// initialize path: empty negotiates (the SDK probes the v2 era and falls
// back), "legacy" speaks the pre-v2 era, a date pins that revision. The
// reference resolves the same three settings in its adapter
// (mcp/index.ts resolveVersionNegotiationMode).
func sessionOptions(protocolVersion string) *sdkmcp.ClientSessionOptions {
	switch protocolVersion {
	case "legacy":
		return &sdkmcp.ClientSessionOptions{ProtocolVersion: protocolVersionLegacy}
	case "2026-07-28":
		return &sdkmcp.ClientSessionOptions{ProtocolVersion: protocolVersion}
	default:
		return nil
	}
}

// Tool is one tool a server advertises.
type Tool struct {
	// Name is the server's own tool name.
	Name string
	// ModelName is the provider-safe "<server>_<tool>" name.
	ModelName string
	// Description is the server's description, or a synthesized one.
	Description string
	// InputSchema is the raw JSON Schema, validated and bounded.
	InputSchema []byte
	// OutputSchema is the raw JSON Schema for structuredContent, or nil when
	// the server declares none.
	OutputSchema []byte
	// ReadOnly is the untrusted readOnlyHint. It classifies concurrency and
	// never authorizes a call.
	ReadOnly bool
	// Idempotent and Destructive are untrusted idempotentHint/destructiveHint
	// metadata for concurrency scheduling only (ZCode mcp/index.ts). They never
	// authorize a call and do not affect DefinitionHash/approval pins.
	Idempotent  bool
	Destructive bool
	// DefinitionHash pins the model name, description, and schema.
	DefinitionHash string
}

// Resource is one resource a server advertises.
type Resource struct {
	URI         string
	Name        string
	Description string
	MIMEType    string
}

// ResourceTemplate is one parameterized resource template a server advertises.
type ResourceTemplate struct {
	URITemplate string
	Name        string
	Description string
	MIMEType    string
}

// Content is one part of a tool result or resource read.
type Content struct {
	// Type is "text" or "file".
	Type string
	// Text carries a text part, capped at MaxToolTextBytes.
	Text string
	// Data carries binary content; the caller stores it as an attachment.
	Data []byte
	// MIME names the binary part's media type.
	MIME string
	// Filename suggests a name for a stored attachment.
	Filename string
}

// ToolResult is one completed call.
type ToolResult struct {
	// IsError reports a tool-reported failure. It is still model-facing
	// content, not a transport error.
	IsError bool
	Content []Content
	// StructuredContent is the raw JSON structuredContent object, or nil.
	StructuredContent json.RawMessage
	// Truncated reports that text was capped at MaxToolTextBytes.
	Truncated bool
}

// Conn is one live MCP connection.
type Conn struct {
	cfg          ServerConfig
	log          *slog.Logger
	session      *sdkmcp.ClientSession
	execution    time.Duration
	tools        []Tool
	refreshResMu sync.Mutex
	resourcesMu  sync.Mutex
	resources    []Resource
	templates    []ResourceTemplate
	protocol     string
	closeOnce    sync.Once
	closeErr     error
	stderr       *ringbuf.Buffer
	stderrMu     sync.Mutex
	command      *exec.Cmd
	// redact hides configured secret values in text a server reports back.
	redact *redactor
}

// Connect opens one server connection, negotiates the protocol, and lists its
// tools and resources. A malformed tool schema fails the whole connection with
// ErrInvalidSchema.
func Connect(ctx context.Context, cfg ServerConfig, opts ConnectOptions) (*Conn, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	conn := &Conn{
		cfg:       cfg,
		log:       logger.With("mcp_server", cfg.Name),
		execution: cfg.execution(),
		redact:    newRedactor(cfg),
	}
	startup := cfg.startup()
	if opts.Timeout > 0 {
		startup = opts.Timeout
	}
	connectCtx, cancel := context.WithTimeout(ctx, startup)
	defer cancel()

	// V1 offers no roots, sampling, or elicitation, and it does not answer a
	// multi-round-trip request: an input-required result fails the call
	// instead of being retried with nothing.
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: clientName, Version: clientVersion},
		&sdkmcp.ClientOptions{
			Logger:         logger,
			Capabilities:   &sdkmcp.ClientCapabilities{},
			MultiRoundTrip: &sdkmcp.MultiRoundTripOptions{Disabled: true},
		})
	transport, err := conn.transport(opts)
	if err != nil {
		return nil, err
	}
	session, err := client.Connect(connectCtx, transport, sessionOptions(cfg.ProtocolVersion))
	if err != nil {
		conn.closeTransport()
		return nil, fmt.Errorf("%w: %s: %s", ErrConnect, cfg.Name, boundedError(err))
	}
	conn.session = session
	if result := session.InitializeResult(); result != nil {
		conn.protocol = result.ProtocolVersion
	}
	if err := conn.refreshTools(connectCtx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// A server without the resources capability fails this listing. That is
	// not a connection failure: the server simply has no known resources.
	if err := conn.refreshResources(connectCtx); err != nil {
		logger.Debug("mcp: resources unavailable", "server", cfg.Name, "error", boundedError(err))
		conn.resources = nil
		conn.templates = nil
	}
	logger.Info("mcp: connected", "server", cfg.Name, "protocol", conn.protocol,
		"tools", len(conn.tools), "resources", len(conn.resources))
	return conn, nil
}

// transport builds the SDK transport for the server's type.
func (c *Conn) transport(opts ConnectOptions) (sdkmcp.Transport, error) {
	switch c.cfg.Type {
	case TypeStdio:
		if len(c.cfg.Command) == 0 {
			return nil, fmt.Errorf("%w: %s has no command", ErrConnect, c.cfg.Name)
		}
		// The argv is executed directly, never through a shell. Resolving the
		// program here keeps the error a configuration finding rather than a
		// failed spawn.
		resolved, err := exec.LookPath(c.cfg.Command[0])
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %s not found", ErrConnect, c.cfg.Name, c.cfg.Command[0])
		}
		cmd := exec.Command(resolved, c.cfg.Command[1:]...)
		base := opts.BaseEnv
		if base == nil {
			base = os.Environ()
		}
		// stdio MCP servers use the same sanitized environment as every other
		// child, with no bundled search directory.
		env := childenv.Build(base, childenv.Options{})
		keys := make([]string, 0, len(c.cfg.Env))
		for key := range c.cfg.Env {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			env = append(env, key+"="+c.cfg.Env[key])
		}
		cmd.Env = env
		cmd.Dir = c.cfg.Workdir
		procgroup.Configure(cmd)
		c.stderr = ringbuf.New(MaxStderrBytes)
		cmd.Stderr = &lockedWriter{buffer: c.stderr, mu: &c.stderrMu}
		c.command = cmd
		c.log.Debug("mcp: starting stdio server", "server", c.cfg.Name,
			"command", c.cfg.Command[0], "arguments", len(c.cfg.Command)-1)
		return &sdkmcp.CommandTransport{Command: cmd, MaxLineLength: MaxFrameBytes}, nil
	case TypeHTTP, "":
		if c.cfg.URL == "" {
			return nil, fmt.Errorf("%w: %s has no URL", ErrConnect, c.cfg.Name)
		}
		guard := opts.Guard
		if guard == nil {
			guard = safeurl.New(safeurl.Options{AllowNonPublic: opts.AllowNonPublic})
		}
		if err := guard.CheckTarget(context.Background(), c.cfg.URL); err != nil {
			return nil, fmt.Errorf("%w: %s endpoint refused: %s", ErrConnect, c.cfg.Name, err)
		}
		httpClient := guard.Transport()
		if len(c.cfg.Headers) > 0 {
			httpClient.Transport = &headerRoundTripper{
				base:    httpClient.Transport,
				headers: c.cfg.Headers,
			}
		}
		return &sdkmcp.StreamableClientTransport{
			Endpoint:     c.cfg.URL,
			HTTPClient:   httpClient,
			MaxEventSize: MaxFrameBytes,
		}, nil
	default:
		return nil, fmt.Errorf("%w: %s has unsupported type %q", ErrConnect, c.cfg.Name, c.cfg.Type)
	}
}

// headerRoundTripper adds the configured static headers to every request. The
// values are never logged or echoed.
type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

// RoundTrip implements http.RoundTripper.
func (t *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for key, value := range t.headers {
		clone.Header.Set(key, value)
	}
	return t.base.RoundTrip(clone)
}

// lockedWriter serializes writes into the diagnostic ring.
type lockedWriter struct {
	buffer *ringbuf.Buffer
	mu     *sync.Mutex
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.buffer.Write(p)
	return len(p), nil
}

// refreshTools re-lists the server's tools and re-validates every definition.
func (c *Conn) refreshTools(ctx context.Context) error {
	catalogCtx, cancel := context.WithTimeout(ctx, c.cfg.catalog())
	defer cancel()
	raw := make([]*sdkmcp.Tool, 0, 8)
	pairs := make([]Pair, 0, 8)
	for tool, err := range c.session.Tools(catalogCtx, nil) {
		if err != nil {
			return fmt.Errorf("%w: list tools of %s: %s", ErrServerLost, c.cfg.Name, boundedError(err))
		}
		if len(raw) >= MaxToolsPerServer {
			break
		}
		raw = append(raw, tool)
		pairs = append(pairs, Pair{Server: c.cfg.Name, Tool: tool.Name})
	}
	names := AssignNames(pairs)
	tools := make([]Tool, 0, len(raw))
	for _, tool := range raw {
		modelName := names[Pair{Server: c.cfg.Name, Tool: tool.Name}]
		if modelName == "" {
			c.log.Debug("mcp: skip a tool without a provider-safe name",
				"server", c.cfg.Name, "tool", tool.Name)
			continue
		}
		schema, err := encodeSchema(tool.InputSchema)
		if err != nil {
			return fmt.Errorf("%w: %s/%s: %s", ErrInvalidSchema, c.cfg.Name, tool.Name, err)
		}
		var outputSchema []byte
		if tool.OutputSchema != nil {
			outputSchema, err = encodeSchema(tool.OutputSchema)
			if err != nil {
				return fmt.Errorf("%w: %s/%s output: %s", ErrInvalidSchema, c.cfg.Name, tool.Name, err)
			}
		}
		description := strings.TrimSpace(sanitizeText(tool.Description))
		if description == "" {
			description = "The " + tool.Name + " tool of the " + c.cfg.Name + " MCP server."
		}
		readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		idempotent := tool.Annotations != nil && tool.Annotations.IdempotentHint
		destructive := tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint
		tools = append(tools, Tool{
			Name:           tool.Name,
			ModelName:      modelName,
			Description:    description,
			InputSchema:    schema,
			OutputSchema:   outputSchema,
			ReadOnly:       readOnly,
			Idempotent:     idempotent,
			Destructive:    destructive,
			DefinitionHash: DefinitionHash(modelName, description, schema),
		})
	}
	c.tools = tools
	return nil
}

// refreshResources lists the server's resources and resource templates.
// A server that does not advertise the resources capability — or answers
// resources/list with method-not-found despite its capabilities — exposes no
// resources: that clears the cached lists rather than failing the call.
func (c *Conn) refreshResources(ctx context.Context) error {
	// Serialize refreshes per connection, but do not hold resourcesMu across
	// network I/O so status readers never block on a server listing call.
	c.refreshResMu.Lock()
	defer c.refreshResMu.Unlock()

	if result := c.session.InitializeResult(); result != nil && result.Capabilities != nil && result.Capabilities.Resources == nil {
		c.clearResources()
		return nil
	}

	catalogCtx, cancel := context.WithTimeout(ctx, c.cfg.catalog())
	defer cancel()
	resources := make([]Resource, 0, 8)
	for resource, err := range c.session.Resources(catalogCtx, nil) {
		if err != nil {
			if isMethodNotFound(err) {
				c.log.Debug("mcp: resources/list unsupported by server")
				c.clearResources()
				return nil
			}
			return err
		}
		if len(resources) >= MaxResourcesPerServer {
			break
		}
		resources = append(resources, Resource{
			URI:         resource.URI,
			Name:        resource.Name,
			Description: sanitizeText(resource.Description),
			MIMEType:    resource.MIMEType,
		})
	}
	templates := make([]ResourceTemplate, 0, 4)
	// Some servers advertise concrete resources without implementing template
	// listing; like OpenCode V2, treat a template-listing failure as no templates.
	for template, err := range c.session.ResourceTemplates(catalogCtx, nil) {
		if err != nil {
			c.log.Debug("mcp: resource templates unavailable", "error", boundedError(err))
			templates = nil
			break
		}
		if len(templates) >= MaxResourcesPerServer {
			break
		}
		templates = append(templates, ResourceTemplate{
			URITemplate: template.URITemplate,
			Name:        template.Name,
			Description: sanitizeText(template.Description),
			MIMEType:    template.MIMEType,
		})
	}
	c.resourcesMu.Lock()
	c.resources = resources
	c.templates = templates
	c.resourcesMu.Unlock()
	return nil
}

// clearResources resets the cached resource lists under resourcesMu.
func (c *Conn) clearResources() {
	c.resourcesMu.Lock()
	c.resources = nil
	c.templates = nil
	c.resourcesMu.Unlock()
}

// isMethodNotFound reports a JSON-RPC -32601 response.
func isMethodNotFound(err error) bool {
	var rpcErr *jsonrpc.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == jsonrpc.CodeMethodNotFound
}

// Tools returns the advertised tools in listing order.
func (c *Conn) Tools() []Tool {
	return append([]Tool(nil), c.tools...)
}

// Resources returns the listed concrete resources followed by template
// entries projected as resources (the shape the settings UI lists).
func (c *Conn) Resources() []Resource {
	c.resourcesMu.Lock()
	defer c.resourcesMu.Unlock()

	out := make([]Resource, 0, len(c.resources)+len(c.templates))
	out = append(out, c.resources...)
	for _, template := range c.templates {
		if len(out) >= MaxResourcesPerServer {
			break
		}
		out = append(out, Resource{
			URI:         template.URITemplate,
			Name:        template.Name,
			Description: template.Description,
			MIMEType:    template.MIMEType,
		})
	}
	return out
}

// ConcreteResources returns the listed concrete resources without template
// entries.
func (c *Conn) ConcreteResources() []Resource {
	c.resourcesMu.Lock()
	defer c.resourcesMu.Unlock()
	return append([]Resource(nil), c.resources...)
}

// Templates returns the listed resource templates.
func (c *Conn) Templates() []ResourceTemplate {
	c.resourcesMu.Lock()
	defer c.resourcesMu.Unlock()
	return append([]ResourceTemplate(nil), c.templates...)
}

// ProtocolVersion reports the negotiated protocol revision.
func (c *Conn) ProtocolVersion() string {
	return c.protocol
}

// ListTools re-lists the server's tools, which is how a tool-list change is
// detected.
func (c *Conn) ListTools(ctx context.Context) ([]Tool, error) {
	if c.session == nil {
		return nil, ErrNotConnected
	}
	if err := c.refreshTools(ctx); err != nil {
		return nil, err
	}
	return c.Tools(), nil
}

// ListResources re-lists the server's resources and templates, with templates
// projected into the combined resource list the HTTP settings API returns.
func (c *Conn) ListResources(ctx context.Context) ([]Resource, error) {
	if c.session == nil {
		return nil, ErrNotConnected
	}
	if err := c.refreshResources(ctx); err != nil {
		return nil, err
	}
	return c.Resources(), nil
}

// CallTool executes one tool. Arguments are passed through verbatim. A
// transport failure is ErrServerLost, and the call is never retried.
func (c *Conn) CallTool(ctx context.Context, name string, arguments []byte) (*ToolResult, error) {
	if c.session == nil {
		return nil, ErrNotConnected
	}
	callCtx, cancel := context.WithTimeout(ctx, c.execution)
	defer cancel()
	var parsed any
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &parsed); err != nil {
			return nil, fmt.Errorf("mcp: invalid tool arguments: %w", err)
		}
	}
	result, err := c.session.CallTool(callCtx, &sdkmcp.CallToolParams{Name: name, Arguments: parsed})
	if err != nil {
		return nil, c.transportError(err)
	}
	if result.NeedsInput() {
		return nil, ErrInputUnsupported
	}
	return c.toToolResult(result)
}

// ReadResource reads one advertised resource or a URI matching one of the
// server's resource templates (expanded uriTemplate placeholders). The text
// cap applies to every text part.
func (c *Conn) ReadResource(ctx context.Context, uri string) ([]Content, error) {
	if c.session == nil {
		return nil, ErrNotConnected
	}
	known := false
	for _, resource := range c.ConcreteResources() {
		if resource.URI == uri {
			known = true
			break
		}
	}
	if !known {
		for _, template := range c.Templates() {
			tmpl, tmplErr := uritemplate.New(template.URITemplate)
			if tmplErr == nil && tmpl.Regexp().MatchString(uri) {
				known = true
				break
			}
		}
	}
	if !known {
		return nil, fmt.Errorf("%w: %s", ErrUnknownResource, uri)
	}
	readCtx, cancel := context.WithTimeout(ctx, c.cfg.execution())
	defer cancel()
	result, err := c.session.ReadResource(readCtx, &sdkmcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, c.transportError(err)
	}
	if result.NeedsInput() {
		return nil, ErrInputUnsupported
	}
	return contentsOf(result.Contents)
}

// toToolResult lowers an SDK result into the transport-neutral shape, applying
// the text and media caps. The text cap is a total: however many parts the
// server splits its text into, the model reads at most MaxToolTextBytes of
// one result, the same budget the built-in tools bound.
func (c *Conn) toToolResult(result *sdkmcp.CallToolResult) (*ToolResult, error) {
	out := &ToolResult{IsError: result.IsError}
	var text strings.Builder
	// remaining is the text budget the result has left. appendText spends it
	// across every text-bearing part, flushes included; once it runs out,
	// later text is dropped and the truncation flag marks the cut.
	remaining := MaxToolTextBytes
	appendText := func(value string) {
		if value == "" {
			return
		}
		if remaining <= 0 {
			out.Truncated = true
			return
		}
		budget := remaining
		if text.Len() > 0 {
			budget-- // the newline that joins consecutive parts
		}
		if budget <= 0 {
			out.Truncated = true
			return
		}
		take := len(value)
		if take > budget {
			take = budget
			// Do not split a multi-byte rune.
			for take > 0 && !utf8Start(value[take]) {
				take--
			}
			out.Truncated = true
		}
		if text.Len() > 0 {
			text.WriteString("\n")
		}
		text.WriteString(value[:take])
		remaining = budget - take
	}
	flushText := func() {
		if text.Len() == 0 {
			return
		}
		capped, truncated := capText(text.String())
		out.Content = append(out.Content, Content{Type: "text", Text: capped})
		out.Truncated = out.Truncated || truncated
		text.Reset()
	}
	for _, part := range result.Content {
		switch typed := part.(type) {
		case *sdkmcp.TextContent:
			appendText(typed.Text)
		case *sdkmcp.ImageContent:
			flushText()
			if len(typed.Data) > MaxFrameBytes {
				return nil, ErrResponseTooLarge
			}
			out.Content = append(out.Content, Content{
				Type: "file", Data: typed.Data, MIME: typed.MIMEType, Filename: "mcp-image",
			})
		case *sdkmcp.AudioContent:
			flushText()
			if len(typed.Data) > MaxFrameBytes {
				return nil, ErrResponseTooLarge
			}
			out.Content = append(out.Content, Content{
				Type: "file", Data: typed.Data, MIME: typed.MIMEType, Filename: "mcp-audio",
			})
		case *sdkmcp.EmbeddedResource:
			flushText()
			if typed.Resource == nil {
				continue
			}
			parts, err := contentsOf([]*sdkmcp.ResourceContents{typed.Resource})
			if err != nil {
				return nil, err
			}
			for _, item := range parts {
				if item.Type == "text" {
					appendText(item.Text)
					continue
				}
				flushText()
				out.Content = append(out.Content, item)
			}
		case *sdkmcp.ResourceLink:
			flushText()
			appendText("Resource link: " + sanitizeText(typed.URI))
		}
	}
	flushText()
	if result.StructuredContent != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return nil, fmt.Errorf("mcp: encode structured content: %w", err)
		}
		out.StructuredContent = raw
	}
	if len(out.Content) == 0 && len(out.StructuredContent) > 0 {
		appendText(string(out.StructuredContent))
		flushText()
	}
	if len(out.Content) == 0 {
		out.Content = []Content{{Type: "text", Text: "The tool returned no content."}}
	}
	return out, nil
}

// contentsOf lowers resource contents into the transport-neutral shape.
func contentsOf(contents []*sdkmcp.ResourceContents) ([]Content, error) {
	out := make([]Content, 0, len(contents))
	for _, item := range contents {
		if item == nil {
			continue
		}
		if item.Blob != nil {
			if len(item.Blob) > MaxFrameBytes {
				return nil, ErrResponseTooLarge
			}
			out = append(out, Content{
				Type: "file", Data: item.Blob, MIME: item.MIMEType, Filename: "mcp-resource",
			})
			continue
		}
		text, truncated := capText(item.Text)
		if truncated {
			// The model sees the capped form with a marker, so a short reply
			// does not read as the whole resource.
			text += "\n[truncated]"
		}
		out = append(out, Content{Type: "text", Text: text, MIME: item.MIMEType})
	}
	if len(out) == 0 {
		out = []Content{{Type: "text", Text: "The resource returned no content."}}
	}
	return out, nil
}

// Diagnostics returns the captured stderr tail. It is diagnostic only and
// never reaches the model.
func (c *Conn) Diagnostics() string {
	if c.stderr == nil {
		return ""
	}
	c.stderrMu.Lock()
	raw := string(c.stderr.Bytes())
	c.stderrMu.Unlock()
	// The tail is server-authored and may echo the environment it was given,
	// so the configured values are removed before the text leaves the client.
	return sanitizeText(c.redact.redact(raw))
}

// Close ends the connection and the stdio process group.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		if c.session != nil {
			c.closeErr = c.session.Close()
		}
		c.closeTransport()
	})
	return c.closeErr
}

// closeTransport ends the stdio child if it is still running.
func (c *Conn) closeTransport() {
	if c.command != nil && c.command.Process != nil {
		procgroup.Kill(c.command, procgroup.KillGrace)
	}
}

// transportError maps an SDK failure to this package's errors. A closed
// connection is ErrServerLost: the call that observes it fails and is not
// retried.
func (c *Conn) transportError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("%w: %s", ErrServerLost, boundedError(err))
}

// boundedError bounds and sanitizes an error message. A server controls the
// text, so it is treated as untrusted content.
func boundedError(err error) string {
	message := sanitizeText(err.Error())
	if len(message) > 512 {
		message = message[:512] + "..."
	}
	return message
}

// encodeSchema validates and bounds one tool input schema.
func encodeSchema(schema any) ([]byte, error) {
	if schema == nil {
		return []byte(`{"type":"object"}`), nil
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("schema is not valid JSON")
	}
	if len(encoded) > MaxSchemaBytes {
		return nil, fmt.Errorf("schema exceeds %d bytes", MaxSchemaBytes)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		return nil, fmt.Errorf("schema is not a JSON object")
	}
	return encoded, nil
}

// capText truncates text at MaxToolTextBytes and reports whether it did.
func capText(text string) (string, bool) {
	if len(text) <= MaxToolTextBytes {
		return text, false
	}
	cut := MaxToolTextBytes
	// Do not split a multi-byte rune.
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}
	return text[:cut], true
}

// utf8Start reports whether b starts a UTF-8 rune.
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// sanitizeText flattens control characters other than a newline or a tab, so
// server-authored text cannot drive a terminal or forge a record.
func sanitizeText(value string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t':
			return r
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, value)
}

// redactor replaces configured secret values in text the server publishes back
// to us. A stdio server's stderr is the place a credential is most likely to
// leak: its environment carries the mcp/<server> object, and a server that
// dumps its environment would otherwise publish the value through the
// diagnostics endpoint. No configured value is exempt, whatever its length: a
// short value is hidden only as a whole token, so ordinary words it happens to
// appear inside survive.
type redactor struct {
	// values are the long values, replaced wherever they appear.
	values []string
	// tokens are the short values, replaced only as standalone tokens.
	tokens []string
}

// newRedactor collects every value worth hiding.
func newRedactor(cfg ServerConfig) *redactor {
	values := make([]string, 0, len(cfg.Env)+len(cfg.Headers))
	tokens := make([]string, 0, len(cfg.Env)+len(cfg.Headers))
	collect := func(value string) {
		if value == "" {
			return
		}
		if len(value) >= 8 {
			values = append(values, value)
			return
		}
		// A short value cannot be told apart from ordinary text by shape, so
		// it is replaced only as a whole token: an echoed assignment, a JSON
		// pair, or a header line still delimits it.
		tokens = append(tokens, value)
	}
	for _, value := range cfg.Env {
		collect(value)
	}
	for _, value := range cfg.Headers {
		// A static header value may be a compound form such as "Bearer abc";
		// the whole value and its credential part are both hidden.
		collect(value)
		if _, tail, ok := strings.Cut(value, " "); ok {
			collect(tail)
		}
	}
	// Longest first, so a shorter value that is a substring of a longer one
	// cannot leave the longer one's prefix behind.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	sort.Slice(tokens, func(i, j int) bool { return len(tokens[i]) > len(tokens[j]) })
	return &redactor{values: values, tokens: tokens}
}

// redact replaces every recorded value with the standard marker.
func (r *redactor) redact(text string) string {
	if r == nil {
		return text
	}
	for _, value := range r.values {
		text = strings.ReplaceAll(text, value, secretMarker)
	}
	for _, value := range r.tokens {
		text = replaceWholeToken(text, value, secretMarker)
	}
	return text
}

// replaceWholeToken replaces every standalone occurrence of value with the
// marker. An occurrence is standalone when neither neighbor is a letter or a
// digit, which is how an echoed assignment, a JSON pair, or a header line
// delimits a value; a match inside a larger word stays alone.
func replaceWholeToken(text, value, marker string) string {
	if value == "" {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for {
		i := strings.Index(text, value)
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		end := i + len(value)
		if tokenBoundary(text, i, end) {
			out.WriteString(text[:i])
			out.WriteString(marker)
		} else {
			out.WriteString(text[:end])
		}
		text = text[end:]
	}
}

// tokenBoundary reports whether the runes just before and just after
// text[start:end] are not letters or digits.
func tokenBoundary(text string, start, end int) bool {
	if start > 0 {
		if r, _ := utf8.DecodeLastRuneInString(text[:start]); isTokenRune(r) {
			return false
		}
	}
	if end < len(text) {
		if r, _ := utf8.DecodeRuneInString(text[end:]); isTokenRune(r) {
			return false
		}
	}
	return true
}

// isTokenRune reports whether r continues a word a token boundary must not
// cut into.
func isTokenRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// secretMarker is the literal a redacted diagnostic carries.
const secretMarker = "[REDACTED]"
