package daemon

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/ijkzen/artemis/internal/telemetry"
)

const maxMetricsBodyBytes = 64 << 10

// newMetricsDebugHandler builds a self-contained /metrics-only mux with the
// same loopback browser/Host guard and body cap as pprof (ADR-0019/ADR-0030).
// It never touches http.DefaultServeMux, Server.Handler, OpenAPI, or relay.
func newMetricsDebugHandler(rec *telemetry.Recorder) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", rec.MetricsHandler())
	return pprofLoopbackGuard(http.MaxBytesHandler(mux, maxMetricsBodyBytes))
}

func newMetricsDebugHTTPServer(rootCtx context.Context, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    maxPProfHeaderBytes,
		BaseContext:       func(net.Listener) context.Context { return rootCtx },
	}
}
