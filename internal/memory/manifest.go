package memory

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ManifestEntry is one memory file's header summary used in the background
// extraction prompt's existing-files manifest.
type ManifestEntry struct {
	Scope       string // "user" | "host" | "project" when combined; "" for single-root
	Filename    string // slash-relative path from its root
	Type        string // valid metadata.type only, else ""
	Description string
	MTimeMs     int64 // metadata.updated timestamp when present, else file mtime
}

// ScanManifest scans one root for lowercase .md files (excluding MEMORY.md and
// directory symlinks), reading first 30 lines, sorted by updated||mtime desc,
// capped at 200 entries.
func ScanManifest(root string) []ManifestEntry {
	return scanManifestScoped(root, "")
}

func scanManifestScoped(root, scope string) []ManifestEntry {
	paths := collectMemoryPaths(root)
	if len(paths) == 0 {
		return nil
	}
	out := make([]ManifestEntry, 0, len(paths))
	for _, p := range paths {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || !st.Mode().IsRegular() {
			continue
		}
		fm := readFrontmatterHead(p, 30)
		ts := st.ModTime().UnixMilli()
		if fm.Updated != "" {
			if t, err := time.Parse("2006-01-02", fm.Updated); err == nil {
				ts = t.UnixMilli()
			}
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			continue
		}
		out = append(out, ManifestEntry{
			Scope:       scope,
			Filename:    filepath.ToSlash(rel),
			Type:        fm.Type,
			Description: fm.Description,
			MTimeMs:     ts,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].MTimeMs > out[j].MTimeMs })
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

// ScanCombinedManifest merges all three scope manifests and returns at most 200
// entries sorted by timestamp descending.
func ScanCombinedManifest(roots ScopeRoots) []ManifestEntry {
	var all []ManifestEntry
	for _, pair := range [][2]string{{"user", roots.User}, {"host", roots.Host}, {"project", roots.Project}} {
		if pair[1] == "" {
			continue
		}
		all = append(all, scanManifestScoped(pair[1], pair[0])...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].MTimeMs > all[j].MTimeMs })
	if len(all) > 200 {
		all = all[:200]
	}
	return all
}

func collectMemoryPaths(root string) []string {
	var out []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil {
			return nil
		}
		if d.IsDir() {
			return nil // never follow directory symlinks (WalkDir does not either)
		}
		name := d.Name()
		if name == IndexFileName || !strings.HasSuffix(name, ".md") {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			st, err := os.Stat(p)
			if err == nil && st.Mode().IsRegular() {
				out = append(out, p)
			}
			return nil
		}
		if d.Type().IsRegular() || d.Type() == 0 {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func readFrontmatterHead(path string, maxLines int) frontmatterInfo {
	f, err := os.Open(path)
	if err != nil {
		return frontmatterInfo{}
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 1024)
	nlCount := 0
loop:
	for nlCount < maxLines && len(buf) < 1<<20 {
		n, rerr := f.Read(chunk)
		if n > 0 {
			for _, b := range chunk[:n] {
				buf = append(buf, b)
				if b == '\n' {
					nlCount++
					if nlCount >= maxLines {
						break loop
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	return parseFrontmatter(string(buf))
}
