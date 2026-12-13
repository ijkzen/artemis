//go:build unix

package server_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/pty"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// TestDaemonPTYSurface drives the workspace PTY REST surface over real HTTP:
// create, list, attach tickets, resize, delete, and the per-workspace limit.
func TestDaemonPTYSurface(t *testing.T) {
	t.Parallel()
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
		PTY:        pty.Limits{PerWorkspace: 1},
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })

	server := httptest.NewServer(d.Handler())
	t.Cleanup(server.Close)
	client, err := sdk.NewClient(sdk.Config{
		Endpoint:  server.URL,
		Transport: http.DefaultTransport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	capabilities := strings.Join(client.Meta().Capabilities, ",")
	if !strings.Contains(capabilities, protocol.CapabilityPTY) || !strings.Contains(capabilities, protocol.CapabilityJobs) {
		t.Fatalf("capabilities = %q, want pty and jobs", capabilities)
	}

	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	terminal, err := client.CreatePTY(ctx, workspace.ID, sdk.CreatePTYRequest{
		Title:   "test terminal",
		Command: "cat",
		Cols:    100,
		Rows:    30,
	})
	if err != nil {
		t.Fatalf("CreatePTY: %v", err)
	}
	if terminal.Status != protocol.PTYStatusRunning || terminal.Cols != 100 || terminal.Rows != 30 {
		t.Fatalf("PTY = %+v", terminal)
	}
	if terminal.Title != "test terminal" || terminal.Shell == "" {
		t.Fatalf("PTY title/shell = %q/%q", terminal.Title, terminal.Shell)
	}

	list, err := client.ListPTYs(ctx, workspace.ID, "")
	if err != nil {
		t.Fatalf("ListPTYs: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != terminal.ID {
		t.Fatalf("list = %+v", list.Items)
	}

	_, err = client.CreatePTY(ctx, workspace.ID, sdk.CreatePTYRequest{Command: "cat"})
	var apiErr *sdk.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "pty_limit" {
		t.Fatalf("second CreatePTY = %v, want pty_limit", err)
	}

	attach, err := client.AttachPTY(ctx, workspace.ID, terminal.ID)
	if err != nil {
		t.Fatalf("AttachPTY: %v", err)
	}
	if attach.Token == "" || !strings.HasPrefix(attach.WsPath, "/api/v1/ptys/attach?token=") {
		t.Fatalf("attach = %+v", attach)
	}
	second, err := client.AttachPTY(ctx, workspace.ID, terminal.ID)
	if err != nil {
		t.Fatalf("second AttachPTY: %v", err)
	}
	if second.Token == attach.Token {
		t.Fatal("two attach tickets used the same token")
	}

	// The attach route authenticates with the ticket, not the bearer token; an
	// unknown ticket is refused before any upgrade.
	response, err := http.Get(server.URL + "/api/v1/ptys/attach?token=not-a-ticket")
	if err != nil {
		t.Fatalf("GET attach route: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown ticket status = %d, want 401", response.StatusCode)
	}

	if err := client.ResizePTY(ctx, workspace.ID, terminal.ID, 120, 40); err != nil {
		t.Fatalf("ResizePTY: %v", err)
	}
	resized, err := client.GetPTY(ctx, workspace.ID, terminal.ID)
	if err != nil {
		t.Fatalf("GetPTY: %v", err)
	}
	if resized.Cols != 120 || resized.Rows != 40 {
		t.Fatalf("resized = %dx%d, want 120x40", resized.Cols, resized.Rows)
	}

	if err := client.DeletePTY(ctx, workspace.ID, terminal.ID); err != nil {
		t.Fatalf("DeletePTY: %v", err)
	}
	if _, err := client.GetPTY(ctx, workspace.ID, terminal.ID); !errors.As(err, &apiErr) || apiErr.Code != "pty_not_found" {
		t.Fatalf("GetPTY after delete = %v, want pty_not_found", err)
	}
	if err := client.ResizePTY(ctx, workspace.ID, terminal.ID, 80, 24); !errors.As(err, &apiErr) || apiErr.Code != "pty_not_found" {
		t.Fatalf("ResizePTY after delete = %v, want pty_not_found", err)
	}
}

// writeFakeShell writes an executable shell script that stays alive, so a
// PTY can start it and the test can read its path back.
func writeFakeShell(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-shell")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatalf("write the fake shell: %v", err)
	}
	return path
}

// newPTYHarness starts one daemon over the given config home (empty for a
// fresh one) and a connected client over real HTTP.
func newPTYHarness(t *testing.T, configHome string) (*sdk.Client, context.Context) {
	t.Helper()
	if configHome == "" {
		configHome = t.TempDir()
	}
	d, err := daemon.Start(context.Background(), daemon.Options{
		StateDir:   t.TempDir(),
		ConfigHome: configHome,
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Shutdown(context.Background()) })
	server := httptest.NewServer(d.Handler())
	t.Cleanup(server.Close)
	client, err := sdk.NewClient(sdk.Config{
		Endpoint:  server.URL,
		Transport: http.DefaultTransport,
		Token:     sdk.StaticToken(d.LocalToken()),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	if err := client.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return client, ctx
}

// The terminal runs the user's login shell, as the reference does, not the
// shell tool's profile-free bash.
func TestDaemonPTYUsesTheLoginShell(t *testing.T) {
	shell := writeFakeShell(t)
	t.Setenv("SHELL", shell)
	client, ctx := newPTYHarness(t, "")

	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	terminal, err := client.CreatePTY(ctx, workspace.ID, sdk.CreatePTYRequest{})
	if err != nil {
		t.Fatalf("CreatePTY: %v", err)
	}
	t.Cleanup(func() { _ = client.DeletePTY(ctx, workspace.ID, terminal.ID) })
	if terminal.Shell != shell {
		t.Fatalf("the PTY shell = %q, want the login shell %q", terminal.Shell, shell)
	}
}

// An explicit shell.path in the global configuration wins over the login
// shell, so the terminal is not fixed to bash.
func TestDaemonPTYUsesTheConfiguredShell(t *testing.T) {
	shell := writeFakeShell(t)
	configHome := t.TempDir()
	config := fmt.Sprintf(`{"shell":{"path":%q}}`, shell)
	if err := os.WriteFile(filepath.Join(configHome, "artemis.json"), []byte(config), 0o600); err != nil {
		t.Fatalf("write the global config: %v", err)
	}
	t.Setenv("SHELL", "/bin/sh")
	client, ctx := newPTYHarness(t, configHome)

	workspace, err := client.CreateWorkspace(ctx, t.TempDir())
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	terminal, err := client.CreatePTY(ctx, workspace.ID, sdk.CreatePTYRequest{})
	if err != nil {
		t.Fatalf("CreatePTY: %v", err)
	}
	t.Cleanup(func() { _ = client.DeletePTY(ctx, workspace.ID, terminal.ID) })
	if terminal.Shell != shell {
		t.Fatalf("the PTY shell = %q, want the configured %q", terminal.Shell, shell)
	}
}
