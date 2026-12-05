package worktree

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// includeFile is the file a workspace uses to list the Git-ignored files and
// directories a new worktree should also receive.
const includeFile = ".worktreeinclude"

// copyIncludes copies the workspace's .worktreeinclude matches into the new
// worktree. Only listed paths are copied: a Git-ignored file nobody listed
// stays out. Every source path is resolved through the workspace root and a
// symlink that leaves it is refused.
func (m *Manager) copyIncludes(ctx context.Context, workspaceRoot, destination string) error {
	data, err := os.ReadFile(filepath.Join(workspaceRoot, includeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("worktree: read %s: %w", includeFile, err)
	}
	entries, err := parseIncludes(data)
	if err != nil {
		return err
	}
	src, err := os.OpenRoot(workspaceRoot)
	if err != nil {
		return fmt.Errorf("worktree: open workspace root: %w", err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenRoot(destination)
	if err != nil {
		return fmt.Errorf("worktree: open worktree root: %w", err)
	}
	defer func() { _ = dst.Close() }()

	seen := map[string]bool{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		matches, err := includeMatches(workspaceRoot, entry)
		if err != nil {
			return err
		}
		for _, relative := range matches {
			if seen[relative] {
				continue
			}
			seen[relative] = true
			if err := copyIncludePath(src, dst, workspaceRoot, relative); err != nil {
				return err
			}
		}
	}
	return nil
}

// parseIncludes reads one .worktreeinclude entry per line. Blank lines and
// lines starting with # are ignored. An entry is relative, slash-separated,
// and may use the shell glob characters filepath.Glob understands.
func parseIncludes(data []byte) ([]string, error) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var entries []string
	for scanner.Scan() {
		entry := strings.TrimSpace(scanner.Text())
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		if strings.ContainsAny(entry, "\\\x00") || filepath.IsAbs(entry) ||
			len(entry) >= 2 && entry[1] == ':' {
			return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, entry)
		}
		cleaned := path.Clean(entry)
		if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") ||
			hasGitComponent(cleaned) {
			return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, entry)
		}
		entries = append(entries, cleaned)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("worktree: read %s: %w", includeFile, err)
	}
	return entries, nil
}

// includeMatches expands one include entry to workspace-relative paths. A
// missing literal entry is not an error: an ignored file may not exist in this
// checkout.
func includeMatches(workspaceRoot, entry string) ([]string, error) {
	if !hasGlob(entry) {
		if _, err := os.Lstat(filepath.Join(workspaceRoot, filepath.FromSlash(entry))); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		} else if err != nil {
			return nil, fmt.Errorf("worktree: inspect %s: %w", entry, err)
		}
		return []string{entry}, nil
	}
	pattern := filepath.Join(workspaceRoot, filepath.FromSlash(entry))
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, entry)
	}
	sort.Strings(matches)
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		relative, err := filepath.Rel(workspaceRoot, match)
		if err != nil || relative == "." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
			hasGitComponent(relative) {
			return nil, fmt.Errorf("%w: %q", ErrUnsafeInclude, entry)
		}
		out = append(out, filepath.ToSlash(relative))
	}
	return out, nil
}

// copyIncludePath copies one workspace-relative file or directory. Symlinks
// are resolved first: one that leaves the workspace is refused; one that stays
// inside is copied by content so the worktree does not depend on the source
// checkout.
func copyIncludePath(src, dst *os.Root, workspaceRoot, relative string) error {
	relative = path.Clean(relative)
	if relative == "." || relative == ".." || strings.HasPrefix(relative, "../") || hasGitComponent(relative) {
		return fmt.Errorf("%w: %q", ErrUnsafeInclude, relative)
	}
	sourcePath := filepath.Join(workspaceRoot, filepath.FromSlash(relative))
	canonical, err := filepath.EvalSymlinks(sourcePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("worktree: resolve %s: %w", relative, err)
	}
	if !within(workspaceRoot, canonical) {
		return fmt.Errorf("%w: %q leaves the workspace", ErrUnsafeInclude, relative)
	}
	if resolved, err := filepath.Rel(workspaceRoot, canonical); err == nil && hasGitComponent(resolved) {
		return fmt.Errorf("%w: %q resolves into Git metadata", ErrUnsafeInclude, relative)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return fmt.Errorf("worktree: stat %s: %w", relative, err)
	}
	local := filepath.FromSlash(relative)
	if info.IsDir() {
		mode := info.Mode().Perm()
		if err := dst.MkdirAll(local, mode); err != nil {
			return fmt.Errorf("worktree: create include directory %s: %w", relative, err)
		}
		if err := dst.Chmod(local, mode); err != nil {
			return fmt.Errorf("worktree: set include directory mode %s: %w", relative, err)
		}
		entries, err := os.ReadDir(canonical)
		if err != nil {
			return fmt.Errorf("worktree: list include directory %s: %w", relative, err)
		}
		for _, entry := range entries {
			if entry.Name() == ".git" {
				continue
			}
			if err := copyIncludePath(src, dst, workspaceRoot, path.Join(relative, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", ErrUnsafeInclude, relative)
	}
	if parent := path.Dir(relative); parent != "." {
		if err := dst.MkdirAll(filepath.FromSlash(parent), 0o700); err != nil {
			return fmt.Errorf("worktree: create include parent %s: %w", parent, err)
		}
	}
	if err := dst.Remove(local); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("worktree: replace include file %s: %w", relative, err)
	}
	mode := info.Mode().Perm()
	if mode == 0 {
		mode = 0o600
	}
	file, err := dst.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("worktree: create include file %s: %w", relative, err)
	}
	source, err := src.Open(local)
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("worktree: open include file %s: %w", relative, err)
	}
	_, copyErr := io.Copy(file, source)
	closeSourceErr := source.Close()
	closeErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("worktree: copy include file %s: %w", relative, copyErr)
	}
	if closeSourceErr != nil || closeErr != nil {
		return fmt.Errorf("worktree: close include file %s: %v", relative, errors.Join(closeSourceErr, closeErr))
	}
	if err := dst.Chmod(local, mode); err != nil {
		return fmt.Errorf("worktree: set include file mode %s: %w", relative, err)
	}
	return nil
}

// hasGlob reports whether entry contains a filepath.Glob wildcard.
func hasGlob(entry string) bool {
	return strings.ContainsAny(entry, "*?[")
}

// hasGitComponent reports whether a slash path names Git metadata. It is never
// copied, whatever .worktreeinclude says.
func hasGitComponent(relative string) bool {
	for _, component := range strings.Split(filepath.ToSlash(relative), "/") {
		if strings.EqualFold(component, ".git") {
			return true
		}
	}
	return false
}
