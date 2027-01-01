package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/sse"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/automation"
	"github.com/ijkzen/artemis/internal/catalog"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/contextsnapshot"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/inboxlock"
	"github.com/ijkzen/artemis/internal/jobs"
	"github.com/ijkzen/artemis/internal/mcp"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/provider/registry"
	"github.com/ijkzen/artemis/internal/pty"
	"github.com/ijkzen/artemis/internal/question"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/internal/worktree"
	"github.com/ijkzen/artemis/protocol"
)

// Handler implements the generated protocol.Handler: the HTTP API over the
// state store.
type Handler struct {
	store     *state.Store
	runtime   *agent.Runtime
	gate      *permission.Gate
	meta      protocol.Meta
	logger    *slog.Logger
	recovered bool
	// actor names the principal behind the local token. Device identity lands
	// with pairing; until then every local reply is "local".
	actor string
	// keepAlive is how often an idle event stream sends a keep-alive comment.
	keepAlive time.Duration
	// jobs owns the session-scoped background shell jobs. Nil means this
	// handler has no job manager.
	jobs *jobs.Manager
	// ptys owns the workspace-owned terminals. Nil reports pty_unsupported.
	ptys *pty.Manager
	// questions holds pending model questions. Nil reports none and refuses
	// replies.
	questions *question.Broker
	// inboxLocks holds the session inbox items' edit locks. Nil reports the
	// lock endpoints as unavailable.
	inboxLocks *inboxlock.Broker
	// worktrees owns Artemis-created Git checkouts. Nil reports worktrees as
	// unavailable in this build.
	worktrees *worktree.Manager
	// worktreeCreations holds server-memory in-flight and failed worktree
	// creation records (guarded by worktreeCreationsMu; per-record mu serializes runs).
	worktreeCreationsMu     sync.Mutex
	worktreeCreations       map[string]*worktreeCreationRecord
	worktreeCreationsRecent map[string]*worktreeCreationRecord
	worktreeRecentOrder     []string
	// searchBinDir and shellPath configure the environment of a new PTY.
	searchBinDir string
	shellPath    string
	// credentials stores provider and MCP credentials in the state database's
	// credentials table (ADR-0013). Nil reports the credential endpoints as
	// unavailable.
	credentials *credential.Store
	// config resolves and watches configuration. Nil reports the built-in
	// layer and refuses patches.
	config *config.Manager
	// agentFiles is the global agents definition directory the agent
	// endpoints write into. Empty reports the agent endpoints as
	// unavailable.
	agentFiles string
	// commandFiles is the global commands definition directory the command
	// definition endpoints write into. Empty reports those endpoints as
	// unavailable.
	commandFiles string
	// skillFiles is the global skills definition directory the skill
	// endpoints write into. Empty reports the skill endpoints as
	// unavailable.
	skillFiles string
	// contexts resolves the command catalog a prompt's slash command expands
	// through. Nil disables server-side command expansion.
	contexts *contextsnapshot.Manager
	// providers exposes the configured providers and opens their streams.
	// Nil reports an empty provider list.
	providers *registry.Registry
	// models is the merged model catalog. Nil reports an empty model list.
	models *catalog.Service
	// mcp is the MCP client manager. Nil reports the MCP endpoints as
	// unavailable and advertises no MCP tool.
	mcp *mcp.Manager
	// pairing owns device enrollment. Nil reports the pairing and device
	// endpoints as unavailable.
	pairing *pairing.Service
	// codeLimiter bounds repeated claims of one pairing code, whether or not
	// the code exists.
	codeLimiter *rateLimiter
	// endpoint is the HTTPS base URL this server answers on, when it has a
	// listener. Pairing payloads carry it.
	endpoint string
	// relayMu guards the relay state the pairing and the meta serve: the
	// typed link a pairing offers, the meta's capabilities, and the relay
	// swap the patch endpoint drives. The daemon's relay leg swap rewrites
	// all three while requests are in flight.
	relayMu   sync.Mutex
	relayLink *protocol.ServerLink
	// relaySwap applies one validated stanza to the server's relay leg and
	// rewrites the relay state; the daemon's Server installs it at start.
	// Nil answers the patch endpoint with a uniform unavailable.
	relaySwap func(*config.RelaySettings) error
	// publish emits transient events. It is the same publisher the gate and
	// question broker use.
	publish func(eventType, sessionID, workspaceID string, data protocol.EventData)
	// hooks receives prompt hook events at admission. Nil runs no hook.
	hooks *hook.Registry
	// promptHookMu serializes prompt hook preparation and guards the retry
	// cache so a repeated client message ID never reruns its hooks.
	promptHookMu    sync.Mutex
	promptHookCache map[string]promptHookOutcome
	// automations owns scheduled tasks and their run history. Nil reports
	// the automation endpoints as unavailable.
	automations *automation.Service
	// draining reports a shutdown in progress. A draining server still answers
	// requests while it finishes its work, but it is no longer an instance a
	// client may attach to: health fails and the discovery file is already
	// gone.
	draining atomic.Bool
}

// HandlerOption configures optional handler services.
type HandlerOption func(*Handler)

// WithJobs attaches the background job manager.
func WithJobs(manager *jobs.Manager) HandlerOption {
	return func(h *Handler) { h.jobs = manager }
}

// WithHooks attaches the hook registry the prompt admission path consults.
// Model request and HTTP hooks are attached to the agent runtime and provider
// registry through agent.Options.Hooks and registry.Options.Hooks.
func WithHooks(hooks *hook.Registry) HandlerOption {
	return func(h *Handler) { h.hooks = hooks }
}

// PTYOptions names the PTY manager and the shell settings new terminals use.
type PTYOptions struct {
	Manager      *pty.Manager
	SearchBinDir string
	ShellPath    string
}

// WithPTY attaches the PTY manager and its shell settings.
func WithPTY(opts PTYOptions) HandlerOption {
	return func(h *Handler) {
		h.ptys = opts.Manager
		h.searchBinDir = opts.SearchBinDir
		h.shellPath = opts.ShellPath
	}
}

// WithQuestions attaches the pending-question broker.
func WithQuestions(broker *question.Broker) HandlerOption {
	return func(h *Handler) { h.questions = broker }
}

// WithInboxLocks attaches the inbox items' edit-lock broker.
func WithInboxLocks(broker *inboxlock.Broker) HandlerOption {
	return func(h *Handler) { h.inboxLocks = broker }
}

// WithWorktrees attaches the Git worktree manager.
func WithWorktrees(manager *worktree.Manager) HandlerOption {
	return func(h *Handler) { h.worktrees = manager }
}

// WithCredentials attaches the credential store. Without it the credential
// endpoints report the store as unavailable and never accept a value.
func WithCredentials(store *credential.Store) HandlerOption {
	return func(h *Handler) { h.credentials = store }
}

// CommandOptions names the resolver server-side command expansion uses.
type CommandOptions struct {
	// Contexts resolves the command catalog for the session's workspace. Nil
	// disables slash-command expansion.
	Contexts *contextsnapshot.Manager
}

// WithProviders attaches the provider registry that GET /providers reports.
func WithProviders(providers *registry.Registry) HandlerOption {
	return func(h *Handler) { h.providers = providers }
}

// WithModels attaches the merged catalog that GET /models reports.
func WithModels(models *catalog.Service) HandlerOption {
	return func(h *Handler) { h.models = models }
}

// WithCommands attaches the command catalog resolver. A prompt that starts
// with "/<command ID>" is then expanded before admission.
func WithCommands(opts CommandOptions) HandlerOption {
	return func(h *Handler) { h.contexts = opts.Contexts }
}

// WithPairing attaches the device-enrollment service.
func WithPairing(service *pairing.Service) HandlerOption {
	return func(h *Handler) {
		h.pairing = service
		// A valid claim succeeds on its first attempt; the small burst only
		// slows repeated guessing of one code value.
		h.codeLimiter = newRateLimiter(10, 3)
	}
}

// WithEndpoint records the HTTPS base URL pairing payloads carry.
func WithEndpoint(endpoint string) HandlerOption {
	return func(h *Handler) { h.endpoint = endpoint }
}

// WithRelayLink sets the typed server link a pairing offers when the server
// pairs over its relay. Nil pairs direct over the server's own endpoint.
func WithRelayLink(link *protocol.ServerLink) HandlerOption {
	return func(h *Handler) { h.relayLink = link }
}

// setRelayState rewrites the pairing's relay link and the meta's
// capabilities for a relay leg swap, and reports the capabilities the meta
// now advertises.
func (h *Handler) setRelayState(link *protocol.ServerLink, capabilities []string) {
	h.relayMu.Lock()
	h.relayLink = link
	meta := h.meta
	h.relayMu.Unlock()
	meta.Capabilities = capabilities
	h.relayMu.Lock()
	h.meta = meta
	h.relayMu.Unlock()
}

// relayState copies the pairing's link and the meta it serves.
func (h *Handler) relayState() (*protocol.ServerLink, protocol.Meta) {
	h.relayMu.Lock()
	defer h.relayMu.Unlock()
	return h.relayLink, h.meta
}

// relayStateMeta is the meta the relay state serves, read under its lock.
func (h *Handler) relayStateMeta() protocol.Meta {
	_, meta := h.relayState()
	return meta
}

// NewHandler returns the API handler serving meta from GET /meta, sessions
// and events from store, prompt admission and interrupts through runtime, and
// pending permissions through gate.
func NewHandler(store *state.Store, meta protocol.Meta, logger *slog.Logger, runtime *agent.Runtime, gate *permission.Gate, recovered bool, opts ...HandlerOption) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if gate == nil {
		gate = permission.NewGate(permission.Options{})
	}
	handler := &Handler{
		store: store, runtime: runtime, gate: gate, meta: meta, logger: logger,
		recovered: recovered, actor: permission.LocalActor,
		keepAlive: sse.DefaultKeepAliveInterval,
	}
	for _, opt := range opts {
		opt(handler)
	}
	return handler
}

// SetDraining marks the server as shutting down. Health then reports 503 so a
// supervisor probing for an instance to attach to cannot adopt a server that
// is on its way out.
func (h *Handler) SetDraining() {
	h.draining.Store(true)
}

// GetHealth implements GET /health.
func (h *Handler) GetHealth(context.Context) (*protocol.Health, error) {
	if h.draining.Load() {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"shutting_down", "the server is shutting down")
	}
	return &protocol.Health{Status: protocol.HealthStatusOk}, nil
}

// GetMeta implements GET /meta.
func (h *Handler) GetMeta(context.Context) (*protocol.Meta, error) {
	_, meta := h.relayState()
	if meta.Capabilities == nil {
		meta.Capabilities = []string{}
	}
	return &meta, nil
}

// actorFor names the principal of a request: the paired device the token
// belongs to, or the local operator.
func (h *Handler) actorFor(ctx context.Context) string {
	if id := auth.DeviceIDFrom(ctx); id != "" {
		return id
	}
	return h.actor
}

// NewError converts a handler or request-decoding failure into the wire
// Error envelope. A malformed request is the client's mistake and says so;
// anything unexpected becomes a redacted 500, with the detail in the log.
func (h *Handler) NewError(ctx context.Context, err error) *protocol.ErrorStatusCode {
	var (
		api      *apierr.Error
		tooLarge *http.MaxBytesError
		params   *ogenerrors.DecodeParamsError
		body     *ogenerrors.DecodeRequestError
	)
	switch {
	case errors.As(err, &api):
		return api.StatusCode()
	case errors.As(err, &tooLarge):
		return apierr.New(http.StatusRequestEntityTooLarge, apierr.TypePayloadTooLarge,
			"payload_too_large", "request body exceeds the size limit").StatusCode()
	case errors.As(err, &params):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_params", "invalid request parameters").StatusCode()
	case errors.As(err, &body):
		return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_body", "invalid request body").StatusCode()
	default:
		h.logger.ErrorContext(ctx, "daemon: request failed", "error", err)
		return apierr.Internal().StatusCode()
	}
}

// notFound maps a storage miss to the not-found error of the resource a
// handler serves. Any other storage error is unexpected and passes through to
// NewError, which hides its detail.
func notFound(err error, code, message string) error {
	if errors.Is(err, state.ErrNotFound) {
		return apierr.New(http.StatusNotFound, apierr.TypeNotFound, code, message)
	}
	return err
}

// invalidCursor is the error for a list cursor this server did not issue.
func invalidCursor() error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"invalid_params", "invalid list cursor")
}

// defaultPageLimit is the page size when a client does not send `limit`. It
// matches the default in api/openapi.yaml.
const defaultPageLimit = 50

// newMeta builds the server identity reported by GET /meta. Capabilities list
// only features this binary actually implements; optional features are added
// as their tickets land.
func newMeta(identity *tlsutil.Identity, capabilities []string) protocol.Meta {
	if capabilities == nil {
		capabilities = []string{}
	}
	return protocol.Meta{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       capabilities,
		ServerVersion:      version.Version,
		Fingerprint:        identity.Fingerprint(),
	}
}
