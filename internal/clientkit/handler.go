package clientkit

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// HandlerTransport drives an http.Handler in process without a TCP listener,
// TLS, or port allocation. It keeps real HTTP/1.1 framing and streaming
// semantics by pairing each client dial with a net.Pipe connection served by a
// private http.Server.
type HandlerTransport struct {
	server    *http.Server
	listener  *pipeListener
	transport *http.Transport
	once      sync.Once
}

// NewHandlerTransport starts a private server for handler and returns a client
// transport that speaks to it in memory. Close releases both ends.
func NewHandlerTransport(handler http.Handler) *HandlerTransport {
	listener := newPipeListener()
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		_ = server.Serve(listener)
	}()

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return listener.dial(ctx)
		},
		MaxIdleConns:        8,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	return &HandlerTransport{
		server:    server,
		listener:  listener,
		transport: transport,
	}
}

// DialContext exposes the transport's in-process dial path for the routes
// that upgrade past HTTP, as the PTY attach's WebSocket. The network and
// address are ignored: the pipes carry the connection.
func (t *HandlerTransport) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	return t.listener.dial(ctx)
}

// RoundTrip implements http.RoundTripper over the in-memory connection.
func (t *HandlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, fmt.Errorf("clientkit: nil request")
	}
	return t.transport.RoundTrip(req)
}

// CloseIdleConnections closes pooled in-memory connections.
func (t *HandlerTransport) CloseIdleConnections() {
	if t != nil {
		t.transport.CloseIdleConnections()
	}
}

// Close stops the private server and closes idle connections. It is
// idempotent.
func (t *HandlerTransport) Close() error {
	if t == nil {
		return nil
	}
	t.once.Do(func() {
		_ = t.server.Close()
		_ = t.listener.Close()
		t.transport.CloseIdleConnections()
	})
	return nil
}

// pipeListener accepts connections created by dial.
type pipeListener struct {
	conns    chan net.Conn
	done     chan struct{}
	closeOne sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns: make(chan net.Conn),
		done:  make(chan struct{}),
	}
}

// dial creates an in-memory connection and hands the server end to Accept.
func (l *pipeListener) dial(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.done:
		_ = client.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = client.Close()
		_ = server.Close()
		return nil, ctx.Err()
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOne.Do(func() { close(l.done) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return pipeAddr{}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "artemis-in-process" }

var _ http.RoundTripper = (*HandlerTransport)(nil)
var _ net.Listener = (*pipeListener)(nil)
