package daemon

import (
	"context"
	"errors"
	"log/slog"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/state"
)

// A provider exists only when the user declared it, so a stored provider
// credential whose ID no configuration names can never be used. The server
// removes those orphans at startup and when a provider is deleted.

// purgeOrphanProviderCredentials deletes stored provider credentials that no
// global or project configuration declares. It keeps the secret whenever a
// workspace still names the ID, and it deletes nothing when the workspace
// listing fails: an incomplete configured set must not cost a live secret.
func purgeOrphanProviderCredentials(ctx context.Context, store *state.Store, configs *config.Manager, credentials *credential.Store, logger *slog.Logger) {
	if store == nil || configs == nil || credentials == nil {
		return
	}
	configured := map[string]bool{}
	for id := range configs.Global().Settings.Providers {
		configured[id] = true
	}
	cursor := ""
	for {
		workspaces, next, err := store.ListWorkspaces(ctx, cursor, 200)
		if err != nil {
			logger.Warn("daemon: skip orphan provider credential cleanup", "error", err)
			return
		}
		for _, workspace := range workspaces {
			for id := range configs.Resolve(workspace.Root).Settings.Providers {
				configured[id] = true
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	removed := 0
	known, err := credentials.Known(ctx, credential.ScopeProviders)
	if err != nil {
		// An unreadable credential table must not cost a live secret: skip
		// the purge and retry at the next startup.
		logger.Warn("daemon: skip orphan provider credential cleanup", "error", err)
		return
	}
	for _, id := range known {
		if configured[id] {
			continue
		}
		key, err := credential.NewKey(string(credential.ScopeProviders), id)
		if err != nil {
			continue
		}
		if err := credentials.Delete(ctx, key); err != nil {
			logger.Warn("daemon: delete an orphan provider credential", "provider", id, "error", err)
			continue
		}
		removed++
	}
	if removed > 0 {
		logger.Info("daemon: removed orphan provider credentials", "count", removed)
	}
}

// deleteProviderCredential removes a deleted provider's stored credential. A
// failure is logged, not returned: the provider is already gone, and the next
// startup purges what this attempt missed.
func (h *Handler) deleteProviderCredential(ctx context.Context, providerID string) {
	if h.credentials == nil {
		return
	}
	key, err := credential.NewKey(string(credential.ScopeProviders), providerID)
	if err != nil {
		return
	}
	if err := h.credentials.Delete(ctx, key); err != nil && !errors.Is(err, credential.ErrNotFound) {
		h.logger.Warn("daemon: delete the provider's stored credential", "provider", providerID, "error", err)
	}
}
