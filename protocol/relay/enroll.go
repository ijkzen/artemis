package relay

// EnrollRequest is a server's self-enrollment request to POST /v1/enroll.
// TokenHash is the SHA-256 of the server's relay token, in the
// `sha256:` + 64 lowercase hex form the config and store use; the raw token
// never crosses this endpoint.
type EnrollRequest struct {
	RelayID   string `json:"relayId"`
	Name      string `json:"name,omitempty"`
	TokenHash string `json:"tokenHash"`
}

// EnrollResponse is the relay's answer to a successful enrollment. Created
// is false when an already-enrolled identity with the same token hash was
// replayed idempotently.
type EnrollResponse struct {
	RelayID string `json:"relayId"`
	Created bool   `json:"created"`
}
