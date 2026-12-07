package config_test

import (
	"path/filepath"
	"testing"

	"github.com/ijkzen/artemis/internal/config"
)

// relayToken is a 32-byte base64url relay token, the shape relay init mints.
const relayToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// TestRelayStanzaDecodesGlobalOnlyConfig covers the typed server relay
// stanza: snake_case keys as the ticket spells them, the auto pair_link
// default, and that an incomplete stanza contributes nothing.
func TestRelayStanzaDecodesGlobalOnlyConfig(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"relay": {
			"url": "wss://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "`+relayToken+`",
			"name": "home-mac",
			"pair_link": "relay"
		}
	}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Global()

	relay := resolved.Settings.Relay
	if got, want := relay.URL, "wss://relay.example.com"; got != want {
		t.Errorf("url = %q, want %q", got, want)
	}
	if got, want := relay.RelayID, "rly_ABCDEFGHIJKLMNOPQRSTUV"; got != want {
		t.Errorf("relay_id = %q, want %q", got, want)
	}
	if got, want := relay.Token, relayToken; got != want {
		t.Errorf("token = %q, want %q", got, want)
	}
	if got, want := relay.Name, "home-mac"; got != want {
		t.Errorf("name = %q, want %q", got, want)
	}
	if got, want := relay.PairLink, config.PairLinkRelay; got != want {
		t.Errorf("pair_link = %q, want %q", got, want)
	}
	if !relay.PairLinkSet {
		t.Error("pair_link was named explicitly but PairLinkSet is false")
	}
	if len(resolved.Diagnostics) != 0 {
		t.Errorf("diagnostics = %v, want none", resolved.Diagnostics)
	}
}

// TestRelayStanzaAutoIsTheDefaultPairLink checks that a configured stanza
// pairs over the relay without saying so: pair_link defaults to auto.
func TestRelayStanzaAutoIsTheDefaultPairLink(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"relay": {
			"url": "wss://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "`+relayToken+`",
			"name": "home-mac"
		}
	}`)
	manager := newManager(t, f, config.Options{})
	relay := manager.Global().Settings.Relay
	if got, want := relay.PairLink, config.PairLinkAuto; got != want {
		t.Errorf("pair_link = %q, want the auto default %q", got, want)
	}
}

// TestRelayStanzaAcceptsCamelCaseAliases accepts the config file's general
// camelCase spelling for the stanza's keys.
func TestRelayStanzaAcceptsCamelCaseAliases(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"), `{
		"relay": {
			"url": "wss://relay.example.com",
			"relayId": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "`+relayToken+`",
			"name": "home-mac",
			"pairLink": "direct"
		}
	}`)
	manager := newManager(t, f, config.Options{})
	relay := manager.Global().Settings.Relay
	if relay.RelayID != "rly_ABCDEFGHIJKLMNOPQRSTUV" || relay.PairLink != config.PairLinkDirect {
		t.Errorf("camelCase stanza decoded wrong: %+v", relay)
	}
}

// TestRelayStanzaValidationRefusesBadValues checks that a malformed stanza is
// dropped with error diagnostics instead of half-configuring the relay.
func TestRelayStanzaValidationRefusesBadValues(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"plain http url": `{
			"url": "http://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "` + relayToken + `"
		}`,
		"relay id without token": `{
			"url": "wss://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV"
		}`,
		"token without relay id": `{
			"url": "wss://relay.example.com",
			"token": "` + relayToken + `"
		}`,
		"bad relay id shape": `{
			"url": "wss://relay.example.com",
			"relay_id": "srv_short",
			"token": "` + relayToken + `"
		}`,
		"bad token shape": `{
			"url": "wss://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "short"
		}`,
		"bad pair link": `{
			"url": "wss://relay.example.com",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "` + relayToken + `",
			"pair_link": "sometimes"
		}`,
		"url without host": `{
			"url": "wss://",
			"relay_id": "rly_ABCDEFGHIJKLMNOPQRSTUV",
			"token": "` + relayToken + `"
		}`,
	}
	for name, document := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			writeFile(t, filepath.Join(f.configHome, "artemis.json"),
				`{"relay": `+document+`}`)
			manager := newManager(t, f, config.Options{})
			resolved := manager.Global()
			if (resolved.Settings.Relay != config.RelaySettings{}) {
				t.Errorf("an invalid stanza survived: %+v", resolved.Settings.Relay)
			}
			if !hasCode(resolved.Diagnostics, config.CodeInvalidType) {
				t.Errorf("diagnostics = %v, want a config_invalid_type error", resolved.Diagnostics)
			}
		})
	}
}

// TestRelayStanzaNameMayCarryUnicodeOnly checks a name-only stanza stays
// inert: no url, no relay leg, no diagnostics.
func TestRelayStanzaNameOnlyIsInert(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	writeFile(t, filepath.Join(f.configHome, "artemis.json"),
		`{"relay": {"name": "home-mac"}}`)
	manager := newManager(t, f, config.Options{})
	resolved := manager.Global()
	relay := resolved.Settings.Relay
	if relay.URL != "" || relay.RelayID != "" || relay.Token != "" {
		t.Errorf("a name-only stanza configured the relay: %+v", relay)
	}
	if got, want := relay.Name, "home-mac"; got != want {
		t.Errorf("name = %q, want %q", got, want)
	}
}
