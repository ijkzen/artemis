package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/sdk"
)

// Options configures an embedded server.
type Options struct {
	// StateDir is required.
	StateDir string
	// ConfigPath is an explicit high-precedence config file.
	ConfigPath string
	// Home overrides the user home configuration discovery reads. Empty uses
	// os.UserHomeDir.
	Home string
	// ConfigHome overrides the user-wide Artemis config directory. Empty uses
	// os.UserConfigDir()/artemis.
	ConfigHome string
	// Listen optionally serves the same handler over TLS 1.3 on a TCP
	// address. Empty keeps the server in-process only.
	Listen string
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
}

// Server is an embedded daemon and the client bound to it.
type Server struct {
	daemon *daemon.Server

	mu        sync.Mutex
	client    *sdk.Client
	transport *clientkit.HandlerTransport
	closed    bool

	shutdownOnce sync.Once
	shutdownErr  error
}

// Start opens the state directory (acquiring its single-instance lock) and,
// when Listen is set, starts the TLS listener. It does not create a client
// until Client is called. Before serving requests it reconciles work left open
// by a previous process and automatically resumes root sessions whose durable
// execution claim survived (crash or graceful shutdown, at-least-once external
// side effects) and unadmitted recoverable background shell/subagent
// completion notifications from durable markers (admitted at most once;
// still-running shell processes are reported cancelled, never revived).
// User-stopped or completed turns are never auto-resumed.
func Start(ctx context.Context, opts Options) (*Server, error) {
	d, err := daemon.Start(ctx, daemon.Options{
		StateDir:   opts.StateDir,
		ConfigPath: opts.ConfigPath,
		Home:       opts.Home,
		ConfigHome: opts.ConfigHome,
		Listen:     opts.Listen,
		Logger:     opts.Logger,
	})
	if err != nil {
		return nil, err
	}
	return &Server{daemon: d}, nil
}

// Handler returns the authenticated HTTP API.
func (s *Server) Handler() http.Handler {
	return s.daemon.Handler()
}

// Endpoint returns the HTTPS base URL, or "" when no listener is configured.
func (s *Server) Endpoint() string {
	return s.daemon.Endpoint()
}

// Client returns an authenticated client bound to the in-memory handler. The
// client is created and connected lazily and cached.
func (s *Server) Client() (*sdk.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrClosed
	}
	if s.client != nil {
		return s.client, nil
	}

	transport := clientkit.NewHandlerTransport(s.daemon.Handler())
	client, err := sdk.NewClient(sdk.Config{
		Endpoint:  "http://artemis.in-process",
		Transport: transport,
		Token:     sdk.StaticToken(s.daemon.LocalToken()),
	})
	if err != nil {
		_ = transport.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		_ = client.Close()
		_ = transport.Close()
		return nil, err
	}
	s.client = client
	s.transport = transport
	return client, nil
}

// Shutdown closes the client transport and stops the daemon. It is idempotent
// and bounded by ctx or the daemon's 10-second shutdown budget.
func (s *Server) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.shutdownOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		client := s.client
		transport := s.transport
		s.client = nil
		s.transport = nil
		s.mu.Unlock()

		var errs []error
		if client != nil {
			errs = append(errs, client.Close())
		}
		if transport != nil {
			errs = append(errs, transport.Close())
		}
		errs = append(errs, s.daemon.Shutdown(ctx))
		s.shutdownErr = errors.Join(errs...)
	})
	return s.shutdownErr
}

// ErrClosed reports use of an embedded server after Shutdown.
var ErrClosed = errors.New("server: embedded server is shut down")
