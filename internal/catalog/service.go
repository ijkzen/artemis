package catalog

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/ijkzen/artemis/internal/config"
)

// Default timers from the server-runtime decisions.
const (
	DefaultRefreshInterval   = 6 * time.Hour
	DefaultDiscoveryInterval = 5 * time.Minute
)

// Options configures a Service.
type Options struct {
	// Dir is the state directory that owns the catalog cache. Empty disables
	// the disk cache; the embedded snapshot still serves.
	Dir string
	// URL is the catalog endpoint. Empty uses DefaultURL.
	URL string
	// HTTPClient performs the refresh. Nil uses a ten-second client.
	HTTPClient *http.Client
	// Logger receives refresh and discovery diagnostics. Nil means
	// slog.Default.
	Logger *slog.Logger
	// Now supplies the clock. Nil uses time.Now.
	Now func() time.Time
	// Getenv reads a catalog provider's environment credential. Nil uses
	// os.Getenv.
	Getenv func(string) string
	// Config resolves the effective configuration for a workspace, or the
	// global one for an empty ID. Nil uses the built-in defaults.
	Config func(ctx context.Context, workspaceID string) (*config.Resolved, error)
	// Providers reports the provider registry's redacted availability without
	// a credential. Nil treats every provider as unconfigured.
	Providers func(ctx context.Context, workspaceID string) ([]Status, error)
	// Credentialed returns provider IDs with a stored credential. Nil skips
	// that availability source.
	Credentialed func() []string
	// Credential checks one provider's stored credential on demand. Nil
	// disables the per-provider probe used when resolving an explicit model.
	Credential func(ctx context.Context, providerID string) (bool, error)
	// Discovery is the local runtime prober. Nil builds one over the three
	// loopback defaults.
	Discovery *Discovery
	// RefreshInterval is the catalog refresh cadence. Zero uses
	// DefaultRefreshInterval.
	RefreshInterval time.Duration
	// DiscoveryInterval is the local discovery cadence. Zero uses
	// DefaultDiscoveryInterval.
	DiscoveryInterval time.Duration
	// DisableRefresh stops the background timers. Explicit Refresh and Probe
	// calls still run; tests use it to keep a run network-free.
	DisableRefresh bool
}

// Service is the merged model catalog.
type Service struct {
	opts      Options
	store     *catalogStore
	discovery *Discovery

	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New builds the catalog over the embedded snapshot and any valid disk cache.
// It never contacts the network.
func New(opts Options) (*Service, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.RefreshInterval <= 0 {
		opts.RefreshInterval = DefaultRefreshInterval
	}
	if opts.DiscoveryInterval <= 0 {
		opts.DiscoveryInterval = DefaultDiscoveryInterval
	}
	store, err := newCatalogStore(opts)
	if err != nil {
		return nil, err
	}
	discovery := opts.Discovery
	if discovery == nil {
		discovery = NewDiscovery(DiscoveryOptions{
			Logger: opts.Logger,
			Now:    opts.Now,
			Getenv: opts.Getenv,
		})
	}
	return &Service{opts: opts, store: store, discovery: discovery}, nil
}

// Start launches the refresh and discovery timers. It probes local runtimes
// immediately, so startup sees an inventory without waiting for the first
// tick. Start is idempotent.
func (s *Service) Start(ctx context.Context) {
	s.once.Do(func() {
		s.ctx, s.cancel = context.WithCancel(ctx)
		s.wg.Add(2)
		go func() {
			defer s.wg.Done()
			s.refreshLoop(s.ctx)
		}()
		go func() {
			defer s.wg.Done()
			s.discoveryLoop(s.ctx)
		}()
	})
}

// Close stops the timers and any in-flight probe.
func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

// Refresh fetches the catalog once. A failure keeps the last good snapshot.
func (s *Service) Refresh(ctx context.Context) error {
	if _, err := s.store.refresh(ctx); err != nil {
		s.opts.Logger.Warn("catalog: refresh", "error", err)
		return err
	}
	return nil
}

// Reload re-probes local runtimes after a configuration reload, first
// applying any configured loopback endpoints. A failure keeps the previous
// inventory with its diagnostics.
func (s *Service) Reload(ctx context.Context) (DiscoveryReport, error) {
	if resolved, err := s.config(ctx, ""); err == nil {
		s.discovery.SetEndpoints(endpointsFromConfig(resolved.Settings.Providers))
	}
	return s.discovery.Probe(ctx)
}

// Probe runs local discovery once.
func (s *Service) Probe(ctx context.Context) (DiscoveryReport, error) {
	return s.discovery.Probe(ctx)
}

// DiscoveryReport returns the last probe's outcome without probing again.
func (s *Service) DiscoveryReport() DiscoveryReport {
	return s.discovery.Report()
}

func (s *Service) refreshLoop(ctx context.Context) {
	if s.opts.DisableRefresh {
		return
	}
	timer := time.NewTimer(jitter(s.opts.RefreshInterval))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if err := s.Refresh(ctx); err != nil && ctx.Err() == nil {
				s.opts.Logger.Warn("catalog: periodic refresh failed; keeping the last good snapshot", "error", err)
			}
			timer.Reset(jitter(s.opts.RefreshInterval))
		}
	}
}

func (s *Service) discoveryLoop(ctx context.Context) {
	if s.opts.DisableRefresh {
		return
	}
	// Startup probes once, before the first tick, without blocking Start.
	if _, err := s.Reload(ctx); err != nil && ctx.Err() == nil {
		s.opts.Logger.Warn("catalog: startup local discovery failed; keeping the last inventory", "error", err)
	}
	timer := time.NewTimer(jitter(s.opts.DiscoveryInterval))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if _, err := s.Reload(ctx); err != nil && ctx.Err() == nil {
				s.opts.Logger.Warn("catalog: local discovery failed; keeping the last inventory", "error", err)
			}
			timer.Reset(jitter(s.opts.DiscoveryInterval))
		}
	}
}

// jitter spreads a timer by up to ten percent so many servers do not refresh
// in lockstep. It never lengthens a test interval above its requested value by
// more than that margin.
func jitter(interval time.Duration) time.Duration {
	if interval <= 0 {
		return interval
	}
	delta := interval / 10
	shift := time.Duration(time.Now().UnixNano()) % (2*delta + 1)
	return interval - delta + shift
}

// config resolves the workspace's merged configuration.
func (s *Service) config(ctx context.Context, workspaceID string) (*config.Resolved, error) {
	if s.opts.Config == nil {
		return &config.Resolved{Settings: config.DefaultSettings()}, nil
	}
	resolved, err := s.opts.Config(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	if resolved == nil {
		return &config.Resolved{Settings: config.DefaultSettings()}, nil
	}
	return resolved, nil
}

// statuses returns the registry's redacted provider availability.
func (s *Service) statuses(ctx context.Context, workspaceID string) (map[string]Status, error) {
	out := map[string]Status{}
	if s.opts.Providers == nil {
		return out, nil
	}
	views, err := s.opts.Providers(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for _, view := range views {
		out[view.ID] = view
	}
	return out, nil
}
