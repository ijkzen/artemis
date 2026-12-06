package clientkit

import (
	"context"
	"fmt"
	"net/http"
)

// TokenSource supplies the bearer token for each request. Tokens are never
// stored by the connection beyond the request and are never logged.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// TokenSourceFunc adapts a function to TokenSource.
type TokenSourceFunc func(ctx context.Context) (string, error)

// Token implements TokenSource.
func (f TokenSourceFunc) Token(ctx context.Context) (string, error) {
	return f(ctx)
}

// StaticToken returns a TokenSource that always yields token.
func StaticToken(token string) TokenSource {
	return TokenSourceFunc(func(context.Context) (string, error) {
		return token, nil
	})
}

// tokenTransport adds the bearer token and user agent to every request. A
// token source failure fails the request; the connection never issues a
// request without a token.
type tokenTransport struct {
	base      http.RoundTripper
	tokens    TokenSource
	userAgent string
}

func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if clone.Header.Get("Authorization") == "" {
		token, err := t.tokens.Token(req.Context())
		if err != nil {
			return nil, fmt.Errorf("clientkit: obtain token: %w", err)
		}
		if token == "" {
			return nil, fmt.Errorf("clientkit: token source returned an empty token")
		}
		clone.Header.Set("Authorization", "Bearer "+token)
	}
	if t.userAgent != "" && clone.Header.Get("User-Agent") == "" {
		clone.Header.Set("User-Agent", t.userAgent)
	}
	return t.base.RoundTrip(clone)
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach the
// transport underneath the token wrapper.
func (t *tokenTransport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}
