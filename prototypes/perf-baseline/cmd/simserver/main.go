// Command simserver is a throwaway, minimal stand-in for artemisd, used only
// by the perf-baseline prototype. It serves in-memory sessions, SSE token
// streams, idle heartbeat connections, and admin endpoints that create
// sessions in bulk. It is NOT production code: no SQLite, no auth, no TLS.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type event struct {
	Seq  int64  `json:"seq"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type session struct {
	id     string
	events []event
}

type server struct {
	mu       sync.RWMutex
	sessions map[string]*session
	nextID   int
	streams  atomic.Int64
}

func newServer() *server {
	return &server{sessions: make(map[string]*session)}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func intParam(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

func floatParam(s string, def float64) float64 {
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return def
	}
	return f
}

func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.nextID++
	sess := &session{id: fmt.Sprintf("ses_%06d", s.nextID)}
	s.sessions[sess.id] = sess
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"id": sess.id})
}

func (s *server) streamSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	_, ok := s.sessions[id]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "no such session", http.StatusNotFound)
		return
	}
	s.serveTokenStream(w, r)
}

// serveTokenStream writes one SSE token event per tick, the way the agent
// loop would relay model tokens. count=0 streams until the client leaves.
func (s *server) serveTokenStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rate := floatParam(q.Get("rate"), 50)
	size := intParam(q.Get("size"), 48)
	count := intParam(q.Get("count"), 0)

	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()

	s.streams.Add(1)
	defer s.streams.Add(-1)

	interval := time.Duration(float64(time.Second) / rate)
	if interval <= 0 {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	ctx := r.Context()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if count > 0 && i >= count {
			return
		}
		text := tokenText(size, i)
		if i%16 == 15 {
			text += "\n\n" // close a paragraph every 16 tokens, as a model does
		}
		fmt.Fprintf(w, "event: token\ndata: {\"seq\":%d,\"kind\":\"token\",\"text\":%q}\n\n", i, text)
		fl.Flush()
	}
}

var tokenWords = []string{
	"the", "quick", "brown", "fox", "jumps", "over", "lazy", "dog",
	"while", "the", "agent", "streams", "tokens", "through", "markdown",
	"and", "keeps", "scrolling", "to", "the", "end",
}

// tokenText builds a realistic token chunk: words separated by spaces, not
// one long unbreakable run, which would make text layout pathologically slow.
func tokenText(size, seq int) string {
	var b strings.Builder
	for b.Len() < size {
		b.WriteString(tokenWords[(seq+b.Len()/4)%len(tokenWords)])
		b.WriteByte(' ')
	}
	s := b.String()
	if len(s) > size {
		s = s[:size]
	}
	return s
}

// idleStream holds a connection open with a heartbeat every 15s. It models a
// client subscribed to the global SSE stream with nothing happening.
func (s *server) idleStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()

	s.streams.Add(1)
	defer s.streams.Add(-1)

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}

// adminSessions creates n sessions in bulk, each with events event records of
// size bytes, so the harness can measure per-session memory overhead.
func (s *server) adminSessions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n := intParam(q.Get("n"), 1)
	events := intParam(q.Get("events"), 0)
	size := intParam(q.Get("size"), 200)
	base := strings.Repeat("y", max(size-8, 0))

	s.mu.Lock()
	first := s.nextID + 1
	for i := 0; i < n; i++ {
		s.nextID++
		sess := &session{id: fmt.Sprintf("ses_%06d", s.nextID)}
		if events > 0 {
			sess.events = make([]event, events)
			for j := range sess.events {
				// Each event gets its own text, as a real log would: sharing one
				// string would hide the payload's memory cost.
				sess.events[j] = event{
					Seq:  int64(j),
					Kind: "message",
					Text: base + fmt.Sprintf("%08d", j),
				}
			}
		}
		s.sessions[sess.id] = sess
	}
	last := s.nextID
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"created": n, "events": events, "from": first, "to": last,
	})
}

func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	n := len(s.sessions)
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions": n,
		"streams":  s.streams.Load(),
	})
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	flag.Parse()

	s := newServer()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/v1/sessions", s.createSession)
	mux.HandleFunc("GET /api/v1/sessions/{id}/stream", s.streamSession)
	mux.HandleFunc("GET /api/v1/global/stream", s.idleStream)
	mux.HandleFunc("POST /admin/sessions", s.adminSessions)
	mux.HandleFunc("GET /admin/stats", s.stats)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("LISTENING http://%s\n", ln.Addr().String())

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		<-sig
		os.Exit(0)
	}()

	srv := &http.Server{Handler: mux}
	if err := srv.Serve(ln); err != nil {
		log.Fatal(err)
	}
}
