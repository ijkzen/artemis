package catalog

import (
	"context"
)

// ProviderDefaults is the catalog's pinned description of one provider: the
// endpoint and credential environment names the trust anchor holds. It is
// metadata about a provider the user configured, never an inventory source.
type ProviderDefaults struct {
	ID       string
	Name     string
	Protocol string
	BaseURL  string
	Env      []string
}

// ProviderDefaults returns the catalog metadata for one provider ID.
func (s *Service) ProviderDefaults(providerID string) (ProviderDefaults, bool) {
	entry, ok := s.store.current().Providers[providerID]
	if !ok {
		return ProviderDefaults{}, false
	}
	return ProviderDefaults{
		ID:       entry.ID,
		Name:     entry.Name,
		Protocol: string(entry.Protocol),
		BaseURL:  entry.BaseURL,
		Env:      append([]string(nil), entry.Env...),
	}, true
}

// ProviderEnv returns a catalog provider's environment credential names. It
// is wired into the registry's credential precedence without a catalog
// dependency there, so a user-added provider whose ID matches the catalog can
// fall back to the catalog's variable names.
func (s *Service) ProviderEnv(providerID string) []string {
	entry, ok := s.store.current().Providers[providerID]
	if !ok {
		return nil
	}
	return append([]string(nil), entry.Env...)
}

// HasSources reports whether the workspace declares any provider. Only user
// configuration counts: the catalog and local discovery never contribute a
// provider. A server with no configured provider keeps its legacy default
// model until one is added.
func (s *Service) HasSources(ctx context.Context, workspaceID string) (bool, error) {
	resolved, err := s.config(ctx, workspaceID)
	if err != nil {
		return false, err
	}
	return len(resolved.Settings.Providers) > 0, nil
}
