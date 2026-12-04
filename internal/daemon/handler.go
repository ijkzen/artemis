package daemon

import (
	"context"
	"strings"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// Info is the server identity and protocol metadata exposed by GET /meta.
type Info struct {
	ProtocolVersion      string
	MinimumClientVersion string
	EventSchemaVersion   int64
	Capabilities         []string
	ServerVersion        string
	Fingerprint          string
}

// DefaultInfo returns development metadata. The daemon boot ticket replaces
// the placeholder fingerprint with the real TLS certificate fingerprint.
func DefaultInfo() Info {
	return Info{
		ProtocolVersion:      protocol.ProtocolVersion,
		MinimumClientVersion: protocol.MinimumClientVersion,
		EventSchemaVersion:   protocol.EventSchemaVersion,
		Capabilities:         []string{},
		ServerVersion:        version.Version,
		Fingerprint:          "sha256:" + strings.Repeat("0", 64),
	}
}

// Handler implements the generated protocol.Handler for the unauthenticated
// health and metadata endpoints. Later tickets add the authenticated API.
type Handler struct {
	info Info
}

// NewHandler returns a handler that serves info from GET /meta.
func NewHandler(info Info) *Handler {
	return &Handler{info: info}
}

// GetHealth implements GET /health.
func (h *Handler) GetHealth(context.Context) (*protocol.Health, error) {
	return &protocol.Health{Status: protocol.HealthStatusOk}, nil
}

// GetMeta implements GET /meta.
func (h *Handler) GetMeta(context.Context) (*protocol.Meta, error) {
	capabilities := h.info.Capabilities
	if capabilities == nil {
		capabilities = []string{}
	}
	return &protocol.Meta{
		ProtocolVersion:      h.info.ProtocolVersion,
		MinimumClientVersion: h.info.MinimumClientVersion,
		EventSchemaVersion:   h.info.EventSchemaVersion,
		Capabilities:         capabilities,
		ServerVersion:        h.info.ServerVersion,
		Fingerprint:          h.info.Fingerprint,
	}, nil
}
