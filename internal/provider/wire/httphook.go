package wire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/hook"
	"github.com/ijkzen/artemis/internal/provider"
)

// httpHookTransport wraps one provider HTTP transport with the session
// http.request and http.response hooks. It runs inside http.Client so hooks
// see the exact request the transport sends after endpoint resolution and
// the response the SSE/JSON parser will consume, for every attempt and
// redirect hop that carries a session hook scope on its context.
type httpHookTransport struct {
	base       http.RoundTripper
	hooks      *hook.Registry
	providerID string
}

func (t *httpHookTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	scope, ok := provider.HTTPHookScopeFromContext(req.Context())
	if !ok {
		return t.base.RoundTrip(req)
	}
	model := hook.ModelRef{ProviderID: scope.ProviderID, ID: scope.ModelID, Variant: scope.Variant}
	if model.ProviderID == "" {
		model.ProviderID = t.providerID
	}
	kind := hook.SessionRequestKind(scope.Kind)
	hasRequest := t.hooks.Has(hook.DomainSession, hook.HookHTTPRequest, model.ProviderID)
	hasResponse := t.hooks.Has(hook.DomainSession, hook.HookHTTPResponse, model.ProviderID)
	if !hasRequest && !hasResponse {
		return t.base.RoundTrip(req)
	}

	sent, bodyBytes, err := snapshotHookRequest(req)
	if err != nil {
		return nil, err
	}
	if hasRequest {
		event := &hook.SessionHTTPRequest{
			SessionID: scope.SessionID,
			Agent:     scope.Agent,
			Model:     model,
			Kind:      kind,
			Request:   sent,
		}
		t.hooks.TriggerSessionHTTPRequest(event)
		if event.Request == nil {
			return nil, errors.New("provider: http.request hook cleared the request")
		}
		sent, bodyBytes, err = finalizeHookRequest(event.Request, req.Context())
		if err != nil {
			return nil, err
		}
	}

	resp, err := t.base.RoundTrip(sent)
	if err != nil || !hasResponse || resp == nil {
		return resp, err
	}

	requestView := sent.Clone(sent.Context())
	requestView.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	requestView.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bodyBytes)), nil
	}
	originalStatus := resp.StatusCode
	event := &hook.SessionHTTPResponse{
		SessionID: scope.SessionID,
		Agent:     scope.Agent,
		Model:     model,
		Kind:      kind,
		Request:   requestView,
		Response:  resp,
	}
	t.hooks.TriggerSessionHTTPResponse(event)
	after := event.Response
	if after == nil {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, errors.New("provider: http.response hook cleared the response")
	}
	if after != resp && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if after.Header == nil {
		after.Header = http.Header{}
	}
	if after.Body == nil {
		after.Body = http.NoBody
	}
	if after.StatusCode != originalStatus || after.Status == "" {
		after.Status = strings.TrimSpace(strconv.Itoa(after.StatusCode) + " " + http.StatusText(after.StatusCode))
	}
	if after.ContentLength > 0 {
		after.ContentLength = -1
	}
	return after, nil
}

// snapshotHookRequest snapshots the outgoing body so hooks can read and
// replace it without consuming the one copy the transport will send.
func snapshotHookRequest(req *http.Request) (*http.Request, []byte, error) {
	cloned := req.Clone(req.Context())
	cloned.RequestURI = ""
	var raw []byte
	if cloned.Body != nil && cloned.Body != http.NoBody {
		read, err := io.ReadAll(cloned.Body)
		if err != nil {
			return nil, nil, fmt.Errorf("provider: read request body for http hooks: %w", err)
		}
		raw = read
		_ = cloned.Body.Close()
	}
	cloned.ContentLength = int64(len(raw))
	if len(raw) == 0 {
		cloned.Body = http.NoBody
		cloned.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
	} else {
		cloned.Body = io.NopCloser(bytes.NewReader(raw))
		cloned.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
	}
	return cloned, raw, nil
}

// finalizeHookRequest normalizes the request a hook returned so net/http sends
// exactly the hook's URL, headers, and body with a matching Content-Length.
func finalizeHookRequest(in *http.Request, ctx context.Context) (*http.Request, []byte, error) {
	sent := in.Clone(ctx)
	sent.RequestURI = ""
	sent.TransferEncoding = nil
	sent.Header.Del("Content-Length")
	var raw []byte
	if sent.Body != nil && sent.Body != http.NoBody {
		read, err := io.ReadAll(sent.Body)
		if err != nil {
			return nil, nil, fmt.Errorf("provider: read hooked request body: %w", err)
		}
		raw = read
		_ = sent.Body.Close()
	}
	sent.ContentLength = int64(len(raw))
	if len(raw) == 0 {
		sent.Body = http.NoBody
		sent.GetBody = func() (io.ReadCloser, error) { return http.NoBody, nil }
	} else {
		sent.Body = io.NopCloser(bytes.NewReader(raw))
		sent.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(raw)), nil
		}
	}
	return sent, raw, nil
}
