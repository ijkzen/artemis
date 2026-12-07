package relay

import (
	"encoding/json"
	"testing"
)

func TestErrorStatusForCode(t *testing.T) {
	cases := map[string]int{
		CodeTicketInvalid:      401,
		CodeTicketExpired:      401,
		CodeTicketUsed:         401,
		CodeGrantRevoked:       403,
		CodeOriginRefused:      403,
		CodeUnknownServer:      404,
		CodeServerOffline:      503,
		CodeTunnelDown:         503,
		CodeNotReady:           503,
		CodeCapacity:           503,
		CodeRateLimited:        429,
		CodeVersionUnsupported: 426,
	}
	for code, want := range cases {
		if got := StatusForCode(code); got != want {
			t.Errorf("StatusForCode(%q) = %d, want %d", code, got, want)
		}
	}
}

func TestNewError(t *testing.T) {
	err := NewError(429, CodeRateLimited, "slow down")
	if err.Status != 429 || err.Code != CodeRateLimited || err.Message != "slow down" {
		t.Fatalf("NewError: %+v", err)
	}
	if err.Type != "too_many_requests" {
		t.Fatalf("NewError family %q, want too_many_requests", err.Type)
	}
}

func TestErrorFamilies(t *testing.T) {
	cases := map[int]string{
		400: "invalid_request",
		401: "authentication_required",
		403: "forbidden",
		404: "not_found",
		426: "upgrade_required",
		429: "too_many_requests",
		503: "unavailable",
		500: "internal",
	}
	for status, want := range cases {
		if got := familyForStatus(status); got != want {
			t.Errorf("familyForStatus(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestErrorWire(t *testing.T) {
	raw, err := json.Marshal(NewError(503, CodeTunnelDown, "the data tunnel is down"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["type"] != "unavailable" || got["code"] != "relay_tunnel_down" ||
		got["message"] != "the data tunnel is down" {
		t.Fatalf("wire: %v", got)
	}
}

func TestDecodeError(t *testing.T) {
	decoded, err := DecodeError([]byte(`{"type":"forbidden","code":"relay_grant_revoked","message":"revoked"}`))
	if err != nil {
		t.Fatalf("DecodeError: %v", err)
	}
	if decoded.Code != CodeGrantRevoked || decoded.Type != "forbidden" || decoded.Status != 0 {
		t.Fatalf("decoded: %+v", decoded)
	}
	if _, err := DecodeError([]byte(`{"type":"forbidden"}`)); err == nil {
		t.Fatal("an envelope without a code must fail to decode")
	}
}
