// Package pathjail is the single path resolver and access package for every
// file-touching tool. It canonicalizes a requested path, classifies it
// against the session's trusted roots, and opens it through os.Root so a
// symlink swapped in after the permission check cannot escape the root it was
// checked against.
//
// The jail is a gate, not a sandbox: it keeps tool paths inside a resolved
// directory tree, but a same-user process can still move files underneath it.
package pathjail

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Resolution errors, matched with errors.Is.
var (
	// ErrEmptyPath reports an empty requested path.
	ErrEmptyPath = errors.New("pathjail: empty path")
	// ErrNUL reports a path containing a NUL byte.
	ErrNUL = errors.New("pathjail: path contains a NUL byte")
	// ErrNotLocal reports a path component that is not a local name, such as
	// an empty component or a Windows reserved device name.
	ErrNotLocal = errors.New("pathjail: path is not a local name")
	// ErrEscapesRoot reports an access os.Root refused because the resolved
	// entry points outside the opened root.
	ErrEscapesRoot = errors.New("pathjail: access escapes the root")
	// ErrIsDirectory reports a write targeting a directory.
	ErrIsDirectory = errors.New("pathjail: target is a directory")
)

// RootKind classifies a trusted root.
type RootKind int

const (
	// RootSession is the session directory: the workspace root or a worktree.
	RootSession RootKind = iota
	// RootWorkspace is the registered workspace root.
	RootWorkspace
	// RootReadOnly is an Artemis-owned read-only root such as tool output.
	RootReadOnly
	// RootManagedWritable is a server-managed trusted writable root (e.g. memory).
	RootManagedWritable
	// RootAdditional is one of the session project's additional working
	// directories: a trusted writable root for file and shell cwd checks that
	// is neither the session cwd nor a server-managed memory root.
	RootAdditional
)

// Root is one trusted directory. Roots are matched most-specific first, so a
// session inside a worktree wins over the workspace root.
type Root struct {
	Path string
	Kind RootKind
}

// Options configures a jail. SessionDir and WorkspaceRoot must be absolute
// and canonical; they come from the state store, which canonicalizes them at
// registration.
type Options struct {
	SessionDir    string
	WorkspaceRoot string
	// ExcludeWorkspaceRoot keeps WorkspaceRoot out of the trusted roots and
	// skips canonicalizing it. Managed worktree sessions outside Workspace.Root
	// use this so writes to the main checkout go through external_directory.
	ExcludeWorkspaceRoot bool
	// ReadOnlyRoots are additional trusted roots that tools may read but
	// never write.
	ReadOnlyRoots []string
	// WritableRoots are additional server-managed trusted roots that tools
	// may read and write without external_directory classification. Each
	// target opens through os.Root at the matched root.
	WritableRoots []string
	// AdditionalRoots are the project roots other than the session's working
	// directory (worktree-mapped for worktree sessions). They are trusted
	// writable roots: paths inside them are internal, not external_directory.
	// Non-existent paths canonicalize through their nearest existing parent.
	AdditionalRoots []string
}

// Jail resolves paths for one session.
type Jail struct {
	sessionDir    string
	roots         []Root
	readOnlyRoots map[string]bool
	foldCase      bool
}

// New returns a jail for one session. The session directory and workspace
// root must be absolute.
func New(opts Options) (*Jail, error) {
	sessionDir, err := canonicalDirectory(opts.SessionDir)
	if err != nil {
		return nil, fmt.Errorf("pathjail: session directory: %w", err)
	}
	var workspaceRoot string
	if !opts.ExcludeWorkspaceRoot && opts.WorkspaceRoot != "" {
		workspaceRoot, err = canonicalDirectory(opts.WorkspaceRoot)
		if err != nil {
			// A deleted primary root must not disable a session whose own
			// directory still exists; the workspace root simply stops
			// being a trusted root until it returns.
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("pathjail: workspace root: %w", err)
			}
			workspaceRoot = ""
		}
	}

	jail := &Jail{
		sessionDir:    sessionDir,
		readOnlyRoots: map[string]bool{},
		foldCase:      probeFoldCase(sessionDir),
	}
	seen := map[string]bool{}
	addRoot := func(path string, kind RootKind) {
		if seen[path] {
			return
		}
		seen[path] = true
		jail.roots = append(jail.roots, Root{Path: path, Kind: kind})
	}
	addRoot(sessionDir, RootSession)
	if workspaceRoot != "" {
		addRoot(workspaceRoot, RootWorkspace)
	}
	for _, root := range opts.ReadOnlyRoots {
		canonical, err := canonicalDirectory(root)
		if err != nil {
			// A read-only root that does not exist yet (tool output before
			// the first write) cannot contain anything to read.
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("pathjail: read-only root: %w", err)
		}
		jail.readOnlyRoots[canonical] = true
		addRoot(canonical, RootReadOnly)
	}
	for _, root := range opts.WritableRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("pathjail: writable root: %w", err)
		}
		canonical, _, _, err := canonicalize(filepath.Clean(abs))
		if err != nil {
			return nil, fmt.Errorf("pathjail: writable root: %w", err)
		}
		addRoot(canonical, RootManagedWritable)
	}
	for _, root := range opts.AdditionalRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("pathjail: additional root: %w", err)
		}
		canonical, _, _, err := canonicalize(filepath.Clean(abs))
		if err != nil {
			return nil, fmt.Errorf("pathjail: additional root: %w", err)
		}
		addRoot(canonical, RootAdditional)
	}
	// Match the most specific root first, so a session or read-only root
	// nested inside the workspace root is classified by the tighter boundary.
	sort.SliceStable(jail.roots, func(i, j int) bool {
		return len(jail.roots[i].Path) > len(jail.roots[j].Path)
	})
	return jail, nil
}

// SessionDir returns the canonical session directory.
func (j *Jail) SessionDir() string {
	return j.sessionDir
}

// FoldCase reports whether the session volume compares file names without
// case. It is used to fold path resources for rule matching.
func (j *Jail) FoldCase() bool {
	return j.foldCase
}

// Target is one resolved path and the root it is opened through.
type Target struct {
	// Canonical is the absolute path with every symlink resolved. For a path
	// that does not exist, it is the canonical nearest ancestor plus the
	// literal remainder.
	Canonical string
	// RootPath is the directory the os.Root is opened at: the matching trusted
	// root for an internal path, or the canonical parent for an external one.
	RootPath string
	// Relative is the path inside RootPath, slash-separated.
	Relative string
	// External reports that the path is outside every trusted root.
	External bool
	// ReadOnly reports that the path lives under a read-only trusted root.
	ReadOnly bool
	// Exists reports that the canonical target exists when it was resolved.
	Exists bool
	// IsDir reports that the existing target is a directory.
	IsDir bool

	jail *Jail
}

// Resolve canonicalizes requested and classifies it against the trusted
// roots. A leading "~" or "~/" is expanded; a relative path is resolved
// against the session directory. Absolute paths are accepted.
func (j *Jail) Resolve(requested string) (*Target, error) {
	if err := validateRequested(requested); err != nil {
		return nil, err
	}

	expanded, err := expandHome(requested)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(j.sessionDir, expanded)
	}
	expanded = filepath.Clean(expanded)

	canonical, exists, info, err := canonicalize(expanded)
	if err != nil {
		return nil, err
	}

	target := &Target{Canonical: canonical, Exists: exists, jail: j}
	if info != nil {
		target.IsDir = info.IsDir()
	}

	for _, root := range j.roots {
		relative, ok := relativeWithin(root.Path, canonical, j.foldCase)
		if !ok {
			continue
		}
		target.RootPath = root.Path
		target.Relative = relative
		target.ReadOnly = j.readOnlyRoots[root.Path]
		return target, nil
	}

	target.External = true
	if target.Exists && target.IsDir {
		// The approved boundary for a directory is the directory itself, so
		// the Root opens there and a sibling swapped into the parent can
		// never be reached through it.
		target.RootPath = canonical
		target.Relative = "."
	} else {
		// The approved boundary for a file is its containing directory.
		target.RootPath = filepath.Dir(canonical)
		target.Relative = filepath.Base(canonical)
	}
	return target, nil
}

// Open opens the target through os.Root and returns the file together with
// its verified information. The caller must close the returned file; the
// returned root is closed by Close.
func (t *Target) Open() (*os.File, os.FileInfo, error) {
	root, err := os.OpenRoot(t.RootPath)
	if err != nil {
		return nil, nil, mapError(err)
	}
	defer func() { _ = root.Close() }()

	file, err := root.Open(t.Relative)
	if err != nil {
		return nil, nil, mapError(err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, mapError(err)
	}
	return file, info, nil
}

// Stat opens the target through os.Root and returns its information without
// reading any content. The file is closed before Stat returns.
func (t *Target) Stat() (os.FileInfo, error) {
	file, info, err := t.Open()
	if err != nil {
		return nil, err
	}
	_ = file.Close()
	return info, nil
}

// Info reports the target's type without opening it. Lstat does not open the
// final component, so a FIFO or device cannot block the caller. A caller that
// then opens the file re-checks its type.
func (t *Target) Info() (os.FileInfo, error) {
	root, err := os.OpenRoot(t.RootPath)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(t.Relative)
	if err != nil {
		return nil, mapError(err)
	}
	return info, nil
}

// DirEntry is one directory listing entry, as observed without following
// symlinks.
type DirEntry struct {
	Name   string
	IsDir  bool
	IsLink bool
	// Size is the entry's own size. A directory's size is filesystem
	// metadata, not the sum of its entries.
	Size int64
}

// ReadDir lists the target directory without following symlink entries. The
// target must be a directory.
func (t *Target) ReadDir() ([]DirEntry, error) {
	root, err := os.OpenRoot(t.RootPath)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = root.Close() }()

	dir, err := root.Open(t.Relative)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = dir.Close() }()

	info, err := dir.Stat()
	if err != nil {
		return nil, mapError(err)
	}
	if !info.IsDir() {
		return nil, ErrNotDirectory
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]DirEntry, 0, len(entries))
	for _, entry := range entries {
		kind := entry.Type()
		item := DirEntry{
			Name:   entry.Name(),
			IsDir:  entry.IsDir(),
			IsLink: kind&fs.ModeSymlink != 0,
		}
		// Info is best-effort: a vanished entry still lists, without a size.
		if info, err := entry.Info(); err == nil {
			item.Size = info.Size()
		}
		out = append(out, item)
	}
	return out, nil
}

// ErrNotDirectory reports a directory listing of a non-directory.
var ErrNotDirectory = errors.New("pathjail: not a directory")

// Document resolves a path for a configuration, instruction, or skill
// document read that happens outside any session's jail. It runs the same
// resolution the jail does — local-name validation and full symlink
// resolution — and hands back a Target whose Open reads the resolved file
// through an os.Root opened at its canonical parent, so a link swapped in
// after the check cannot leave the directory the path resolved into. The
// caller classifies the canonical path before opening it; for a document
// that reaches model context that includes the sensitive-file check.
func Document(requested string) (*Target, error) {
	if err := validateRequested(requested); err != nil {
		return nil, err
	}
	expanded, err := expandHome(requested)
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(expanded) {
		absolute, err := filepath.Abs(expanded)
		if err != nil {
			return nil, mapError(err)
		}
		expanded = absolute
	}
	expanded = filepath.Clean(expanded)
	canonical, exists, info, err := canonicalize(expanded)
	if err != nil {
		return nil, err
	}
	target := &Target{Canonical: canonical, Exists: exists}
	if info != nil {
		target.IsDir = info.IsDir()
	}
	if exists && target.IsDir {
		// The approved boundary for a directory is the directory itself.
		target.RootPath = canonical
		target.Relative = "."
	} else {
		// The approved boundary for a file is its containing directory.
		target.RootPath = filepath.Dir(canonical)
		target.Relative = filepath.Base(canonical)
	}
	return target, nil
}

// Sibling returns the target of name inside the same directory as t.
func (t *Target) Sibling(name string) (*Target, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, ErrNotLocal
	}
	parent, err := t.Parent()
	if err != nil {
		return nil, err
	}
	if parent.External {
		return &Target{
			Canonical: filepath.Join(parent.Canonical, name),
			RootPath:  parent.Canonical,
			Relative:  name,
			External:  true,
			jail:      t.jail,
		}, nil
	}
	return &Target{
		Canonical: filepath.Join(parent.Canonical, name),
		RootPath:  parent.RootPath,
		Relative:  filepath.ToSlash(filepath.Join(filepath.FromSlash(parent.Relative), name)),
		ReadOnly:  parent.ReadOnly,
		jail:      t.jail,
	}, nil
}

// Parent returns the target of t's containing directory.
func (t *Target) Parent() (*Target, error) {
	if t.jail == nil {
		return nil, fmt.Errorf("pathjail: target has no jail")
	}
	return t.jail.Resolve(filepath.Dir(t.Canonical))
}

// validateRequested rejects a path that carries no local meaning: NUL bytes,
// Windows drive-relative/UNC forms, reserved device names, alternate data
// streams, and components with trailing dots or spaces. On other platforms
// only NUL is rejected, because every other byte is a legal file name.
func validateRequested(requested string) error {
	if requested == "" {
		return ErrEmptyPath
	}
	if strings.ContainsRune(requested, 0) {
		return ErrNUL
	}
	if runtime.GOOS != "windows" {
		return nil
	}
	if len(requested) >= 2 && isASCIILetter(requested[0]) && requested[1] == ':' &&
		(len(requested) == 2 || !isPathSeparator(requested[2])) {
		return fmt.Errorf("%w: drive-relative path", ErrNotLocal)
	}
	if strings.HasPrefix(requested, `\\`) || strings.HasPrefix(requested, "//") {
		return fmt.Errorf("%w: UNC path", ErrNotLocal)
	}
	volume := filepath.VolumeName(requested)
	for _, component := range strings.FieldsFunc(requested[len(volume):], func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if err := validateWindowsComponent(component); err != nil {
			return err
		}
	}
	return nil
}

// validateWindowsComponent rejects names Windows cannot address as ordinary
// local files.
func validateWindowsComponent(name string) error {
	if name == "" || name == "." || name == ".." {
		return nil
	}
	if strings.ContainsRune(name, ':') {
		return fmt.Errorf("%w: %q is an alternate data stream", ErrNotLocal, name)
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return fmt.Errorf("%w: %q has a trailing dot or space", ErrNotLocal, name)
	}
	base := name
	if index := strings.IndexByte(base, '.'); index >= 0 {
		base = base[:index]
	}
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "CLOCK$",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("%w: %q is a reserved device name", ErrNotLocal, name)
	}
	return nil
}

func isASCIILetter(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isPathSeparator(b byte) bool {
	return b == '/' || b == '\\'
}

// expandHome replaces a leading "~" or "~/" with the user's home directory.
func expandHome(requested string) (string, error) {
	if requested != "~" && !strings.HasPrefix(requested, "~/") && !strings.HasPrefix(requested, `~\`) {
		return requested, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("pathjail: expand home: %w", err)
	}
	if requested == "~" {
		return home, nil
	}
	return filepath.Join(home, requested[2:]), nil
}

// canonicalize resolves every symlink in path, including in the longest
// existing ancestor when the target itself does not exist. It reports whether
// the target exists and its information when it does.
func canonicalize(path string) (string, bool, os.FileInfo, error) {
	ancestor := path
	var remainder []string
	for {
		_, err := os.Lstat(ancestor)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(ancestor)
			if err != nil {
				return "", false, nil, mapError(err)
			}
			canonical := resolved
			for i := len(remainder) - 1; i >= 0; i-- {
				component := remainder[i]
				if component == "" || component == "." || component == ".." {
					return "", false, nil, fmt.Errorf("%w: %q", ErrNotLocal, component)
				}
				canonical = filepath.Join(canonical, component)
			}
			if len(remainder) != 0 {
				return canonical, false, nil, nil
			}
			info, err := os.Stat(canonical)
			if err != nil {
				return "", false, nil, mapError(err)
			}
			return canonical, true, info, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", false, nil, mapError(err)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", false, nil, mapError(err)
		}
		remainder = append(remainder, filepath.Base(ancestor))
		ancestor = parent
	}
}

// canonicalDirectory resolves an existing directory to its canonical absolute
// path.
func canonicalDirectory(dir string) (string, error) {
	if dir == "" {
		return "", ErrEmptyPath
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", mapError(err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", mapError(err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrNotDirectory, canonical)
	}
	return canonical, nil
}

// relativeWithin reports where path sits inside root. Both are canonical
// absolute paths. When the volume compares names without case, a path whose
// prefix differs only in case is still inside the root; the returned relative
// path keeps the path's own case and is opened through a Root at the root's
// canonical case.
func relativeWithin(root, path string, foldCase bool) (string, bool) {
	if within(root, path) {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return "", false
		}
		return filepath.ToSlash(relative), true
	}
	if !foldCase || len(path) < len(root) {
		return "", false
	}
	if len(path) == len(root) {
		if strings.EqualFold(path, root) {
			return ".", true
		}
		return "", false
	}
	separator := string(filepath.Separator)
	if path[len(root)] != separator[0] || !strings.EqualFold(path[:len(root)], root) {
		return "", false
	}
	return filepath.ToSlash(path[len(root)+1:]), true
}

// within reports whether path is root itself or below it. Both are canonical
// absolute paths, so a string-prefix check with a separator boundary is
// exact.
func within(root, path string) bool {
	if path == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(path, prefix)
}

// probeFoldCase reports whether the volume holding dir compares names without
// case. It stats a case-swapped sibling of dir and compares identity, which
// needs no write access.
func probeFoldCase(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil {
		return runtime.GOOS == "windows"
	}
	base := filepath.Base(dir)
	swapped := swapCase(base)
	if swapped == base {
		return runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	}
	other, err := os.Stat(filepath.Join(filepath.Dir(dir), swapped))
	if err != nil {
		return runtime.GOOS == "windows"
	}
	return os.SameFile(info, other)
}

// swapCase flips the case of every letter in s.
func swapCase(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		switch {
		case r >= 'a' && r <= 'z':
			runes[i] = r - 'a' + 'A'
		case r >= 'A' && r <= 'Z':
			runes[i] = r - 'A' + 'a'
		}
	}
	return string(runes)
}

// mapError converts an os file error into the jail's typed errors where the
// cause is meaningful to a tool.
func mapError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	case errors.Is(err, fs.ErrPermission):
		return err
	}
	// os.Root refuses a symlink that leaves its root with a PathError whose
	// text names the escape. There is no typed error for it yet, so match the
	// documented wording and keep the cause.
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && strings.Contains(pathErr.Err.Error(), "escapes") {
		return fmt.Errorf("%w: %w", ErrEscapesRoot, err)
	}
	return err
}
