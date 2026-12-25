package daemon

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/serverrelay"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// relayLegOptions is what the daemon knows when it starts the leg.
type relayLegOptions struct {
	Stanza      config.RelaySettings
	Listen      string
	Fingerprint string
	Store       *state.Store
	Logger      *slog.Logger
}

// startRelayLeg opens the server's leg to its relay: one control connection
// plus one data tunnel that pipes accepted streams into the server's own
// TLS listener, with the documented reconnect schedule.
func startRelayLeg(ctx context.Context, opts relayLegOptions) (*serverrelay.Leg, error) {
	return serverrelay.Start(ctx, serverrelay.Options{
		URL:      opts.Stanza.URL,
		RelayID:  opts.Stanza.RelayID,
		Token:    opts.Stanza.Token,
		Name:     opts.Stanza.Name,
		ServerID: opts.Fingerprint,
		Version:  version.Version,
		Listen:   opts.Listen,
		Grants: func(ctx context.Context) ([]relayproto.Grant, error) {
			return deviceRelayGrants(ctx, opts.Store)
		},
		Logger: opts.Logger,
	})
}

// deviceRelayGrants derives the authoritative device grant list from the
// store: every active device that paired over the relay carries a ticket
// hash, and its grant is long-lived and never expires. The relay replaces
// its whole grant set with this list at every hello.
func deviceRelayGrants(ctx context.Context, store *state.Store) ([]relayproto.Grant, error) {
	devices, err := store.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	grants := make([]relayproto.Grant, 0, len(devices))
	for i := range devices {
		device := devices[i]
		if device.RevokedMs != 0 || device.RelayTicketHash == "" {
			continue
		}
		raw, err := hex.DecodeString(device.RelayTicketHash)
		if err != nil || len(raw) != 32 {
			continue // a corrupt hash never becomes a grant
		}
		var hash relayproto.Hash
		copy(hash[:], raw)
		grants = append(grants, relayproto.Grant{
			ID:         pairing.GrantIDForHexHash(device.RelayTicketHash),
			Hash:       hash,
			Purpose:    relayproto.PurposeDevice,
			MaxStreams: pairing.DeviceGrantStreams,
		})
	}
	return grants, nil
}

// swapRelay applies one relay stanza while the server serves: the running
// leg stops, a fresh one starts for it, and the handler's pairing link,
// capabilities, and grant sink follow. A nil or incomplete stanza removes
// the leg — the server pairs direct. A leg that cannot start fails the
// swap: the server pairs direct meanwhile, and the patch answers with the
// error.
func (s *Server) swapRelay(stanza *config.RelaySettings) error {
	s.legMu.Lock()
	defer s.legMu.Unlock()

	if s.relayLeg != nil {
		_ = s.relayLeg.Close()
		s.relayLeg = nil
	}
	if s.api != nil && s.api.pairing != nil {
		s.api.pairing.SetGrants(nil)
	}

	relayLink := (*protocol.ServerLink)(nil)
	capabilities := append([]string(nil), s.baseCapabilities...)
	if stanza != nil && stanza.URL != "" && stanza.RelayID != "" && stanza.Token != "" &&
		s.listener != nil && s.identity != nil && s.rootCtx.Err() == nil {
		started, err := startRelayLeg(s.rootCtx, relayLegOptions{
			Stanza:      *stanza,
			Listen:      s.listener.Addr().String(),
			Fingerprint: s.identity.Fingerprint(),
			Store:       s.store,
			Logger:      s.logger,
		})
		if err != nil {
			s.logger.Warn("daemon: relay leg unavailable", "error", err)
			if s.api != nil {
				if s.api.pairing != nil {
					s.api.pairing.SetGrants(nil)
				}
				s.api.setRelayState(nil, capabilities)
			}
			return fmt.Errorf("daemon: relay leg unavailable: %w", err)
		}
		s.relayLeg = started
		// Pairing over the relay is the configured default; the direct
		// selection opts out and offers the server's own endpoint.
		if stanza.PairLink != config.PairLinkDirect {
			relayLink = &protocol.ServerLink{
				Kind:     protocol.ServerLinkKindRelay,
				Endpoint: parseURL(stanza.URL),
				RelayId:  protocol.NewOptString(stanza.RelayID),
			}
		}
		capabilities = append(capabilities, protocol.CapabilityRelay)
	}
	if s.api != nil {
		if s.api.pairing != nil {
			s.api.pairing.SetGrants(s.relayLeg)
		}
		s.api.setRelayState(relayLink, capabilities)
	}
	s.logger.Info("daemon: relay leg swapped", "relay", s.relayLeg != nil)
	return nil
}

// UpdateRelay implements PATCH /api/v1/relay: it validates the stanza,
// writes it into the global configuration, and swaps the server's relay
// leg so it applies at once. A stanza whose url, relay ID, and token are
// all empty removes the stanza and stops the leg so the server pairs
// direct. On a non-empty stanza an empty or omitted token keeps the
// currently stored token (the token stays write-only and is never echoed).
func (h *Handler) UpdateRelay(ctx context.Context, req *protocol.RelayConfigUpdate) (*protocol.RelayConfigStatus, error) {
	if h.config == nil || h.relaySwap == nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"relay_unavailable", "the relay patch endpoint is not wired in this build")
	}
	if req == nil {
		req = &protocol.RelayConfigUpdate{}
	}
	rawURL := strings.TrimSpace(req.URL.Or(""))
	relayID := strings.TrimSpace(req.RelayId.Or(""))
	token := strings.TrimSpace(req.Token.Or(""))

	if rawURL == "" && relayID == "" && token == "" {
		if err := h.relaySwap(nil); err != nil {
			return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
				"relay_unavailable", "the relay leg could not stop: "+err.Error())
		}
		if _, err := h.config.SetRelay(nil); err != nil {
			return nil, configError(err)
		}
		_, meta := h.relayState()
		h.security("relay.cleared", "actor", h.actorFor(ctx))
		return &protocol.RelayConfigStatus{
			Configured:   false,
			Capabilities: meta.Capabilities,
		}, nil
	}

	if token == "" {
		if current := h.config.Global(); current != nil {
			token = current.Settings.Relay.Token
		}
	}
	pairLink := config.PairLinkAuto
	if req.PairLink.Set {
		pairLink = string(req.PairLink.Value)
	}
	stanza := &config.RelaySettings{
		URL:      rawURL,
		RelayID:  relayID,
		Token:    token,
		Name:     req.Name.Or(""),
		PairLink: pairLink,
	}
	if err := config.ValidateRelaySettings(*stanza); err != nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"config_invalid", err.Error())
	}
	// The swap runs before the write: a leg that cannot start fails the
	// patch with the old stanza still in force, rather than a configuration
	// that promises a relay the server cannot speak to.
	if err := h.relaySwap(stanza); err != nil {
		return nil, apierr.New(http.StatusServiceUnavailable, apierr.TypeUnavailable,
			"relay_unavailable", "the relay leg could not start: "+err.Error())
	}
	if _, err := h.config.SetRelay(stanza); err != nil {
		return nil, configError(err)
	}
	_, meta := h.relayState()
	status := &protocol.RelayConfigStatus{
		Configured:   true,
		URL:          protocol.NewOptString(stanza.URL),
		RelayId:      protocol.NewOptString(stanza.RelayID),
		PairLink:     protocol.NewOptString(stanza.PairLink),
		Capabilities: meta.Capabilities,
	}
	h.security("relay.configured", "relay_id", stanza.RelayID, "actor", h.actorFor(ctx))
	return status, nil
}
