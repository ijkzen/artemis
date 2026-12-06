package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/permission"
	"github.com/ijkzen/artemis/internal/secret"
)

// The OpenCode import is the one-way, explicit conversion of OpenCode
// configuration and definition files into Artemis configuration (GLOSSARY:
// OpenCode import). OpenCode files are never a runtime source: the resolver
// never reads them, and only this command copies their retained content into
// the regular Artemis config and definition paths. Out-of-scope keys and
// project-widening entries are dropped with diagnostics; credentials are
// imported only when asked and only API keys; the import is idempotent, and
// --force is required to overwrite a conflicting definition.
//
// The command reuses the runtime's document pipeline — the OpenCode V1 alias
// table, the tighten-only project rules (ADR-0002), and the literal-only
// project rule — so an imported document resolves exactly as it was reported.

// OpenCodeImportOptions configures one ImportOpenCode run.
type OpenCodeImportOptions struct {
	// Home is the user's home directory. Empty uses os.UserHomeDir.
	Home string
	// ConfigHome is the Artemis global config directory. Empty uses
	// os.UserConfigDir()/artemis.
	ConfigHome string
	// OpenCodeConfigDir is OpenCode's global config directory. Empty uses
	// $XDG_CONFIG_HOME/opencode or ~/.config/opencode.
	OpenCodeConfigDir string
	// DataHome is the XDG data directory holding OpenCode's auth.json. Empty
	// uses $XDG_DATA_HOME or ~/.local/share.
	DataHome string
	// Workspace is the workspace root whose project scope is imported. Empty
	// skips the project scope.
	Workspace string
	// Global selects the global scope.
	Global bool
	// Credentials asks for the API-key credential import. Without it the
	// OpenCode auth file is never read.
	Credentials bool
	// DryRun reports what would change and writes nothing.
	DryRun bool
	// Force allows overwriting a conflicting definition. An overwrite of an
	// existing file keeps a timestamped backup.
	Force bool
	// Store receives imported credentials. It is required when Credentials is
	// set and DryRun is not.
	Store *credential.Store
	// Getenv resolves {env:} substitutions in global documents. Nil uses
	// os.LookupEnv.
	Getenv func(string) (string, bool)
	// Now supplies backup timestamps. Nil uses time.Now.
	Now func() time.Time
	// ValidateDefinition classifies one definition file the way the loader
	// would. This package cannot import internal/definition, so the command
	// supplies it. Nil skips validation and copies every readable candidate.
	ValidateDefinition func(def Definition, data []byte, providers map[string]Provider) (bool, []Diagnostic)
}

func (o OpenCodeImportOptions) withDefaults() OpenCodeImportOptions {
	if o.Home == "" {
		o.Home, _ = os.UserHomeDir()
	}
	if o.ConfigHome == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			o.ConfigHome = filepath.Join(dir, "artemis")
		}
	}
	if o.OpenCodeConfigDir == "" {
		o.OpenCodeConfigDir = filepath.Join(xdgHome("XDG_CONFIG_HOME", o.Home, ".config"), "opencode")
	}
	if o.DataHome == "" {
		o.DataHome = xdgHome("XDG_DATA_HOME", o.Home, filepath.Join(".local", "share"))
	}
	if o.Getenv == nil {
		o.Getenv = os.LookupEnv
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// xdgHome resolves one XDG base directory.
func xdgHome(env, home, fallback string) string {
	if dir := os.Getenv(env); dir != "" {
		return dir
	}
	if home == "" {
		return fallback
	}
	return filepath.Join(home, fallback)
}

// OpenCodeImportEntry is one definition the import maps into a target.
type OpenCodeImportEntry struct {
	// Scope is the scope the entry belongs to.
	Scope Scope `json:"scope"`
	// Kind names the entry: agent, command, provider, mcp, permission,
	// policy, setting, or credential.
	Kind string `json:"kind"`
	// ID is the entry's identifier, such as the agent ID or the rule's
	// "action resource" pair.
	ID string `json:"id"`
	// Target is the config key path or file the entry lands at.
	Target string `json:"target"`
	// Action is write, overwrite, or unchanged.
	Action string `json:"action"`
}

// OpenCodeImportReport is the structured result of one import run.
type OpenCodeImportReport struct {
	// Global reports whether the global scope ran.
	Global bool `json:"global,omitempty"`
	// Workspace is the imported workspace root, if any.
	Workspace string `json:"workspace,omitempty"`
	// DryRun reports a report-only run.
	DryRun bool `json:"dryRun,omitempty"`
	// Mapped lists the definitions the run maps into Artemis.
	Mapped []OpenCodeImportEntry `json:"mapped"`
	// Dropped lists out-of-scope keys, rejected files, and widening entries,
	// each with the reason.
	Dropped []Diagnostic `json:"dropped,omitempty"`
	// Conflicts lists definitions that already exist with different content
	// and were skipped for lack of --force.
	Conflicts []OpenCodeImportEntry `json:"conflicts,omitempty"`
	// Written lists the files the run wrote. A dry run leaves it empty.
	Written []string `json:"written,omitempty"`
	// Backups lists the timestamped backups made before an overwrite.
	Backups []string `json:"backups,omitempty"`
	// CredentialsImported lists the provider IDs whose API keys went into the
	// credential store. It never carries a value.
	CredentialsImported []string `json:"credentialsImported,omitempty"`
	// CredentialsSkipped explains a credential import that did not run.
	CredentialsSkipped string `json:"credentialsSkipped,omitempty"`
}

// ImportOpenCode runs the one-way OpenCode import. It reports the mapped and
// dropped definitions, writes only into the regular Artemis config and
// definition paths, and never turns a configuration problem into an error: a
// problem is a dropped entry. Only a failure that prevents the run — a missing
// scope selection, an invalid workspace, or a missing credential store — is an
// error.
func ImportOpenCode(ctx context.Context, opts OpenCodeImportOptions) (*OpenCodeImportReport, error) {
	opts = opts.withDefaults()
	if !opts.Global && opts.Workspace == "" {
		return nil, fmt.Errorf("opencode import: select a scope with --global or --workspace")
	}
	report := &OpenCodeImportReport{
		DryRun:    opts.DryRun,
		Global:    opts.Global,
		Workspace: opts.Workspace,
		Mapped:    []OpenCodeImportEntry{},
	}
	root := ""
	if opts.Workspace != "" {
		resolved, err := filepath.Abs(opts.Workspace)
		if err != nil {
			return nil, fmt.Errorf("opencode import: resolve workspace: %w", err)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("opencode import: workspace %s is not a directory", opts.Workspace)
		}
		root = resolved
	}
	base := openCodeImportBase(opts, root)
	providers := openCodeImportProviders(base)

	if opts.Global {
		ocDir := opts.OpenCodeConfigDir
		docs := existingPaths(
			filepath.Join(ocDir, "opencode.json"),
			filepath.Join(ocDir, "opencode.jsonc"),
		)
		tree := importOpenCodeDocuments(docs, ScopeGlobal, "", nil, opts, report)
		target := filepath.Join(opts.ConfigHome, "artemis.jsonc")
		writeOpenCodeTarget(target, tree, ScopeGlobal, opts, report)
		importOpenCodeDefinitionFiles(openCodeGlobalDefinitions(opts), ScopeGlobal, providers, opts, report)
	}

	if root != "" {
		docs := existingPaths(
			filepath.Join(root, "opencode.json"),
			filepath.Join(root, "opencode.jsonc"),
			filepath.Join(root, ".opencode", "opencode.json"),
			filepath.Join(root, ".opencode", "opencode.jsonc"),
		)
		tree := importOpenCodeDocuments(docs, ScopeProject, root, base, opts, report)
		target := filepath.Join(root, ".artemis", "artemis.jsonc")
		writeOpenCodeTarget(target, tree, ScopeProject, opts, report)
		importOpenCodeDefinitionFiles(openCodeProjectDefinitions(root), ScopeProject, providers, opts, report)
	}

	if !opts.Credentials {
		report.CredentialsSkipped = "not requested; pass --credentials to import API keys"
		return report, nil
	}
	if err := importOpenCodeCredentials(ctx, opts, report); err != nil {
		return nil, err
	}
	return report, nil
}

// existingPaths returns the paths that exist, in the given order.
func existingPaths(paths ...string) []string {
	var out []string
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			out = append(out, path)
		}
	}
	return out
}

// emptyContainer reports a map or array that carries nothing.
func emptyContainer(value any) bool {
	if object, ok := asMap(value); ok {
		return len(object) == 0
	}
	if array, ok := asArray(value); ok {
		return len(array) == 0
	}
	return false
}

// openCodeImportBase builds the merged base the project documents are checked
// against: the built-in layer, the existing global Artemis documents, and the
// workspace's existing project documents below the import target. Base
// diagnostics belong to the existing configuration, so they are discarded
// here.
func openCodeImportBase(opts OpenCodeImportOptions, root string) map[string]any {
	tree := treeFromSettings(DefaultSettings())
	diags := []Diagnostic{}
	var paths []baseDocument
	for _, path := range existingPaths(
		filepath.Join(opts.ConfigHome, "artemis.json"),
		filepath.Join(opts.ConfigHome, "artemis.jsonc"),
	) {
		paths = append(paths, baseDocument{path: path, scope: ScopeGlobal})
	}
	if root != "" {
		// The project layers below the import target. The target itself,
		// .artemis/artemis.jsonc, is the import's output.
		for _, path := range existingPaths(
			filepath.Join(root, "artemis.json"),
			filepath.Join(root, "artemis.jsonc"),
			filepath.Join(root, ".artemis", "artemis.json"),
		) {
			paths = append(paths, baseDocument{path: path, scope: ScopeProject, root: root})
		}
	}
	for _, document := range paths {
		data, err := os.ReadFile(document.path)
		if err != nil {
			continue
		}
		parsed, err := parseDocument(data)
		if err != nil {
			continue
		}
		ctx := &diagnosticContext{scope: document.scope, source: document.path, root: document.root, home: opts.Home, diags: &diags}
		if document.scope == ScopeProject {
			parsed = rejectProjectSubstitutions(parsed, ctx)
		} else {
			parsed = substituteDocument(parsed, filepath.Dir(document.path), opts.Getenv, ctx)
		}
		parsed = normalizeDocument(parsed, ctx)
		if document.scope == ScopeProject {
			parsed = applyProjectRules(parsed, tree, ctx)
		}
		tree = mergeTree(tree, parsed)
	}
	return tree
}

// baseDocument is one existing Artemis document the import base merges, with
// the scope it resolves under.
type baseDocument struct {
	path  string
	scope Scope
	root  string
}

// importOpenCodeDocuments converts the OpenCode documents of one scope into
// one canonical tree, recording every dropped entry. The OpenCode $schema
// reference is not imported: it names OpenCode's schema, not Artemis's.
func importOpenCodeDocuments(docs []string, scope Scope, root string, base map[string]any, opts OpenCodeImportOptions, report *OpenCodeImportReport) map[string]any {
	out := map[string]any{}
	for _, path := range docs {
		data, err := os.ReadFile(path)
		if err != nil {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityWarning, Code: CodeParse, Source: path,
				Message: "OpenCode configuration document could not be read",
			})
			continue
		}
		parsed, err := parseDocument(data)
		if err != nil {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeParse, Source: path,
				Message: "OpenCode configuration document is not valid JSONC: " + err.Error(),
			})
			continue
		}
		ctx := &diagnosticContext{scope: scope, source: path, root: root, home: opts.Home, diags: &report.Dropped}
		if scope == ScopeProject {
			parsed = rejectProjectSubstitutions(parsed, ctx)
		} else {
			parsed = substituteDocument(parsed, filepath.Dir(path), opts.Getenv, ctx)
		}
		parsed = normalizeDocument(parsed, ctx)
		if _, exists := parsed["$schema"]; exists {
			delete(parsed, "$schema")
			ctx.add(SeverityWarning, CodeImportRejected, "$schema",
				"the OpenCode schema reference is not imported")
		}
		if scope == ScopeProject {
			// Each document tightens against the base plus the documents
			// before it, the way a resolution accumulates layers.
			parsed = applyProjectRules(parsed, mergeTree(base, out), ctx)
			// A section emptied by the tighten-only pass carries nothing;
			// writing its empty shell would be noise.
			for _, key := range sortedKeys(parsed) {
				if emptyContainer(parsed[key]) {
					delete(parsed, key)
				}
			}
			if permissions, ok := asMap(parsed["permissions"]); ok {
				if rules, ok := asArray(permissions["rules"]); ok && len(rules) == 0 {
					delete(permissions, "rules")
				}
				if len(permissions) == 0 {
					delete(parsed, "permissions")
				}
			}
		}
		out = mergeTree(out, parsed)
	}
	return out
}

// writeOpenCodeTarget merges the mapped tree into the scope's target config
// document and writes it atomically. A dry run records the actions only. An
// empty mapped tree changes nothing.
func writeOpenCodeTarget(target string, incoming map[string]any, scope Scope, opts OpenCodeImportOptions, report *OpenCodeImportReport) {
	if len(incoming) == 0 {
		return
	}
	existing := map[string]any{}
	var existingBytes []byte
	existed := false
	if data, err := os.ReadFile(target); err == nil {
		existingBytes = data
		existed = true
		if parsed, err := parseDocument(data); err == nil {
			existing = parsed
		} else {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeParse, Source: target,
				Message: "the target Artemis configuration is not valid JSONC; nothing was merged",
			})
			return
		}
	}
	pruned := pruneDuplicateListEntries(existing, incoming)
	merged, mappedView, conflicts := mergeOpenCodeDefinitions(pruned, incoming, opts.Force, scope)
	report.Conflicts = append(report.Conflicts, conflicts...)
	data, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		report.Dropped = append(report.Dropped, Diagnostic{
			Severity: SeverityError, Code: CodeParse, Source: target,
			Message: "the merged configuration could not be encoded: " + err.Error(),
		})
		return
	}
	data = append(data, '\n')
	action := "write"
	if existed {
		if string(data) == string(existingBytes) {
			action = "unchanged"
		} else {
			action = "overwrite"
		}
	}
	markOpenCodeMapped(mappedView, scope, action, report)
	if opts.DryRun || action == "unchanged" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		report.Dropped = append(report.Dropped, Diagnostic{
			Severity: SeverityError, Code: CodeImportRejected, Source: target,
			Message: "the target directory could not be created: " + err.Error(),
		})
		return
	}
	if existed {
		if backup, err := backupFile(target, existingBytes, opts.Now); err == nil {
			report.Backups = append(report.Backups, backup)
		}
	}
	if err := writeFileAtomic(target, data, 0o600); err != nil {
		report.Dropped = append(report.Dropped, Diagnostic{
			Severity: SeverityError, Code: CodeImportRejected, Source: target,
			Message: "the target configuration could not be written: " + err.Error(),
		})
		return
	}
	report.Written = append(report.Written, target)
}

// backupFile copies old bytes to a timestamped sibling of path and returns
// the backup path.
func backupFile(path string, old []byte, now func() time.Time) (string, error) {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	stamp := now().Format("20060102T150405.000000000")
	backup := path + ".bak-" + stamp
	for attempt := 2; ; attempt++ {
		if _, err := os.Stat(backup); err != nil {
			break
		}
		backup = fmt.Sprintf("%s.bak-%s-%d", path, stamp, attempt)
	}
	if err := writeFileAtomic(backup, old, mode); err != nil {
		return "", err
	}
	return backup, nil
}

// listMergePaths are the ordered lists whose entries concatenate across
// layers. The import removes their existing entries that an incoming entry
// already covers, so re-running the import never duplicates them.
var listMergePaths = [][]string{
	{"permissions", "rules"},
	{"policies"},
	{"instructions"},
	{"disabled"},
}

func pruneDuplicateListEntries(existing, incoming map[string]any) map[string]any {
	out := cloneTree(existing)
	for _, path := range listMergePaths {
		existingList, ok := listAtPath(out, path)
		if !ok {
			continue
		}
		incomingList, ok := listAtPath(incoming, path)
		if !ok {
			continue
		}
		out = setListAtPath(out, path, removeDuplicates(existingList, incomingList))
	}
	return out
}

func listAtPath(tree map[string]any, path []string) ([]any, bool) {
	var current any = tree
	for _, key := range path {
		object, ok := asMap(current)
		if !ok {
			return nil, false
		}
		current = object[key]
	}
	return asArray(current)
}

func setListAtPath(tree map[string]any, path []string, list []any) map[string]any {
	out := tree
	for i, key := range path {
		object, ok := asMap(out[key])
		if !ok {
			object = map[string]any{}
		}
		out[key] = object
		if i == len(path)-1 {
			value := make([]any, len(list))
			copy(value, list)
			object[key] = value
			return tree
		}
		out = object
	}
	return tree
}

func removeDuplicates(existing, incoming []any) []any {
	kept := make([]any, 0, len(existing))
	for _, entry := range existing {
		duplicated := false
		for _, candidate := range incoming {
			if reflect.DeepEqual(entry, candidate) {
				duplicated = true
				break
			}
		}
		if !duplicated {
			kept = append(kept, entry)
		}
	}
	return kept
}

// definitionMapKeys are the sections merged by ID. An entry that already
// exists with different content is a conflicting definition: it is skipped
// unless force is set.
var definitionMapKeys = []string{"agents", "commands", "providers"}

func mergeOpenCodeDefinitions(existing, incoming map[string]any, force bool, scope Scope) (merged, mappedView map[string]any, conflicts []OpenCodeImportEntry) {
	view := cloneTree(incoming)
	for _, key := range definitionMapKeys {
		existingMap, _ := asMap(existing[key])
		incomingMap, ok := asMap(incoming[key])
		if !ok {
			continue
		}
		viewMap, _ := asMap(view[key])
		for _, id := range sortedKeys(incomingMap) {
			if previous, exists := existingMap[id]; exists && !reflect.DeepEqual(previous, incomingMap[id]) && !force {
				conflicts = append(conflicts, OpenCodeImportEntry{
					Scope: scope, Kind: singularDefinitionKind(key), ID: id,
					Target: key + "." + id, Action: "conflict",
				})
				delete(viewMap, id)
			}
		}
	}
	return mergeTree(existing, view), view, conflicts
}

func singularDefinitionKind(key string) string {
	switch key {
	case "agents":
		return "agent"
	case "commands":
		return "command"
	case "providers":
		return "provider"
	}
	return key
}

// markOpenCodeMapped records one report entry per mapped definition. The view
// holds the incoming entries that were not skipped as conflicts.
func markOpenCodeMapped(view map[string]any, scope Scope, action string, report *OpenCodeImportReport) {
	for _, key := range definitionMapKeys {
		section, ok := asMap(view[key])
		if !ok {
			continue
		}
		for _, id := range sortedKeys(section) {
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: scope, Kind: singularDefinitionKind(key), ID: id,
				Target: key + "." + id, Action: action,
			})
		}
	}
	if servers, ok := asMap(view["mcp"]); ok {
		for _, id := range sortedKeys(servers) {
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: scope, Kind: "mcp", ID: id, Target: "mcp." + id, Action: action,
			})
		}
	}
	if permissions, ok := asMap(view["permissions"]); ok {
		rules, _ := asArray(permissions["rules"])
		for _, rule := range rules {
			entry, _ := asMap(rule)
			actionText, _ := asString(entry["action"])
			resource, _ := asString(entry["resource"])
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: scope, Kind: "permission", ID: actionText + " " + resource,
				Target: "permissions.rules", Action: action,
			})
		}
	}
	if policies, ok := asArray(view["policies"]); ok {
		for _, policy := range policies {
			entry, _ := asMap(policy)
			actionText, _ := asString(entry["action"])
			resource, _ := asString(entry["resource"])
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: scope, Kind: "policy", ID: actionText + " " + resource,
				Target: "policies", Action: action,
			})
		}
	}
	for _, key := range sortedKeys(view) {
		switch key {
		case "agents", "commands", "providers", "mcp", "permissions", "policies":
			continue
		}
		report.Mapped = append(report.Mapped, OpenCodeImportEntry{
			Scope: scope, Kind: "setting", ID: key, Target: key, Action: action,
		})
	}
}

// maxOpenCodeDefinitionBytes bounds one copied definition file (CFG-7: the
// import copies config and definitions only, never unbounded content).
const maxOpenCodeDefinitionBytes = 1 << 20

// openCodeDefinitionSet pairs the OpenCode source directories of one
// definition kind with the Artemis directory they are copied into. Both the
// singular and the plural spelling are scanned; OpenCode reads both.
type openCodeDefinitionSet struct {
	kind       DefinitionKind
	reportKind string
	sources    []string
	target     string
}

// openCodeGlobalDefinitions pairs OpenCode's global agent and command
// directories with the Artemis global definition directories.
func openCodeGlobalDefinitions(opts OpenCodeImportOptions) []openCodeDefinitionSet {
	ocDir := opts.OpenCodeConfigDir
	return []openCodeDefinitionSet{
		{
			kind: DefinitionAgent, reportKind: "agent",
			sources: []string{filepath.Join(ocDir, "agent"), filepath.Join(ocDir, "agents")},
			target:  filepath.Join(opts.ConfigHome, "agents"),
		},
		{
			kind: DefinitionCommand, reportKind: "command",
			sources: []string{filepath.Join(ocDir, "command"), filepath.Join(ocDir, "commands")},
			target:  filepath.Join(opts.ConfigHome, "commands"),
		},
	}
}

// openCodeProjectDefinitions pairs OpenCode's project agent and command
// directories with the workspace's Artemis definition directories.
func openCodeProjectDefinitions(root string) []openCodeDefinitionSet {
	ocDir := filepath.Join(root, ".opencode")
	return []openCodeDefinitionSet{
		{
			kind: DefinitionAgent, reportKind: "agent",
			sources: []string{filepath.Join(ocDir, "agent"), filepath.Join(ocDir, "agents")},
			target:  filepath.Join(root, ".artemis", "agents"),
		},
		{
			kind: DefinitionCommand, reportKind: "command",
			sources: []string{filepath.Join(ocDir, "command"), filepath.Join(ocDir, "commands")},
			target:  filepath.Join(root, ".artemis", "commands"),
		},
	}
}

// openCodeImportProviders decodes the base configuration's providers for the
// definition validator. Base diagnostics belong to the existing
// configuration, so they are discarded here.
func openCodeImportProviders(base map[string]any) map[string]Provider {
	diags := []Diagnostic{}
	ctx := &diagnosticContext{scope: ScopeGlobal, diags: &diags}
	return decodeSettings(base, nil, ctx).Providers
}

// openCodeCandidate is one definition file queued for validation and copy.
type openCodeCandidate struct {
	rel  string
	id   string
	path string
}

// importOpenCodeDefinitionFiles walks the OpenCode definition directories,
// validates each candidate the way the loader would, and copies the accepted
// files into the Artemis definition directories. Invalid or unsafe files are
// dropped with diagnostics and never copied. Re-running over identical
// content changes nothing; a differing target is a conflict unless force.
func importOpenCodeDefinitionFiles(sets []openCodeDefinitionSet, scope Scope, providers map[string]Provider, opts OpenCodeImportOptions, report *OpenCodeImportReport) {
	for _, set := range sets {
		candidates := collectOpenCodeCandidates(set, report)
		for _, candidate := range candidates {
			data, err := os.ReadFile(candidate.path)
			if err != nil {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityWarning, Code: CodeImportRejected,
					Path: candidate.rel, Source: candidate.path,
					Message: "definition file could not be read",
				})
				continue
			}
			def := Definition{
				ID: candidate.id, Kind: set.kind, Path: candidate.path,
				Source: SourceDefinitions, Scope: scope,
			}
			if opts.ValidateDefinition != nil {
				ok, diagnostics := opts.ValidateDefinition(def, data, providers)
				report.Dropped = append(report.Dropped, diagnostics...)
				if !ok {
					continue
				}
			}
			target := filepath.Join(set.target, filepath.FromSlash(candidate.rel))
			existing, err := os.ReadFile(target)
			action := "write"
			if err == nil {
				switch {
				case bytes.Equal(existing, data):
					action = "unchanged"
				default:
					if !opts.Force {
						report.Conflicts = append(report.Conflicts, OpenCodeImportEntry{
							Scope: scope, Kind: set.reportKind, ID: candidate.id,
							Target: target, Action: "conflict",
						})
						continue
					}
					action = "overwrite"
				}
			}
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: scope, Kind: set.reportKind, ID: candidate.id,
				Target: target, Action: action,
			})
			if opts.DryRun || action == "unchanged" {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityError, Code: CodeImportRejected, Source: target,
					Message: "the definition directory could not be created: " + err.Error(),
				})
				continue
			}
			if action == "overwrite" {
				if backup, err := backupFile(target, existing, opts.Now); err == nil {
					report.Backups = append(report.Backups, backup)
				}
			}
			if err := writeFileAtomic(target, data, 0o644); err != nil {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityError, Code: CodeImportRejected, Source: target,
					Message: "the definition file could not be written: " + err.Error(),
				})
				continue
			}
			report.Written = append(report.Written, target)
		}
	}
}

// collectOpenCodeCandidates walks one set's source directories and returns
// the files eligible for validation, deduped by ID across the singular and
// plural directories (the first wins, in the fixed source order).
func collectOpenCodeCandidates(set openCodeDefinitionSet, report *OpenCodeImportReport) []openCodeCandidate {
	var candidates []openCodeCandidate
	seen := map[string]bool{}
	for _, source := range set.sources {
		canonicalSource, err := filepath.EvalSymlinks(source)
		if err != nil {
			continue
		}
		_ = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			relative, err := filepath.Rel(source, path)
			if err != nil || relative == "." {
				return nil
			}
			extension := strings.ToLower(filepath.Ext(entry.Name()))
			switch extension {
			case ".md", ".json", ".jsonc":
			default:
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityWarning, Code: CodeImportRejected,
					Path: relative, Source: source,
					Message: fmt.Sprintf("definition file type %q is not imported", extension),
				})
				return nil
			}
			canonical, err := filepath.EvalSymlinks(path)
			if err != nil {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityWarning, Code: CodeImportRejected,
					Path: relative, Source: source,
					Message: "definition file could not be resolved",
				})
				return nil
			}
			if !containedPath(canonicalSource, canonical) {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityError, Code: CodeImportRejected,
					Path: relative, Source: source,
					Message: "definition file resolves outside its source directory and was rejected",
				})
				return nil
			}
			if permission.SensitivePath(canonical) {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityError, Code: CodeSensitivePath,
					Path: relative, Source: source,
					Message: "definition file resolves to a sensitive file and was dropped",
				})
				return nil
			}
			info, err := os.Stat(canonical)
			if err != nil || !info.Mode().IsRegular() {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityWarning, Code: CodeImportRejected,
					Path: relative, Source: source,
					Message: "definition file is not a regular file",
				})
				return nil
			}
			if info.Size() > maxOpenCodeDefinitionBytes {
				report.Dropped = append(report.Dropped, Diagnostic{
					Severity: SeverityError, Code: CodeImportRejected,
					Path: relative, Source: source,
					Message: fmt.Sprintf("definition file exceeds the %d-byte import cap", maxOpenCodeDefinitionBytes),
				})
				return nil
			}
			id, ok := definitionID(set.kind, source, relative)
			if !ok {
				return nil
			}
			if seen[id] {
				return nil
			}
			seen[id] = true
			candidates = append(candidates, openCodeCandidate{
				rel: filepath.ToSlash(relative), id: id, path: path,
			})
			return nil
		})
	}
	return candidates
}

// containedPath reports whether path stays inside root, both canonical.
func containedPath(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative == "." ||
		(relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

// importOpenCodeCredentials imports only the API-key entries of OpenCode's
// auth.json into the credential store. The report carries provider IDs only,
// never a value.
func importOpenCodeCredentials(ctx context.Context, opts OpenCodeImportOptions, report *OpenCodeImportReport) error {
	path := filepath.Join(opts.DataHome, "opencode", "auth.json")
	data, err := os.ReadFile(path)
	if err != nil {
		report.CredentialsSkipped = "no OpenCode auth file to import"
		return nil
	}
	parsed, err := parseDocument(data)
	if err != nil {
		report.Dropped = append(report.Dropped, Diagnostic{
			Severity: SeverityError, Code: CodeParse, Source: path,
			Message: "the OpenCode auth file is not valid JSON: " + err.Error(),
		})
		return nil
	}
	if opts.DryRun {
		reportOpenCodeCredentials(parsed, path, "write", report)
		return nil
	}
	if opts.Store == nil {
		return fmt.Errorf("opencode import: no credential store; open one before importing credentials")
	}
	for _, id := range reportOpenCodeCredentials(parsed, path, "", report) {
		key, _ := asString(parsed[id].(map[string]any)["key"])
		storeKey, err := credential.NewKey(string(credential.ScopeProviders), id)
		if err != nil {
			continue
		}
		if err := opts.Store.Set(ctx, storeKey, secret.New(key)); err != nil {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeImportRejected, Path: id, Source: path,
				Message: "the credential store refused the entry: " + err.Error(),
			})
			continue
		}
		report.CredentialsImported = append(report.CredentialsImported, id)
	}
	return nil
}

// reportOpenCodeCredentials records every auth.json entry as mapped or
// dropped. The store path returns the provider IDs whose API key should be
// stored; the dry-run path never stores anything.
func reportOpenCodeCredentials(parsed map[string]any, path, action string, report *OpenCodeImportReport) []string {
	var storable []string
	for _, id := range sortedKeys(parsed) {
		entry, ok := asMap(parsed[id])
		if !ok {
			continue
		}
		kind, _ := asString(entry["type"])
		if kind != "api" {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeImportRejected, Path: id, Source: path,
				Message: fmt.Sprintf("credential entry type %q is not an API key; only API keys are imported", kind),
			})
			continue
		}
		key, _ := asString(entry["key"])
		if key == "" {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeImportRejected, Path: id, Source: path,
				Message: "the credential entry has no API key value",
			})
			continue
		}
		if _, err := credential.NewKey(string(credential.ScopeProviders), id); err != nil {
			report.Dropped = append(report.Dropped, Diagnostic{
				Severity: SeverityError, Code: CodeImportRejected, Path: id, Source: path,
				Message: "the credential entry's provider ID is not a valid credential-store ID",
			})
			continue
		}
		if action != "" {
			report.Mapped = append(report.Mapped, OpenCodeImportEntry{
				Scope: ScopeGlobal, Kind: "credential", ID: id,
				Target: "credential store providers/" + id, Action: action,
			})
		}
		storable = append(storable, id)
	}
	return storable
}
