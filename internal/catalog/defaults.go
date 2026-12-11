package catalog

import (
	"context"
	"sort"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
)

// ProviderDefaults is the catalog's description of a provider that has no
// configuration entry: the protocol and endpoint it speaks, and the
// environment names its credential may come from.
type ProviderDefaults struct {
	ID       string
	Name     string
	Protocol string
	BaseURL  string
	Env      []string
	// NoAuth reports a built-in local runtime, which accepts no credential.
	NoAuth bool
}

// ProviderDefaults returns the catalog metadata for one provider. A local
// runtime with a discovered inventory counts even when models.dev does not
// list it.
func (s *Service) ProviderDefaults(providerID string) (ProviderDefaults, bool) {
	for _, entry := range s.discovery.Inventory() {
		if entry.ProviderID != providerID || len(entry.Models) == 0 {
			continue
		}
		return ProviderDefaults{
			ID:       entry.ProviderID,
			Name:     entry.Name,
			Protocol: string(provider.ProtocolOpenAIChat),
			BaseURL:  openAIBaseURL(entry.BaseURL),
			NoAuth:   true,
		}, true
	}
	if entry, ok := s.store.current().Providers[providerID]; ok {
		defaults := ProviderDefaults{
			ID:       entry.ID,
			Name:     entry.Name,
			Protocol: string(entry.Protocol),
			BaseURL:  entry.BaseURL,
			Env:      append([]string(nil), entry.Env...),
		}
		return defaults, true
	}
	return ProviderDefaults{}, false
}

// ProviderEnv returns a catalog provider's environment credential names. It
// is wired into the registry's credential precedence without a catalog
// dependency there.
func (s *Service) ProviderEnv(providerID string) []string {
	entry, ok := s.store.current().Providers[providerID]
	if !ok {
		return nil
	}
	return append([]string(nil), entry.Env...)
}

// AllProviderDefaults returns every provider the catalog can describe,
// including providers without a configured credential. The settings search
// uses it to offer the catalog; resolution still decides availability from the
// credential and endpoint.
func (s *Service) AllProviderDefaults() []ProviderDefaults {
	out := []ProviderDefaults{}
	seen := map[string]bool{}
	for _, entry := range s.store.current().Providers {
		seen[entry.ID] = true
		out = append(out, ProviderDefaults{
			ID: entry.ID, Name: entry.Name, Protocol: string(entry.Protocol),
			BaseURL: entry.BaseURL, Env: append([]string(nil), entry.Env...),
		})
	}
	for _, entry := range s.discovery.Inventory() {
		if len(entry.Models) == 0 || seen[entry.ProviderID] {
			continue
		}
		seen[entry.ProviderID] = true
		out = append(out, ProviderDefaults{
			ID: entry.ProviderID, Name: entry.Name,
			Protocol: string(provider.ProtocolOpenAIChat), BaseURL: openAIBaseURL(entry.BaseURL),
			NoAuth: true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// CatalogProviders returns the providers that are usable without a
// configuration entry: a catalog provider whose environment credential is
// set or whose credential is stored, or a locally discovered runtime with an
// inventory.
func (s *Service) CatalogProviders() []ProviderDefaults {
	out := []ProviderDefaults{}
	stored := s.storedProviders()
	for _, entry := range s.store.current().Providers {
		available := stored[entry.ID]
		for _, name := range entry.Env {
			if s.opts.Getenv(name) != "" {
				available = true
				break
			}
		}
		if !available {
			continue
		}
		out = append(out, ProviderDefaults{
			ID: entry.ID, Name: entry.Name, Protocol: string(entry.Protocol),
			BaseURL: entry.BaseURL, Env: append([]string(nil), entry.Env...),
		})
	}
	for _, entry := range s.discovery.Inventory() {
		if len(entry.Models) == 0 {
			continue
		}
		out = append(out, ProviderDefaults{
			ID: entry.ProviderID, Name: entry.Name,
			Protocol: string(provider.ProtocolOpenAIChat), BaseURL: openAIBaseURL(entry.BaseURL),
			NoAuth: true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// openAIBaseURL turns a local runtime's native address into the
// OpenAI-compatible base URL the adapters append their protocol path to.
func openAIBaseURL(raw string) string {
	trimmed := strings.TrimRight(raw, "/")
	if trimmed == "" {
		return ""
	}
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed
	}
	return trimmed + "/v1"
}

// HasSources reports whether the workspace has any catalog input at all: a
// configured provider, a discovered local runtime, or a catalog provider whose
// environment credential is set. A server with no source keeps its legacy
// default model until a provider is configured.
func (s *Service) HasSources(ctx context.Context, workspaceID string) (bool, error) {
	resolved, err := s.config(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	if len(resolved.Settings.Providers) > 0 || len(s.storedProviders()) > 0 {
		return true, nil
	}
	for _, entry := range s.discovery.Inventory() {
		if len(entry.Models) > 0 {
			return true, nil
		}
	}
	for _, entry := range s.store.current().Providers {
		for _, name := range entry.Env {
			if s.opts.Getenv(name) != "" {
				return true, nil
			}
		}
	}
	return false, nil
}
