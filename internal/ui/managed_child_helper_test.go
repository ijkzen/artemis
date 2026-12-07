package ui

import (
	"crypto/tls"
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

	"github.com/ijkzen/artemis/internal/tlsutil"
)

// runManagedChildHelper is the helper child's behavior, in place of an
// artemisd binary: it serves the API surface a client's attach needs —
// /health, /meta, the workspace and session lists, and an open global feed —
// over pinned TLS 1.3 on an ephemeral loopback port, writes the discovery
// file atomically with 0600, removes it on SIGTERM, and honors the crash
// knobs the tests set. The identity is the server's own: tlsutil's
// load-or-create certificate under the state directory, so a restart in the
// same directory keeps its fingerprint the way artemisd does. The state
// directory comes from --state-dir, the supervisor's own argument, or the
// environment.
//
//	ARTEMIS_UI_TEST_STATE       state directory (default: --state-dir)
//	ARTEMIS_UI_TEST_CRASH_MS    crash this many milliseconds after discovery
//	ARTEMIS_UI_TEST_CRASH_ONCE  crash once only, when a sentinel is absent
//	ARTEMIS_UI_TEST_FAIL_ONCE   exit at once on the first run, healthy after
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

	// failOnce exits at once on the first run of the directory — before any
	// listener or discovery file — and behaves from the next run on, the
	// way a first launch that cannot start and a restart that can would.
	if os.Getenv("ARTEMIS_UI_TEST_FAIL_ONCE") == "1" {
		sentinel := filepath.Join(dir, "helper-failed-once")
		if _, err := os.Stat(sentinel); err != nil {
			_ = os.WriteFile(sentinel, []byte("1"), 0o600)
			os.Exit(101)
		}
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

	identity, err := tlsutil.LoadOrCreate(dir, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper child:", err)
		os.Exit(2)
	}

	var ln net.Listener
	if os.Getenv("ARTEMIS_UI_TEST_NO_LISTEN") != "1" {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper child:", err)
			os.Exit(2)
		}
		server := &http.Server{Handler: helperAPI(identity.Fingerprint()), ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = server.Serve(tls.NewListener(ln, identity.ServerConfig())) }()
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
		endpoint = "https://" + ln.Addr().String()
	}
	body, _ := json.Marshal(managedDiscovery{
		PID:             os.Getpid(),
		Endpoint:        endpoint,
		ProtocolVersion: "1.0",
		ServerVersion:   "helper",
		Fingerprint:     identity.Fingerprint(),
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

// helperAPI is the minimal API surface a client attach walks: the health
// probe's /health, the handshake's /meta, the connect-time workspace and
// session lists, and a global feed that stays open the way the server's
// does. Everything else answers 404, as it would on a server with nothing
// in it.
func helperAPI(fingerprint string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/meta", func(w http.ResponseWriter, _ *http.Request) {
		writeHelperJSON(w, fmt.Sprintf(
			`{"protocolVersion":"1.0","minClientVersion":"0.0.0","eventSchemaVersion":1,`+
				`"capabilities":[],"serverVersion":"helper","fingerprint":%q}`, fingerprint))
	})
	mux.HandleFunc("/api/v1/workspaces", func(w http.ResponseWriter, _ *http.Request) {
		writeHelperJSON(w, `{"items":[]}`)
	})
	// The composer's model picker reads the child's merged catalog; the
	// late-attach test asserts the shell fetches it when the child comes up.
	mux.HandleFunc("/api/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		writeHelperJSON(w, `{"models":[{"id":"helper/helper-model","providerID":"p_0192f3a0-7b1c-7d2e-8f3a-123456789abc","modelID":"helper-model","name":"Helper Model","protocol":"openai_chat","available":true,"capabilities":{"tools":true,"input":["text"],"output":["text"]},"limits":{"context":4096,"input":4096,"output":1024},"variants":[]}]}`)
	})
	mux.HandleFunc("/api/v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
		writeHelperJSON(w, `{"items":[]}`)
	})
	mux.HandleFunc("/api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	// A focused session syncs the fixture the wire tests carry, and its
	// log stream stays open the way the server's does, so a re-focused
	// session rebuilds its projection.
	mux.HandleFunc("/api/v1/sessions/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sync"):
			writeHelperJSON(w, wireSessionSync())
		case strings.HasSuffix(r.URL.Path, "/log"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/log")
			w.Header().Set("Content-Type", "text/event-stream")
			writeFrame(w, sseFrame(wireLogSynced(id, 100)))
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})
	return mux
}

// writeHelperJSON answers one JSON body.
func writeHelperJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprint(w, body)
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
