package daemon

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	// maxPProfSeconds bounds CPU, trace, and delta profile durations so one
	// request cannot hold a profiler for an unbounded time (S10). It stays far
	// above pprof's 30 s CPU default and cancels immediately on disconnect or
	// server shutdown.
	maxPProfSeconds = 600

	// maxPProfHeaderBytes matches the API's header cap (DOS-1); pprof profile
	// names and selectors never need large headers.
	maxPProfHeaderBytes = 64 << 10

	// maxPProfBodyBytes bounds request bodies before any middleware or
	// handler reads them; standard pprof endpoints use query parameters.
	maxPProfBodyBytes = 64 << 10
)

// newPProfHandler builds a self-contained pprof mux. It deliberately does
// not use http.DefaultServeMux: importing net/http/pprof registers its routes
// on DefaultServeMux globally, so anything serving DefaultServeMux would
// expose an unauthenticated debug surface (ADR-0019). Only the stdlib
// /debug/pprof routes are mounted here, with stdlib's GET-only contract.
func newPProfHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)
	// Index also dispatches named runtime profiles (heap, goroutine, allocs,
	// block, mutex, threadcreate) and honors gc/debug/seconds parameters.
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)

	// Guard -> body cap -> seconds cap -> mux. Browser requests and DNS
	// rebinding are refused before they can trigger a CPU/trace profile.
	return pprofLoopbackGuard(
		http.MaxBytesHandler(
			pprofSecondsLimit(mux),
			maxPProfBodyBytes,
		),
	)
}

func newPProfHTTPServer(rootCtx context.Context, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    maxPProfHeaderBytes,
		BaseContext:       func(net.Listener) context.Context { return rootCtx },
	}
}

// listenPProf binds the debug listener and refuses any address that did not
// bind to a loopback IP. Checking the bound socket's address catches wildcard
// and empty hosts (":6060", "0.0.0.0:0", "[::]:0") after resolution as well.
func listenPProf(listen string) (net.Listener, error) {
	return listenLoopbackDebug("pprof", listen)
}

// listenLoopbackDebug binds a debug socket and refuses any address that did
// not bind to a loopback IP, sharing pprof's post-bind validation (ADR-0019).
func listenLoopbackDebug(kind, listen string) (net.Listener, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, fmt.Errorf("daemon: %s listen on %s (loopback only): %w", kind, listen, err)
	}
	bound := ln.Addr().String()
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !tcpAddr.IP.IsLoopback() {
		_ = ln.Close()
		return nil, fmt.Errorf("daemon: %s listen address must be loopback, got %s", kind, bound)
	}
	return ln, nil
}

func pprofHTTPEndpoint(addr net.Addr) string {
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return "http://" + addr.String()
	}
	return "http://" + net.JoinHostPort(host, port)
}

// pprofLoopbackGuard keeps the plaintext loopback listener from answering
// browser-originated or DNS-rebinding requests (AUTH-7, AUTH-12). Standard
// clients (go tool pprof, curl) send neither Origin nor Sec-Fetch-Site and
// address the socket by its loopback IP or localhost.
func pprofLoopbackGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "forbidden fetch site", http.StatusForbidden)
			return
		}
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.Trim(host, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func pprofSecondsLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if raw := r.URL.Query().Get("seconds"); raw != "" {
			// Integer seconds match stdlib's CPU and delta profile parser:
			// stdlib's pprof.Profile silently falls back to 30 s on ParseInt
			// failure, so non-integers must be refused before reaching it.
			sec, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || sec <= 0 || sec > maxPProfSeconds {
				http.Error(w, fmt.Sprintf("invalid value for \"seconds\" - must be a positive integer no greater than %d", maxPProfSeconds), http.StatusBadRequest)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
