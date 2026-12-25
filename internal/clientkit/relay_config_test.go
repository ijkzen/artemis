package clientkit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/ijkzen/artemis/internal/clientkit"
)

// GetRelayConfig must read the non-secret stanza from values.relay, treat
// absent or empty relay values as unconfigured (never as a 404 error), and
// never surface the redacted token placeholder.
func TestGetRelayConfigDecodesRedactedStanza(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		values   string
		wantConf bool
		wantURL  string
		wantID   string
		wantPair string
	}{
		{
			name:     "no relay in values",
			values:   `{}`,
			wantConf: false,
			wantPair: "auto",
		},
		{
			name:     "empty relay object",
			values:   `{"relay":{}}`,
			wantConf: false,
			wantPair: "auto",
		},
		{
			name:     "configured relay with redacted token",
			values:   `{"relay":{"url":"wss://relay.example.test","relayId":"rly_ABCDEFGHIJKLMNOPQRSTUV","name":"home-mac","pairLink":"relay","token":"[REDACTED]"}}`,
			wantConf: true,
			wantURL:  "wss://relay.example.test",
			wantID:   "rly_ABCDEFGHIJKLMNOPQRSTUV",
			wantPair: "relay",
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := newCmdServer()
			fake.answer("/config", http.StatusOK,
				`{"revision":"cfg_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","scope":"global","sources":[],"diagnostics":[],"values":`+tc.values+`,"updated":1}`)
			conn := newCmdConn(t, fake)

			info, err := conn.GetRelayConfig(context.Background())
			if err != nil {
				t.Fatalf("GetRelayConfig: %v", err)
			}
			if info.Configured != tc.wantConf || info.URL != tc.wantURL ||
				info.RelayID != tc.wantID || info.PairLink != tc.wantPair {
				t.Errorf("info = %+v, want configured=%v url=%q id=%q pair=%q",
					info, tc.wantConf, tc.wantURL, tc.wantID, tc.wantPair)
			}
		})
	}
}

// SetRelayConfig omits a blank token from the PATCH body so the server keeps
// its stored token, and ClearRelayConfig sends an empty object that removes
// the stanza instead of failing validation.
func TestRelayConfigWriteBodiesPreserveOrClearToken(t *testing.T) {
	t.Parallel()

	fake := newCmdServer()
	fake.answer("/relay", http.StatusOK,
		`{"configured":true,"capabilities":["pairing","relay"]}`)
	conn := newCmdConn(t, fake)

	_, err := conn.SetRelayConfig(context.Background(), clientkit.RelayUpdateInput{
		URL: "wss://relay.example.test", RelayID: "rly_ABCDEFGHIJKLMNOPQRSTUV", PairLink: "relay",
	})
	if err != nil {
		t.Fatalf("SetRelayConfig: %v", err)
	}
	body := fake.lastPost("/relay")
	var fields map[string]any
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatalf("PATCH body is not JSON: %v (%s)", err, body)
	}
	if _, hasToken := fields["token"]; hasToken {
		t.Errorf("blank token must be omitted so the server keeps the stored one, body = %s", body)
	}
	if fields["url"] != "wss://relay.example.test" || fields["relayId"] != "rly_ABCDEFGHIJKLMNOPQRSTUV" || fields["pairLink"] != "relay" {
		t.Errorf("PATCH fields = %v", fields)
	}

	if _, err := conn.ClearRelayConfig(context.Background()); err != nil {
		t.Fatalf("ClearRelayConfig: %v", err)
	}
	if got := strings.TrimSpace(fake.lastPost("/relay")); got != "{}" {
		t.Errorf("ClearRelayConfig body = %s, want {}", got)
	}
}
