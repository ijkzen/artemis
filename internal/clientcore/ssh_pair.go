package clientcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/clientkit"
	"github.com/ijkzen/artemis/protocol"
)

func (t *SSHTask) loopbackJSON(ctx context.Context, hc *http.Client, base, method, path, bearer string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return clientkit.APIErrorFromResponse(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(out)
}

func (t *SSHTask) mintPairing(ctx context.Context, hc *http.Client, base, localToken, kind string) (*protocol.PairingGrant, error) {
	req := &protocol.CreatePairingRequest{}
	if kind != "" {
		req.Link = protocol.NewOptCreatePairingRequestLink(protocol.CreatePairingRequestLink(kind))
	}
	var out protocol.PairingGrant
	if err := t.loopbackJSON(ctx, hc, base, http.MethodPost, "/api/v1/pair", localToken, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (t *SSHTask) patchLoopbackRelay(ctx context.Context, hc *http.Client, base, localToken string, in map[string]any) ([]string, error) {
	var out struct {
		Configured   bool     `json:"configured"`
		URL          string   `json:"url"`
		RelayID      string   `json:"relayId"`
		Capabilities []string `json:"capabilities"`
	}
	if err := t.loopbackJSON(ctx, hc, base, http.MethodPatch, "/api/v1/relay", localToken, in, &out); err != nil {
		return nil, err
	}
	if !out.Configured {
		return nil, &SSHError{Kind: SSHErrRelayConfigFailed, Detail: "not_configured"}
	}
	return out.Capabilities, nil
}

func (t *SSHTask) existingRelayURL(ctx context.Context, hc *http.Client, base, localToken string) string {
	var raw struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if err := t.loopbackJSON(ctx, hc, base, http.MethodGet, "/api/v1/config", localToken, nil, &raw); err != nil {
		return ""
	}
	relayRaw, ok := raw.Values["relay"]
	if !ok || len(relayRaw) == 0 {
		return ""
	}
	var relay struct {
		URL     string `json:"url"`
		RelayID string `json:"relayId"`
	}
	if err := json.Unmarshal(relayRaw, &relay); err != nil {
		return ""
	}
	return strings.TrimSpace(relay.URL)
}

// probePairContext runs the pinned /meta probe for direct or relay payloads
// with a context the caller controls (unlike fixed-background helper APIs).
func (t *SSHTask) probePairContext(ctx context.Context, payload clientkit.PairingPayload) (*protocol.Meta, error) {
	pin, err := protocol.ParseFingerprint(payload.Fingerprint)
	if err != nil {
		return nil, err
	}
	transport, base, err := clientkit.PairRide(payload, pin)
	if err != nil {
		return nil, err
	}
	var client *http.Client
	if transport == nil {
		client = clientkit.PinnedHTTPClient(pin)
	} else {
		client = &http.Client{Transport: transport}
	}
	defer func() {
		if closer, ok := client.Transport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
		if closer, ok := transport.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}()
	ctxReq, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxReq, http.MethodGet, strings.TrimRight(base, "/")+"/meta", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &SSHError{Kind: SSHErrPairFailed, Detail: "meta status"}
	}
	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&meta); err != nil {
		return nil, err
	}
	actualPin, err := protocol.ParseFingerprint(meta.Fingerprint)
	if err != nil || actualPin != pin || meta.Fingerprint != payload.Fingerprint {
		return nil, &clientkit.PinMismatchError{Expected: payload.Fingerprint, Actual: meta.Fingerprint}
	}
	major, ok := protocol.MajorVersion(meta.ProtocolVersion)
	if !ok || major != payload.ProtocolMajor {
		return nil, &SSHError{Kind: SSHErrProtocolIncompatible}
	}
	return &meta, nil
}

type sshClaimResult struct {
	DeviceName  string
	DeviceID    string
	Token       string
	RelayTicket string
}

func (t *SSHTask) claimPairContext(ctx context.Context, payload clientkit.PairingPayload) (*sshClaimResult, error) {
	pin, err := protocol.ParseFingerprint(payload.Fingerprint)
	if err != nil {
		return nil, err
	}
	transport, base, err := clientkit.PairRide(payload, pin)
	if err != nil {
		return nil, err
	}
	var client *http.Client
	if transport == nil {
		client = clientkit.PinnedHTTPClient(pin)
	} else {
		client = &http.Client{Transport: transport}
	}
	defer func() {
		if closer, ok := client.Transport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
		if closer, ok := transport.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}()

	info := clientkit.LocalDeviceInfo(t.opts.ClientKind)
	name := strings.TrimSpace(info.Hostname)
	if strings.EqualFold(name, "localhost") {
		name = ""
	}
	reqBody := &protocol.ClaimPairingRequest{Code: payload.Code}
	if name != "" {
		reqBody.Name = protocol.NewOptString(name)
	}
	meta := protocol.DeviceMetadata{
		Os:         protocol.NewOptString(info.Os),
		OsVersion:  protocol.NewOptString(info.OsVersion),
		Arch:       protocol.NewOptString(info.Arch),
		Hostname:   protocol.NewOptString(info.Hostname),
		AppVersion: protocol.NewOptString(info.AppVersion),
	}
	if info.ClientKind != "" {
		meta.ClientKind = protocol.NewOptDeviceMetadataClientKind(protocol.DeviceMetadataClientKind(info.ClientKind))
	}
	reqBody.Device = protocol.NewOptDeviceMetadata(meta)
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	ctxReq, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctxReq, http.MethodPost,
		strings.TrimRight(base, "/")+"/api/v1/pair/claim", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, clientkit.APIErrorFromResponse(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	var claim protocol.PairingClaim
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&claim); err != nil {
		return nil, err
	}
	if claim.Token == "" {
		return nil, errors.New("server returned no device token")
	}
	out := &sshClaimResult{
		DeviceName:  claim.Device.Name,
		DeviceID:    string(claim.Device.ID),
		Token:       claim.Token,
		RelayTicket: claim.RelayTicket.Or(""),
	}
	if payload.OverRelay() && out.RelayTicket == "" {
		return nil, errors.New("server returned no relay ticket")
	}
	return out, nil
}
