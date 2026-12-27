package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/ijkzen/artemis/internal/version"
)

// ServeOptions configure one relay process.
type ServeOptions struct {
	// ConfigPath is the config file to load. Empty uses DefaultFileName.
	ConfigPath string
	// Logger receives lifecycle events. Nil builds one from the config's log
	// settings on stderr.
	Logger *slog.Logger
	// Stderr is the log destination when Logger is nil. Nil means os.Stderr.
	Stderr io.Writer
}

// Check loads and validates one config file, including its enrollment key
// and store files when enrollment is configured. It is the --check gate: it
// prints nothing and reports the first problem.
func Check(path string) error {
	cfg, err := Load(path)
	if err != nil {
		return err
	}
	if _, err := loadEnrollmentRuntime(cfg); err != nil {
		return fmt.Errorf("config: %s: %w", path, err)
	}
	return nil
}

// Serve runs the relay until ctx ends: it loads the config, serves the three
// /v1 paths plus health and ready on the listener, serves the metrics
// listener when configured, and drains up to the no-progress timeout on
// shutdown.
func Serve(ctx context.Context, opts ServeOptions) error {
	path := opts.ConfigPath
	if path == "" {
		path = DefaultFileName
	}
	cfg, err := Load(path)
	if err != nil {
		return err
	}

	logger := opts.Logger
	if logger == nil {
		logger = newLogger(cfg.Log, opts.Stderr)
	}
	slog.SetDefault(logger)

	service, err := New(Options{Config: cfg, Logger: logger})
	if err != nil {
		return err
	}

	listener, err := listen(cfg)
	if err != nil {
		return fmt.Errorf("relay: listen on %s: %w", cfg.Listen, err)
	}
	httpServer := &http.Server{
		Handler:           service.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	serveDone := make(chan error, 1)
	go func() { serveDone <- httpServer.Serve(listener) }()

	var metricsServer *http.Server
	if cfg.Metrics.Listen != "" {
		metricsListener, err := net.Listen("tcp", cfg.Metrics.Listen)
		if err != nil {
			_ = listener.Close()
			return fmt.Errorf("relay: metrics listen on %s: %w", cfg.Metrics.Listen, err)
		}
		metricsServer = &http.Server{
			Handler:           service.MetricsHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() { _ = metricsServer.Serve(metricsListener) }()
	}

	service.SetReady(true)
	logger.Info("artemis-relay started",
		"version", version.Version,
		"listen", cfg.Listen,
		"tls", cfg.TLS != nil,
		"public_url", cfg.PublicURL,
		"enrolled_servers", len(cfg.Servers),
		"metrics", cfg.Metrics.Listen)

	<-ctx.Done()
	logger.Info("artemis-relay shutting down", "reason", ctx.Err())

	// Stop accepting, tell the servers to reconnect, close the legs, drain
	// the streams.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Limits.NoProgressTimeout)
	defer cancel()
	_ = listener.Close()
	service.Shutdown(shutdownCtx)
	if err := httpServer.Shutdown(context.Background()); err != nil {
		_ = httpServer.Close()
	}
	if metricsServer != nil {
		_ = metricsServer.Close()
	}
	select {
	case err := <-serveDone:
		if err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			return err
		}
	case <-time.After(5 * time.Second):
	}
	return nil
}

// listen opens the configured listener: TLS-terminating when the config
// carries a certificate, plain HTTP behind a proxy otherwise. Accepted
// conns carry a 30-second TCP keepalive, which is the client leg's liveness.
func listen(cfg *Config) (net.Listener, error) {
	raw, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, err
	}
	if cfg.TLS != nil {
		certificate, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			_ = raw.Close()
			return nil, fmt.Errorf("relay: load TLS certificate: %w", err)
		}
		raw = tls.NewListener(raw, &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{certificate},
			NextProtos:   []string{"http/1.1"},
		})
	}
	return keepAliveListener{Listener: raw}, nil
}

// keepAliveListener sets the client leg's TCP keepalive on every accepted
// connection: idle streams are reclaimed by TCP failure, not by a WebSocket
// ping.
type keepAliveListener struct {
	net.Listener
}

func (l keepAliveListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetKeepAlive(true)
		_ = tcp.SetKeepAlivePeriod(30 * time.Second)
	}
	return conn, nil
}

// newLogger builds the structured logger the log config selects.
func newLogger(cfg LogConfig, stderr io.Writer) *slog.Logger {
	if stderr == nil {
		stderr = os.Stderr
	}
	level := slog.LevelInfo
	switch cfg.Level {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	if cfg.Format == "text" {
		return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	}
	return slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))
}
