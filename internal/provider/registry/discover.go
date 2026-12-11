package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/provider"
	"github.com/ijkzen/artemis/internal/provider/wire"
	"github.com/ijkzen/artemis/internal/provider/wire/anthropicmessages"
)

// The model editor's remote model discovery. The server asks the provider for
// its own model list through the same endpoint, credential, redirect, and TLS
// rules an inference request uses. The credential never leaves the process and
// the upstream body is never echoed to the client.

// ErrProviderNotReady reports a discovery request for a provider without a
// usable endpoint or credential.
var ErrProviderNotReady = errors.New("registry: provider is not ready for discovery")

// ErrRemoteModels reports a failed discovery request or an unreadable answer.
var ErrRemoteModels = errors.New("registry: provider model list failed")

// RemoteModel is one model ID a provider serves.
type RemoteModel struct {
	ID   string
	Name string
}

// maxRemoteModelsBytes bounds the provider's model list answer.
const maxRemoteModelsBytes = 1 << 20

// RemoteModels reads the model list the provider serves.
func (r *Registry) RemoteModels(ctx context.Context, providerID string) ([]RemoteModel, error) {
	if providerID == "" {
		return nil, ErrProviderNotReady
	}
	resolved, err := r.resolve(ctx, "")
	if err != nil {
		return nil, ErrProviderNotReady
	}
	configured, found := resolved.Settings.Providers[providerID]
	if !found {
		defaults, ok := r.catalogProvider(providerID)
		if !ok {
			return nil, ErrProviderNotReady
		}
		auth := config.Auth{Env: append([]string(nil), defaults.Env...)}
		if defaults.NoAuth {
			auth.Type = config.AuthNone
		}
		configured = config.Provider{
			ID:       defaults.ID,
			Name:     defaults.Name,
			Protocol: defaults.Protocol,
			BaseURL:  defaults.BaseURL,
			Auth:     auth,
		}
	}
	if configured.Disabled {
		return nil, ErrProviderNotReady
	}
	protocol := canonicalProtocol(configured.Protocol)
	if protocol == "" || configured.BaseURL == "" || !validBaseURL(configured.BaseURL) {
		return nil, ErrProviderNotReady
	}
	auth := r.resolveAuth(ctx, configured)
	if !auth.noAuth && !auth.configured {
		return nil, ErrProviderNotReady
	}

	headers := cloneStrings(configured.Headers)
	wireConfig := wire.Config{
		ProviderID: configured.ID,
		Protocol:   protocol,
		BaseURL:    configured.BaseURL,
		Headers:    headers,
		Auth:       auth.value,
		TLS:        tlsConfig(configured.TLS),
		Proxy:      configured.Proxy,
	}
	switch protocol {
	case provider.ProtocolAnthropicMessages:
		wireConfig.AuthHeader = "x-api-key"
		wireConfig.AuthPrefix = ""
		if _, ok := wireConfig.Headers["anthropic-version"]; !ok {
			if wireConfig.Headers == nil {
				wireConfig.Headers = map[string]string{}
			}
			wireConfig.Headers["anthropic-version"] = anthropicmessages.AnthropicVersion
		}
	default:
		wireConfig.AuthHeader = "Authorization"
		wireConfig.AuthPrefix = "Bearer "
	}
	client, err := wire.New(wireConfig)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProviderNotReady, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := client.Get(ctx, "/models")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRemoteModels, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRemoteModelsBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRemoteModels, err)
	}
	models, err := decodeRemoteModels(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrRemoteModels, err)
	}
	return models, nil
}

// decodeRemoteModels reads the OpenAI-compatible data array and the common
// models array shape.
func decodeRemoteModels(raw []byte) ([]RemoteModel, error) {
	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
			Name        string `json:"name"`
		} `json:"data"`
		Models []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	seen := map[string]RemoteModel{}
	for _, entry := range payload.Data {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			continue
		}
		name := strings.TrimSpace(entry.DisplayName)
		if name == "" {
			name = strings.TrimSpace(entry.Name)
		}
		seen[id] = RemoteModel{ID: id, Name: name}
	}
	for _, entry := range payload.Models {
		id := strings.TrimSpace(entry.ID)
		if id == "" {
			id = strings.TrimSpace(entry.Name)
		}
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = RemoteModel{ID: id, Name: strings.TrimSpace(entry.Name)}
	}
	models := make([]RemoteModel, 0, len(seen))
	for _, model := range seen {
		models = append(models, model)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}
