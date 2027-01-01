package config

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/permission"
)

// Options configures a Manager. Every field has a documented default; a test
// may shorten the watch timings.
type Options struct {
	// Home is the user's home directory. Empty uses os.UserHomeDir.
	Home string
	// ConfigHome is the user-wide Artemis config directory. Empty uses
	// os.UserConfigDir()/artemis.
	ConfigHome string
	// ExplicitPath is an additional high-precedence config file.
	ExplicitPath string
	// Explicit is an in-memory override loaded after ExplicitPath. It is user
	// authority, so substitutions are allowed.
	Explicit []byte
	// Getenv resolves substitutions. Nil uses os.LookupEnv.
	Getenv func(string) (string, bool)
	// Debounce is how long a burst of edits is coalesced. Zero uses 250 ms.
	Debounce time.Duration
	// ScanInterval is retained for source compatibility. The watcher is
	// event-driven now, so it no longer drives periodic directory scans; the
	// field may be set but has no effect.
	ScanInterval time.Duration
	// ReconcileInterval forces a full rescan on a bounded timer as a fallback
	// for missed filesystem notifications. Zero uses 60 seconds.
	ReconcileInterval time.Duration
	// Publish receives one event per changed revision. Nil drops events.
	Publish func(Event)
	// Logger receives lifecycle messages. Nil means slog.Default.
	Logger *slog.Logger
	// Now supplies timestamps. Nil uses time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Home == "" {
		o.Home, _ = os.UserHomeDir()
	}
	if o.ConfigHome == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			o.ConfigHome = filepath.Join(dir, "artemis")
		}
	}
	if o.Getenv == nil {
		o.Getenv = os.LookupEnv
	}
	if o.Debounce <= 0 {
		o.Debounce = 250 * time.Millisecond
	}
	if o.ScanInterval <= 0 {
		o.ScanInterval = 250 * time.Millisecond
	}
	if o.ReconcileInterval <= 0 {
		o.ReconcileInterval = 60 * time.Second
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// sourceSpec is one input in precedence order.
type sourceSpec struct {
	path     string
	scope    Scope
	kind     SourceKind
	config   bool
	explicit bool
	inMemory []byte
	// definition is the kind of definition a directory source contributes.
	definition DefinitionKind
}

// globalSpecs returns the global sources in precedence order.
func (m *Manager) globalSpecs() []sourceSpec {
	var specs []sourceSpec
	// Compatibility skills: Claude and agents directories are read in place.
	for _, root := range []string{
		filepath.Join(m.opts.Home, ".claude", "skills"),
		filepath.Join(m.opts.Home, ".agents", "skills"),
	} {
		for _, dir := range skillDirectories(root) {
			specs = append(specs, sourceSpec{
				path: dir, scope: ScopeGlobal, kind: SourceCompat, definition: DefinitionSkill,
			})
		}
	}
	// Global definition directories.
	for _, definition := range []struct {
		kind DefinitionKind
		dir  string
	}{
		{DefinitionAgent, filepath.Join(m.opts.ConfigHome, "agents")},
		{DefinitionCommand, filepath.Join(m.opts.ConfigHome, "commands")},
		{DefinitionSkill, filepath.Join(m.opts.ConfigHome, "skills")},
	} {
		specs = append(specs, sourceSpec{
			path: definition.dir, scope: ScopeGlobal, kind: SourceDefinitions,
			definition: definition.kind,
		})
	}
	specs = append(specs, m.configFiles(m.opts.ConfigHome, ScopeGlobal)...)
	return specs
}

// projectSpecs returns the workspace sources in precedence order.
func (m *Manager) projectSpecs(root string) []sourceSpec {
	specs := projectDefinitionSpecs(root)
	specs = append(specs, m.configFiles(root, ScopeProject)...)
	specs = append(specs,
		sourceSpec{path: filepath.Join(root, ".artemis", "artemis.json"), scope: ScopeProject, kind: SourceConfig, config: true},
		sourceSpec{path: filepath.Join(root, ".artemis", "artemis.jsonc"), scope: ScopeProject, kind: SourceConfig, config: true},
	)
	return specs
}

// projectDefinitionSpecs returns only a directory's definition-file sources
// (never artemis.json project config, MCP, hooks, or permissions).
func projectDefinitionSpecs(root string) []sourceSpec {
	var specs []sourceSpec
	for _, dir := range []string{
		filepath.Join(root, ".claude", "skills"),
		filepath.Join(root, ".agents", "skills"),
	} {
		for _, skill := range skillDirectories(dir) {
			specs = append(specs, sourceSpec{
				path: skill, scope: ScopeProject, kind: SourceCompat, definition: DefinitionSkill,
			})
		}
	}
	for _, definition := range []struct {
		kind DefinitionKind
		dir  string
	}{
		{DefinitionAgent, filepath.Join(root, ".artemis", "agents")},
		{DefinitionCommand, filepath.Join(root, ".artemis", "commands")},
		{DefinitionSkill, filepath.Join(root, ".artemis", "skills")},
	} {
		specs = append(specs, sourceSpec{
			path: definition.dir, scope: ScopeProject, kind: SourceDefinitions,
			definition: definition.kind,
		})
	}
	return specs
}

// AdditionalProjectDefinitions scans only the top-level definition directories
// of the given additional working directories (deduplicated, in order) and
// namespaces every ID as `<basename>/<id>` so they coexist with primary-root
// definitions. Scope stays ScopeProject so tighten-only agent constraints apply.
// Project config files, MCP, hooks, and permissions are never read from these
// directories.
func AdditionalProjectDefinitions(dirs []string) []Definition {
	var out []Definition
	seenDir := map[string]bool{}
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		if dir == "" || seenDir[clean] {
			continue
		}
		seenDir[clean] = true
		var merged []Definition
		for _, spec := range projectDefinitionSpecs(clean) {
			found, _ := scanDefinitions(spec.path, spec.definition, spec.scope, spec.kind)
			merged = mergeDefinitions(merged, found)
		}
		ns := additionalNamespace(clean)
		for i := range merged {
			merged[i].ID = ns + "/" + merged[i].ID
		}
		out = mergeDefinitions(out, merged)
	}
	return out
}

// additionalNamespace is the directory's base name cleaned to token-safe
// characters ([A-Za-z0-9._-]) so `<ns>/<id>` never contains spaces.
func additionalNamespace(cleanDir string) string {
	base := filepath.Base(cleanDir)
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" || s == "." || s == ".." {
		return "root"
	}
	return s
}

func (m *Manager) configFiles(dir string, scope Scope) []sourceSpec {
	return []sourceSpec{
		{path: filepath.Join(dir, "artemis.json"), scope: scope, kind: SourceConfig, config: true},
		{path: filepath.Join(dir, "artemis.jsonc"), scope: scope, kind: SourceConfig, config: true},
	}
}

func (m *Manager) explicitSpecs() []sourceSpec {
	var specs []sourceSpec
	if m.opts.ExplicitPath != "" {
		specs = append(specs, sourceSpec{
			path: m.opts.ExplicitPath, scope: ScopeExplicit, kind: SourceExplicit, config: true, explicit: true,
		})
	}
	if len(m.opts.Explicit) > 0 {
		specs = append(specs, sourceSpec{
			path: "<memory>", scope: ScopeExplicit, kind: SourceExplicit, config: true, explicit: true,
			inMemory: m.opts.Explicit,
		})
	}
	return specs
}

// specs returns every source for root in documented precedence order.
func (m *Manager) specs(root string) []sourceSpec {
	specs := m.globalSpecs()
	if root != "" {
		specs = append(specs, m.projectSpecs(root)...)
	}
	return append(specs, m.explicitSpecs()...)
}

// skillDirectories returns the skill directories below root, sorted by name.
// A skill directory is one that contains SKILL.md.
func skillDirectories(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if _, err := os.Stat(filepath.Join(dir, "SKILL.md")); err == nil {
			dirs = append(dirs, dir)
		}
	}
	sort.Strings(dirs)
	return dirs
}

// scanDefinitions reads one definition directory. It returns the discovered
// definitions sorted by ID and a content hash for the source summary.
func scanDefinitions(dir string, kind DefinitionKind, scope Scope, source SourceKind) ([]Definition, string) {
	definitions := map[string]Definition{}
	hash := sha256.New()
	var files []string
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		files = append(files, path)
		return nil
	})
	sort.Strings(files)
	for _, path := range files {
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			continue
		}
		id, ok := definitionID(kind, dir, relative)
		if !ok {
			continue
		}
		if permission.SensitivePath(path) {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		definition := Definition{
			ID: id, Kind: kind, Path: path, Source: source, Scope: scope,
		}
		definitions[id] = definition
		hash.Write([]byte(filepath.ToSlash(relative)))
		hash.Write([]byte{0})
		sum := sha256.Sum256(data)
		hash.Write(sum[:])
	}
	ids := make([]string, 0, len(definitions))
	for id := range definitions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Definition, 0, len(ids))
	for _, id := range ids {
		out = append(out, definitions[id])
	}
	return out, hex.EncodeToString(hash.Sum(nil))
}

// definitionID derives a stable ID from a path relative to the definition
// directory. Skills use their directory name (or a flat Markdown filename);
// agents and commands use their relative path without the extension.
func definitionID(kind DefinitionKind, dir, relative string) (string, bool) {
	relative = filepath.ToSlash(relative)
	base := filepath.Base(relative)
	switch kind {
	case DefinitionSkill:
		if base == "SKILL.md" {
			folder := filepath.ToSlash(filepath.Dir(relative))
			if folder == "." {
				return filepath.Base(dir), true
			}
			return folder, true
		}
		if filepath.Dir(relative) == "." && strings.EqualFold(filepath.Ext(base), ".md") {
			return strings.TrimSuffix(base, filepath.Ext(base)), true
		}
		return "", false
	case DefinitionAgent, DefinitionCommand:
		switch strings.ToLower(filepath.Ext(base)) {
		case ".md", ".json", ".jsonc":
			id := strings.TrimSuffix(relative, filepath.Ext(relative))
			if id == "" || id == "." {
				return "", false
			}
			return id, true
		}
	}
	return "", false
}

// sourceHash hashes a config file, an in-memory document, or a directory of
// definition files. A missing path hashes as empty and reports false.
func sourceHash(spec sourceSpec) (string, bool) {
	if spec.inMemory != nil {
		sum := sha256.Sum256(spec.inMemory)
		return hex.EncodeToString(sum[:]), true
	}
	info, err := os.Stat(spec.path)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		hash := sha256.New()
		var files []string
		_ = filepath.WalkDir(spec.path, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			files = append(files, path)
			return nil
		})
		sort.Strings(files)
		for _, path := range files {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			relative, _ := filepath.Rel(spec.path, path)
			hash.Write([]byte(filepath.ToSlash(relative)))
			hash.Write([]byte{0})
			sum := sha256.Sum256(data)
			hash.Write(sum[:])
		}
		return hex.EncodeToString(hash.Sum(nil)), true
	}
	data, err := os.ReadFile(spec.path)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), true
}
