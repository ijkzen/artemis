//go:build ignore

// Command probe verifies one live Artemis relay deployment end-to-end by
// dialing the public relay URL with a pair ticket, running pinned inner TLS
// 1.3 over the smux stream to the target server, and issuing both an
// unauthenticated GET /meta and a local-token-authenticated GET /api/v1/config.
//
// Run from the module root:
//
//	ARTEMIS_RELAY_TICKET=<ticket> go run ./scripts/relay/probe.go \
//	  -relay-url wss://relay.example.com -relay-id rly_... -pin sha256:... \
//	  -token-file /path/to/local-token
//
// The ticket is read from the environment so it never appears in argv.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

func main() {
	os.Exit(run())
}

func run() int {
	relayURL := flag.String("relay-url", "", "public ws:// or wss:// relay URL")
	relayID := flag.String("relay-id", "", "server's rly_ ID at the relay")
	pinText := flag.String("pin", "", "server certificate fingerprint sha256:...")
	tokenFile := flag.String("token-file", "", "path to the server's local-token file")
	flag.Parse()

	if *relayURL == "" || *relayID == "" || *pinText == "" || *tokenFile == "" {
		fmt.Fprintln(os.Stderr, "probe: -relay-url, -relay-id, -pin, and -token-file are required")
		return 2
	}
	ticket := os.Getenv("ARTEMIS_RELAY_TICKET")
	if ticket == "" {
		fmt.Fprintln(os.Stderr, "probe: ARTEMIS_RELAY_TICKET is required in the environment")
		return 2
	}
	pin, err := protocol.ParseFingerprint(*pinText)
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe: parse pin: %v\n", err)
		return 2
	}
	localToken, err := os.ReadFile(*tokenFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe: read local token: %v\n", err)
		return 1
	}
	base, err := httpBase(*relayURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe: relay URL: %v\n", err)
		return 2
	}

	tr, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     *relayURL,
		RelayID: *relayID,
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) { return ticket, nil }),
		Pin:     pin,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "probe: build relay transport: %v\n", err)
		return 1
	}
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}

	if err := getJSON(client, base+"/meta", ""); err != nil {
		fmt.Fprintf(os.Stderr, "probe: GET /meta through relay failed: %v\n", err)
		tr.CloseIdleConnections()
		return 1
	}
	if err := getJSON(client, base+"/api/v1/config", string(localToken)); err != nil {
		fmt.Fprintf(os.Stderr, "probe: GET /api/v1/config through relay failed: %v\n", err)
		tr.CloseIdleConnections()
		return 1
	}
	// Close idle streams before exiting so the relay's active_streams gauge
	// drops back to zero immediately.
	tr.CloseIdleConnections()
	fmt.Println("relay end-to-end probe OK: /meta and authenticated /api/v1/config returned 200 over pinned TLS through the relay")
	return 0
}

func httpBase(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "wss":
		u.Scheme = "https"
	case "ws":
		u.Scheme = "http"
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	u.Path = ""
	return u.String(), nil
}

func getJSON(client *http.Client, target, bearer string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %s", resp.StatusCode, truncate(string(body), 200))
	}
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("non-JSON 200 body: %w", err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
