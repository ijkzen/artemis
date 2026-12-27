package clientcore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/update"
	relayproto "github.com/ijkzen/artemis/protocol/relay"
)

// ValidateSSHRelayEnrollURL validates a wss:// (or loopback ws://) relay base
// URL and derives its HTTPS base URL for POST /v1/enroll.
func ValidateSSHRelayEnrollURL(raw string) (normalized, httpsBase string, err error) {
	trimmed := strings.TrimSpace(raw)
	u, parseErr := url.Parse(trimmed)
	if parseErr != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") || (u.Scheme != "wss" && u.Scheme != "ws") {
		return "", "", &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: "relay_url"}
	}
	u.Path = ""
	u.RawPath = ""
	u.Fragment = ""
	loopback := isLoopbackHostname(u.Hostname())
	if u.Scheme != "wss" && !loopback {
		return "", "", &SSHError{Kind: SSHErrRelayInsecureURL}
	}
	norm := strings.TrimRight(u.String(), "/")
	httpScheme := "https"
	if u.Scheme == "ws" {
		httpScheme = "http"
	}
	httpsBase = httpScheme + "://" + u.Host
	return norm, httpsBase, nil
}

func mintRelayIdentity(name string) (relayID, token, tokenHash string, err error) {
	var idRaw [16]byte
	if _, err = rand.Read(idRaw[:]); err != nil {
		return "", "", "", err
	}
	var tokRaw [32]byte
	if _, err = rand.Read(tokRaw[:]); err != nil {
		return "", "", "", err
	}
	relayID = "rly_" + base64.RawURLEncoding.EncodeToString(idRaw[:])
	token = base64.RawURLEncoding.EncodeToString(tokRaw[:])
	sum := sha256.Sum256([]byte(token))
	tokenHash = "sha256:" + hex.EncodeToString(sum[:])
	return relayID, token, tokenHash, nil
}

type sshEnrollHTTPRequest struct {
	RelayID   string `json:"relayId"`
	Name      string `json:"name,omitempty"`
	TokenHash string `json:"tokenHash"`
}

type errRelayEnrollConflict struct{}

func (e *errRelayEnrollConflict) Error() string { return "relay identity already enrolled" }

func (t *SSHTask) enrollOnRelay(ctx context.Context, relayURL, enrollKey, name string) (relayID, token string, err error) {
	_, httpsBase, err := ValidateSSHRelayEnrollURL(relayURL)
	if err != nil {
		return "", "", err
	}
	name = strings.TrimSpace(name)
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}
	hc := t.opts.RelayHTTPClient
	if hc == nil {
		hc = update.NewHTTPClient()
	}
	// One identity is reused for ambiguous transport failures and rate-limit
	// (429) / transient 5xx retries; an explicit 409 conflict generates a
	// fresh identity (bounded conflict attempts). Enrollment is idempotent
	// for the same relayID + tokenHash pair on the relay.
	ctxBudget, cancelBudget := context.WithTimeout(ctx, 20*time.Second)
	defer cancelBudget()
	conflicts := 0
	id, tok, hash, genErr := mintRelayIdentity(name)
	if genErr != nil {
		return "", "", &SSHError{Kind: SSHErrInternal, err: genErr}
	}
	backoff := time.Second
	for {
		status, retryAfter, callErr := t.postRelayEnrollment(ctxBudget, hc, httpsBase, id, hash, name, enrollKey)
		if callErr == nil && (status == http.StatusOK || status == http.StatusCreated) {
			return id, tok, nil
		}
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		var conflict *errRelayEnrollConflict
		if errors.As(callErr, &conflict) {
			conflicts++
			if conflicts >= 4 || ctxBudget.Err() != nil {
				return "", "", &SSHError{Kind: SSHErrRelayEnrollConflict}
			}
			if id, tok, hash, genErr = mintRelayIdentity(name); genErr != nil {
				return "", "", &SSHError{Kind: SSHErrInternal, err: genErr}
			}
			backoff = time.Second
			continue
		}
		if ctxBudget.Err() != nil {
			if callErr != nil {
				return "", "", callErr
			}
			return "", "", ctxBudget.Err()
		}
		transient := (callErr != nil && isAmbiguousEnrollError(callErr)) ||
			status == http.StatusTooManyRequests || status >= 500
		if !transient {
			if callErr != nil {
				return "", "", callErr
			}
			return "", "", &SSHError{Kind: SSHErrRelayEnrollFailed}
		}
		wait := backoff
		if retryAfter > 0 {
			wait = retryAfter
		}
		if wait > 5*time.Second {
			wait = 5 * time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", "", ctx.Err()
		case <-ctxBudget.Done():
			timer.Stop()
			if callErr != nil {
				return "", "", callErr
			}
			return "", "", ctxBudget.Err()
		case <-timer.C:
		}
		if backoff < 3*time.Second {
			backoff += 500 * time.Millisecond
		}
	}
}

func isAmbiguousEnrollError(err error) bool {
	var se *SSHError
	if errors.As(err, &se) {
		return se.Kind == "" // transport wrapper
	}
	return true
}

func (t *SSHTask) postRelayEnrollment(ctx context.Context, hc *http.Client, httpsBase, relayID, tokenHash, name, enrollKey string) (status int, retryAfter time.Duration, err error) {
	t.recordSecret(enrollKey)
	body, _ := json.Marshal(sshEnrollHTTPRequest{RelayID: relayID, Name: name, TokenHash: tokenHash})
	ctxReq, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxReq, http.MethodPost,
		strings.TrimRight(httpsBase, "/")+relayproto.PathEnroll, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+enrollKey)
	req.Header.Set("X-Artemis-Relay-Version", "1")

	resp, err := hc.Do(req)
	if err != nil {
		return 0, 0, &SSHError{Detail: redactSSHText(err.Error(), t.secretSnapshot()), err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if secs, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil && secs > 0 {
		retryAfter = time.Duration(secs) * time.Second
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, 0, nil
	}
	var env relayproto.Error
	_ = json.Unmarshal(raw, &env)
	msg := redactSSHText(env.Message, t.secretSnapshot())
	t.recordSecret(enrollKey)
	switch {
	case resp.StatusCode == http.StatusConflict || env.Code == relayproto.CodeEnrollConflict:
		return resp.StatusCode, retryAfter, &errRelayEnrollConflict{}
	case resp.StatusCode == http.StatusForbidden && (env.Code == relayproto.CodeEnrollDisabled || env.Code == "relay_enrollment_disabled"):
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollDisabled, Detail: msg}
	case resp.StatusCode == http.StatusUnauthorized:
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollUnauthorized, Detail: msg}
	case resp.StatusCode == http.StatusForbidden && env.Code == "":
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollDisabled, Detail: msg}
	case resp.StatusCode == http.StatusBadRequest:
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollInvalid, Detail: msg}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode >= 500:
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollFailed, Detail: fmt.Sprintf("%d %s %s", resp.StatusCode, env.Code, msg)}
	default:
		return resp.StatusCode, retryAfter, &SSHError{Kind: SSHErrRelayEnrollFailed, Detail: fmt.Sprintf("%d %s", resp.StatusCode, env.Code)}
	}
}
