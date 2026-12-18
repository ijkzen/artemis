package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"os"
	"path/filepath"
	"sort"
)

// resolve computes one resolution. It never returns an error: configuration
// problems are diagnostics, and startup continues.
func (m *Manager) resolve(scope Scope, root string) *Resolved {
	if m.onResolve != nil {
		m.onResolve()
	}
	diags := []Diagnostic{}
	sources := []Source{}
	definitions := []Definition{}
	degraded := false

	// The built-in layer is the base every document merges over.
	accumulated := treeFromSettings(DefaultSettings())

	for _, spec := range m.specs(root) {
		hash, exists := sourceHash(spec)
		if !exists {
			continue
		}
		sources = append(sources, Source{
			Path:  spec.path,
			Scope: spec.scope,
			Kind:  spec.kind,
			Hash:  hash,
		})
		ctx := &diagnosticContext{scope: spec.scope, source: spec.path, root: root, home: m.opts.Home, diags: &diags}
		if !spec.config {
			found, _ := scanDefinitions(spec.path, spec.definition, spec.scope, spec.kind)
			definitions = mergeDefinitions(definitions, found)
			continue
		}

		data := spec.inMemory
		if data == nil {
			read, err := os.ReadFile(spec.path)
			if err != nil {
				ctx.add(SeverityError, CodeParse, "", "configuration document could not be read")
				if spec.scope == ScopeProject {
					degraded = true
				}
				continue
			}
			data = read
		}
		tree, err := parseDocument(data)
		if err != nil {
			ctx.add(SeverityError, CodeParse, "", "configuration document is not valid JSONC: "+err.Error())
			if spec.scope == ScopeProject {
				degraded = true
			}
			continue
		}
		if spec.scope == ScopeProject {
			tree = rejectProjectSubstitutions(tree, ctx)
		} else {
			baseDir := "."
			if spec.path != "<memory>" {
				baseDir = filepath.Dir(spec.path)
			}
			tree = substituteDocument(tree, baseDir, m.opts.Getenv, ctx)
		}
		tree = normalizeDocument(tree, ctx)
		if spec.scope == ScopeProject {
			tree = applyProjectRules(tree, accumulated, ctx)
		}
		accumulated = mergeTree(accumulated, tree)
	}

	if degraded {
		diags = append(diags, Diagnostic{
			Severity: SeverityError,
			Code:     CodeDegraded,
			Source:   root,
			Message:  "project configuration could not fully load; global and built-in values apply",
		})
	}

	ctx := &diagnosticContext{scope: scope, source: root, root: root, home: m.opts.Home, diags: &diags}
	settings := decodeSettings(accumulated, definitions, ctx)
	resolved := &Resolved{
		Scope:         scope,
		WorkspaceRoot: root,
		Settings:      settings,
		Discovered:    definitions,
		Sources:       sources,
		Diagnostics:   diags,
		Degraded:      degraded,
		ResolvedAt:    m.opts.Now(),
	}
	resolved.Revision = revisionOf(resolved)
	return resolved
}

// mergeDefinitions applies merge-by-ID in source order: a later definition
// replaces an earlier one at the same position.
func mergeDefinitions(existing, incoming []Definition) []Definition {
	index := make(map[string]int, len(existing))
	for i, definition := range existing {
		index[definitionKey(definition)] = i
	}
	for _, definition := range incoming {
		key := definitionKey(definition)
		if at, ok := index[key]; ok {
			existing[at] = definition
			continue
		}
		index[key] = len(existing)
		existing = append(existing, definition)
	}
	return existing
}

func definitionKey(definition Definition) string {
	return string(definition.Kind) + "\x00" + definition.ID
}

// writeSecretHashes includes the values redacted from the JSON form, so a
// changed credential or substituted secret file produces a new revision.
func writeSecretHashes(digest hash.Hash, settings Settings) {
	credentialKeys := make([]string, 0, len(settings.Credentials))
	for key := range settings.Credentials {
		credentialKeys = append(credentialKeys, key)
	}
	sort.Strings(credentialKeys)
	for _, key := range credentialKeys {
		digest.Write([]byte(key))
		digest.Write([]byte{0})
		digest.Write([]byte(settings.Credentials[key].Value()))
		digest.Write([]byte{0})
	}
	providerKeys := make([]string, 0, len(settings.Providers))
	for key := range settings.Providers {
		providerKeys = append(providerKeys, key)
	}
	sort.Strings(providerKeys)
	for _, key := range providerKeys {
		provider := settings.Providers[key]
		digest.Write([]byte(key))
		digest.Write([]byte{0})
		digest.Write([]byte(provider.Auth.Value.Value()))
		digest.Write([]byte{0})
		headerKeys := make([]string, 0, len(provider.Headers))
		for header := range provider.Headers {
			headerKeys = append(headerKeys, header)
		}
		sort.Strings(headerKeys)
		for _, header := range headerKeys {
			digest.Write([]byte(header))
			digest.Write([]byte{0})
			digest.Write([]byte(provider.Headers[header]))
			digest.Write([]byte{0})
		}
	}
}

// revisionOf hashes the source contents, the resolved settings, and the
// diagnostic shape into a content-derived cfg_ revision.
func revisionOf(resolved *Resolved) string {
	hash := sha256.New()
	for _, source := range resolved.Sources {
		hash.Write([]byte(string(source.Scope)))
		hash.Write([]byte{0})
		hash.Write([]byte(string(source.Kind)))
		hash.Write([]byte{0})
		hash.Write([]byte(source.Path))
		hash.Write([]byte{0})
		hash.Write([]byte(source.Hash))
		hash.Write([]byte{0})
	}
	// The settings can change without a source changing when an environment
	// substitution or a {file:} reference resolves differently. The typed
	// JSON redacts credentials, so hash the raw secret material separately.
	if data, err := json.Marshal(resolved.Settings); err == nil {
		hash.Write(data)
	}
	writeSecretHashes(hash, resolved.Settings)
	// A diagnostic message is deterministic for one content and environment.
	// The shape is sorted so the revision cannot depend on the order the
	// resolver happened to append findings in.
	hash.Write([]byte{0})
	diagnostics := append([]Diagnostic(nil), resolved.Diagnostics...)
	sort.Slice(diagnostics, func(i, j int) bool {
		left, right := diagnostics[i], diagnostics[j]
		if left.Severity != right.Severity {
			return left.Severity < right.Severity
		}
		if left.Code != right.Code {
			return left.Code < right.Code
		}
		return left.Path < right.Path
	})
	for _, diagnostic := range diagnostics {
		hash.Write([]byte(string(diagnostic.Severity)))
		hash.Write([]byte{0})
		hash.Write([]byte(diagnostic.Code))
		hash.Write([]byte{0})
		hash.Write([]byte(diagnostic.Path))
		hash.Write([]byte{0})
	}
	return "cfg_" + hex.EncodeToString(hash.Sum(nil)[:16])
}
