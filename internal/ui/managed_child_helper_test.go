package ui

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// helperFingerprint is the fixed certificate fingerprint the helper child
// reports, in the protocol's canonical form.
const helperFingerprint = "sha256:0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"

// runManagedChildHelper is the helper child's behavior, in place of an
// artemisd binary: it listens on an ephemeral loopback port, serves /health,
// writes the discovery file atomically with 0600, removes it on SIGTERM, and
// honors the crash knobs the tests set. The state directory comes from
// --state-dir, the supervisor's own argument, or the environment.
//
//	ARTEMIS_UI_TEST_STATE       state directory (default: --state-dir)
//	ARTEMIS_UI_TEST_CRASH_MS    crash this many milliseconds after discovery
//	ARTEMIS_UI_TEST_CRASH_ONCE  crash once only, when a sentinel is absent
//	ARTEMIS_UI_TEST_NO_LISTEN   serve no /health (health probes fail)
//	ARTEMIS_UI_TEST_NO_DISCOVERY never write the discovery file
func runManagedChildHelper() {
	dir := helperFlag("state-dir")
	if dir == "" {
		dir = os.Getenv("ARTEMIS_UI_TEST_STATE")
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "helper child: no state directory")
		os.Exit(2)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(2)
	}

	// scheduleCrash starts the crash timer the tests asked for, honoring
	// the once-only sentinel: the run after a crash stays up.
	if ms := os.Getenv("ARTEMIS_UI_TEST_CRASH_MS"); ms != "" {
		if n, err := strconv.Atoi(ms); err == nil && n > 0 {
			sentinel := filepath.Join(dir, "helper-crashed-once")
			once := os.Getenv("ARTEMIS_UI_TEST_CRASH_ONCE") == "1"
			if !once || func() bool { _, err := os.Stat(sentinel); return err != nil }() {
				go func() {
					time.Sleep(time.Duration(n) * time.Millisecond)
					if once {
						_ = os.WriteFile(sentinel, []byte("1"), 0o600)
					}
					os.Exit(101)
				}()
			}
		}
	}

	var ln net.Listener
	if os.Getenv("ARTEMIS_UI_TEST_NO_LISTEN") != "1" {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper child:", err)
			os.Exit(2)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"status":"ok"}`)
		})
		server := &http.Server{Handler: mux}
		go func() { _ = server.Serve(ln) }()
	}

	if os.Getenv("ARTEMIS_UI_TEST_NO_DISCOVERY") == "1" {
		if os.Getenv("ARTEMIS_UI_TEST_EXIT_NOW") == "1" {
			// A child that dies at once, before anything: the crash
			// schedule's specimen.
			os.Exit(101)
		}
		waitForSignal()
		os.Exit(0)
	}

	endpoint := ""
	if ln != nil {
		endpoint = "http://" + ln.Addr().String()
	}
	body, _ := json.Marshal(managedDiscovery{
		PID:             os.Getpid(),
		Endpoint:        endpoint,
		ProtocolVersion: "1.0.0",
		ServerVersion:   "helper",
		Fingerprint:     helperFingerprint,
		StartedAt:       time.Now().UnixMilli(),
	})
	path := filepath.Join(dir, "server.json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(2)
	}
	if err := os.Rename(tmp, path); err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(2)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(2)
	}

	waitForSignal()
	_ = os.Remove(path)
	os.Exit(0)
}

// waitForSignal blocks until SIGTERM or SIGINT, the way artemisd waits to
// shut down.
func waitForSignal() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
	<-sig
}

// helperFlag reads one `--name value` or `--name=value` argument out of the
// helper's command line, ignoring the test runner's own flags.
func helperFlag(name string) string {
	prefix := "--" + name
	for i, arg := range os.Args {
		if arg == prefix && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		if value, ok := strings.CutPrefix(arg, prefix+"="); ok {
			return value
		}
	}
	return ""
}
