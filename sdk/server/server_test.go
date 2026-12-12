package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
	"github.com/ijkzen/artemis/sdk/server"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// clearCatalogEnvironment keeps credentials from the developer's shell out of
// tests that specify the available providers. Tests using it cannot be parallel.
func clearCatalogEnvironment(t *testing.T) {
	t.Helper()
	snapshot, err := catalog.Embedded()
	if err != nil {
		t.Fatalf("read the embedded catalog: %v", err)
	}
	for _, provider := range snapshot.Providers {
		for _, name := range provider.Env {
			t.Setenv(name, "")
		}
	}
}

func TestEmbeddedServerReturnsAuthenticatedClient(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv, err := server.Start(ctx, server.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	if srv.Endpoint() != "" {
		t.Errorf("Endpoint = %q, want empty for an in-process server", srv.Endpoint())
	}
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	meta := client.Meta()
	if meta.ProtocolVersion != protocol.ProtocolVersion {
		t.Errorf("protocolVersion = %q, want %q", meta.ProtocolVersion, protocol.ProtocolVersion)
	}
	if !protocol.ValidFingerprint(meta.Fingerprint) {
		t.Errorf("fingerprint = %q, not canonical", meta.Fingerprint)
	}

	// The generated client goes through the same bearer-authenticated
	// transport; the public /meta operation proves the transport works.
	if _, err := client.API().GetMeta(ctx); err != nil {
		t.Fatalf("API GetMeta: %v", err)
	}

	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown: %v", err)
	}
	if _, err := srv.Client(); !errors.Is(err, server.ErrClosed) {
		t.Errorf("Client after Shutdown = %v, want ErrClosed", err)
	}
}

func TestEmbeddedServerWithListener(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	srv, err := server.Start(ctx, server.Options{
		StateDir:   t.TempDir(),
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	if srv.Endpoint() == "" {
		t.Fatal("Endpoint is empty with a listener")
	}
	client, err := srv.Client()
	if err != nil {
		t.Fatalf("Client: %v", err)
	}
	if client.Meta().Fingerprint == "" {
		t.Error("client metadata has no fingerprint")
	}
	if srv.Handler() == nil {
		t.Error("Handler is nil")
	}
}

func TestEmbeddedServerRequiresStateDir(t *testing.T) {
	t.Parallel()

	if srv, err := server.Start(context.Background(), server.Options{Logger: quietLogger()}); err == nil {
		_ = srv.Shutdown(context.Background())
		t.Fatal("Start without a state directory succeeded")
	}
}

func TestEmbeddedSecondInstanceIsRefused(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	first, err := server.Start(context.Background(), server.Options{StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	t.Cleanup(func() { _ = first.Shutdown(context.Background()) })

	second, err := server.Start(context.Background(), server.Options{StateDir: dir, ConfigHome: t.TempDir(), Logger: quietLogger()})
	if err == nil {
		_ = second.Shutdown(context.Background())
		t.Fatal("second Start succeeded")
	}
}

func TestPublicSDKDrivesTheTLSListener(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	srv, err := server.Start(context.Background(), server.Options{
		StateDir:   dir,
		ConfigHome: t.TempDir(),
		Listen:     "127.0.0.1:0",
		Logger:     quietLogger(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	// The managed desktop child discovers the endpoint and pin the same way.
	data, err := os.ReadFile(filepath.Join(dir, "server.json"))
	if err != nil {
		t.Fatalf("read discovery file: %v", err)
	}
	var discovery struct {
		Endpoint    string `json:"endpoint"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(data, &discovery); err != nil {
		t.Fatalf("decode discovery file: %v", err)
	}
	pin, err := protocol.ParseFingerprint(discovery.Fingerprint)
	if err != nil {
		t.Fatalf("parse fingerprint: %v", err)
	}

	client, err := sdk.NewClient(sdk.Config{
		Endpoint: discovery.Endpoint,
		Pin:      pin,
		Token:    sdk.StaticToken("stand-in-token"),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Connect(context.Background()); err != nil {
		t.Fatalf("Connect over pinned TLS: %v", err)
	}
	if got := client.Meta().Fingerprint; got != discovery.Fingerprint {
		t.Errorf("meta fingerprint = %q, want %q", got, discovery.Fingerprint)
	}
}
