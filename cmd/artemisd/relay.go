package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/serverrelay"
	"github.com/ijkzen/artemis/internal/state"
)

// relayInitOutput is the machine-readable `relay init --json` document.
type relayInitOutput struct {
	Version    int             `json:"version"`
	Server     serverStanza    `json:"server"`
	Enrollment relayEnrollment `json:"enrollment"`
}

// serverStanza is the relay section of the artemisd configuration: what the
// operator pastes into the global artemis.json.
type serverStanza struct {
	URL      string `json:"url"`
	RelayID  string `json:"relay_id"`
	Token    string `json:"token"`
	Name     string `json:"name"`
	PairLink string `json:"pair_link"`
}

// relayEnrollment is one entry of artemis-relay.jsonc's servers list: what
// the operator pastes into the relay's configuration.
type relayEnrollment struct {
	RelayID   string `json:"relay_id"`
	Name      string `json:"name,omitempty"`
	TokenHash string `json:"token_hash"`
}

// runRelay dispatches `artemisd relay <subcommand>`.
func runRelay(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "artemisd relay: expected a subcommand (init)")
		return 2
	}
	if args[0] != "init" {
		fmt.Fprintf(os.Stderr, "artemisd relay: unknown subcommand %q (want init)\n", args[0])
		return 2
	}
	return runRelayInit(args[1:])
}

// runRelayInit mints or reprints the server's relay identity and prints the
// two stanzas the operator copies: the server's relay stanza and the relay's
// enrollment entry. The relay ID persists in the state directory, so re-runs
// print the same identity the enrolled relay already trusts.
func runRelayInit(args []string) int {
	flags := flag.NewFlagSet("relay init", flag.ContinueOnError)
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	relayURL := flags.String("url", "", "the relay's public URL, ws:// or wss://")
	name := flags.String("name", "", "the server's display name at the relay")
	asJSON := flags.Bool("json", false, "print one machine-readable JSON document")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *relayURL == "" {
		fmt.Fprintln(os.Stderr, "artemisd relay init: --url is required (the relay's public URL)")
		return 2
	}
	if err := validateRelayPublicURL(*relayURL); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
		return 2
	}

	dir := *stateDir
	if dir == "" {
		resolved, err := state.DefaultDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
			return 1
		}
		dir = resolved
	}
	if _, err := state.EnsureDir(dir); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
		return 1
	}
	identity, _, err := serverrelay.LoadOrCreateIdentity(dir, *name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
		return 1
	}

	server := serverStanza{
		URL:      *relayURL,
		RelayID:  identity.RelayID,
		Token:    identity.Token,
		Name:     identity.Name,
		PairLink: config.PairLinkAuto,
	}
	enrollment := relayEnrollment{
		RelayID:   identity.RelayID,
		Name:      identity.Name,
		TokenHash: serverrelay.TokenHashHex(identity.Token),
	}
	if *asJSON {
		if err := json.NewEncoder(os.Stdout).Encode(relayInitOutput{
			Version:    1,
			Server:     server,
			Enrollment: enrollment,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
			return 1
		}
		return 0
	}
	var buffer bytes.Buffer
	buffer.WriteString("# artemisd global configuration (artemis.json):\n")
	if err := writeStanzaJSON(&buffer, map[string]any{"relay": server}); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
		return 1
	}
	buffer.WriteString("\n# artemis-relay.jsonc servers entry:\n")
	if err := writeStanzaJSON(&buffer, enrollment); err != nil {
		fmt.Fprintf(os.Stderr, "artemisd relay init: %v\n", err)
		return 1
	}
	_, err = os.Stdout.Write(buffer.Bytes())
	if err != nil {
		return 1
	}
	return 0
}

// validateRelayPublicURL refuses a relay URL no leg could dial.
func validateRelayPublicURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" ||
		(parsed.Scheme != "ws" && parsed.Scheme != "wss") {
		return fmt.Errorf("--url %q is not a ws:// or wss:// URL with a host", raw)
	}
	return nil
}

// writeStanzaJSON renders one copy-pasteable JSON snippet.
func writeStanzaJSON(buffer *bytes.Buffer, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	buffer.Write(data)
	buffer.WriteByte('\n')
	return nil
}
