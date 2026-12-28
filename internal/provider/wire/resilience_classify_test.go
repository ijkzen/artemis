package wire_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
)

func classifyHTTP(t *testing.T, status int, body string, hdr http.Header) *provider.Error {
	t.Helper()
	if hdr == nil {
		hdr = http.Header{}
	}
	resp := &http.Response{StatusCode: status, Header: hdr, Body: http.NoBody}
	resp.Body = ioNopCloser{strings.NewReader(body)}
	err := wire.ReadHTTPError(resp, nil)
	pe, ok := err.(*provider.Error)
	if !ok {
		t.Fatalf("ReadHTTPError returned %T, want *provider.Error", err)
	}
	return pe
}

type ioNopCloser struct{ *strings.Reader }

func (ioNopCloser) Close() error { return nil }

// Invariant: TPM/rate-limit messages mentioning context window/tokens are
// rate limits (retryable), never context_overflow compaction triggers; billing
// quota errors are terminal even on HTTP 429 (OpenCode provider-error.ts, P1-5).
func TestWireClassifySeparatesRateLimitQuotaAndContextOverflow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
		wantRet  bool
	}{
		{"tpm rate limit mentions context window", 400, `{"error":{"message":"rate limit exceeded: context window tokens per minute limit reached"}}`, provider.CodeRateLimited, true},
		{"429 context length wording", 429, `{"error":{"message":"maximum context length exceeded per minute"}}`, provider.CodeRateLimited, true},
		{"true context overflow 400", 400, `{"error":{"message":"maximum context length is 8192 tokens","code":"context_length_exceeded"}}`, provider.CodeContextOverflow, false},
		{"anthropic prompt too long 400", 400, `{"error":{"type":"invalid_request_error","message":"prompt is too long: 200000 tokens > 180000 maximum"}}`, provider.CodeContextOverflow, false},
		{"openai insufficient_quota on 429", 429, `{"error":{"message":"You exceeded your current quota","code":"insufficient_quota"}}`, provider.CodeQuota, false},
		{"opencode go usage limit code on 429", 429, `{"error":{"message":"Go usage limit reached","code":"gousagelimiterror"}}`, provider.CodeQuota, false},
		{"billing error on 429", 429, `{"error":{"message":"billing error: add credits","code":"billing_error"}}`, provider.CodeQuota, false},
		{"ordinary 429 rate limit", 429, `{"error":{"message":"too many requests"}}`, provider.CodeRateLimited, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe := classifyHTTP(t, tc.status, tc.body, nil)
			if pe.Code != tc.wantCode || pe.Retryable != tc.wantRet {
				t.Errorf("status %d body %s -> code=%q retryable=%v, want %q/%v", tc.status, tc.body, pe.Code, pe.Retryable, tc.wantCode, tc.wantRet)
			}
		})
	}
}

// Invariant: retry-after-ms header is honored and Retry-After within 15m keeps
// error retryable while >15m stops retrying (OpenCode retry.ts, P1-5).
func TestWireRetryAfterMsAndFifteenMinuteCap(t *testing.T) {
	t.Parallel()

	pe := classifyHTTP(t, 429, `{}`, http.Header{"Retry-After-Ms": {"1500"}})
	if pe.RetryAfter != 1500*time.Millisecond {
		t.Errorf("Retry-After-Ms 1500 -> RetryAfter %v, want 1.5s", pe.RetryAfter)
	}

	pe = classifyHTTP(t, 429, `{}`, http.Header{"Retry-After": {"900"}})
	if !pe.Retryable || pe.RetryAfter != 15*time.Minute {
		t.Errorf("Retry-After 900 -> retryable=%v after=%v, want true/15m", pe.Retryable, pe.RetryAfter)
	}
}
