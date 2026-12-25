package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ijkzen/artemis/internal/provider"
)

// The provider editor's manager seam. A provider declaration lives in the
// highest-precedence global document, written with the JSONC member editor
// so the file's comments survive. The editor's fields are the ones the
// settings UI names; headers, body overlays, TLS material, and proxies are
// hand-written configuration the editor never touches, and a write leaves
// them exactly where they were. A literal credential value is never
// accepted through here: credentials travel only through the credential
// store's write-only endpoint.

// providerIDPattern is the accepted provider ID shape. It matches the
// credential-store ID shape, so every provider can name a providers/<id>
// object.
var providerIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// providerProtocols are the wire protocols a configured provider may speak,
// with the aliases the configuration accepts. This three-protocol HTTP set is
// the user-confirmed local boundary (V2 alignment #22, 2026-12-25): provider
// WebSocket transports and other V2 packages/ai protocols are not added here.
var providerProtocols = map[string]string{
	"openai-chat":        "openai-chat",
	"openai":             "openai-chat",
	"chat":               "openai-chat",
	"openai-responses":   "openai-responses",
	"responses":          "openai-responses",
	"anthropic-messages": "anthropic-messages",
	"anthropic":          "anthropic-messages",
}

// canonicalProviderProtocol maps a protocol name or alias to its canonical
// form, "" when it names none.
func canonicalProviderProtocol(raw string) string {
	return providerProtocols[strings.ToLower(strings.TrimSpace(raw))]
}

// ProviderFields are the fields the provider editor writes. Auth carries the
// credential's source, never its value.
type ProviderFields struct {
	Name     string
	Protocol string
	BaseURL  string
	Auth     Auth
	Disabled bool
}

// ProviderRevisionError reports a write whose base revision is not the
// configuration's current one: the document moved under the editor.
type ProviderRevisionError struct {
	// Base is the revision the write carried.
	Base string
	// Current is the revision that holds now.
	Current string
}

func (e *ProviderRevisionError) Error() string {
	return "config: the provider's base revision " + e.Base +
		" is not the current revision " + e.Current
}

// ProviderManagedError reports a write to a provider a project document
// declares. Those are file-authored: the API never edits repository-owned
// configuration.
type ProviderManagedError struct {
	// Source names where the provider came from.
	Source string
}

func (e *ProviderManagedError) Error() string {
	return "config: provider is managed by " + e.Source + " configuration"
}

// ProviderDefaultError reports a delete of the provider the default model
// reference resolves through.
type ProviderDefaultError struct {
	Provider string
}

func (e *ProviderDefaultError) Error() string {
	return "config: provider " + e.Provider + " carries the default model"
}

// ProviderExistsError reports a create whose ID already names a configured or
// project provider. Catalog IDs are refused by the daemon, which owns the
// catalog lookup.
type ProviderExistsError struct {
	Provider string
}

func (e *ProviderExistsError) Error() string {
	return "config: provider " + e.Provider + " already exists"
}

// ProviderNotFoundError reports a model write naming a provider that has no
// configuration entry and no catalog seed.
type ProviderNotFoundError struct {
	Provider string
}

func (e *ProviderNotFoundError) Error() string {
	return "config: provider " + e.Provider + " is not configured"
}

// ModelDefaultError reports a model delete that a default, agent, or command
// reference still selects.
type ModelDefaultError struct {
	Reference string
}

func (e *ModelDefaultError) Error() string {
	return "config: model " + e.Reference + " is selected by the default, an agent, or a command"
}

// GetProvider returns the global configuration's provider declaration for
// id, and whether one is configured there. The catalog supplies model
// metadata only, never a provider declaration.
func (m *Manager) GetProvider(id string) (Provider, bool) {
	resolved := m.Global()
	provider, ok := resolved.Settings.Providers[id]
	return provider, ok
}

// PutProvider writes one provider's editor fields into the highest-precedence
// global document and re-resolves. baseRevision must be the revision the
// editor read; a stale one is refused before any write. A project-declared
// provider is refused: the repository owns it. Fields the editor does not
// name — headers, body overlays, TLS material, proxies, per-model overlays —
// are left exactly as they were.
func (m *Manager) PutProvider(id string, fields ProviderFields, baseRevision string) (*Resolved, error) {
	if !providerIDPattern.MatchString(id) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	if err := validateProviderFields(fields); err != nil {
		return nil, err
	}
	return m.writeProvider(id, &fields, baseRevision)
}

// CreateProvider writes a new provider declaration. The ID must not already
// be configured; any other valid ID is the user's to claim, including one the
// model catalog describes. The write is the same structured splice the
// editor's PUT uses.
func (m *Manager) CreateProvider(id string, fields ProviderFields, baseRevision string) (*Resolved, error) {
	if !providerIDPattern.MatchString(id) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	if err := validateProviderFields(fields); err != nil {
		return nil, err
	}
	return m.editGlobal(baseRevision, func(resolved *Resolved, data []byte) ([]byte, error) {
		if _, ok := resolved.Settings.Providers[id]; ok {
			return nil, &ProviderExistsError{Provider: id}
		}
		for _, root := range m.WatchedRoots() {
			if existing, ok := m.Resolve(root).Settings.Providers[id]; ok && existing.Project {
				return nil, &ProviderManagedError{Source: "project"}
			}
		}
		if _, ok := providerEntryIn(data, id); ok {
			return nil, &ProviderExistsError{Provider: id}
		}
		return EditJSONCMember(data, []string{"providers", id}, editorEntry(fields, authEntry(fields.Auth)))
	})
}

// DeleteProvider removes one provider declaration from the highest-precedence
// global document and re-resolves. A provider with no configured entry
// changes nothing, but the base revision is still enforced. The provider the
// default model resolves through is refused.
func (m *Manager) DeleteProvider(id, baseRevision string) (*Resolved, error) {
	if !providerIDPattern.MatchString(id) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	return m.writeProvider(id, nil, baseRevision)
}

// writeProvider is the one write path both editor operations run under. nil
// fields delete the entry.
func (m *Manager) writeProvider(id string, fields *ProviderFields, baseRevision string) (*Resolved, error) {
	return m.editGlobal(baseRevision, func(resolved *Resolved, data []byte) ([]byte, error) {
		// A repository that declares the name keeps its own entry in that
		// workspace; a global write under the same name would be shadowed
		// there and confusing everywhere else. Refuse it rather than create
		// two authorities for one name.
		for _, root := range m.WatchedRoots() {
			if existing, ok := m.Resolve(root).Settings.Providers[id]; ok && existing.Project {
				return nil, &ProviderManagedError{Source: "project"}
			}
		}
		if fields == nil {
			if providerCarriesDefault(resolved, id) {
				return nil, &ProviderDefaultError{Provider: id}
			}
			if _, ok := providerEntryIn(data, id); !ok {
				// Nothing configured carries the name: the reset is a no-op
				// that touches no file and no revision.
				return nil, nil
			}
			cleaned, err := RemoveJSONCMember(data, []string{"providers", id})
			if err != nil {
				// A document that parsed but cannot be spliced is a malformed
				// global configuration, not a bad request.
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			return cleaned, nil
		}

		// The editor's fields replace their keys; the entry's other keys
		// stay, comments included. A literal credential value from a
		// hand-written document is dropped: the editor writes the auth
		// source it was shown.
		auth := authEntry(fields.Auth)
		// Create the entry when absent, so the field writes descend into
		// it; write each field separately, so the entry's untouched keys
		// keep their bytes.
		if _, ok := providerEntryIn(data, id); !ok {
			created, err := EditJSONCMember(data, []string{"providers", id}, editorEntry(*fields, auth))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			return created, nil
		}
		for _, field := range []struct {
			name  string
			value any
		}{
			{"auth", auth},
			{"disabled", fields.Disabled},
		} {
			edited, err := EditJSONCMember(data, []string{"providers", id, field.name}, field.value)
			if err != nil {
				return nil, err
			}
			data = edited
		}
		for _, field := range []struct {
			name  string
			value string
		}{
			{"name", fields.Name},
			{"protocol", fields.Protocol},
			{"baseURL", fields.BaseURL},
		} {
			if field.value == "" {
				continue
			}
			edited, err := EditJSONCMember(data, []string{"providers", id, field.name}, field.value)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			data = edited
		}
		return data, nil
	})
}

// editGlobal runs fn against the global JSONC document under the patch lock,
// after checking the base revision, then writes and re-resolves. A document
// that parsed but cannot be spliced is a malformed global configuration, not
// a bad request.
func (m *Manager) editGlobal(baseRevision string, fn func(*Resolved, []byte) ([]byte, error)) (*Resolved, error) {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	resolved := m.Global()
	if baseRevision != resolved.Revision {
		return nil, &ProviderRevisionError{Base: baseRevision, Current: resolved.Revision}
	}
	if err := os.MkdirAll(m.opts.ConfigHome, 0o700); err != nil {
		return nil, fmt.Errorf("config: create config directory: %w", err)
	}
	target := filepath.Join(m.opts.ConfigHome, "artemis.jsonc")
	var data []byte
	if raw, err := os.ReadFile(target); err == nil {
		data = raw
	}
	if data != nil {
		if _, err := parseDocument(data); err != nil {
			return nil, ErrInvalidGlobal
		}
	}
	next, err := fn(resolved, data)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return resolved, nil
	}
	if err := writeFileAtomic(target, next, 0o600); err != nil {
		return nil, err
	}
	written := m.refresh("", ScopeGlobal, "", true)
	for _, root := range m.WatchedRoots() {
		m.refresh(root, ScopeProject, root, false)
	}
	// The write published its own event; rebaseline the watcher so the same
	// write is not published again by the watcher.
	m.resetFingerprint("")
	for _, root := range m.WatchedRoots() {
		m.resetFingerprint(root)
	}
	return written, nil
}

// authEntry renders a credential source for the document. The value never
// appears here.
func authEntry(auth Auth) map[string]any {
	entry := map[string]any{}
	if auth.Type != "" {
		entry["type"] = string(auth.Type)
	}
	if len(auth.Env) > 0 {
		env := make([]any, len(auth.Env))
		for i, name := range auth.Env {
			env[i] = name
		}
		entry["env"] = env
	}
	return entry
}

// editorEntry is the entry a create writes, with every editor field.
func editorEntry(fields ProviderFields, auth map[string]any) map[string]any {
	entry := map[string]any{}
	if fields.Name != "" {
		entry["name"] = fields.Name
	}
	if fields.Protocol != "" {
		entry["protocol"] = fields.Protocol
	}
	if fields.BaseURL != "" {
		entry["baseURL"] = fields.BaseURL
	}
	entry["auth"] = auth
	entry["disabled"] = fields.Disabled
	return entry
}

// providerEntryIn reads the entry id currently carries in the document
// bytes.
func providerEntryIn(data []byte, id string) (map[string]any, bool) {
	if len(data) == 0 {
		return nil, false
	}
	tree, err := parseDocument(data)
	if err != nil {
		return nil, false
	}
	providers, ok := asMap(tree["providers"])
	if !ok {
		return nil, false
	}
	entry, ok := asMap(providers[id])
	return entry, ok
}

// providerCarriesDefault reports whether the resolution's default model
// reference resolves through id.
func providerCarriesDefault(resolved *Resolved, id string) bool {
	if resolved.Settings.Model == "" {
		return false
	}
	providerID, _, _, ok := splitModelReference(resolved.Settings.Model)
	return ok && providerID == id
}

// splitModelReference splits provider/model#variant.
func splitModelReference(reference string) (providerID, modelID, variant string, ok bool) {
	providerID, rest, found := strings.Cut(reference, "/")
	if !found || providerID == "" || rest == "" {
		return "", "", "", false
	}
	if index := strings.Index(rest, "#"); index >= 0 {
		variant = rest[index+1:]
		rest = rest[:index]
	}
	if rest == "" {
		return "", "", "", false
	}
	return providerID, rest, variant, true
}

// validateProviderFields checks the shape the editor writes.
func validateProviderFields(fields ProviderFields) error {
	if fields.Auth.Value.Value() != "" {
		return &InvalidPatchError{Message: "a literal credential value is not accepted through the provider editor"}
	}
	switch fields.Auth.Type {
	case "", AuthNone, AuthEnv, AuthStore:
	default:
		return &InvalidPatchError{Message: "the credential type must be none, env, or store"}
	}
	for _, name := range fields.Auth.Env {
		if name == "" {
			return &InvalidPatchError{Message: "an auth environment variable name is empty"}
		}
	}
	if fields.Protocol == "" {
		return &InvalidPatchError{Message: "a provider needs a protocol"}
	}
	if canonicalProviderProtocol(fields.Protocol) == "" {
		return &InvalidPatchError{Message: "the protocol must be openai-chat, openai-responses, or anthropic-messages"}
	}
	if fields.BaseURL == "" {
		return &InvalidPatchError{Message: "a provider needs a base URL"}
	}
	// The shape the runtime enforces: userinfo and fragments are refused,
	// and a public endpoint always speaks HTTPS. A base URL the editor
	// accepts must never resolve to a permanently unavailable provider.
	if !provider.ValidBaseURL(fields.BaseURL) {
		return &InvalidPatchError{Message: "the base URL must be an absolute http or https URL without userinfo or a fragment, and https on a public host"}
	}
	return nil
}
