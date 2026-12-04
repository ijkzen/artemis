// Command loadgen is a throwaway SSE load generator for the perf-baseline
// prototype. It opens N connections to the sim server and holds them open
// until SIGTERM, optionally subscribing each to a streaming session.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

func main() {
	base := flag.String("base", "http://127.0.0.1:8000", "server base URL")
	conns := flag.Int("conns", 1, "number of SSE connections")
	mode := flag.String("mode", "idle", "idle | stream")
	rate := flag.Float64("rate", 50, "events per second per connection (stream)")
	size := flag.Int("size", 48, "event text bytes (stream)")
	flag.Parse()

	streamURL := *base + "/api/v1/global/stream"
	if *mode == "stream" {
		id, err := createSession(*base)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loadgen: create session: %v\n", err)
			os.Exit(1)
		}
		streamURL = fmt.Sprintf("%s/api/v1/sessions/%s/stream?rate=%g&size=%d", *base, id, *rate, *size)
	}

	client := &http.Client{Transport: &http.Transport{
		MaxIdleConns:        *conns + 8,
		MaxIdleConnsPerHost: *conns + 8,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
	}}

	var bytesRead, events, errs atomic.Int64
	ready := make(chan struct{}, *conns)
	for i := 0; i < *conns; i++ {
		go func() {
			req, err := http.NewRequest(http.MethodGet, streamURL, nil)
			if err != nil {
				errs.Add(1)
				ready <- struct{}{}
				return
			}
			req.Header.Set("Accept", "text/event-stream")
			resp, err := client.Do(req)
			if err != nil {
				errs.Add(1)
				ready <- struct{}{}
				return
			}
			defer resp.Body.Close()
			ready <- struct{}{}
			r := bufio.NewReaderSize(resp.Body, 256<<10)
			for {
				line, err := r.ReadBytes('\n')
				if len(line) > 0 {
					bytesRead.Add(int64(len(line)))
					if bytes.HasPrefix(line, []byte("data: ")) {
						events.Add(1)
					}
				}
				if err != nil {
					if err != io.EOF {
						errs.Add(1)
					}
					return
				}
			}
		}()
	}
	for i := 0; i < *conns; i++ {
		<-ready
	}
	fmt.Printf("READY conns=%d mode=%s\n", *conns, *mode)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	fmt.Printf("STATS conns=%d bytes=%d events=%d errors=%d\n", *conns, bytesRead.Load(), events.Load(), errs.Load())
}

func createSession(base string) (string, error) {
	resp, err := http.Post(base+"/api/v1/sessions", "application/json", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.ID, nil
}
