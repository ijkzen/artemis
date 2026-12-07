package relay

// Wire constants for the Artemis relay protocol. Paths are versioned with
// /v1; every /v1 request carries HeaderVersion with the major relay version,
// and a mismatch is refused with 426.
const (
	// RelayVersion is the major relay wire protocol version.
	RelayVersion = 1
	// Subprotocol is the WebSocket subprotocol every relay leg speaks. A
	// client that does not offer it is refused before the upgrade.
	Subprotocol = "artemis-relay.v1"

	// HeaderVersion carries the major relay protocol version on every /v1
	// request. A missing or different major is refused with 426.
	HeaderVersion = "X-Artemis-Relay-Version"
	// HeaderRelayID names the server the request routes to.
	HeaderRelayID = "X-Artemis-Relay-ID"
	// HeaderEnrollment carries the enrollment token on the first
	// registration of a relay ID when the relay enables enrollment. It is
	// only read for an unknown relay ID and never logged.
	HeaderEnrollment = "X-Artemis-Relay-Enrollment"

	// PathServer is the server control WebSocket path.
	PathServer = "/v1/server"
	// PathTunnel is the server data-tunnel WebSocket path.
	PathTunnel = "/v1/tunnel"
	// PathConnect is the client connect WebSocket path.
	PathConnect = "/v1/connect"

	// PathHealthz is the unauthenticated liveness endpoint.
	PathHealthz = "/healthz"
	// PathReadyz is the unauthenticated readiness endpoint.
	PathReadyz = "/readyz"
	// PathMetrics is the unauthenticated Prometheus metrics endpoint. It is
	// served on the separate metrics listener.
	PathMetrics = "/metrics"
)
