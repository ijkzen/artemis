package daemon

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/searchbin"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
)

// resolveWorkspaceFileRoot resolves the optional `root` query parameter of
// the workspace files endpoints onto an approved root directory: one of the
// workspace's project roots, or (when sessionID is given and belongs to this
// workspace) the session's own directory. Never opens an arbitrary root.
func (h *Handler) resolveWorkspaceFileRoot(ctx context.Context, workspace *state.Workspace, rootParam, sessionIDParam string) (string, error) {
	root := workspace.Root
	if strings.TrimSpace(rootParam) != "" {
		root = state.MatchWorkspaceRoot(workspace, rootParam)
		if root == "" && sessionIDParam != "" {
			if session, err := h.store.GetSession(ctx, sessionIDParam); err == nil &&
				session.WorkspaceID == workspace.ID &&
				sameCleanPath(rootParam, session.Directory) {
				root = session.Directory
			}
		}
		if root == "" {
			return "", apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
				"invalid_root", "root must be one of the workspace's roots")
		}
	}
	if root == "" {
		return "", filesPathError()
	}
	return root, nil
}

func sameCleanPath(a, b string) bool {
	ca := filepath.Clean(a)
	if ca == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(filepath.Clean(b))
	return errA == nil && errB == nil && ra == rb
}

// SearchWorkspaceFiles implements GET /api/v1/workspaces/{id}/files/search.
// It searches files inside one approved project root using bundled ripgrep
// (respecting .gitignore, skipping .git), with a pure-Go fallback when no rg
// binary is installed on this server.
func (h *Handler) SearchWorkspaceFiles(ctx context.Context, params protocol.SearchWorkspaceFilesParams) (*protocol.WorkspaceFileSearchList, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.resolveWorkspaceFileRoot(ctx, workspace, params.Root.Or(""), string(params.SessionID.Or("")))
	if err != nil {
		return nil, err
	}
	if info, statErr := os.Stat(root); statErr != nil || !info.IsDir() {
		// An allowed root that was deleted on disk yields no matches.
		return &protocol.WorkspaceFileSearchList{Items: []protocol.WorkspaceFileSearchEntry{}}, nil
	}
	limit := params.Limit.Or(50)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	query := strings.ToLower(strings.TrimSpace(params.Query.Or("")))
	relPaths, err := listSearchableFiles(ctx, root, h.store.Dir)
	if err != nil {
		return nil, err
	}
	type scoredPath struct {
		rel   string
		score int
	}
	var matches []scoredPath
	for _, rel := range relPaths {
		score, ok := matchFileQuery(strings.ToLower(rel), query)
		if ok {
			matches = append(matches, scoredPath{rel: rel, score: score})
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score < matches[j].score
		}
		if len(matches[i].rel) != len(matches[j].rel) {
			return len(matches[i].rel) < len(matches[j].rel)
		}
		return matches[i].rel < matches[j].rel
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	items := make([]protocol.WorkspaceFileSearchEntry, 0, len(matches))
	for _, m := range matches {
		relSlash := filepath.ToSlash(m.rel)
		items = append(items, protocol.WorkspaceFileSearchEntry{
			Name:         filepath.Base(m.rel),
			Path:         filepath.Join(root, m.rel),
			RelativePath: relSlash,
			Type:         protocol.WorkspaceFileSearchEntryTypeFile,
		})
	}
	return &protocol.WorkspaceFileSearchList{Items: items}, nil
}

// listSearchableFiles returns slash-separated relative file paths under root,
// ignoring .git and respecting .gitignore when bundled rg is available.
func listSearchableFiles(ctx context.Context, root, stateDir string) ([]string, error) {
	searchCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rgPath := filepath.Join(searchbin.BinDir(stateDir), searchbin.LinkName(runtime.GOOS))
	if _, err := os.Stat(rgPath); err != nil {
		if found, lookErr := exec.LookPath("rg"); lookErr == nil {
			rgPath = found
		} else {
			return walkSearchableFiles(searchCtx, root)
		}
	}
	cmd := exec.CommandContext(searchCtx, rgPath,
		"--files", "--hidden", "--null", "--no-messages", "--glob", "!.git")
	cmd.Dir = root
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return walkSearchableFiles(searchCtx, root)
	}
	if err := cmd.Start(); err != nil {
		return walkSearchableFiles(searchCtx, root)
	}
	var out []string
	reader := bufio.NewReaderSize(stdout, 64*1024)
	const maxPaths = 100000
	for len(out) < maxPaths {
		chunk, err := reader.ReadBytes(0)
		if len(chunk) > 0 {
			rel := strings.TrimRight(string(bytes.TrimRight(chunk, "\x00")), "\r\n")
			rel = strings.TrimPrefix(rel, "./")
			if rel != "" {
				out = append(out, rel)
			}
		}
		if err != nil {
			break
		}
	}
	_ = cmd.Wait()
	return out, nil
}

func walkSearchableFiles(ctx context.Context, root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr == nil {
			out = append(out, rel)
		}
		return nil
	})
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	return out, nil
}

// matchFileQuery scores a lowercase relative path against a lowercase query:
// exact substring ranks first (basename hits ahead of deep paths), then fuzzy
// subsequence order. Lower score sorts first.
func matchFileQuery(relLower, query string) (int, bool) {
	if query == "" {
		return 1000, true
	}
	if idx := strings.Index(relLower, query); idx >= 0 {
		score := 10 + idx
		baseIdx := strings.LastIndex(relLower, "/")
		if baseIdx >= 0 && strings.Contains(relLower[baseIdx+1:], query) {
			score -= 8
		}
		return score, true
	}
	// Fuzzy subsequence match.
	qi := 0
	for i := 0; i < len(relLower) && qi < len(query); i++ {
		if relLower[i] == query[qi] {
			qi++
		}
	}
	if qi == len(query) {
		return 500 + len(relLower) - len(query), true
	}
	return 0, false
}
