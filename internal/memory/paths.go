// Package memory implements cross-session persistent memory Markdown stores.
//
// It holds pure file-format, frontmatter stamping, secret-format, generated-index,
// manifest, and Bash AST policy logic. It has no UI, daemon, or SDK dependencies.
package memory

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// IndexFileName is the generated per-root index file name.
const IndexFileName = "MEMORY.md"

// IndexEditMessage is the exact model-facing reason for editing MEMORY.md.
const IndexEditMessage = "MEMORY.md is generated from each memory file's frontmatter (name, description) and cannot be edited directly. To change an index line, edit that memory file's description; to remove one, delete the file."

// ScopeRoots are the three non-nesting memory roots active for one project on a Server.
type ScopeRoots struct {
	User    string
	Host    string
	Project string
}

// ProjectKey hashes the stable WorkspaceID (never a session path), so worktree
// sessions, forked root sessions, and workspace relocation share project memory.
func ProjectKey(workspaceID string) string {
	sum := sha256.Sum256([]byte(workspaceID))
	return "project-" + hex.EncodeToString(sum[:])[:16]
}

// UserRoot is the cross-project user memory root on this Server.
func UserRoot(stateDir string) string {
	return filepath.Join(stateDir, "memories", "user", "memory")
}

// HostRoot is the machine-bound environment memory root on this Server.
func HostRoot(stateDir string) string {
	return filepath.Join(stateDir, "memories", "host", "memory")
}

// ProjectRoot returns the project memory root for one workspace.
func ProjectRoot(stateDir, workspaceID string) string {
	return filepath.Join(stateDir, "memories", "projects", ProjectKey(workspaceID), "memory")
}

// RootsFor returns the three active roots in prompt/scope order: user, host, project.
func RootsFor(stateDir, workspaceID string) ScopeRoots {
	return ScopeRoots{
		User:    UserRoot(stateDir),
		Host:    HostRoot(stateDir),
		Project: ProjectRoot(stateDir, workspaceID),
	}
}

// List returns non-empty roots in user, host, project order.
func (r ScopeRoots) List() []string {
	var out []string
	for _, root := range []string{r.User, r.Host, r.Project} {
		if root != "" {
			out = append(out, root)
		}
	}
	return out
}

// EnsureRoot creates a memory root best-effort with private 0700 permissions.
func EnsureRoot(root string) error {
	if root == "" {
		return nil
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(root, 0o700)
	return nil
}

// ContainingRoot returns the root (verbatim from roots) containing path by
// canonical filesystem identity, or "". Non-existent leaves resolve via their
// nearest existing ancestor's symlinks.
func ContainingRoot(roots []string, path string) string {
	p := canonicalPath(path)
	for _, root := range roots {
		if root == "" {
			continue
		}
		r := canonicalPath(root)
		if _, ok := relativeContainedClean(r, p); ok {
			return root
		}
	}
	return ""
}

func canonicalPath(path string) string {
	return resolveSymlinkParents(cleanAbs(path))
}

func resolveSymlinkParents(p string) string {
	cur := p
	var tail []string
	for i := 0; i < 64; i++ {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{r}, reverseStrings(tail)...)
			return filepath.Clean(filepath.Join(parts...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
	return p
}

func reverseStrings(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[len(in)-1-i] = s
	}
	return out
}

// RelativeSlashPath returns path relative to root with slash separators and no
// leading "./". Empty when path is not inside root.
func RelativeSlashPath(root, path string) string {
	rel, ok := relativeContainedClean(canonicalPath(root), canonicalPath(path))
	if !ok {
		return ""
	}
	rel = filepath.ToSlash(rel)
	rel = strings.TrimPrefix(rel, "./")
	return rel
}

// IsIndexPath reports whether path is the exact top-level MEMORY.md of root.
func IsIndexPath(root, path string) bool {
	if root == "" || ContainingRoot([]string{root}, path) == "" {
		return false
	}
	return isIndexRel(RelativeSlashPath(root, path))
}

// IsFactPath reports whether path is a lowercase .md fact file under root (and
// not the top-level MEMORY.md).
func IsFactPath(root, path string) bool {
	if root == "" || ContainingRoot([]string{root}, path) == "" {
		return false
	}
	rel := RelativeSlashPath(root, path)
	return strings.HasSuffix(rel, ".md") && !isIndexRel(rel)
}

// isIndexRel compares an index basename case-insensitively on Windows, whose
// case-insensitive filesystem opens MEMORY.md for a lowercase memory.md write.
func isIndexRel(rel string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(rel, IndexFileName)
	}
	return rel == IndexFileName
}

// ScopeLabel describes a root's scope inside a Contents of ... header.
func ScopeLabel(root string, roots ScopeRoots) string {
	switch root {
	case roots.User:
		return "user's cross-project auto-memory, shared by all projects on this machine"
	case roots.Host:
		return "local machine environment memory for this server host"
	case roots.Project:
		return "user's project auto-memory, persists across conversations"
	default:
		return "user's auto-memory, persists across conversations"
	}
}

func cleanAbs(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(abs)
}

func relativeContainedClean(r, p string) (string, bool) {
	// filepath.Rel already compares Windows components with strings.EqualFold
	// while returning targ's ORIGINAL case: pre-lowering inputs here would turn
	// "MEMORY.md" into "memory.md" and defeat IsIndexPath's exact-case check.
	rel, err := filepath.Rel(r, p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// sensitiveMemorySegments are ZCode's 21 path segments forbidden to the
// background memory agent's Write/Edit policy (case/bidi/ADS/dot-space normalized).
var sensitiveMemorySegments = map[string]bool{
	".git": true, "hooks": true, ".husky": true, ".githooks": true,
	"node_modules": true, ".vscode": true, ".idea": true, "head": true,
	"config": true, "objects": true, "refs": true, ".claude": true,
	".zcode": true, "skills": true, "commands": true, "agents": true,
	".cargo": true, ".devcontainer": true, ".yarn": true, ".mvn": true,
}

func normalizeSensitiveSegment(seg string) string {
	seg = strings.ToLower(seg)
	seg = strings.Map(func(r rune) rune {
		if (r >= 0x200C && r <= 0x200F) || (r >= 0x202A && r <= 0x202E) ||
			(r >= 0x206A && r <= 0x206F) || r == 0xFEFF || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, seg)
	if idx := strings.IndexByte(seg, ':'); idx >= 0 {
		seg = seg[:idx]
	}
	return strings.TrimRight(seg, ". ")
}

// HasSensitivePathSegment reports whether any relative path component is on the
// sensitive memory segment blacklist.
func HasSensitivePathSegment(relSlash string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(relSlash, "\\", "/"), "/") {
		if sensitiveMemorySegments[normalizeSensitiveSegment(seg)] {
			return true
		}
	}
	return false
}

// SafePolicyMarkdownPath reports whether path passes ZCode's background Write/Edit
// policy path rules: contained under one of roots, lowercase .md suffix, and no
// sensitive relative path segment. Top-level MEMORY.md still passes this path
// policy and is rejected later by the write handler's index gate (like ZCode Wqo).
func SafePolicyMarkdownPath(roots []string, path string) string {
	root := ContainingRoot(roots, path)
	if root == "" {
		return ""
	}
	rel := RelativeSlashPath(root, path)
	if !strings.HasSuffix(rel, ".md") || HasSensitivePathSegment(rel) {
		return ""
	}
	return path
}

// CanonicalRoots returns cleaned, symlink-resolved absolute root paths where
// resolvable (matching pathjail.Target.Canonical prefixes on macOS/Linux).
func CanonicalRoots(roots []string) []string {
	if len(roots) == 0 {
		return nil
	}
	out := make([]string, 0, len(roots))
	seen := map[string]bool{}
	for _, r := range roots {
		if strings.TrimSpace(r) == "" {
			continue
		}
		c := cleanAbs(r)
		if resolved, err := filepath.EvalSymlinks(c); err == nil {
			c = filepath.Clean(resolved)
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

// ScopeRootsFromList rebuilds a ScopeRoots from a user, host, project ordered
// list (nil/short lists leave missing fields empty).
func ScopeRootsFromList(list []string) ScopeRoots {
	var r ScopeRoots
	if len(list) > 0 {
		r.User = list[0]
	}
	if len(list) > 1 {
		r.Host = list[1]
	}
	if len(list) > 2 {
		r.Project = list[2]
	}
	return r
}

// CanonicalScopeRoots resolves symlinks on each root so comparisons match
// pathjail.Target.Canonical prefixes.
func CanonicalScopeRoots(r ScopeRoots) ScopeRoots {
	c := CanonicalRoots(r.List())
	return ScopeRootsFromList(c)
}
