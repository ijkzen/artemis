package clientkit_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// Over relay HTTP/1.1, parallel request bursts must reuse pooled idle
// connections rather than closing everything beyond Go's default 2 idle
// conns per host and re-dialing /v1/connect (and its per-IP rate-limit token)
// for every subsequent wave.
func TestRelayTransportReusesIdleConnectionsAcrossBursts(t *testing.T) {
	h := newTransportHarness(t)
	h.waitServing()

	tr, err := clientkit.NewRelayTransport(clientkit.RelayTransportConfig{
		URL:     h.http.URL,
		RelayID: transportRelayID,
		Tickets: clientkit.TokenSourceFunc(func(context.Context) (string, error) {
			return transportTicket, nil
		}),
		Pin:              h.pin,
		HandshakeTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewRelayTransport: %v", err)
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{Transport: tr}

	runWave := func(wave int) {
		t.Helper()
		const parallel = 8
		errs := make(chan error, parallel)
		var wg sync.WaitGroup
		for i := 0; i < parallel; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := client.Get(h.inner + "/pool-burst")
				if err != nil {
					errs <- err
					return
				}
				defer func() { _ = resp.Body.Close() }()
				raw, err := io.ReadAll(resp.Body)
				if err != nil {
					errs <- err
					return
				}
				if resp.StatusCode != http.StatusOK || string(raw) != "ok" {
					errs <- fmt.Errorf("status=%d body=%q", resp.StatusCode, raw)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("wave %d request failed: %v", wave, err)
			}
		}
	}

	runWave(0)
	warmDials := h.connectDials.Load()
	if warmDials < 4 {
		t.Fatalf("warm-up burst only dialed %d relay connections; expected parallel conns for the fixture", warmDials)
	}

	for wave := 1; wave <= 10; wave++ {
		runWave(wave)
	}
	extraDials := h.connectDials.Load() - warmDials
	if extraDials != 0 {
		t.Fatalf("10 subsequent 8-way bursts dialed %d new /v1/connect WebSockets (total %d); want 0 (keep-alive reuse)", extraDials, h.connectDials.Load())
	}
}
