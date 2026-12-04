package clientkit_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

const (
	eventA = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abc"
	eventB = "evt_0192f3a0-7b1c-7d2e-8f3a-123456789abd"
)

func streamRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		"http://artemis.invalid/api/v1/sessions/ses_0192f3a0-7b1c-7d2e-8f3a-123456789abc/log", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}

func TestEventStreamDecodesEnvelopes(t *testing.T) {
	t.Parallel()

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range []string{
			"retry: 3000\n\n",
			// Unknown envelope fields ride along without breaking the decode.
			"id: " + eventA + "\ndata: {\"id\":\"" + eventA + "\",\"created\":7,\"type\":\"session.renamed\",\"data\":{\"title\":\"x\"},\"futureField\":true}\n\n",
			": keep-alive\n\n",
			// An event type the client does not know is delivered, not dropped.
			"data: {\"id\":\"" + eventB + "\",\"created\":8,\"type\":\"session.teleported\",\"data\":{\"anything\":[1,2]}}\n\n",
		} {
			_, _ = io.WriteString(w, frame)
		}
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })

	stream, err := clientkit.OpenEventStream(context.Background(), &http.Client{Transport: transport}, streamRequest(t), 0)
	if err != nil {
		t.Fatalf("OpenEventStream: %v", err)
	}
	t.Cleanup(func() { _ = stream.Close() })

	first, err := stream.Next()
	if err != nil {
		t.Fatalf("first Next: %v", err)
	}
	if first.Type != protocol.EventSessionRenamed || first.ID != eventA || first.Created != 7 {
		t.Errorf("first = %s %s @%d, want %s %s @7", first.Type, first.ID, first.Created, protocol.EventSessionRenamed, eventA)
	}
	if string(first.Data) != `{"title":"x"}` || first.Durable.IsSet() || first.SessionID.IsSet() {
		t.Errorf("first data/durable/session = %s %v %v, want the raw payload and neither set", first.Data, first.Durable.IsSet(), first.SessionID.IsSet())
	}

	second, err := stream.Next()
	if err != nil {
		t.Fatalf("second Next: %v", err)
	}
	if second.Type != "session.teleported" || string(second.Data) != `{"anything":[1,2]}` {
		t.Errorf("second = %s %s, want the unknown event passed through", second.Type, second.Data)
	}

	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("Next after the stream ended = %v, want io.EOF", err)
	}
}

func TestEventStreamReportsTypedErrors(t *testing.T) {
	t.Parallel()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"type":"not_found","code":"session_not_found","message":"session not found","status":404}}`)
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })

	stream, err := clientkit.OpenEventStream(context.Background(), &http.Client{Transport: transport}, streamRequest(t), 0)
	if stream != nil {
		t.Error("OpenEventStream returned a stream with an error response")
	}
	var api *clientkit.APIError
	if !errors.As(err, &api) {
		t.Fatalf("OpenEventStream error = %v, want *clientkit.APIError", err)
	}
	if api.Status != http.StatusNotFound || api.Type != "not_found" || api.Code != "session_not_found" {
		t.Errorf("APIError = %+v, want 404 not_found session_not_found", api)
	}
	if api.Retryable() {
		t.Error("a 404 is not retryable")
	}
}

func TestEventStreamDetectsAStalledServer(t *testing.T) {
	t.Parallel()

	stalled := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\""+eventA+"\",\"created\":7,\"type\":\"session.renamed\",\"data\":{}}\n\n")
		w.(http.Flusher).Flush()
		// Then go silent: no events and no keep-alive comments.
		<-r.Context().Done()
		close(stalled)
	})
	transport := clientkit.NewHandlerTransport(handler)
	t.Cleanup(func() { _ = transport.Close() })

	stream, err := clientkit.OpenEventStream(context.Background(), &http.Client{Transport: transport}, streamRequest(t),
		50*time.Millisecond)
	if err != nil {
		t.Fatalf("OpenEventStream: %v", err)
	}
	if _, err := stream.Next(); err != nil {
		t.Fatalf("first Next: %v", err)
	}

	start := time.Now()
	_, err = stream.Next()
	if !errors.Is(err, clientkit.ErrStalled) {
		t.Fatalf("Next on a silent stream = %v, want ErrStalled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("stall detection took %s, want about the 50ms heartbeat timeout", elapsed)
	}
	select {
	case <-stalled:
	case <-time.After(2 * time.Second):
		t.Error("closing the stalled stream did not end the server handler")
	}
}

func TestEventStreamRejectsAMissingContentType(t *testing.T) {
	t.Parallel()

	transport := clientkit.NewHandlerTransport(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"unexpected":"shape"}`)
	}))
	t.Cleanup(func() { _ = transport.Close() })

	_, err := clientkit.OpenEventStream(context.Background(), &http.Client{Transport: transport}, streamRequest(t), 0)
	if err == nil || !strings.Contains(err.Error(), "text/event-stream") {
		t.Errorf("OpenEventStream with a JSON response = %v, want a content type error", err)
	}
}
