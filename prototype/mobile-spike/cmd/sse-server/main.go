// PROTOTYPE — throwaway HTTPS SSE source for the mobile feasibility spike
// (wayfinder ticket #23). Not production code: the certificate is
// self-signed and the app skips verification in this spike only.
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
	"log"
	"math/big"
	"net"
	"net/http"
	"time"
)

type event struct {
	Text string `json:"text"`
}

const transcript = "# Artemis mobile spike\n\n" +
	"This text arrives over **HTTPS SSE**, token by token.\n\n" +
	"- virtualized 10k-row list\n" +
	"- IME text input\n" +
	"- system file picker\n" +
	"- reconnect after a drop\n\n" +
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
	"Math: $E = mc^2$, ~~strikethrough~~, and a [link](https://example.com).\n\n" +
	"Done — the stream stays open for keepalives.\n"

func main() {
	addr := flag.String("addr", ":8443", "listen address")
	delay := flag.Duration("delay", 40*time.Millisecond, "delay between chunks")
	flag.Parse()

	cert, err := selfSigned()
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("SSE client %s", r.RemoteAddr)
		serveEvents(w, r, *delay)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "artemis mobile spike SSE server: GET /events")
	})

	ln, err := tls.Listen("tcp", *addr, &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("listening on https://%s/events", *addr)
	for _, ip := range hostIPs() {
		log.Printf("  iOS simulator: https://%s%s/events", ip, portOf(*addr))
	}
	log.Printf("  Android emulator: https://10.0.2.2%s/events", portOf(*addr))
	log.Fatal(http.Serve(ln, mux))
}

func portOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return ":" + port
}

func serveEvents(w http.ResponseWriter, r *http.Request, delay time.Duration) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fl.Flush()

	ctx := r.Context()
	chunks := chunkRunes(transcript, 7)
	for i, chunk := range chunks {
		select {
		case <-ctx.Done():
			log.Printf("SSE client left after %d/%d chunks", i, len(chunks))
			return
		case <-time.After(delay):
		}
		b, _ := json.Marshal(event{Text: chunk})
		fmt.Fprintf(w, "data: %s\n\n", b)
		fl.Flush()
	}

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		}
	}
}

func chunkRunes(s string, n int) []string {
	r := []rune(s)
	var out []string
	for len(r) > 0 {
		k := n
		if k > len(r) {
			k = len(r)
		}
		out = append(out, string(r[:k]))
		r = r[k:]
	}
	return out
}

func hostIPs() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLoopback() {
			continue
		}
		ip4 := ipnet.IP.To4()
		if ip4 == nil {
			continue
		}
		out = append(out, ip4.String())
	}
	return out
}

func selfSigned() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.2.2")}
	for _, s := range hostIPs() {
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
		}
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "artemis-mobile-spike"},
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
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return tls.X509KeyPair(certPEM, keyPEM)
}
