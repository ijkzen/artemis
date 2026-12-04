// Package auth owns the server's local bearer token and the request
// middleware that enforces it.
//
// Only /health and /meta are unauthenticated. Every other request must carry
// the local token in the Authorization header; tokens are never accepted in
// query strings, and requests carrying an Origin header are rejected so a
// browser cannot reach the loopback API.
package auth
