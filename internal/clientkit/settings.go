package clientkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/version"
	"github.com/ijkzen/artemis/protocol"
)

// The Settings window's endpoints. Each method posts to its documented path
// over the connection's pinned-TLS client with its token source, and decodes
// the documented shape. A credential value travels through the write-only
// credential endpoint alone, and never comes back.

// Providers reads the redacted provider summaries: GET /api/v1/providers.
func (c *Connection) Providers(ctx context.Context) (*protocol.ProviderList, error) {
	var out protocol.ProviderList
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/providers", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProviderDocument reads one configured provider for the settings editor: its
// redacted fields with the revision a write goes against. The catalog supplies
// no document, so an unknown ID is a 404.
func (c *Connection) ProviderDocument(ctx context.Context, providerID string) (*protocol.ProviderDocument, error) {
	var out protocol.ProviderDocument
	path := "/api/v1/providers/" + url.PathEscape(providerID)
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutProviderDocument writes one provider's editor fields with the revision
// they were read under. The server enforces the base revision and refuses a
// literal credential; the credential itself travels through
// StoreProviderCredential.
func (c *Connection) PutProviderDocument(ctx context.Context, providerID string, req *protocol.ProviderWrite) (*protocol.ProviderDocument, error) {
	var out protocol.ProviderDocument
	path := "/api/v1/providers/" + url.PathEscape(providerID)
	if err := c.sendJSON(ctx, http.MethodPut, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteProviderDocument removes one provider's configuration entry and its
// stored credential, with the revision the editor read.
func (c *Connection) DeleteProviderDocument(ctx context.Context, providerID, baseRevision string) error {
	query := url.Values{"baseRevision": {baseRevision}}
	path := "/api/v1/providers/" + url.PathEscape(providerID) + "?" + query.Encode()
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// StoreProviderCredential writes one provider's credential value into the
// server's secret store through the write-only credential endpoint. The
// value is never echoed or returned by any endpoint.
func (c *Connection) StoreProviderCredential(ctx context.Context, providerID, value string) error {
	req := &protocol.CredentialWriteRequest{Value: value}
	path := "/api/v1/credentials/providers/" + url.PathEscape(providerID)
	return c.sendJSON(ctx, http.MethodPut, path, req, nil)
}

// DeleteProviderCredential removes one provider's stored credential.
func (c *Connection) DeleteProviderCredential(ctx context.Context, providerID string) error {
	path := "/api/v1/credentials/providers/" + url.PathEscape(providerID)
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// The pairing flow's wire pieces. The desktop validates an artemis://pair
// link before any network call, probes the endpoint over its pinned
// certificate, and claims the code only on the user's confirm.

// PairingPayload is the QR and deep-link document one device hands to
// another. It is the protocol's own type.
type PairingPayload = protocol.PairingPayload

// PairLinkVersion is the current version of the artemis://pair payload.
const PairLinkVersion = protocol.PairLinkVersion

// ParsePairLink parses and validates an artemis://pair link strictly,
// before any network call.
func ParsePairLink(link string) (PairingPayload, error) {
	return protocol.ParsePairLink(link)
}

// FormatPairLink renders the payload as its canonical artemis://pair URL.
func FormatPairLink(payload PairingPayload) (string, error) {
	return protocol.FormatPairLink(payload)
}

// ParseFingerprint reads a canonical sha256: fingerprint.
func ParseFingerprint(fingerprint string) ([32]byte, error) {
	return protocol.ParseFingerprint(fingerprint)
}

// MajorVersion reads a protocol version string's major.
func MajorVersion(version string) (int, bool) {
	return protocol.MajorVersion(version)
}

// PairProbe is what a pairing probe learns of the server: the identity the
// probed /meta carries.
type PairProbe struct {
	ServerVersion   string
	ProtocolVersion string
}

// PairRide builds the transport a pairing payload's probe and claim ride,
// with the base URL they build their paths on. A direct payload rides the
// pinned TLS client to the payload's endpoint; a relay payload rides the
// relay transport — the pairing code is its ticket — to the relay's https
// base, and the server's identity travels inside the pinned TLS.
func PairRide(payload PairingPayload, pin [32]byte) (http.RoundTripper, string, error) {
	if !payload.OverRelay() {
		return nil, trimEndpoint(payload.Endpoint), nil
	}
	transport, err := NewRelayTransport(RelayTransportConfig{
		URL:     payload.RelayURL,
		RelayID: payload.RelayID,
		Tickets: StaticToken(payload.Code),
		Pin:     pin,
	})
	if err != nil {
		return nil, "", err
	}
	base, err := RelayBase(payload.RelayURL)
	if err != nil {
		return nil, "", err
	}
	return transport, base, nil
}

// pairClient is the client a payload's probe and claim ride on.
func pairClient(payload PairingPayload, pin [32]byte) (*http.Client, string, error) {
	transport, base, err := PairRide(payload, pin)
	if err != nil {
		return nil, "", err
	}
	if transport == nil {
		return PinnedHTTPClient(pin), base, nil
	}
	return &http.Client{Transport: transport}, base, nil
}

// ProbePairIdentity performs the pinned GET /meta the confirmation screen
// shows, and checks the protocol major the payload requires. A relay
// payload probes through its relay; the server's answers travel inside the
// pinned TLS.
func ProbePairIdentity(payload PairingPayload) (PairProbe, error) {
	pin, err := protocol.ParseFingerprint(payload.Fingerprint)
	if err != nil {
		return PairProbe{}, fmt.Errorf("clientkit: the link's fingerprint is not canonical: %w", err)
	}
	client, base, err := pairClient(payload, pin)
	if err != nil {
		return PairProbe{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		trimEndpoint(base)+"/meta", nil)
	if err != nil {
		return PairProbe{}, fmt.Errorf("clientkit: build the pairing probe: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "artemis-desktop/"+version.Version)

	resp, err := client.Do(req)
	if err != nil {
		return PairProbe{}, fmt.Errorf("clientkit: reach the server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return PairProbe{}, fmt.Errorf("clientkit: the server answered %d", resp.StatusCode)
	}
	var meta protocol.Meta
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetaBytes)).Decode(&meta); err != nil {
		return PairProbe{}, fmt.Errorf("clientkit: decode the server's identity: %w", err)
	}
	major, ok := protocol.MajorVersion(meta.ProtocolVersion)
	if !ok || major != payload.ProtocolMajor {
		return PairProbe{}, fmt.Errorf("clientkit: the server speaks protocol %s, the link requires major %d",
			meta.ProtocolVersion, payload.ProtocolMajor)
	}
	return PairProbe{ServerVersion: meta.ServerVersion, ProtocolVersion: meta.ProtocolVersion}, nil
}

// PairClaim is what a successful pairing claim carries: the device the
// server enrolled, the token it issued, and the typed link the client
// stores. The token is carried once, to the secret store; it is never
// logged. LinkKind, LinkEndpoint, and LinkRelayID mirror the claim's typed
// server link: the server's own base URL for a direct link, the relay's
// public URL plus relay ID for a relay link. RelayTicket is the long-lived
// relay ticket, present only for a relay pairing.
type PairClaim struct {
	DeviceName   string
	DeviceID     string
	Token        string
	LinkKind     string
	LinkEndpoint string
	LinkRelayID  string
	RelayTicket  string
}

// ClaimPair posts the payload's code to the endpoint's claim route over the
// pinned TLS client, with the device's own facts: the hostname is the
// default device name — the platform's name when the host reports none, the
// way every Android host reports "localhost" — and the facts ride along as
// the device metadata the server keeps for its device list. A relay payload
// claims through its relay — the code is the ticket — and the claim's
// long-lived relay ticket comes back beside the token. The token it returns
// is carried once, to the secret store; it is never logged.
func ClaimPair(payload PairingPayload, info DeviceInfo) (PairClaim, error) {
	pin, err := protocol.ParseFingerprint(payload.Fingerprint)
	if err != nil {
		return PairClaim{}, fmt.Errorf("clientkit: the link's fingerprint is not canonical: %w", err)
	}
	client, base, err := pairClient(payload, pin)
	if err != nil {
		return PairClaim{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req := &protocol.ClaimPairingRequest{Code: payload.Code}
	if name := deviceNameOf(info); name != "" {
		req.Name = protocol.NewOptString(name)
	}
	if info != (DeviceInfo{}) {
		req.Device = protocol.NewOptDeviceMetadata(info.wire())
	}
	body, err := json.Marshal(req)
	if err != nil {
		return PairClaim{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		trimEndpoint(base)+"/api/v1/pair/claim", bytes.NewReader(body))
	if err != nil {
		return PairClaim{}, fmt.Errorf("clientkit: build the pairing claim: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "artemis-desktop/"+version.Version)

	resp, err := client.Do(request)
	if err != nil {
		return PairClaim{}, fmt.Errorf("clientkit: reach the server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return PairClaim{}, APIErrorFromResponse(resp)
	}
	var claim protocol.PairingClaim
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBodyBytes)).Decode(&claim); err != nil {
		return PairClaim{}, fmt.Errorf("clientkit: decode the pairing: %w", err)
	}
	if claim.Token == "" {
		return PairClaim{}, fmt.Errorf("clientkit: the server answered no pairing token")
	}
	return PairClaim{
		DeviceName:   claim.Device.Name,
		DeviceID:     string(claim.Device.ID),
		Token:        claim.Token,
		LinkKind:     string(claim.Link.Kind),
		LinkEndpoint: claim.Link.Endpoint.String(),
		LinkRelayID:  claim.Link.RelayId.Or(""),
		RelayTicket:  claim.RelayTicket.Or(""),
	}, nil
}

// PairedServerName is the name a client's saved server entry carries: the
// server's own name from the pair link, or the claiming device's name for a
// version 1 or 2 link that predates the server name.
func PairedServerName(payload PairingPayload, claim PairClaim) string {
	if name := strings.TrimSpace(payload.ServerName); name != "" {
		return name
	}
	return claim.DeviceName
}

// ConfigPatchValues are the global allowlist values a client may patch, in
// the client's own shape. Nil leaves a field untouched.
type ConfigPatchValues struct {
	Model            *string
	DefaultAgent     *string
	UpdateChannel    *string
	DefaultTimeoutMs *int64
	MaxTimeoutMs     *int64
}

// PatchConfigValues applies the global allowlist patch:
// PATCH /api/v1/config.
func (c *Connection) PatchConfigValues(ctx context.Context, in ConfigPatchValues) (*protocol.ConfigRevision, error) {
	patch := &protocol.ConfigPatch{}
	if in.Model != nil {
		patch.Model = protocol.NewOptString(*in.Model)
	}
	if in.DefaultAgent != nil {
		patch.DefaultAgent = protocol.NewOptString(*in.DefaultAgent)
	}
	if in.UpdateChannel != nil {
		patch.UpdateChannel = protocol.NewOptConfigPatchUpdateChannel(protocol.ConfigPatchUpdateChannel(*in.UpdateChannel))
	}
	if in.DefaultTimeoutMs != nil || in.MaxTimeoutMs != nil {
		shell := protocol.ConfigPatchShell{}
		if in.DefaultTimeoutMs != nil {
			shell.DefaultTimeoutMs = protocol.NewOptInt64(*in.DefaultTimeoutMs)
		}
		if in.MaxTimeoutMs != nil {
			shell.MaxTimeoutMs = protocol.NewOptInt64(*in.MaxTimeoutMs)
		}
		patch.Shell = protocol.NewOptConfigPatchShell(shell)
	}
	return c.PatchConfig(ctx, patch)
}

// ProviderWriteInput are the provider editor's fields, in the client's own
// shape.
type ProviderWriteInput struct {
	BaseRevision string
	Name         string
	Protocol     string
	BaseURL      string
	AuthType     string
	AuthEnv      []string
	Disabled     bool
}

// PutProviderInput writes one provider's editor fields with the revision
// they were read under: PUT /api/v1/providers/{id}.
func (c *Connection) PutProviderInput(ctx context.Context, providerID string, in ProviderWriteInput) (*protocol.ProviderDocument, error) {
	req := &protocol.ProviderWrite{
		BaseRevision: in.BaseRevision,
		Provider:     providerDetail(in),
	}
	return c.PutProviderDocument(ctx, providerID, req)
}

// CreateProviderInput creates one custom provider: POST /api/v1/providers.
func (c *Connection) CreateProviderInput(ctx context.Context, providerID string, in ProviderWriteInput) (*protocol.ProviderDocument, error) {
	req := &protocol.ProviderCreate{
		ID:           providerID,
		BaseRevision: in.BaseRevision,
		Provider:     providerDetail(in),
	}
	var out protocol.ProviderDocument
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/providers", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// providerDetail renders the client's provider fields for the wire.
func providerDetail(in ProviderWriteInput) protocol.ProviderDetail {
	return protocol.ProviderDetail{
		Name:     protocol.NewOptString(in.Name),
		Protocol: in.Protocol,
		BaseURL:  in.BaseURL,
		Auth: protocol.ProviderDetailAuth{
			Type: in.AuthType,
			Env:  in.AuthEnv,
		},
		Disabled: in.Disabled,
	}
}

// ProviderModels reads one provider's merged models for the editor:
// GET /api/v1/providers/{id}/models.
func (c *Connection) ProviderModels(ctx context.Context, providerID string) (*protocol.ProviderModelList, error) {
	var out protocol.ProviderModelList
	path := "/api/v1/providers/" + url.PathEscape(providerID) + "/models"
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProviderModelVariantInput is one reasoning level in the client's shape.
type ProviderModelVariantInput struct {
	ID                   string
	ReasoningEffort      string
	Thinking             string
	ThinkingBudgetTokens int64
}

// ProviderModelInput are the model editor's fields in the client's shape.
type ProviderModelInput struct {
	BaseRevision string
	ModelID      string
	Context      int64
	MaxOutput    int64
	Tools        bool
	Input        []string
	Reasoning    bool
	Variants     []ProviderModelVariantInput
}

// PutProviderModelInput writes one model overlay: PUT /api/v1/providers/{id}/models.
func (c *Connection) PutProviderModelInput(ctx context.Context, providerID string, in ProviderModelInput) (*protocol.ProviderModelList, error) {
	model := protocol.ProviderModelFields{
		Context:   in.Context,
		MaxOutput: in.MaxOutput,
		Tools:     in.Tools,
		Input:     append([]string(nil), in.Input...),
		Reasoning: in.Reasoning,
		Variants:  make([]protocol.ModelVariant, 0, len(in.Variants)),
	}
	for _, variant := range in.Variants {
		item := protocol.ModelVariant{ID: variant.ID}
		settings := protocol.ModelVariantSettings{}
		any := false
		if variant.ReasoningEffort != "" {
			settings.ReasoningEffort = protocol.NewOptString(variant.ReasoningEffort)
			any = true
		}
		if variant.Thinking != "" {
			settings.Thinking = protocol.NewOptModelVariantSettingsThinking(
				protocol.ModelVariantSettingsThinking(variant.Thinking))
			any = true
		}
		if variant.ThinkingBudgetTokens > 0 {
			settings.ThinkingBudgetTokens = protocol.NewOptInt64(variant.ThinkingBudgetTokens)
			any = true
		}
		if any {
			item.Settings = protocol.NewOptModelVariantSettings(settings)
		}
		model.Variants = append(model.Variants, item)
	}
	req := &protocol.ProviderModelWrite{
		BaseRevision: in.BaseRevision,
		ModelID:      in.ModelID,
		Model:        model,
	}
	var out protocol.ProviderModelList
	path := "/api/v1/providers/" + url.PathEscape(providerID) + "/models"
	if err := c.sendJSON(ctx, http.MethodPut, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteProviderModelInput removes one model overlay — a catalog model's
// reset: DELETE /api/v1/providers/{id}/models.
func (c *Connection) DeleteProviderModelInput(ctx context.Context, providerID, modelID, baseRevision string) error {
	query := url.Values{"modelID": {modelID}, "baseRevision": {baseRevision}}
	path := "/api/v1/providers/" + url.PathEscape(providerID) + "/models?" + query.Encode()
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// RemoteProviderModels reads the model list the provider serves:
// GET /api/v1/providers/{id}/models/remote.
func (c *Connection) RemoteProviderModels(ctx context.Context, providerID string) (*protocol.RemoteModelList, error) {
	var out protocol.RemoteModelList
	path := "/api/v1/providers/" + url.PathEscape(providerID) + "/models/remote"
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RecommendModel matches a model ID against the catalog:
// GET /api/v1/models/recommendation.
func (c *Connection) RecommendModel(ctx context.Context, modelID, providerID, protocolName string) (*protocol.ModelRecommendation, error) {
	query := url.Values{"modelID": {modelID}}
	if providerID != "" {
		query.Set("providerID", providerID)
	}
	if protocolName != "" {
		query.Set("protocol", protocolName)
	}
	var out protocol.ModelRecommendation
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/models/recommendation?"+query.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Devices reads the server's paired devices: GET /api/v1/devices.
func (c *Connection) Devices(ctx context.Context) (*protocol.DeviceList, error) {
	var out protocol.DeviceList
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/devices", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RevokeDevice revokes one paired device: DELETE /api/v1/devices/{id}.
func (c *Connection) RevokeDevice(ctx context.Context, device string) error {
	path := "/api/v1/devices/" + url.PathEscape(device)
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// RenameDevice sets one paired device's display name:
// PATCH /api/v1/devices/{id}.
func (c *Connection) RenameDevice(ctx context.Context, device, name string) (*protocol.Device, error) {
	return c.updateDevice(ctx, device, &protocol.UpdateDeviceRequest{
		Name: protocol.NewOptString(name),
	})
}

// ReportDevice refreshes one device's self-reported facts:
// PATCH /api/v1/devices/{id}. A device reports its own; the server refuses
// anyone else's with device_metadata_forbidden.
func (c *Connection) ReportDevice(ctx context.Context, device string, info DeviceInfo) (*protocol.Device, error) {
	return c.updateDevice(ctx, device, &protocol.UpdateDeviceRequest{
		Device: protocol.NewOptDeviceMetadata(info.wire()),
	})
}

// updateDevice is the device update route both callers share.
func (c *Connection) updateDevice(ctx context.Context, device string, req *protocol.UpdateDeviceRequest) (*protocol.Device, error) {
	var out protocol.Device
	path := "/api/v1/devices/" + url.PathEscape(device)
	if err := c.sendJSON(ctx, http.MethodPatch, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Pair mints one single-use pairing code with the server identity and the
// ready-made artemis://pair payload: POST /api/v1/pair. The server's
// configured pair_link picks the flavor.
func (c *Connection) Pair(ctx context.Context) (*protocol.PairingGrant, error) {
	var out protocol.PairingGrant
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/pair", emptyBody(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PairWithKind mints one single-use pairing code of an explicit flavor:
// POST /api/v1/pair. A direct flavor forces the direct payload even on a
// relay-configured server; a relay flavor requires the server's relay
// stanza. An empty kind keeps the server's configured default.
func (c *Connection) PairWithKind(ctx context.Context, kind string) (*protocol.PairingGrant, error) {
	req := &protocol.CreatePairingRequest{}
	if kind != "" {
		req.Link = protocol.NewOptCreatePairingRequestLink(protocol.CreatePairingRequestLink(kind))
	}
	var out protocol.PairingGrant
	if err := c.sendJSON(ctx, http.MethodPost, "/api/v1/pair", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// emptyBody is the pointer a POST with no fields sends, so the wire type's
// pointer-receiver marshaling emits an empty object.
func emptyBody() *struct{} { return &struct{}{} }

// SavedRules reads one workspace's durable always rules:
// GET /api/v1/permissions/saved?workspaceID=…
func (c *Connection) SavedRules(ctx context.Context, workspace string) (*protocol.SavedRuleList, error) {
	query := url.Values{"workspaceID": {workspace}}
	var out protocol.SavedRuleList
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/permissions/saved?"+query.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSavedRule revokes one saved rule — deleting it is how it is revoked:
// DELETE /api/v1/permissions/saved/{id}.
func (c *Connection) DeleteSavedRule(ctx context.Context, rule, workspace string) error {
	query := url.Values{"workspaceID": {workspace}}
	path := "/api/v1/permissions/saved/" + url.PathEscape(rule) + "?" + query.Encode()
	return c.sendJSON(ctx, http.MethodDelete, path, nil, nil)
}

// Config reads the redacted resolved configuration: GET /api/v1/config.
func (c *Connection) Config(ctx context.Context) (*protocol.ConfigRevision, error) {
	var out protocol.ConfigRevision
	if err := c.sendJSON(ctx, http.MethodGet, "/api/v1/config", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PatchConfig applies the global allowlist patch: PATCH /api/v1/config.
func (c *Connection) PatchConfig(ctx context.Context, req *protocol.ConfigPatch) (*protocol.ConfigRevision, error) {
	var out protocol.ConfigRevision
	if err := c.sendJSON(ctx, http.MethodPatch, "/api/v1/config", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPServers reads one workspace's MCP servers: GET /api/v1/workspaces/{id}/mcp.
func (c *Connection) MCPServers(ctx context.Context, workspace string) (*protocol.MCPServerList, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/mcp"
	var out protocol.MCPServerList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EnableMCPServer connects or re-enables a server: POST …/mcp/{server}/connect.
// targetHash is only echoed for a legacy needs_approval status.
func (c *Connection) EnableMCPServer(ctx context.Context, workspace string, server, targetHash string) error {
	req := &protocol.MCPConnectRequest{TargetHash: protocol.NewOptString(targetHash)}
	path := mcpServerPath(workspace, server) + "/connect"
	return c.sendJSON(ctx, http.MethodPost, path, req, nil)
}

// DisableMCPServer disconnects a connected server: POST …/mcp/{server}/disconnect.
func (c *Connection) DisableMCPServer(ctx context.Context, workspace string, server string) error {
	path := mcpServerPath(workspace, server) + "/disconnect"
	return c.sendJSON(ctx, http.MethodPost, path, emptyBody(), nil)
}

// DeleteMCPServer removes a global server declaration: DELETE …/mcp/{server}.
func (c *Connection) DeleteMCPServer(ctx context.Context, workspace string, server string) error {
	return c.sendJSON(ctx, http.MethodDelete, mcpServerPath(workspace, server), nil, nil)
}

// ListMCPResources reads a ready server's resources and templates: GET
// …/mcp/{server}/resources. The server caps the listing at 200 entries.
func (c *Connection) ListMCPResources(ctx context.Context, workspace, server string) (*protocol.MCPResourceList, error) {
	var out protocol.MCPResourceList
	path := mcpServerPath(workspace, server) + "/resources"
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReadMCPResource reads one resource the listing named: POST
// …/mcp/{server}/resources/read. Text up to the cap comes inline; larger or
// binary content arrives as a stored attachment ID.
func (c *Connection) ReadMCPResource(ctx context.Context, workspace, server, uri string) (*protocol.MCPResourceContents, error) {
	req := &protocol.MCPReadResourceRequest{URI: uri}
	var out protocol.MCPResourceContents
	path := mcpServerPath(workspace, server) + "/resources/read"
	if err := c.sendJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MCPServerInput is one global MCP server declaration, in the client's own
// shape.
type MCPServerInput struct {
	Name    string
	Kind    string
	Command []string
	URL     string
	// TimeoutMs bounds the server's calls; zero leaves the field unset.
	TimeoutMs int64
	// Env and Headers write the declaration's environment and static header
	// objects; a nil map leaves the field unset.
	Env     map[string]string
	Headers map[string]string
	// ProtocolVersion carries the form's protocol choice: empty negotiates,
	// "legacy" speaks the pre-v2 era, "2026-07-28" pins it. An empty value
	// leaves the field unset.
	ProtocolVersion string
	// Isolation writes the workspace process-sharing choice; an empty value
	// leaves the field unset.
	Isolation string
	// Replace overwrites an existing declaration of the same name instead of
	// conflicting, which is how the edit form saves.
	Replace bool
	// Disabled writes the durable off switch; otherwise the field stays unset
	// and the server starts enabled.
	Disabled bool
}

// CreateMCPServer writes one global server declaration:
// POST /api/v1/workspaces/{id}/mcp.
func (c *Connection) CreateMCPServer(ctx context.Context, workspace string, in MCPServerInput) error {
	req := &protocol.MCPServerWriteRequest{Name: in.Name}
	switch in.Kind {
	case "http":
		req.Type = protocol.MCPServerWriteRequestTypeHTTP
		req.URL = protocol.NewOptString(in.URL)
	default:
		req.Type = protocol.MCPServerWriteRequestTypeStdio
		req.Command = in.Command
	}
	if in.TimeoutMs > 0 {
		req.TimeoutMs = protocol.NewOptInt64(in.TimeoutMs)
	}
	if len(in.Env) > 0 {
		req.Env = protocol.NewOptMCPServerWriteRequestEnv(protocol.MCPServerWriteRequestEnv(in.Env))
	}
	if len(in.Headers) > 0 {
		req.Headers = protocol.NewOptMCPServerWriteRequestHeaders(protocol.MCPServerWriteRequestHeaders(in.Headers))
	}
	if in.Disabled {
		req.Enabled = protocol.NewOptBool(false)
	}
	if in.ProtocolVersion != "" {
		req.ProtocolVersion = protocol.NewOptMCPServerWriteRequestProtocolVersion(
			protocol.MCPServerWriteRequestProtocolVersion(in.ProtocolVersion))
	}
	if in.Isolation != "" {
		req.Isolation = protocol.NewOptMCPServerWriteRequestIsolation(
			protocol.MCPServerWriteRequestIsolation(in.Isolation))
	}
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/mcp"
	if in.Replace {
		path += "?replace=true"
	}
	return c.sendJSON(ctx, http.MethodPost, path, req, nil)
}

// mcpServerPath is one workspace MCP server's base path.
func mcpServerPath(workspace, server string) string {
	return "/api/v1/workspaces/" + url.PathEscape(workspace) +
		"/mcp/" + url.PathEscape(server)
}

// AgentDefinitions reads one workspace's resolved agent profiles — the
// built-ins, the definition files, and the inline configuration agents
// merged by ID: GET /api/v1/workspaces/{id}/agents.
func (c *Connection) AgentDefinitions(ctx context.Context, workspace string) (*protocol.AgentDefinitionList, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/agents"
	var out protocol.AgentDefinitionList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AgentInput is one user agent definition, in the client's own shape. An
// empty Model inherits the session's choice, an empty Mode is the all mode,
// and a nil Tools is every tool.
type AgentInput struct {
	Name         string
	Description  string
	Model        string
	Mode         string
	ThoughtLevel string
	Tools        []string
	Prompt       string
}

// agentInput converts the client's shape onto the wire request. A nil Tools
// stays nil: the wire's absent tools is the every-tool allowlist, an empty
// one is none.
func agentInput(in AgentInput) *protocol.AgentDefinitionWriteRequest {
	req := &protocol.AgentDefinitionWriteRequest{
		Name:        in.Name,
		Description: in.Description,
		Prompt:      in.Prompt,
	}
	if in.Model != "" {
		req.Model = protocol.NewOptString(in.Model)
	}
	if in.ThoughtLevel != "" {
		req.ThoughtLevel = protocol.NewOptString(in.ThoughtLevel)
	}
	switch in.Mode {
	case "primary":
		req.Mode = protocol.NewOptAgentDefinitionWriteRequestMode(protocol.AgentDefinitionWriteRequestModePrimary)
	case "subagent":
		req.Mode = protocol.NewOptAgentDefinitionWriteRequestMode(protocol.AgentDefinitionWriteRequestModeSubagent)
	}
	if in.Tools != nil {
		req.Tools = in.Tools
	}
	return req
}

// CreateAgentDefinition writes a new user agent definition file:
// POST /api/v1/workspaces/{id}/agents.
func (c *Connection) CreateAgentDefinition(ctx context.Context, workspace string, in AgentInput) (*protocol.AgentDefinition, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/agents"
	var out protocol.AgentDefinition
	if err := c.sendJSON(ctx, http.MethodPost, path, agentInput(in), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// agentDefinitionPath is one workspace agent's base path.
func agentDefinitionPath(workspace, agent string) string {
	return "/api/v1/workspaces/" + url.PathEscape(workspace) +
		"/agents/" + url.PathEscape(agent)
}

// UpdateAgentDefinition rewrites a user agent definition file, renaming it
// when the name changed: PUT /api/v1/workspaces/{id}/agents/{agent}.
func (c *Connection) UpdateAgentDefinition(ctx context.Context, workspace, agent string, in AgentInput) (*protocol.AgentDefinition, error) {
	var out protocol.AgentDefinition
	if err := c.sendJSON(ctx, http.MethodPut, agentDefinitionPath(workspace, agent), agentInput(in), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetAgentEnabled enables or disables a user agent by splicing the global
// configuration's disabled list: PATCH /api/v1/workspaces/{id}/agents/{agent}.
func (c *Connection) SetAgentEnabled(ctx context.Context, workspace, agent string, enabled bool) (*protocol.AgentDefinition, error) {
	req := &protocol.AgentDefinitionPatch{Enabled: protocol.NewOptBool(enabled)}
	var out protocol.AgentDefinition
	if err := c.sendJSON(ctx, http.MethodPatch, agentDefinitionPath(workspace, agent), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetAgentOverride writes a built-in or inline configuration profile's model
// and thought-level override; an empty value follows the default.
func (c *Connection) SetAgentOverride(ctx context.Context, workspace, agent, model, thoughtLevel string) (*protocol.AgentDefinition, error) {
	req := &protocol.AgentDefinitionPatch{
		Model:        protocol.NewOptString(model),
		ThoughtLevel: protocol.NewOptString(thoughtLevel),
	}
	var out protocol.AgentDefinition
	if err := c.sendJSON(ctx, http.MethodPatch, agentDefinitionPath(workspace, agent), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAgentDefinition removes a user agent definition file:
// DELETE /api/v1/workspaces/{id}/agents/{agent}.
func (c *Connection) DeleteAgentDefinition(ctx context.Context, workspace, agent string) error {
	return c.sendJSON(ctx, http.MethodDelete, agentDefinitionPath(workspace, agent), nil, nil)
}

// CommandDefinitions reads one workspace's command definitions for the
// settings page — the built-ins excluded, the disabled file definitions
// included so the page can re-enable them:
// GET /api/v1/workspaces/{id}/command-definitions.
func (c *Connection) CommandDefinitions(ctx context.Context, workspace string) (*protocol.CommandDefinitionList, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/command-definitions"
	var out protocol.CommandDefinitionList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SkillDefinitions reads one workspace's skill catalog for the settings
// page — the resolved skills, the disabled entries, and the findings:
// GET /api/v1/workspaces/{id}/skill-definitions.
func (c *Connection) SkillDefinitions(ctx context.Context, workspace string) (*protocol.SkillDefinitionList, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/skill-definitions"
	var out protocol.SkillDefinitionList
	if err := c.sendJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CommandInput is one user command definition, in the client's own shape. An
// empty Description or ArgumentHint stays off the wire, and the Scope picks
// where the file lands: the global commands directory or the workspace's
// .artemis/commands.
type CommandInput struct {
	Name         string
	Description  string
	ArgumentHint string
	Prompt       string
	Scope        string
}

// commandInput converts the client's shape onto the wire request.
func commandInput(in CommandInput) *protocol.CommandDefinitionWriteRequest {
	req := &protocol.CommandDefinitionWriteRequest{
		Name:   in.Name,
		Prompt: in.Prompt,
	}
	if in.Description != "" {
		req.Description = protocol.NewOptString(in.Description)
	}
	if in.ArgumentHint != "" {
		req.ArgumentHint = protocol.NewOptString(in.ArgumentHint)
	}
	if in.Scope == "project" {
		req.Scope = protocol.CommandDefinitionWriteRequestScopeProject
	} else {
		req.Scope = protocol.CommandDefinitionWriteRequestScopeGlobal
	}
	return req
}

// CreateCommandDefinition writes a new command definition file:
// POST /api/v1/workspaces/{id}/command-definitions.
func (c *Connection) CreateCommandDefinition(ctx context.Context, workspace string, in CommandInput) (*protocol.CommandDefinition, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/command-definitions"
	var out protocol.CommandDefinition
	if err := c.sendJSON(ctx, http.MethodPost, path, commandInput(in), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SkillInput is one user skill definition, in the client's own shape.
type SkillInput struct {
	Name        string
	Description string
	Body        string
}

// CreateSkillDefinition writes a new user skill, <name>/SKILL.md under the
// server's skills directory: POST /api/v1/workspaces/{id}/skill-definitions.
func (c *Connection) CreateSkillDefinition(ctx context.Context, workspace string, in SkillInput) (*protocol.SkillDefinition, error) {
	path := "/api/v1/workspaces/" + url.PathEscape(workspace) + "/skill-definitions"
	req := &protocol.SkillDefinitionWriteRequest{Name: in.Name, Description: in.Description, Body: in.Body}
	var out protocol.SkillDefinition
	if err := c.sendJSON(ctx, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// commandDefinitionPath is one workspace command's base path.
func commandDefinitionPath(workspace, command string) string {
	return "/api/v1/workspaces/" + url.PathEscape(workspace) +
		"/command-definitions/" + url.PathEscape(command)
}

// UpdateCommandDefinition rewrites a command's Markdown definition file:
// PUT /api/v1/workspaces/{id}/command-definitions/{command}.
func (c *Connection) UpdateCommandDefinition(ctx context.Context, workspace, command string, in CommandInput) (*protocol.CommandDefinition, error) {
	var out protocol.CommandDefinition
	if err := c.sendJSON(ctx, http.MethodPut, commandDefinitionPath(workspace, command), commandInput(in), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// skillDefinitionPath is one workspace skill's base path.
func skillDefinitionPath(workspace, skill string) string {
	return "/api/v1/workspaces/" + url.PathEscape(workspace) +
		"/skill-definitions/" + url.PathEscape(skill)
}

// SetSkillEnabled enables or disables a workspace skill by splicing the
// global configuration's disabled list:
// PATCH /api/v1/workspaces/{id}/skill-definitions/{skill}.
func (c *Connection) SetSkillEnabled(ctx context.Context, workspace, skill string, enabled bool) (*protocol.SkillDefinition, error) {
	req := &protocol.SkillDefinitionPatch{Enabled: enabled}
	var out protocol.SkillDefinition
	if err := c.sendJSON(ctx, http.MethodPatch, skillDefinitionPath(workspace, skill), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetCommandEnabled enables or disables a command by splicing the global
// configuration's disabled list:
// PATCH /api/v1/workspaces/{id}/command-definitions/{command}.
func (c *Connection) SetCommandEnabled(ctx context.Context, workspace, command string, enabled bool) (*protocol.CommandDefinition, error) {
	req := &protocol.CommandDefinitionPatch{Enabled: enabled}
	var out protocol.CommandDefinition
	if err := c.sendJSON(ctx, http.MethodPatch, commandDefinitionPath(workspace, command), req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteCommandDefinition removes a command definition file:
// DELETE /api/v1/workspaces/{id}/command-definitions/{command}.
func (c *Connection) DeleteCommandDefinition(ctx context.Context, workspace, command string) error {
	return c.sendJSON(ctx, http.MethodDelete, commandDefinitionPath(workspace, command), nil, nil)
}

// DeleteSkillDefinition removes a workspace skill's definition file:
// DELETE /api/v1/workspaces/{id}/skill-definitions/{skill}.
func (c *Connection) DeleteSkillDefinition(ctx context.Context, workspace, skill string) error {
	return c.sendJSON(ctx, http.MethodDelete, skillDefinitionPath(workspace, skill), nil, nil)
}

// TrimEndpoint normalizes an endpoint the way every caller does: the
// trailing slashes and the surrounding space go.
func TrimEndpoint(endpoint string) string {
	return trimEndpoint(endpoint)
}

// IsPinMismatch reports whether err is the pinned client's certificate
// refusal: the server's certificate did not match the pin.
func IsPinMismatch(err error) bool {
	var mismatch *PinMismatchError
	return errors.As(err, &mismatch)
}

// RelayStanzaInfo is the non-secret view of the server's configured relay
// stanza, decoded from the redacted global configuration values. The token
// never appears here; it is write-only on the server.
type RelayStanzaInfo struct {
	Configured bool
	URL        string
	RelayID    string
	Name       string
	// PairLink is auto, relay, or direct; defaults to auto when unset.
	PairLink string
}

// GetRelayConfig reads the server's current relay stanza from the redacted
// global configuration (`GET /api/v1/config`, values.relay). A server with
// no stanza answers Configured=false and PairLink="auto", never an error.
func (c *Connection) GetRelayConfig(ctx context.Context) (*RelayStanzaInfo, error) {
	rev, err := c.Config(ctx)
	if err != nil {
		return nil, err
	}
	info := &RelayStanzaInfo{PairLink: "auto"}
	raw, ok := rev.Values["relay"]
	if !ok || len(raw) == 0 {
		return info, nil
	}
	var fields struct {
		URL      string `json:"url"`
		RelayID  string `json:"relayId"`
		Name     string `json:"name"`
		PairLink string `json:"pairLink"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("clientkit: decode relay config values: %w", err)
	}
	info.URL = strings.TrimSpace(fields.URL)
	info.RelayID = strings.TrimSpace(fields.RelayID)
	info.Name = fields.Name
	if fields.PairLink != "" {
		info.PairLink = fields.PairLink
	}
	info.Configured = info.URL != "" && info.RelayID != ""
	return info, nil
}

// RelayUpdateInput is one relay stanza the client writes back to the
// server: the relay's public URL, the relay ID naming the server at it,
// and optionally a new relay token. The token is a credential — write-only,
// never echoed. An empty Token keeps the server's currently configured
// token; an input whose URL, RelayID, and Token are all empty clears the
// stanza (prefer ClearRelayConfig for that).
type RelayUpdateInput struct {
	URL     string
	RelayID string
	Token   string
	Name    string
	// PairLink is auto, relay, or direct; empty keeps auto.
	PairLink string
}

// SetRelayConfig writes the server's relay stanza and swaps its relay leg:
// PATCH /api/v1/relay. The answer carries the capabilities the server now
// advertises, so the caller can refresh what it gates on the capability.
func (c *Connection) SetRelayConfig(ctx context.Context, in RelayUpdateInput) (*protocol.RelayConfigStatus, error) {
	req := &protocol.RelayConfigUpdate{}
	if in.URL != "" {
		req.URL = protocol.NewOptString(in.URL)
	}
	if in.RelayID != "" {
		req.RelayId = protocol.NewOptString(in.RelayID)
	}
	if in.Token != "" {
		req.Token = protocol.NewOptString(in.Token)
	}
	if in.Name != "" {
		req.Name = protocol.NewOptString(in.Name)
	}
	if in.PairLink != "" {
		req.PairLink = protocol.NewOptRelayConfigUpdatePairLink(protocol.RelayConfigUpdatePairLink(in.PairLink))
	}
	return c.patchRelay(ctx, req)
}

// ClearRelayConfig removes the server's relay stanza, stops its relay leg,
// and restores direct pairing: PATCH /api/v1/relay with an empty object.
func (c *Connection) ClearRelayConfig(ctx context.Context) (*protocol.RelayConfigStatus, error) {
	return c.patchRelay(ctx, &protocol.RelayConfigUpdate{})
}

func (c *Connection) patchRelay(ctx context.Context, req *protocol.RelayConfigUpdate) (*protocol.RelayConfigStatus, error) {
	var out protocol.RelayConfigStatus
	if err := c.sendJSON(ctx, http.MethodPatch, "/api/v1/relay", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAttachment removes one unreferenced stored attachment: DELETE
// /api/v1/attachments/{id}. A still-referenced attachment is a 409
// attachment_referenced.
func (c *Connection) DeleteAttachment(ctx context.Context, id string) error {
	return c.sendJSON(ctx, http.MethodDelete, "/api/v1/attachments/"+url.PathEscape(id), nil, nil)
}

// UpdateSavedRule replaces a saved rule's resource: PATCH
// /api/v1/permissions/saved/{id}. The workspace, action, and allow effect
// are immutable.
func (c *Connection) UpdateSavedRule(ctx context.Context, rule, workspace, resource string) (*protocol.SavedRule, error) {
	req := &protocol.UpdateSavedRuleRequest{Resource: resource}
	query := url.Values{"workspaceID": {workspace}}
	path := "/api/v1/permissions/saved/" + url.PathEscape(rule) + "?" + query.Encode()
	var out protocol.SavedRule
	if err := c.sendJSON(ctx, http.MethodPatch, path, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
