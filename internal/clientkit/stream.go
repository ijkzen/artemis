package clientkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-faster/jx"
	"github.com/ogen-go/ogen/sse"

	"github.com/ijkzen/artemis/protocol"
)

// maxErrorBodyBytes bounds how much of an error response is read. The
// envelope is small; anything larger is truncated.
const maxErrorBodyBytes = 32 << 10

// APIError is a typed non-success response in the server's Error envelope.
// It never contains a token or a credential.
type APIError struct {
	Status     int
	Type       string
	Code       string
	Message    string
	RetryAfter time.Duration
	// Details is the optional structured error context. It never contains a
	// secret; values are decoded as generic JSON.
	Details map[string]any
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("clientkit: server returned %d (%s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("clientkit: server returned %d: %s", e.Status, e.Message)
}

// Retryable reports whether the same request can succeed later: the server
// asked for a pause or hit a transient failure.
func (e *APIError) Retryable() bool {
	return e.Status == http.StatusTooManyRequests || e.Status >= http.StatusInternalServerError
}

// APIErrorFromResponse reads the Error envelope from a failed response and
// closes its body. A body that is not the envelope still yields the status.
func APIErrorFromResponse(resp *http.Response) *APIError {
	defer func() { _ = resp.Body.Close() }()

	apiErr := &APIError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
		apiErr.RetryAfter = time.Duration(seconds) * time.Second
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err != nil || len(data) == 0 {
		return apiErr
	}
	var envelope protocol.Error
	if err := envelope.Decode(jx.DecodeBytes(data)); err != nil {
		return apiErr
	}
	if body := envelope.Error; body.Type != "" {
		apiErr.Type, apiErr.Code, apiErr.Message = body.Type, body.Code, body.Message
		if ms, ok := body.RetryAfterMs.Get(); ok && ms > 0 {
			apiErr.RetryAfter = time.Duration(ms) * time.Millisecond
		}
		if details, ok := body.Details.Get(); ok {
			apiErr.Details = decodeDetails(details)
		}
	}
	return apiErr
}

// APIErrorFromGenerated converts the generated client's typed error. It
// reports false for any other error, which is a transport or decoding failure.
func APIErrorFromGenerated(err error) (*APIError, bool) {
	var status *protocol.ErrorStatusCode
	if !errors.As(err, &status) {
		return nil, false
	}
	apiErr := &APIError{
		Status:  status.StatusCode,
		Type:    status.Response.Error.Type,
		Code:    status.Response.Error.Code,
		Message: status.Response.Error.Message,
	}
	if ms, ok := status.Response.Error.RetryAfterMs.Get(); ok && ms > 0 {
		apiErr.RetryAfter = time.Duration(ms) * time.Millisecond
	}
	if details, ok := status.Response.Error.Details.Get(); ok {
		apiErr.Details = decodeDetails(details)
	}
	return apiErr, true
}

// decodeDetails converts the wire details map into generic JSON values.
func decodeDetails(details protocol.ErrorBodyDetails) map[string]any {
	out := make(map[string]any, len(details))
	for key, raw := range details {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			continue
		}
		out[key] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Doer issues HTTP requests. *http.Client satisfies it.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

var (
	// ErrStalled reports an event stream that sent nothing for longer than its
	// heartbeat timeout. The server keeps healthy streams alive with a comment
	// every 15 seconds, so silence means the connection is dead.
	ErrStalled = errors.New("clientkit: event stream stalled")
	// ErrMalformedEvent reports an event whose data is not a valid envelope.
	ErrMalformedEvent = errors.New("clientkit: malformed event")
)

const (
	// DefaultHeartbeatTimeout is three server keep-alive intervals: slow
	// enough to tolerate missed comments, short enough to reconnect promptly.
	DefaultHeartbeatTimeout = 45 * time.Second
	// maxEventBytes is the largest event the decoder accepts: twice the
	// server's event payload limit, with room for the envelope around it, so
	// a peer cannot grow memory without limit.
	maxEventBytes = 4 << 20
)

// EventStream reads one Server-Sent Events response. Each event's data field
// is decoded as an EventEnvelope; unknown event types and fields pass through.
// It does not reconnect: when the stream ends or fails, Next returns the error.
type EventStream struct {
	body    io.ReadCloser
	dec     *sse.Decoder
	cancel  context.CancelFunc
	timeout time.Duration
	last    atomic.Int64 // when the last bytes arrived, in Unix nanoseconds
}

// OpenEventStream issues req and returns the live event stream. A non-200
// response returns an *APIError built from the server's Error envelope.
//
// heartbeat fails a read that receives nothing for that long, so a dead
// connection is noticed rather than waited on forever. Zero uses
// DefaultHeartbeatTimeout.
func OpenEventStream(ctx context.Context, client Doer, req *http.Request, heartbeat time.Duration) (*EventStream, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	req = req.WithContext(streamCtx)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("clientkit: open event stream: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		return nil, APIErrorFromResponse(resp)
	}
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(contentType, "text/event-stream") {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("%w: response content type is %q, want text/event-stream",
			ErrMalformedEvent, resp.Header.Get("Content-Type"))
	}

	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeatTimeout
	}
	stream := &EventStream{cancel: cancel, timeout: heartbeat}
	stream.last.Store(time.Now().UnixNano())
	stream.body = &lastByteReader{body: resp.Body, last: &stream.last}
	stream.dec = sse.NewDecoder(stream.body, 0, maxEventBytes, "", nil)
	return stream, nil
}

// Next blocks until the next event arrives or the stream ends. It returns an
// error wrapping ErrStalled when nothing arrives for the heartbeat timeout.
func (s *EventStream) Next() (protocol.EventEnvelope, error) {
	type result struct {
		envelope protocol.EventEnvelope
		err      error
	}
	// Decode on its own goroutine: a blocked read cannot be interrupted, but
	// cancelling the stream's context can end it.
	done := make(chan result, 1)
	go func() {
		envelope, err := s.decode()
		done <- result{envelope, err}
	}()

	timer := time.NewTimer(s.timeout)
	defer timer.Stop()
	for {
		select {
		case r := <-done:
			return r.envelope, r.err
		case <-timer.C:
			// Bytes may have arrived since the timer was armed, so measure
			// from the last of them.
			remaining := s.timeout - time.Since(time.Unix(0, s.last.Load()))
			if remaining <= 0 {
				s.cancel()
				<-done // the decoder owns the stream until it returns
				return protocol.EventEnvelope{}, fmt.Errorf("%w: nothing received for %s", ErrStalled, s.timeout)
			}
			timer.Reset(remaining)
		}
	}
}

func (s *EventStream) decode() (protocol.EventEnvelope, error) {
	raw, err := s.dec.Decode()
	if err != nil {
		return protocol.EventEnvelope{}, err
	}
	var envelope protocol.EventEnvelope
	decoder := jx.DecodeBytes([]byte(raw.Data))
	if err := envelope.Decode(decoder); err != nil {
		return protocol.EventEnvelope{}, fmt.Errorf("%w: %v", ErrMalformedEvent, err)
	}
	if err := decoder.Skip(); !errors.Is(err, io.EOF) {
		return protocol.EventEnvelope{}, fmt.Errorf("%w: unexpected trailing data", ErrMalformedEvent)
	}
	return envelope, nil
}

// Close releases the stream. It is idempotent.
func (s *EventStream) Close() error {
	if s == nil {
		return nil
	}
	s.cancel()
	return s.body.Close()
}

// lastByteReader records when stream bytes last arrived.
type lastByteReader struct {
	body io.ReadCloser
	last *atomic.Int64
}

func (r *lastByteReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		r.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (r *lastByteReader) Close() error {
	return r.body.Close()
}
