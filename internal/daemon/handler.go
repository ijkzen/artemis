package daemon

import (
	"context"
	"strings"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// DefaultMeta returns development metadata. The daemon boot ticket replaces
// the placeholder fingerprint with the real TLS certificate fingerprint.
func DefaultMeta() protocol.Meta {
	return protocol.Meta{
		ProtocolVersion:    protocol.ProtocolVersion,
		MinClientVersion:   protocol.MinClientVersion,
		EventSchemaVersion: protocol.EventSchemaVersion,
		Capabilities:       []string{},
		ServerVersion:      version.Version,
		Fingerprint:        "sha256:" + strings.Repeat("0", 64),
	}
}

// Handler implements the generated protocol.Handler for the unauthenticated
// health and metadata endpoints. Later tickets add the authenticated API.
type Handler struct {
	meta protocol.Meta
}

// NewHandler returns a handler that serves meta from GET /meta.
func NewHandler(meta protocol.Meta) *Handler {
	return &Handler{meta: meta}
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
