package relay_test

import (
	"encoding/json"
	"testing"

	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// TestEnrollWireTypes fixes the HTTP enrollment JSON field names and error
// codes the client side consumes.
func TestEnrollWireTypes(t *testing.T) {
	t.Parallel()
	if relayproto.PathEnroll != "/v1/enroll" {
		t.Fatalf("PathEnroll = %q, want /v1/enroll", relayproto.PathEnroll)
	}
	request := relayproto.EnrollRequest{
		RelayID:   "rly_ABCDEFGHIJKLMNOPQRSTUV",
		Name:      "home-mac",
		TokenHash: "sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff",
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal request: %v", err)
	}
	if fields["relayId"] != request.RelayID || fields["name"] != request.Name || fields["tokenHash"] != request.TokenHash {
		t.Fatalf("request JSON = %s", raw)
	}
	var decoded relayproto.EnrollRequest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if decoded != request {
		t.Fatalf("decoded request = %+v, want %+v", decoded, request)
	}

	response, err := json.Marshal(relayproto.EnrollResponse{RelayID: request.RelayID, Created: true})
	if err != nil {
		t.Fatalf("marshal response: %v", err)
	}
	var responseFields map[string]any
	if err := json.Unmarshal(response, &responseFields); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if responseFields["relayId"] != request.RelayID || responseFields["created"] != true {
		t.Fatalf("response JSON = %s", response)
	}
}

// TestEnrollErrorStatuses pins the status each enrollment error code rides
// with so client error handling is stable.
func TestEnrollErrorStatuses(t *testing.T) {
	t.Parallel()
	cases := map[string]int{
		relayproto.CodeEnrollDisabled:     403,
		relayproto.CodeEnrollUnauthorized: 401,
		relayproto.CodeEnrollInvalid:      400,
		relayproto.CodeEnrollConflict:     409,
	}
	for code, want := range cases {
		if got := relayproto.StatusForCode(code); got != want {
			t.Errorf("StatusForCode(%q) = %d, want %d", code, got, want)
		}
	}
	conflict := relayproto.NewError(409, relayproto.CodeEnrollConflict, "already enrolled")
	if conflict.Type != relayproto.TypeConflict {
		t.Fatalf("409 error family = %q, want %q", conflict.Type, relayproto.TypeConflict)
	}
}
