// PROTOTYPE — throwaway HTTPS source for the mobile UI spike (wayfinder
// ticket #28). Not production code: self-signed certificate, first-wins
// approvals kept in memory. It stands in for artemisd so the app can be
// driven end to end.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const fingerprint = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const transcript = "# Artemis mobile UI spike\n\n" +
	"Tokens arrive over **HTTPS SSE** from the local spike server.\n\n" +
	"- durable log with event IDs\n" +
	"- reconnect with Last-Event-ID\n" +
	"- `/sync` fills the gap after resume\n\n" +
	"```go\n" +
	"func main() {\n" +
	"\tfmt.Println(\"hello from SSE\")\n" +
	"}\n" +
	"```\n\n" +
	"| piece | status |\n" +
	"|---|---|\n" +
	"| SSE | streaming |\n" +
	"| TLS | self-signed |\n" +
	"| markdown | tables + code |\n\n" +
	"Math: $E = mc^2$, ~~strikethrough~~, and a [link](https://example.com).\n\n"

type streamEvent struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

type approvalState struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Tool     string `json:"tool"`
	Summary  string `json:"summary"`
	Pending  bool   `json:"pending"`
	Decision string `json:"decision,omitempty"`
}

type hub struct {
	mu     sync.Mutex
	cond   *sync.Cond
	next   int64
	events []streamEvent
}

func newHub() *hub {
	h := &hub{}
	h.cond = sync.NewCond(&h.mu)
	return h
}

func (h *hub) publish(text string) {
	h.mu.Lock()
	h.next++
	h.events = append(h.events, streamEvent{ID: h.next, Text: text})
	if len(h.events) > 20000 {
		h.events = append([]streamEvent(nil), h.events[len(h.events)-10000:]...)
	}
	h.cond.Broadcast()
	h.mu.Unlock()
}

func (h *hub) current() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.next
}

func (h *hub) waitAfter(after int64, timeout time.Duration) (streamEvent, bool) {
	deadline := time.Now().Add(timeout)
	h.mu.Lock()
	defer h.mu.Unlock()
	for {
		for _, e := range h.events {
			if e.ID > after {
				return e, true
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return streamEvent{}, false
		}
		h.cond.Wait()
	}
}

func main() {
	addr := flag.String("addr", ":8443", "listen address")
	rate := flag.Int("rate", 60, "events per second")
	flag.Parse()

	h := newHub()
	go func() {
		runes := []rune(strings.Repeat(transcript, 20))
		pos := 0
		interval := time.Second / time.Duration(*rate)
		t := time.NewTicker(interval)
		defer t.Stop()
		for range t.C {
			n := 8
			if pos+n > len(runes) {
				pos = 0
			}
			h.publish(string(runes[pos : pos+n]))
			pos += n
		}
	}()

	var approvalsMu sync.Mutex
	approvals := map[string]*approvalState{}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/meta", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"id": "srv-spike", "name": "Spike Server", "version": "0.0.1",
			"protocol": "1", "fingerprint": fingerprint,
		})
	})
	mux.HandleFunc("/pair", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Code != "123456" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "bad code"})
			return
		}
		log.Printf("PAIR accepted code=%s", req.Code)
		writeJSON(w, http.StatusOK, map[string]string{
			"server_id":   "srv-spike",
			"token":       strings.Repeat("t", 43),
			"fingerprint": fingerprint,
		})
	})
	mux.HandleFunc("/sync", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		cur := h.current()
		writeJSON(w, http.StatusOK, map[string]int64{
			"after": after, "current": cur, "missed": cur - after,
		})
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var total int64
		for _, fhs := range r.MultipartForm.File {
			for _, fh := range fhs {
				f, err := fh.Open()
				if err == nil {
					n, _ := io.Copy(io.Discard, f)
					f.Close()
					total += n
				}
			}
		}
		log.Printf("UPLOAD bytes=%d", total)
		writeJSON(w, http.StatusOK, map[string]int64{"bytes": total})
	})
	mux.HandleFunc("/approvals", func(w http.ResponseWriter, r *http.Request) {
		var ap approvalState
		if err := json.NewDecoder(r.Body).Decode(&ap); err != nil || ap.ID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad approval"})
			return
		}
		approvalsMu.Lock()
		ap.Pending = true
		approvals[ap.ID] = &ap
		approvalsMu.Unlock()
		log.Printf("APPROVAL created id=%s kind=%s", ap.ID, ap.Kind)
		writeJSON(w, http.StatusOK, ap)
	})
	mux.HandleFunc("/approvals/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/approvals/")
		id, ok := strings.CutSuffix(rest, "/reply")
		if !ok || !strings.HasSuffix(rest, "/reply") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no route"})
			return
		}
		var req struct {
			Decision string `json:"decision"`
			Device   string `json:"device"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		approvalsMu.Lock()
		ap, exists := approvals[id]
		if !exists {
			approvalsMu.Unlock()
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown approval"})
			return
		}
		if ap.Decision != "" {
			winner := ap.Decision
			approvalsMu.Unlock()
			writeJSON(w, http.StatusConflict, map[string]string{"code": "already_replied", "winner": winner})
			return
		}
		ap.Decision = req.Decision
		ap.Pending = false
		approvalsMu.Unlock()
		log.Printf("APPROVAL reply id=%s decision=%s device=%s", id, req.Decision, req.Device)
		writeJSON(w, http.StatusOK, map[string]string{"winner": req.Decision})
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		serveEvents(w, r, h)
	})

	ln, err := tls.Listen("tcp", *addr, &tls.Config{Certificates: []tls.Certificate{mustCert()}})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on https://%s", *addr)
	log.Printf("  iOS simulator: %s", defaultURL("127.0.0.1", *addr))
	log.Printf("  Android emulator: %s", defaultURL("10.0.2.2", *addr))
	log.Fatal(http.Serve(ln, mux))
}

func serveEvents(w http.ResponseWriter, r *http.Request, h *hub) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	last := h.current()
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			last = n
			log.Printf("SSE resume after=%d (missed=%d)", last, h.current()-last)
		}
	} else {
		log.Printf("SSE client from id=%d", last)
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("Connection", "keep-alive")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	ctx := r.Context()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		if ev, ok := h.waitAfter(last, 200*time.Millisecond); ok {
			b, _ := json.Marshal(streamEvent{ID: ev.ID, Text: ev.Text})
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.ID, b)
			fl.Flush()
			last = ev.ID
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		default:
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func defaultURL(host, addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "https://" + host
	}
	return "https://" + net.JoinHostPort(host, port)
}

func mustCert() tls.Certificate {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.2.2")}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(28),
		Subject:               pkix.Name{CommonName: "artemis-mobile-ui-spike"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		log.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		log.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		log.Fatal(err)
	}
	return cert
}
