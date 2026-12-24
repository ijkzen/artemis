package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Invariant: artemisd exposes pprof only when --pprof-listen or
// ARTEMIS_PPROF_LISTEN selects a loopback address; explicit flag beats env,
// non-loopback values fail startup, and closing the serve context closes the
// debug listener.
func TestServeContextPProfFlagEnvAndLifecycle(t *testing.T) {
	// Not parallel: t.Setenv and serveContext's slog.SetDefault touch process
	// globals. HOME and the platform config vars point at t.TempDir() so
	// daemon.Start never reads the developer's real global config.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AppData", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))

	plainClient := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	defer plainClient.CloseIdleConnections()

	t.Run("disabled by default", func(t *testing.T) {
		t.Setenv("ARTEMIS_PPROF_LISTEN", "")
		stateDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- serveContext(ctx, []string{"--state-dir", stateDir, "--listen", "127.0.0.1:0"})
		}()

		endpoint := waitForDiscoveryEndpoint(t, stateDir, done)
		tokenBytes, err := os.ReadFile(filepath.Join(stateDir, "local-token"))
		if err != nil {
			t.Fatalf("read local-token: %v", err)
		}
		tlsClient := &http.Client{Transport: &http.Transport{
			Proxy:           nil,
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13},
		}}
		defer tlsClient.CloseIdleConnections()

		req, err := http.NewRequest(http.MethodGet, endpoint+"/debug/pprof/", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tokenBytes)))
		resp, err := tlsClient.Do(req)
		if err != nil {
			t.Fatalf("GET API /debug/pprof/: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("default-off API GET /debug/pprof/ = %d, want 404", resp.StatusCode)
		}

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serveContext returned %v after cancel, want nil", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("serveContext did not stop within 10s of context cancel")
		}
	})

	t.Run("env default serves and closes with context", func(t *testing.T) {
		addr := reserveLoopbackAddr(t)
		t.Setenv("ARTEMIS_PPROF_LISTEN", addr)
		stateDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- serveContext(ctx, []string{"--state-dir", stateDir, "--listen", "127.0.0.1:0"})
		}()

		waitForPProfOK(t, plainClient, "http://"+addr+"/debug/pprof/heap?debug=1", done)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serveContext returned %v after cancel, want nil", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("serveContext did not stop within 10s of context cancel")
		}
		assertPortClosed(t, addr)
	})

	t.Run("explicit flag overrides invalid env", func(t *testing.T) {
		t.Setenv("ARTEMIS_PPROF_LISTEN", "0.0.0.0:0")
		addr := reserveLoopbackAddr(t)
		stateDir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- serveContext(ctx, []string{
				"--state-dir", stateDir,
				"--listen", "127.0.0.1:0",
				"--pprof-listen", addr,
			})
		}()

		waitForPProfOK(t, plainClient, "http://"+addr+"/debug/pprof/cmdline", done)
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serveContext returned %v after cancel, want nil", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("serveContext did not stop within 10s of context cancel")
		}
		assertPortClosed(t, addr)
	})

	t.Run("non-loopback env without flag fails startup", func(t *testing.T) {
		t.Setenv("ARTEMIS_PPROF_LISTEN", "0.0.0.0:0")
		err := serveContext(context.Background(), []string{
			"--state-dir", t.TempDir(),
			"--listen", "127.0.0.1:0",
		})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "loopback") {
			t.Fatalf("serveContext with non-loopback env error = %v, want loopback refusal", err)
		}
	})
}

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback listener: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close reserved listener: %v", err)
	}
	return addr
}

func waitForDiscoveryEndpoint(t *testing.T, stateDir string, done <-chan error) string {
	t.Helper()
	deadline := time.After(15 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	path := filepath.Join(stateDir, "server.json")
	for {
		select {
		case err := <-done:
			t.Fatalf("serveContext exited before discovery: %v", err)
		case <-deadline:
			t.Fatal("server.json discovery file not written within 15s")
		case <-ticker.C:
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var d struct {
				Endpoint string `json:"endpoint"`
			}
			if json.Unmarshal(data, &d) == nil && d.Endpoint != "" {
				return d.Endpoint
			}
		}
	}
}

func waitForPProfOK(t *testing.T, client *http.Client, url string, done <-chan error) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("serveContext exited before pprof became ready: %v", err)
		case <-deadline:
			t.Fatalf("pprof endpoint %s did not return 200 within 15s", url)
		case <-ticker.C:
			resp, err := client.Get(url)
			if err != nil {
				continue
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
	}
}

func assertPortClosed(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		t.Errorf("debug port %s still accepting connections after shutdown", addr)
	}
}
