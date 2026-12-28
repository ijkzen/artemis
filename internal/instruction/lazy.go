package instruction

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/ijkzen/artemis/internal/permission"
)

const lazyFilename = "AGENTS.md"

// DiscoverNearby finds AGENTS.md files from a successfully read target's
// directory upward toward root, stopping before root itself (the baseline
// already supplies the root instruction). For a directory read the walk starts
// at the directory itself so its own AGENTS.md is found; for a file it starts
// at the file's parent directory. Paths outside root return nil. The returned
// order is nearest-first.
func DiscoverNearby(root, target string, isDir bool) []string {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	if root == "" || root == "." || target == "" || target == "." {
		return nil
	}
	start := target
	if !isDir {
		start = filepath.Dir(target)
	}
	if !withinRoot(root, start) {
		return nil
	}
	var paths []string
	for current := start; current != root; {
		candidate := filepath.Join(current, lazyFilename)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			paths = append(paths, candidate)
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return paths
}

// ReadLazyContent reads one discovered instruction file under the same
// sensitive-file and symlink checks as the baseline prefix, applies the
// per-file budget, and wraps the body as untrusted content. ok is false when
// the file cannot be read or names a sensitive file.
func ReadLazyContent(path string) (body string, ok bool) {
	if permission.SensitivePath(path) {
		return "", false
	}
	data, err := readDocument(path)
	if err != nil {
		return "", false
	}
	trimmed := strings.TrimRight(string(data), "\r\n")
	trimmed, _ = truncateAtLine(trimmed, MaxFileBytes)
	return wrap(true, trimmed, NewNonce()), true
}

func withinRoot(root, dir string) bool {
	rel, err := filepath.Rel(root, dir)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}
