// Package auth owns the server's local bearer token, the device-token
// verifier seam, and the request middleware that enforces both.
//
// GET /health, GET /meta, and the pairing-code claim are unauthenticated.
// Every other request must carry the local token or a paired device's token
// in the Authorization header; tokens are never accepted in query strings,
// and requests carrying an Origin header are rejected so a browser cannot
// reach the loopback API. A request authenticated by a device token carries
// the device ID in its context; the local token authenticates as the local
// operator.
package auth
