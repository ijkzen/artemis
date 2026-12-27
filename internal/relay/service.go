package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// Options configure one relay Service.
type Options struct {
	// Config is the validated configuration. It must come from Load or Parse.
	Config *Config
	// Logger receives lifecycle and connection events. Nil means slog.Default.
	Logger *slog.Logger
	// Now drives expiry checks; tests replace it. Nil means time.Now.
	Now func() time.Time
}

// Service is one running relay: the stateless forwarder between clients and
// servers. It holds enrolled servers from the config, registered servers
// from live control connections, their grants by ticket hash, and their data
// tunnels. It never holds a database or a payload.
type Service struct {
	cfg              *Config
	limits           Limits
	logger           *slog.Logger
	now              func() time.Time
	ipNets           []*net.IPNet
	controlHeartbeat time.Duration

	limiter *rateLimiter
	metrics *metrics

	enrollMu        sync.Mutex
	enrollLimiter   *rateLimiter
	enrollEnabled   bool
	enrollKeyHash   [32]byte
	enrollMax       int
	staticEnrolled  map[string]bool
	dynamicEnrolled map[string]bool

	mu         sync.Mutex
	ready      bool
	enrolled   map[string]*enrolledServer
	registered map[string]*serverState
	byHash     map[[32]byte]*grantRef
	global     streamCounters
}

// enrolledServer is one config-enrolled server profile. The token hash is
// the only credential material the relay keeps.
type enrolledServer struct {
	relayID   string
	name      string
	tokenHash [32]byte
}

// serverState is one registered server: everything its connections carry.
type serverState struct {
	relayID   string
	name      string
	serverID  string
	version   string
	tokenHash [32]byte

	control   *controlConn
	helloDone bool
	tunnel    *tunnelConn

	grants  map[string]*grant
	streams int
}

// grant is one relay ticket grant the relay holds. Revoked grants stay so a
// later connect reports the right code instead of an unknown ticket.
type grant struct {
	id         string
	hash       [32]byte
	purpose    relayproto.Purpose
	expiresAt  int64
	maxStreams int
	revoked    bool
	streams    int
}

// grantRef locates a grant through the global hash index.
type grantRef struct {
	relayID string
	grantID string
}

// streamCounters are the global stream and pending counters.
type streamCounters struct {
	streams int
	pending int
}

// New builds a Service from validated options. Call Handler to serve and
// Shutdown to stop it.
func New(opts Options) (*Service, error) {
	if opts.Config == nil {
		return nil, errors.New("relay: a config is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	ipNets, err := parseCIDRs(opts.Config.TrustedProxies, defaultTrustedProxies())
	if err != nil {
		return nil, err
	}
	enrollment, err := loadEnrollmentRuntime(opts.Config)
	if err != nil {
		return nil, fmt.Errorf("relay: enrollment: %w", err)
	}
	s := &Service{
		cfg:              opts.Config,
		limits:           opts.Config.Limits,
		logger:           logger,
		now:              now,
		ipNets:           ipNets,
		controlHeartbeat: relayproto.ControlHeartbeatMS * time.Millisecond,
		limiter:          newRateLimiter(opts.Config.Limits.ConnectsPerMinute, opts.Config.Limits.ConnectBurst),
		metrics:          newMetrics(nil),
		enrollLimiter:    newRateLimiter(enrollRatePerMinute, enrollRateBurst),
		enrolled:         make(map[string]*enrolledServer, len(opts.Config.Servers)),
		staticEnrolled:   make(map[string]bool, len(opts.Config.Servers)),
		dynamicEnrolled:  make(map[string]bool),
		registered:       make(map[string]*serverState),
		byHash:           make(map[[32]byte]*grantRef),
	}
	for i := range opts.Config.Servers {
		entry := opts.Config.Servers[i]
		s.enrolled[entry.RelayID] = &enrolledServer{relayID: entry.RelayID, name: entry.Name, tokenHash: entry.TokenHash}
		s.staticEnrolled[entry.RelayID] = true
	}
	if enrollment != nil {
		s.enrollEnabled = true
		s.enrollKeyHash = enrollment.keyHash
		s.enrollMax = enrollment.maxServers
		for _, record := range enrollment.servers {
			if s.staticEnrolled[record.relayID] {
				logger.Warn("relay: ignoring persisted enrollment for a static relay id",
					"relay_id", record.relayID)
				continue
			}
			if _, exists := s.enrolled[record.relayID]; exists {
				continue
			}
			s.enrolled[record.relayID] = &enrolledServer{
				relayID: record.relayID, name: record.name, tokenHash: record.tokenHash,
			}
			s.dynamicEnrolled[record.relayID] = true
		}
	}
	s.metrics.gauges = s.liveGauges
	return s, nil
}

// liveGauges reports the instantaneous gauge values for the exposition.
func (s *Service) liveGauges() (servers, tunnels, streams, pending int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, state := range s.registered {
		if state.control != nil && state.helloDone {
			servers++
		}
		if state.tunnel != nil {
			tunnels++
		}
		streams += state.streams
	}
	pending = s.global.pending
	return servers, tunnels, streams, pending
}

// Gauge reports the live counters: registered servers with a completed
// hello, live data tunnels, open streams, and pending connects. It is the
// detail-free observation point behind the exposition; embedders and
// integration tests read it instead of scraping metrics.
func (s *Service) Gauge() (servers, tunnels, streams, pending int) {
	return s.liveGauges()
}

// Handler returns the relay's HTTP handler: the three /v1 WebSocket paths,
// the enrollment POST path, plus the unauthenticated health and ready
// endpoints.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(relayproto.PathServer, s.serveControl)
	mux.HandleFunc(relayproto.PathTunnel, s.serveTunnel)
	mux.HandleFunc(relayproto.PathConnect, s.serveConnect)
	mux.HandleFunc(relayproto.PathEnroll, s.serveEnroll)
	mux.HandleFunc(relayproto.PathHealthz, s.serveHealthz)
	mux.HandleFunc(relayproto.PathReadyz, s.serveReadyz)
	return mux
}

// MetricsHandler returns the unauthenticated Prometheus exposition.
func (s *Service) MetricsHandler() http.Handler {
	return s.metrics.handler()
}

// Ready reports whether startup completed. serveReadyz answers it.
func (s *Service) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready
}

// SetReady marks startup complete; /readyz turns 200 once it is set.
func (s *Service) SetReady(ready bool) {
	s.mu.Lock()
	s.ready = ready
	s.mu.Unlock()
}

// Shutdown stops every connection: it sends goaway on the control
// connections, closes the data tunnels and every client leg, and reports not
// ready. It returns after the drain window or when ctx ends, whichever is
// first.
func (s *Service) Shutdown(ctx context.Context) {
	s.SetReady(false)
	s.mu.Lock()
	controls := make([]*controlConn, 0, len(s.registered))
	tunnels := make([]*tunnelConn, 0, len(s.registered))
	for _, state := range s.registered {
		if state.control != nil {
			controls = append(controls, state.control)
		}
		if state.tunnel != nil {
			tunnels = append(tunnels, state.tunnel)
		}
	}
	s.mu.Unlock()

	// Tell every server to reconnect after a short delay, then drop the legs.
	const goawayRetryAfterMS = 5000
	goaway, _ := relayproto.Encode(&relayproto.GoAway{RetryAfterMS: goawayRetryAfterMS})
	for _, control := range controls {
		control.sendGoAway(goaway)
	}
	for _, tunnel := range tunnels {
		tunnel.close(1012, "shutdown")
	}
	for _, control := range controls {
		control.close(1012, "shutdown")
	}
	s.mu.Lock()
	for _, state := range s.registered {
		state.control = nil
		state.tunnel = nil
		state.helloDone = false
	}
	s.mu.Unlock()

	// The copy loops close their client legs as their streams die; the drain
	// window only waits for them to notice.
	drain := s.limits.NoProgressTimeout
	if d, ok := ctx.Deadline(); ok && time.Until(d) < drain {
		drain = time.Until(d)
	}
	until := s.now().Add(drain)
	for {
		s.mu.Lock()
		remaining := s.global.streams + s.global.pending
		s.mu.Unlock()
		if remaining <= 0 || !s.now().Before(until) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	s.logger.Info("relay: shutdown complete")
}

// serveHealthz answers unauthenticated liveness. It carries no detail.
func (s *Service) serveHealthz(w http.ResponseWriter, r *http.Request) {
	if !plainGet(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// serveReadyz answers unauthenticated readiness: the config is loaded and
// the service is serving.
func (s *Service) serveReadyz(w http.ResponseWriter, r *http.Request) {
	if !plainGet(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if !s.Ready() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready\n"))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

// plainGet allows only GET and rejects everything else.
func plainGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

// writeError renders the relay Error envelope with its status and, for
// retryable statuses, a Retry-After hint.
func (s *Service) writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	wire, _ := relayproto.Encode(relayproto.NewError(status, code, message))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", fmt.Sprint(len(wire)))
	if retryAfterSeconds(status) {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(status)
	_, _ = w.Write(wire)
}

// retryAfterSeconds reports whether the status should carry Retry-After:
// the rate limit and the capacity family are retryable on a timer.
func retryAfterSeconds(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}
