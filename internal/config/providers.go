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
// with the aliases the configuration accepts.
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

// GetProvider returns the global configuration's provider declaration for
// id, and whether one is configured there. Catalog defaults live with the
// catalog, not here.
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

// DeleteProvider removes one provider declaration from the highest-precedence
// global document and re-resolves. A provider with no configured entry
// changes nothing — that is a catalog provider's reset — but the base
// revision is still enforced. The provider the default model resolves
// through is refused.
func (m *Manager) DeleteProvider(id, baseRevision string) (*Resolved, error) {
	if !providerIDPattern.MatchString(id) {
		return nil, &InvalidPatchError{Message: "a provider ID must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$"}
	}
	return m.writeProvider(id, nil, baseRevision)
}

// writeProvider is the one write path both editor operations run under: it
// holds the patch lock, checks the base revision and the project boundary,
// splices the document, and re-resolves. nil fields delete the entry.
func (m *Manager) writeProvider(id string, fields *ProviderFields, baseRevision string) (*Resolved, error) {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()

	resolved := m.Global()
	if baseRevision != resolved.Revision {
		return nil, &ProviderRevisionError{Base: baseRevision, Current: resolved.Revision}
	}
	// A repository that declares the name keeps its own entry in that
	// workspace; a global write under the same name would be shadowed there
	// and confusing everywhere else. Refuse it rather than create two
	// authorities for one name.
	for _, root := range m.WatchedRoots() {
		if existing, ok := m.Resolve(root).Settings.Providers[id]; ok && existing.Project {
			return nil, &ProviderManagedError{Source: "project"}
		}
	}
	if fields == nil && providerCarriesDefault(resolved, id) {
		return nil, &ProviderDefaultError{Provider: id}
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
	if fields == nil {
		if _, ok := providerEntryIn(data, id); !ok {
			// Nothing configured carries the name: the reset is a no-op
			// that touches no file and no revision.
			return resolved, nil
		}
		cleaned, err := RemoveJSONCMember(data, []string{"providers", id})
		if err != nil {
			// A document that parsed but cannot be spliced is a malformed
			// global configuration, not a bad request.
			return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
		}
		data = cleaned
	} else {
		// The editor's fields replace their keys; the entry's other keys
		// stay, comments included. A literal credential value from a
		// hand-written document is dropped: the editor writes the auth
		// source it was shown.
		auth := map[string]any{}
		if fields.Auth.Type != "" {
			auth["type"] = string(fields.Auth.Type)
		}
		if len(fields.Auth.Env) > 0 {
			env := make([]any, len(fields.Auth.Env))
			for i, name := range fields.Auth.Env {
				env[i] = name
			}
			auth["env"] = env
		}
		// Create the entry when absent, so the field writes descend into
		// it; write each field separately, so the entry's untouched keys
		// keep their bytes.
		if _, ok := providerEntryIn(data, id); !ok {
			created, err := EditJSONCMember(data, []string{"providers", id}, editorEntry(*fields, auth))
			if err != nil {
				return nil, fmt.Errorf("%w: %v", ErrInvalidGlobal, err)
			}
			data = created
		} else {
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
		}
	}
	if err := writeFileAtomic(target, data, 0o600); err != nil {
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
