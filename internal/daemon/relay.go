package daemon

import (
	"context"
	"encoding/hex"
	"log/slog"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/pairing"
	"github.com/ijkzen/artemis/internal/serverrelay"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/version"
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
