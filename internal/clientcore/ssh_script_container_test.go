package clientcore_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sshLinuxProbeSource = `package main
import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)
func main() {
	if len(os.Args) != 2 { os.Exit(2) }
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	for _, path := range []string{"/health", "/meta"} {
		resp, err := hc.Get("https://127.0.0.1:" + os.Args[1] + path)
		if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK { os.Exit(1) }
	}
}
`

// TestSSHBootstrapScriptOnLinuxContainers runs the embedded POSIX script
// against a real Linux artemisd binary in throwaway Debian and Alpine
// containers. It only uses Docker and images already present on the local
// machine (never pulls or touches production hosts during `make check`).
func TestSSHBootstrapScriptOnLinuxContainers(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("docker CLI not installed; Linux script integration runs where Docker is available")
	}
	ctxInfo, cancelInfo := context.WithTimeout(context.Background(), 5*time.Second)
	err = exec.CommandContext(ctxInfo, docker, "info", "--format", "{{.ServerVersion}}").Run()
	cancelInfo()
	if err != nil {
		t.Skip("Docker daemon unavailable")
	}

	images := []string{"debian:stable-slim", "alpine:3"}
	if extra := os.Getenv("ARTEMIS_LINUX_SCRIPT_TEST_IMAGES"); extra != "" {
		images = strings.Split(extra, ",")
	}
	present := make([]string, 0, len(images))
	for _, img := range images {
		img = strings.TrimSpace(img)
		if img == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := exec.CommandContext(ctx, docker, "image", "inspect", img).Run()
		cancel()
		if err == nil {
			present = append(present, img)
		}
	}
	if len(present) == 0 {
		t.Skip("no local Debian/Alpine test image present (test never pulls images)")
	}

	fixture := t.TempDir()
	for _, pair := range [][2]string{
		{"ssh_bootstrap.sh", "script.sh"},
		{"testdata/ssh_bootstrap_linux_test.sh", "harness.sh"},
	} {
		raw, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fixture, pair[1]), raw, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	probeSrc := filepath.Join(fixture, "probe.go")
	if err := os.WriteFile(probeSrc, []byte(sshLinuxProbeSource), 0o600); err != nil {
		t.Fatal(err)
	}
	buildGo := func(env []string, out, pkg string) {
		cmd := exec.Command("go", "build", "-trimpath", "-o", out, pkg)
		cmd.Env = append(os.Environ(), env...)
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, raw)
		}
	}
	probePath := filepath.Join(fixture, "probe")
	buildGo([]string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64"}, probePath, probeSrc)
	// Build real Linux artemisd from the current module source offline.
	artemisdOut := filepath.Join(fixture, "artemisd")
	cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w -X github.com/ijkzen/artemis/internal/version.Version=0.9.9-scripttest", "-o", artemisdOut, "../../cmd/artemisd")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build Linux artemisd: %v\n%s", err, raw)
	}

	for _, img := range present {
		img := img
		t.Run(img, func(t *testing.T) {
			// Do not parallelize containers sharing the same fixture read-only mount.
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			args := []string{"run", "--rm", "--user", "0:0", "-e", "HOME=/tmp/artemis-home-" + strings.NewReplacer(":", "_", "/", "_").Replace(img),
				"-v", fixture + ":/fixture:ro", "--entrypoint", "/bin/sh", img, "/fixture/harness.sh"}
			out, err := exec.CommandContext(ctx, docker, args...).CombinedOutput()
			if err != nil {
				t.Fatalf("container %s failed: %v\n%s", img, err, out)
			}
			if !strings.Contains(string(out), "LINUX_SCRIPT_TESTS_OK") {
				t.Fatalf("container %s missing success marker:\n%s", img, out)
			}
		})
	}
}
