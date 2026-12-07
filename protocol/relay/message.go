package relay

import (
	"encoding/json"
	"fmt"
)

// Control message type names. The control path is JSON text only; unknown
// fields and unknown types are ignored, so additive changes need no version
// bump.
const (
	TypeHello       = "hello"
	TypeHelloOK     = "hello_ok"
	TypeGrantAdd    = "grant.add"
	TypeGrantRevoke = "grant.revoke"
	TypeGrantAck    = "grant.ack"
	TypeGoAway      = "goaway"
)

// Liveness and multiplexing defaults. The control connection pings every
// heartbeat and is closed when no frame arrives within four heartbeats; the
// data tunnel runs on smux keepalives instead of WebSocket pings.
const (
	ControlHeartbeatMS      = 20000
	SmuxVersion             = 2
	SmuxMaxFrameSize        = 16384
	SmuxMaxStreamBuffer     = 262144
	SmuxMaxReceiveBuffer    = 16777216
	SmuxKeepAliveIntervalMS = 10000
	SmuxKeepAliveTimeoutMS  = 60000
)

// SmuxSettings are the smux v2 settings hello_ok dictates. smux has no
// version negotiation: the relay dictates, and the server must use exactly
// these values or fail closed before opening its data tunnel.
type SmuxSettings struct {
	Version             int `json:"version"`
	MaxFrameSize        int `json:"maxFrameSize"`
	MaxStreamBuffer     int `json:"maxStreamBuffer"`
	MaxReceiveBuffer    int `json:"maxReceiveBuffer"`
	KeepAliveIntervalMS int `json:"keepAliveInterval"`
	KeepAliveTimeoutMS  int `json:"keepAliveTimeout"`
}

// DefaultSmuxSettings returns the settings the relay dictates.
func DefaultSmuxSettings() SmuxSettings {
	return SmuxSettings{
		Version:             SmuxVersion,
		MaxFrameSize:        SmuxMaxFrameSize,
		MaxStreamBuffer:     SmuxMaxStreamBuffer,
		MaxReceiveBuffer:    SmuxMaxReceiveBuffer,
		KeepAliveIntervalMS: SmuxKeepAliveIntervalMS,
		KeepAliveTimeoutMS:  SmuxKeepAliveTimeoutMS,
	}
}

// Grant is one relay ticket grant: the server-owned record behind a ticket.
// The relay learns it in hello or grant.add, stores it in memory, and only
// ever sees the ticket's hash — never the ticket value.
type Grant struct {
	ID string `json:"grantID"`
	// Hash is the SHA-256 of the ticket, base64url without padding on the wire.
	Hash Hash `json:"ticketHash"`
	// Purpose selects the ticket's role: pair or device.
	Purpose Purpose `json:"purpose"`
	// ExpiresAtMS is the Unix-millisecond expiry, 0 for never. The relay
	// allows a small skew past a non-zero expiry.
	ExpiresAtMS int64 `json:"expiresAt"`
	// MaxStreams bounds the concurrent streams the grant may carry.
	MaxStreams int `json:"maxStreams"`
}

// Hello is the first control message the server sends. Its grant list is
// authoritative: the relay replaces every active grant for the server with
// it.
type Hello struct {
	Type         string  `json:"type"`
	RelayID      string  `json:"relayID"`
	ServerID     string  `json:"serverID"`
	Name         string  `json:"name"`
	Version      string  `json:"version"`
	RelayVersion int     `json:"relayVersion"`
	Grants       []Grant `json:"grants"`
}

// HelloOK is the relay's answer to a hello. Its smux settings are binding.
type HelloOK struct {
	Type        string       `json:"type"`
	HeartbeatMS int          `json:"heartbeatMs"`
	Smux        SmuxSettings `json:"smux"`
}

// GrantAdd registers one or more grants; the relay acks each with grant.ack.
type GrantAdd struct {
	Type   string  `json:"type"`
	Grants []Grant `json:"grants"`
}

// GrantRevoke stops new connects for one grant. CloseStreams false keeps the
// grant's established streams (the pairing claim); true closes them too
// (device deletion).
type GrantRevoke struct {
	Type         string `json:"type"`
	GrantID      string `json:"grantID"`
	CloseStreams bool   `json:"closeStreams"`
}

// GrantAck confirms one grant.add or grant.revoke.
type GrantAck struct {
	Type    string `json:"type"`
	GrantID string `json:"grantID"`
}

// GoAway asks the peer to disconnect and reconnect after RetryAfterMS.
type GoAway struct {
	Type         string `json:"type"`
	RetryAfterMS int    `json:"retryAfterMs"`
}

// MarshalJSON stamps the message type, so a caller can build a message
// without setting Type and still send a complete envelope.
func (m Hello) MarshalJSON() ([]byte, error) {
	m.Type = TypeHello
	return json.Marshal(helloAlias(m))
}

type helloAlias Hello

// MarshalJSON stamps the message type.
func (m HelloOK) MarshalJSON() ([]byte, error) {
	m.Type = TypeHelloOK
	return json.Marshal(helloOKAlias(m))
}

type helloOKAlias HelloOK

// MarshalJSON stamps the message type.
func (m GrantAdd) MarshalJSON() ([]byte, error) {
	m.Type = TypeGrantAdd
	return json.Marshal(grantAddAlias(m))
}

type grantAddAlias GrantAdd

// MarshalJSON stamps the message type.
func (m GrantRevoke) MarshalJSON() ([]byte, error) {
	m.Type = TypeGrantRevoke
	return json.Marshal(grantRevokeAlias(m))
}

type grantRevokeAlias GrantRevoke

// MarshalJSON stamps the message type.
func (m GrantAck) MarshalJSON() ([]byte, error) {
	m.Type = TypeGrantAck
	return json.Marshal(grantAckAlias(m))
}

type grantAckAlias GrantAck

// MarshalJSON stamps the message type.
func (m GoAway) MarshalJSON() ([]byte, error) {
	m.Type = TypeGoAway
	return json.Marshal(goAwayAlias(m))
}

type goAwayAlias GoAway

// Message is one decoded control message. Exactly one pointer is set; Unknown
// carries the type name of an unrecognized message the caller ignores.
type Message struct {
	Hello       *Hello
	HelloOK     *HelloOK
	GrantAdd    *GrantAdd
	GrantRevoke *GrantRevoke
	GrantAck    *GrantAck
	GoAway      *GoAway
	Unknown     string
}

// Encode marshals a control message for the wire.
func Encode(message any) ([]byte, error) {
	return json.Marshal(message)
}

// Decode parses one control message. Unknown fields are ignored; an unknown
// type returns a Message with Unknown set and no error, so a peer can add
// message types without coordinating releases.
func Decode(data []byte) (Message, error) {
	var typed struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &typed); err != nil {
		return Message{}, fmt.Errorf("relay: decode control message: %w", err)
	}
	if typed.Type == "" {
		return Message{}, fmt.Errorf("relay: decode control message: the type is missing")
	}
	switch typed.Type {
	case TypeHello:
		var hello Hello
		if err := json.Unmarshal(data, &hello); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		hello.Type = TypeHello
		return Message{Hello: &hello}, nil
	case TypeHelloOK:
		var ok HelloOK
		if err := json.Unmarshal(data, &ok); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		ok.Type = TypeHelloOK
		return Message{HelloOK: &ok}, nil
	case TypeGrantAdd:
		var add GrantAdd
		if err := json.Unmarshal(data, &add); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		add.Type = TypeGrantAdd
		return Message{GrantAdd: &add}, nil
	case TypeGrantRevoke:
		var revoke GrantRevoke
		if err := json.Unmarshal(data, &revoke); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		revoke.Type = TypeGrantRevoke
		return Message{GrantRevoke: &revoke}, nil
	case TypeGrantAck:
		var ack GrantAck
		if err := json.Unmarshal(data, &ack); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		ack.Type = TypeGrantAck
		return Message{GrantAck: &ack}, nil
	case TypeGoAway:
		var goaway GoAway
		if err := json.Unmarshal(data, &goaway); err != nil {
			return Message{}, fmt.Errorf("relay: decode %s: %w", typed.Type, err)
		}
		goaway.Type = TypeGoAway
		return Message{GoAway: &goaway}, nil
	default:
		return Message{Unknown: typed.Type}, nil
	}
}
