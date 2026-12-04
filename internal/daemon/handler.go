package daemon

import (
	"context"

	"github.com/ijkzen/artemis/internal/tlsutil"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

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
