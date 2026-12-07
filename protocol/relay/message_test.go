package relay

import (
	"encoding/json"
	"testing"
)

// helloFixture is the documented control message from the relay spec.
const helloFixture = `{"type":"hello","relayID":"rly_0123456789abcdefghijkl","serverID":"srv_x","name":"home-mac","version":"0.1.0","relayVersion":1,"grants":[{"grantID":"grt_0123456789","ticketHash":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","purpose":"device","expiresAt":0,"maxStreams":16}],"futureField":"ignored"}`

func TestDecodeHello(t *testing.T) {
	msg, err := Decode([]byte(helloFixture))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Hello == nil {
		t.Fatalf("Decode produced %#v, want a hello", msg)
	}
	hello := msg.Hello
	if hello.Type != TypeHello || hello.RelayID == "" || hello.ServerID != "srv_x" ||
		hello.Name != "home-mac" || hello.Version != "0.1.0" || hello.RelayVersion != 1 {
		t.Fatalf("decoded hello: %+v", hello)
	}
	if len(hello.Grants) != 1 {
		t.Fatalf("decoded %d grants, want 1", len(hello.Grants))
	}
	grant := hello.Grants[0]
	if grant.ID != "grt_0123456789" || grant.Purpose != PurposeDevice ||
		grant.ExpiresAtMS != 0 || grant.MaxStreams != 16 {
		t.Fatalf("decoded grant: %+v", grant)
	}
	var raw [32]byte
	for i := range raw {
		raw[i] = byte(i)
	}
	if grant.Hash != raw {
		t.Fatalf("decoded ticket hash %x, want %x", grant.Hash, raw)
	}
}

func TestDecodeHelloOK(t *testing.T) {
	wire := `{"type":"hello_ok","heartbeatMs":20000,"smux":{"version":2,"maxFrameSize":16384,"maxStreamBuffer":262144,"maxReceiveBuffer":16777216,"keepAliveInterval":10000,"keepAliveTimeout":60000}}`
	msg, err := Decode([]byte(wire))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.HelloOK == nil || msg.HelloOK.Type != TypeHelloOK ||
		msg.HelloOK.HeartbeatMS != 20000 || msg.HelloOK.Smux.Version != 2 ||
		msg.HelloOK.Smux.MaxFrameSize != 16384 || msg.HelloOK.Smux.KeepAliveIntervalMS != 10000 {
		t.Fatalf("decoded hello_ok: %#v", msg)
	}
}

func TestDecodeGrantMessages(t *testing.T) {
	add, err := Decode([]byte(`{"type":"grant.add","grants":[{"grantID":"grt_0123456789","ticketHash":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","purpose":"pair","expiresAt":1733550000000,"maxStreams":8}]}`))
	if err != nil || add.GrantAdd == nil || len(add.GrantAdd.Grants) != 1 {
		t.Fatalf("grant.add decode: %v %#v", err, add)
	}
	if add.GrantAdd.Grants[0].Purpose != PurposePair || add.GrantAdd.Grants[0].MaxStreams != 8 {
		t.Fatalf("grant.add grant: %+v", add.GrantAdd.Grants[0])
	}

	revoke, err := Decode([]byte(`{"type":"grant.revoke","grantID":"grt_0123456789","closeStreams":true}`))
	if err != nil || revoke.GrantRevoke == nil ||
		revoke.GrantRevoke.GrantID != "grt_0123456789" || !revoke.GrantRevoke.CloseStreams {
		t.Fatalf("grant.revoke decode: %v %#v", err, revoke)
	}

	ack, err := Decode([]byte(`{"type":"grant.ack","grantID":"grt_0123456789"}`))
	if err != nil || ack.GrantAck == nil || ack.GrantAck.GrantID != "grt_0123456789" {
		t.Fatalf("grant.ack decode: %v %#v", err, ack)
	}

	goaway, err := Decode([]byte(`{"type":"goaway","retryAfterMs":5000}`))
	if err != nil || goaway.GoAway == nil || goaway.GoAway.RetryAfterMS != 5000 {
		t.Fatalf("goaway decode: %v %#v", err, goaway)
	}
}

func TestDecodeUnknownType(t *testing.T) {
	msg, err := Decode([]byte(`{"type":"grant.madeup","x":1}`))
	if err != nil {
		t.Fatalf("Decode unknown type: %v", err)
	}
	if msg.Unknown != "grant.madeup" {
		t.Fatalf("Decode unknown type produced %#v", msg)
	}
}

func TestDecodeErrors(t *testing.T) {
	for _, bad := range []string{``, `{`, `[]`, `{"noType":1}`} {
		if _, err := Decode([]byte(bad)); err == nil {
			t.Fatalf("Decode(%q) succeeded, want an error", bad)
		}
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	hello := Hello{
		RelayID: "rly_0123456789abcdefghijkl", ServerID: "srv_x", Name: "n",
		Version: "1.0.0", RelayVersion: RelayVersion,
		Grants: []Grant{{ID: "grt_0123456789", Hash: [32]byte{1}, Purpose: PurposePair, MaxStreams: 8}},
	}
	raw, err := Encode(&hello)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		t.Fatalf("Decode round trip: %v", err)
	}
	if decoded.Hello == nil || decoded.Hello.Type != TypeHello || decoded.Hello.RelayID != hello.RelayID {
		t.Fatalf("round trip: %#v", decoded)
	}
	if decoded.Hello.Grants[0].Hash[0] != 1 {
		t.Fatalf("round trip grant: %+v", decoded.Hello.Grants[0])
	}

	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("Encode produced invalid JSON: %v", err)
	}
	if wire["type"] != "hello" {
		t.Fatalf("Encode did not set the type: %v", wire["type"])
	}
}

// FuzzDecodeControlMessage is the ST-48 fuzz target for the control-JSON
// parser (RLY-6): any input must decode without a panic, and a successful
// decode must name exactly one message variant or an unknown type, which a
// re-encode must reproduce.
func FuzzDecodeControlMessage(f *testing.F) {
	for _, seed := range []string{
		helloFixture,
		`{"type":"hello_ok","heartbeatMs":20000,"smux":{"version":2,"maxFrameSize":16384}}`,
		`{"type":"grant.add","grants":[{"grantID":"grt_0123456789","ticketHash":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","purpose":"pair","expiresAt":1733550000000,"maxStreams":8}]}`,
		`{"type":"grant.revoke","grantID":"grt_0123456789","closeStreams":true}`,
		`{"type":"grant.ack","grantID":"grt_0123456789"}`,
		`{"type":"goaway","retryAfterMs":5000}`,
		`{"type":"grant.madeup","x":1}`,
		`{"type":""}`, `{"noType":1}`, `{`, `[]`, ``, "hello", "\xff\xfe",
		`{"type":"hello","grants":"not-an-array"}`,
		`{"type":"hello","grants":[{},{},null,{}]}`,
		`{"type":"hello","relayID":123,"grants":[{"maxStreams":-1,"ticketHash":"!!!"}]}`,
		`{"type":"hello_ok","smux":{"version":"2","maxFrameSize":null}}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		message, err := Decode(data)
		if err != nil {
			if (Message{}) != message {
				t.Fatalf("Decode(%q) failed but set fields: %v (%v)", data, message, err)
			}
			return
		}
		variants := 0
		var payload any
		if message.Hello != nil {
			variants++
			payload = message.Hello
		}
		if message.HelloOK != nil {
			variants++
			payload = message.HelloOK
		}
		if message.GrantAdd != nil {
			variants++
			payload = message.GrantAdd
		}
		if message.GrantRevoke != nil {
			variants++
			payload = message.GrantRevoke
		}
		if message.GrantAck != nil {
			variants++
			payload = message.GrantAck
		}
		if message.GoAway != nil {
			variants++
			payload = message.GoAway
		}
		if variants > 1 || variants == 1 && message.Unknown != "" || variants == 0 && message.Unknown == "" {
			t.Fatalf("Decode(%q) named %d variants with unknown %q", data, variants, message.Unknown)
		}
		if variants == 0 {
			return
		}
		// A decoded message re-encodes to the same variant: the type stamp
		// and the decode must agree.
		raw, err := Encode(payload)
		if err != nil {
			t.Fatalf("Encode of a decoded message: %v", err)
		}
		again, err := Decode(raw)
		if err != nil {
			t.Fatalf("Decode of a re-encoded message: %v", err)
		}
		if again.Unknown != "" {
			t.Fatalf("a re-encoded typed message decoded as unknown %q", again.Unknown)
		}
	})
}
