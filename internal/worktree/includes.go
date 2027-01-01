package worktree

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ijkzen/artemis/internal/state"
)

// includeFile is the file at the source checkout root that lists which
// git-ignored files a new worktree should also receive. Syntax is gitignore,
// not a hand-rolled glob dialect.
const includeFile = ".worktreeinclude"

const (
	// includeListTimeout bounds the gitignore candidate and check-ignore calls.
	includeListTimeout = worktreeListTimeout
	// includeListMaxBytes caps candidate list output so a hostile manifest
	// cannot balloon server memory (ADR-0020).
	includeListMaxBytes = 32 << 20
	// checkIgnoreBatch keeps argv below Windows command line limits.
	checkIgnoreBatch = 100
	// copyConcurrency matches the reference's bounded parallel file copies.
	copyConcurrency = 16
)

// ErrIncludeTooLarge reports an include candidate list above the byte cap.
var ErrIncludeTooLarge = errors.New("worktree: .worktreeinclude file list too large")

// IncludeEntries reads the cleaned pattern lines of .worktreeinclude for
// display in the creation UI (threat model WS-6). Missing file returns nil.
func (m *Manager) IncludeEntries(workspaceRoot string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(workspaceRoot, includeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	entries := make([]string, 0, len(lines))
	seen := map[string]bool{}
	for _, line := range lines {
		entry := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// copyIncludes copies files that are both matched by .worktreeinclude and
// ignored by Git's standard ignore rules from sourceRoot into destination.
// It returns the number of regular files copied. Symlink sources are skipped;
// a destination parent symlink or any unreadable/unwritable file fails the
// entire creation so the caller rolls back the worktree.
func (m *Manager) copyIncludes(ctx context.Context, workspaceRoot, destination string) (int, error) {
	exists, err := fileExistsRegular(filepath.Join(workspaceRoot, includeFile))
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrCopyFailed, includeFile)
	}
	if !exists {
		return 0, nil
	}
	paths, err := m.listIncludedIgnoredFiles(ctx, workspaceRoot)
	if err != nil {
		return 0, err
	}
	if len(paths) == 0 {
		return 0, nil
	}

	src, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return 0, fmt.Errorf("%w: open source root: %v", ErrCopyFailed, err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(destination)
	if err != nil {
		return 0, fmt.Errorf("%w: open destination root: %v", ErrCopyFailed, err)
	}
	defer func() { _ = dst.Close() }()

	var mu sync.Mutex
	copied := 0
	var firstErr error
	jobs := make(chan string)
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for relative := range jobs {
			mu.Lock()
			stop := firstErr != nil
			mu.Unlock()
			if stop {
				continue
			}
			ok, copyErr := copyOneInclude(ctx, src, dst, workspaceRoot, destination, relative)
			mu.Lock()
			if copyErr != nil {
				if firstErr == nil {
					firstErr = copyErr
				}
			} else if ok {
				copied++
			}
			mu.Unlock()
		}
	}
	workers := copyConcurrency
	if workers > len(paths) {
		workers = len(paths)
	}
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go worker()
	}
	for _, rel := range paths {
		jobs <- rel
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return 0, firstErr
	}
	return copied, nil
}

// listIncludedIgnoredFiles computes .worktreeinclude candidates with git
// ls-files and then confirms each batch with git check-ignore so only truly
// git-ignored files are copied and the whole ignored tree is never listed.
func (m *Manager) listIncludedIgnoredFiles(ctx context.Context, workspaceRoot string) ([]string, error) {
	lctx, cancel := context.WithTimeout(ctx, includeListTimeout)
	defer cancel()
	out, err := m.git.runLimit(lctx, workspaceRoot, includeListMaxBytes,
		"ls-files", "--others", "--ignored", "--exclude-from="+includeFile, "-z")
	if err != nil {
		return nil, fmt.Errorf("%w: list .worktreeinclude candidates: %v", ErrCopyFailed, err)
	}
	raw := strings.Split(string(out), "\x00")
	candidates := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, token := range raw {
		if token == "" {
			continue
		}
		rel, ok := cleanIncludeRelative(token)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, token)
		}
		if !seen[rel] {
			seen[rel] = true
			candidates = append(candidates, rel)
		}
	}

	ignored := make([]string, 0, len(candidates))
	for start := 0; start < len(candidates); start += checkIgnoreBatch {
		end := start + checkIgnoreBatch
		if end > len(candidates) {
			end = len(candidates)
		}
		batch := candidates[start:end]
		input := strings.Join(batch, "\x00") + "\x00"
		checked, err := m.git.runStdinLimit(lctx, workspaceRoot, input, includeListMaxBytes, "check-ignore", "--stdin", "-z")
		if err != nil {
			if isGitExitCode(err, 1) {
				continue
			}
			return nil, fmt.Errorf("%w: git check-ignore: %v", ErrCopyFailed, err)
		}
		for _, token := range strings.Split(string(checked), "\x00") {
			if token == "" {
				continue
			}
			rel, ok := cleanIncludeRelative(token)
			if !ok {
				return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, token)
			}
			ignored = append(ignored, rel)
		}
	}
	return ignored, nil
}

func cleanIncludeRelative(token string) (string, bool) {
	if token == "" || strings.ContainsRune(token, 0) || strings.Contains(token, "\\") ||
		strings.HasPrefix(token, "/") || (len(token) >= 2 && token[1] == ':') {
		return "", false
	}
	cleaned := path.Clean(token)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || hasGitComponent(cleaned) {
		return "", false
	}
	return cleaned, true
}

func fileExistsRegular(file string) (bool, error) {
	info, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// copyOneInclude copies one ordinary file without following source symlinks
// and without overwriting an existing destination. os.Root on both ends
// prevents any symlink from writing outside either root.
func copyOneInclude(ctx context.Context, src, dst *os.Root, workspaceRoot, destination, relative string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	local := filepath.FromSlash(relative)
	// Source check via os.Lstat so symlinks themselves are skipped, never followed.
	info, err := os.Lstat(filepath.Join(workspaceRoot, local))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s: %v", ErrCopyFailed, relative, err)
	}
	if !info.Mode().IsRegular() {
		return false, nil
	}

	// Refuse an existing symlink anywhere along the destination parent chain.
	parentRel := path.Dir(relative)
	if parentRel != "." {
		cur := destination
		for _, segment := range strings.Split(parentRel, "/") {
			if segment == "" || segment == "." {
				continue
			}
			cur = filepath.Join(cur, segment)
			pinfo, lerr := os.Lstat(cur)
			if lerr != nil {
				if errors.Is(lerr, fs.ErrNotExist) {
					break
				}
				return false, fmt.Errorf("%w: %s: %v", ErrCopyFailed, relative, lerr)
			}
			if pinfo.Mode()&os.ModeSymlink != 0 {
				return false, fmt.Errorf("%w: %s: parent passes through a symbolic link", ErrCopyFailed, relative)
			}
		}
		if err := dst.MkdirAll(filepath.FromSlash(parentRel), state.DirMode); err != nil {
			return false, fmt.Errorf("%w: mkdir %s: %v", ErrCopyFailed, relative, err)
		}
	}

	file, err := dst.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: create %s: %v", ErrCopyFailed, relative, err)
	}
	// Verify through fstat on an os.Root-opened source handle after open.
	source, err := src.Open(local)
	if err != nil {
		_ = file.Close()
		_ = dst.Remove(local)
		return false, fmt.Errorf("%w: open %s: %v", ErrCopyFailed, relative, err)
	}
	finfo, statErr := source.Stat()
	if statErr != nil || !finfo.Mode().IsRegular() {
		_ = source.Close()
		_ = file.Close()
		_ = dst.Remove(local)
		return false, nil
	}
	_, copyErr := io.Copy(file, source)
	closeSourceErr := source.Close()
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || closeSourceErr != nil {
		_ = dst.Remove(local)
		return false, fmt.Errorf("%w: write %s: %v", ErrCopyFailed, relative, errors.Join(copyErr, closeErr, closeSourceErr))
	}
	if err := dst.Chmod(local, info.Mode().Perm()); err != nil {
		return false, fmt.Errorf("%w: chmod %s: %v", ErrCopyFailed, relative, err)
	}
	return true, nil
}

// hasGitComponent reports whether a slash path names Git metadata.
func hasGitComponent(relative string) bool {
	for _, part := range strings.Split(filepath.ToSlash(relative), "/") {
		if part == ".git" {
			return true
		}
	}
	return false
}
