package catalog

import (
	"context"
	"sort"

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
			BaseURL:  entry.BaseURL,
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

// CatalogProviders returns the providers that are usable without a
// configuration entry: a catalog provider whose environment credential is
// set, or a locally discovered runtime with an inventory.
func (s *Service) CatalogProviders() []ProviderDefaults {
	out := []ProviderDefaults{}
	for _, entry := range s.store.current().Providers {
		for _, name := range entry.Env {
			if s.opts.Getenv(name) == "" {
				continue
			}
			out = append(out, ProviderDefaults{
				ID: entry.ID, Name: entry.Name, Protocol: string(entry.Protocol),
				BaseURL: entry.BaseURL, Env: append([]string(nil), entry.Env...),
			})
			break
		}
	}
	for _, entry := range s.discovery.Inventory() {
		if len(entry.Models) == 0 {
			continue
		}
		out = append(out, ProviderDefaults{
			ID: entry.ProviderID, Name: entry.Name,
			Protocol: string(provider.ProtocolOpenAIChat), BaseURL: entry.BaseURL,
			NoAuth: true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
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
	if len(resolved.Settings.Providers) > 0 {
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
