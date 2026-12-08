package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/protocol"
)

const serverDirectoryLimit = 1000

// ListServerDirectories implements GET /api/v1/server/directories.
func (h *Handler) ListServerDirectories(ctx context.Context, params protocol.ListServerDirectoriesParams) (*protocol.ServerDirectoryList, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path := params.Path.Or("")
	if path == "" {
		path = home
	}
	canonical, err := canonicalServerDirectory(path)
	if err != nil {
		return nil, apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
			"invalid_path", "path must name an existing readable directory")
	}
	entries, err := os.ReadDir(canonical)
	if err != nil {
		return nil, apierr.New(http.StatusForbidden, apierr.TypeForbidden,
			"directory_unavailable", "the server cannot read this directory")
	}
	result := &protocol.ServerDirectoryList{
		Path:  canonical,
		Home:  home,
		Items: make([]protocol.ServerDirectoryEntry, 0),
	}
	parent := filepath.Dir(canonical)
	if parent != canonical {
		result.Parent = protocol.NewOptString(parent)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		full := filepath.Join(canonical, entry.Name())
		info, err := os.Stat(full)
		if err != nil || !info.IsDir() {
			continue
		}
		if len(result.Items) == serverDirectoryLimit {
			result.Truncated = true
			break
		}
		result.Items = append(result.Items, protocol.ServerDirectoryEntry{
			Name:    entry.Name(),
			Path:    full,
			Symlink: entry.Type()&os.ModeSymlink != 0,
		})
	}
	return result, nil
}

func canonicalServerDirectory(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", os.ErrNotExist
	}
	return canonical, nil
}
