package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/ogen-go/ogen/ogenerrors"
	"github.com/ogen-go/ogen/sse"

	"github.com/ijkzen/artemis/internal/agent"
	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/internal/version"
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
}

// NewHandler returns the API handler serving meta from GET /meta, sessions
// and events from store, prompt admission and interrupts through runtime, and
// pending permissions through gate.
func NewHandler(store *state.Store, meta protocol.Meta, logger *slog.Logger, runtime *agent.Runtime, gate *permission.Gate, recovered bool) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if gate == nil {
		gate = permission.NewGate(permission.Options{})
	}
	return &Handler{
		store: store, runtime: runtime, gate: gate, meta: meta, logger: logger,
		recovered: recovered, actor: permission.LocalActor,
		keepAlive: sse.DefaultKeepAliveInterval,
	}
}

// GetHealth implements GET /health.
func (h *Handler) GetHealth(context.Context) (*protocol.Health, error) {
	return &protocol.Health{Status: protocol.HealthStatusOk}, nil
}

// GetMeta implements GET /meta.
func (h *Handler) GetMeta(context.Context) (*protocol.Meta, error) {
	meta := h.meta
	if meta.Capabilities == nil {
		meta.Capabilities = []string{}
	}
	return &meta, nil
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
