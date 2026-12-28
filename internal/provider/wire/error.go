package wire

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/secret"
)

// Error payload bounds. The message is truncated to 8 KiB after sanitizing.
const (
	defaultMaxErrorBytes = 64 << 10
	maxErrorMessageBytes = 8 << 10
)

// seekPatterns redact recognizable key material a provider may echo.
var (
	keyPattern    = regexp.MustCompile(`\b(?:sk|pk|rk|api|key)[-_][A-Za-z0-9_-]{8,}`)
	bearerPattern = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)
)

// Redactor sanitizes provider text: configured secrets and recognizable key
// material are replaced, control characters are flattened, and the result is
// truncated to 8 KiB.
type Redactor struct {
	values []string
}

// NewRedactor builds a redactor over the given secrets. They are copied.
func NewRedactor(secrets ...secret.Secret) *Redactor {
	r := &Redactor{}
	for _, value := range secrets {
		if raw := value.Value(); raw != "" {
			r.values = append(r.values, raw)
			if escaped, err := json.Marshal(raw); err == nil {
				r.values = append(r.values, strings.Trim(string(escaped), `"`))
			}
		}
	}
	return r
}

// Sanitize replaces known secrets and key-shaped tokens, flattens control
// characters, collapses whitespace, and truncates the message.
func (r *Redactor) Sanitize(message string) string {
	result := message
	if r != nil {
		for _, value := range r.values {
			result = strings.ReplaceAll(result, value, secret.Redacted)
		}
	}
	result = keyPattern.ReplaceAllString(result, secret.Redacted)
	result = bearerPattern.ReplaceAllString(result, "Bearer "+secret.Redacted)
	result = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		default:
			return r
		}
	}, result)
	result = strings.Join(strings.Fields(result), " ")
	if len(result) > maxErrorMessageBytes {
		result = truncateUTF8(result, maxErrorMessageBytes)
	}
	return result
}

func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ReadHTTPError turns a non-2xx response into a typed provider error. It reads
// a bounded body, extracts the provider message, classifies the failure, and
// sanitizes everything.
func ReadHTTPError(resp *http.Response, redactor *Redactor) error {
	limit := int64(defaultMaxErrorBytes)
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	message, code, kind := errorBody(body)
	if message == "" {
		message = "provider returned HTTP " + strconv.Itoa(resp.StatusCode)
	}
	if redactor == nil {
		redactor = NewRedactor()
	}
	message = redactor.Sanitize(message)
	providerErr := &provider.Error{
		Message:    message,
		StatusCode: resp.StatusCode,
		RequestID:  requestID(resp.Header),
	}
	providerErr.Code, providerErr.Retryable = classify(resp.StatusCode, code, kind, message)
	// A server ask is honored for every retryable failure, including a
	// provider 5xx (Anthropic overloaded, gateway maintenance) and a rate
	// limit. A delay beyond the cap fails instead of stalling the execution.
	// OpenCode executor.ts order: retry-after-ms first, then Retry-After.
	after := time.Duration(0)
	if ms := strings.TrimSpace(resp.Header.Get("Retry-After-Ms")); ms != "" {
		if millis, err := strconv.ParseInt(ms, 10, 64); err == nil && millis > 0 {
			after = time.Duration(millis) * time.Millisecond
		}
	}
	if after <= 0 {
		after = retryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	if after > 0 {
		providerErr.RetryAfter = after
		if after > MaxRetryAfter {
			providerErr.Retryable = false
		}
	}
	if retry := resp.Header.Get("X-Should-Retry"); retry != "" {
		if value, err := strconv.ParseBool(retry); err == nil {
			providerErr.Retryable = value
		}
	}
	return providerErr
}

// ErrorFromText builds a typed provider error from a mid-stream error event.
// There is no HTTP status to classify; the provider's code and type carry the
// class, and an unclassifiable failure is a retryable provider error.
func ErrorFromText(code, kind, message string, redactor *Redactor) *provider.Error {
	if redactor == nil {
		redactor = NewRedactor()
	}
	if message == "" {
		message = "provider stream failed"
	}
	providerErr := &provider.Error{Message: redactor.Sanitize(message)}
	providerErr.Code, providerErr.Retryable = classify(0, code, kind, providerErr.Message)
	return providerErr
}

// errorBody extracts a provider error message and code from the common JSON
// shapes: {"error":{"message","type","code"}}, {"error":"text"}, or a flat
// {"message","type","code"} object. Plain text is returned unchanged.
func errorBody(body []byte) (message, code, kind string) {
	var parsed struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
		Type    string          `json:"type"`
		Code    string          `json:"code"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return strings.TrimSpace(string(body)), "", ""
	}
	message = parsed.Message
	code = parsed.Code
	kind = parsed.Type
	var detail struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	}
	if len(parsed.Error) > 0 {
		switch parsed.Error[0] {
		case '{':
			if err := json.Unmarshal(parsed.Error, &detail); err == nil {
				if detail.Message != "" {
					message = detail.Message
				}
				if detail.Code != "" {
					code = detail.Code
				}
				if detail.Type != "" {
					kind = detail.Type
				}
			} else {
				message = string(parsed.Error)
			}
		case '"':
			var text string
			if err := json.Unmarshal(parsed.Error, &text); err == nil {
				message = text
			}
		}
	}
	return strings.TrimSpace(message), code, kind
}

func classify(status int, code, kind, message string) (string, bool) {
	text := strings.ToLower(code + " " + kind + " " + message)
	codeLower := strings.ToLower(strings.TrimSpace(code))
	rate := status == http.StatusTooManyRequests || containsAny(text,
		"rate_limit", "rate limit", "too many requests", "resource_exhausted", "throttling")
	// OpenCode provider-error.ts exclusions: never classify TPM/rate-limit
	// wording mentioning tokens or context window as a context overflow.
	overflow := !rate && status != http.StatusTooManyRequests && containsAny(text,
		"context_length_exceeded", "context length", "context window", "maximum context",
		"too many tokens", "prompt is too long", "input is too long", "reduce the length")
	// Billing/quota exhaustion is terminal even when delivered over HTTP 429
	// (OpenAI insufficient_quota, OpenCode Go usage/billing codes). It must be
	// checked before generic 429 rate-limit retry.
	quotaCodes := containsAny(codeLower, "insufficient_quota", "usage_not_included", "billing_error",
		"gousagelimit", "freeusagelimit", "creditlimitexceeded", "credit_balance_exhausted")
	quota := quotaCodes || containsAny(text, "insufficient_quota", "quota", "billing", "credit balance", "out of credits", "spend limit")
	policy := containsAny(text, "content_policy", "content policy", "content_filter", "content filter",
		"moderation", "refusal", "safety")
	unsupported := containsAny(text, "unsupported", "not supported", "not_supported", "does not support")
	auth := containsAny(text, "authentication_error", "invalid_api_key", "invalid api key",
		"incorrect api key", "unauthorized", "permission_error", "permission denied")
	server := containsAny(text, "overloaded", "server_error", "internal_error", "api_error",
		"service unavailable", "bad gateway")
	payload := containsAny(text, "request entity too large", "payload too large", "request_too_large",
		"request body too large")
	invalid := containsAny(text, "invalid_request", "invalid request", "invalid_prompt",
		"not_found", "does not exist")

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provider.CodeAuth, false
	case status == http.StatusPaymentRequired:
		return provider.CodeQuota, false
	case quota:
		return provider.CodeQuota, false
	case auth:
		return provider.CodeAuth, false
	case rate:
		return provider.CodeRateLimited, true
	case overflow:
		return provider.CodeContextOverflow, false
	case status == http.StatusRequestEntityTooLarge:
		return provider.CodePayload, false
	case payload:
		return provider.CodePayload, false
	case status == http.StatusRequestTimeout:
		return provider.CodeUnavailable, true
	case policy:
		return provider.CodePolicy, false
	case unsupported:
		return provider.CodeUnsupported, false
	case status >= 500 || server:
		return provider.CodeServerError, true
	case status >= 400 || invalid:
		return provider.CodeInvalidRequest, false
	default:
		return provider.CodeServerError, true
	}
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func requestID(header http.Header) string {
	for _, name := range []string{"x-request-id", "request-id", "cf-ray", "x-amzn-requestid"} {
		if value := header.Get(name); value != "" {
			return value
		}
	}
	return ""
}

// retryAfter accepts delta-seconds or an HTTP date. A past or malformed value
// is zero.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds <= 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		if delay := when.Sub(now); delay > 0 {
			return delay
		}
	}
	return 0
}
