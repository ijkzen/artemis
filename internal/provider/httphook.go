package provider

import "context"

// HTTPHookScope identifies one session model request for session HTTP hooks.
// It rides the request context from the agent runtime down to the HTTP wire
// client so every physical send of that request (including retries) carries
// the same hook identity. ProviderID is the provider half of the model
// reference; Kind is one of primary, compaction, title, or generate.
type HTTPHookScope struct {
	SessionID  string
	Agent      string
	ProviderID string
	ModelID    string
	Variant    string
	Kind       string
}

type httpHookScopeKey struct{}

// WithHTTPHookScope attaches the session HTTP hook identity to ctx.
func WithHTTPHookScope(ctx context.Context, scope HTTPHookScope) context.Context {
	return context.WithValue(ctx, httpHookScopeKey{}, scope)
}

// HTTPHookScopeFromContext returns the session HTTP hook identity on ctx.
func HTTPHookScopeFromContext(ctx context.Context) (HTTPHookScope, bool) {
	if ctx == nil {
		return HTTPHookScope{}, false
	}
	scope, ok := ctx.Value(httpHookScopeKey{}).(HTTPHookScope)
	return scope, ok
}
