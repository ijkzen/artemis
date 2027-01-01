package daemon

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/ijkzen/artemis/internal/apierr"
	"github.com/ijkzen/artemis/internal/pathjail"
	"github.com/ijkzen/artemis/protocol"
)

// The workspace files API backs the desktop's read-only file tree and file
// viewer. It lists one directory and reads one file's text at a time, both
// inside the workspace root, paged with the repository's cursor convention.
// It never writes and never follows a symlink entry out of the root.

// defaultContentPage and maxContentPage bound one content page in bytes,
// and maxFilePage the listing page in entries.
const (
	defaultContentPage = 64 << 10
	maxContentPage     = 1 << 20
	maxFilePage        = 200
)

// filesJail builds the read-only jail for one workspace's files: every path
// resolves inside the registered root.
func filesJail(root string) (*pathjail.Jail, error) {
	return pathjail.New(pathjail.Options{
		SessionDir:    root,
		WorkspaceRoot: root,
	})
}

// filesPathError is the one invalid-path shape both endpoints answer with.
func filesPathError() error {
	return apierr.New(http.StatusBadRequest, apierr.TypeInvalidRequest,
		"invalid_path", "path is not inside the workspace root")
}

// decodeFileCursor parses a cursor this server issued: an encoded position.
func decodeFileCursor(cursor string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	position, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || position < 0 {
		return 0, errors.New("invalid file cursor")
	}
	return position, nil
}

// encodeFileCursor packs a position into an opaque cursor string.
func encodeFileCursor(position int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(position, 10)))
}

// ListWorkspaceFiles implements GET /api/v1/workspaces/{id}/files.
func (h *Handler) ListWorkspaceFiles(ctx context.Context, params protocol.ListWorkspaceFilesParams) (*protocol.WorkspaceFileList, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.resolveWorkspaceFileRoot(ctx, workspace, params.Root.Or(""), string(params.SessionID.Or("")))
	if err != nil {
		return nil, err
	}
	jail, err := filesJail(root)
	if err != nil {
		return nil, err
	}
	// An absent path defaults to the root; an explicit empty value means
	// the root as well rather than a rejected path.
	path := params.Path.Or(".")
	if path == "" {
		path = "."
	}
	target, err := jail.Resolve(path)
	if err != nil || !target.Exists || !target.IsDir || target.External {
		return nil, filesPathError()
	}
	entries, err := target.ReadDir()
	if err != nil {
		if errors.Is(err, pathjail.ErrNotDirectory) {
			return nil, filesPathError()
		}
		return nil, err
	}
	// Directories first, then files, each name-sorted; the client's tree
	// reads top-down. The cursor is the position in this order.
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	start, err := decodeFileCursor(params.Cursor.Or(""))
	if err != nil {
		return nil, invalidCursor()
	}
	if start > int64(len(entries)) {
		return nil, invalidCursor()
	}
	limit := params.Limit.Or(defaultPageLimit)
	if limit < 1 {
		limit = 1
	}
	if limit > maxFilePage {
		limit = maxFilePage
	}
	end := start + int64(limit)
	if end > int64(len(entries)) {
		end = int64(len(entries))
	}
	list := &protocol.WorkspaceFileList{
		Items: make([]protocol.WorkspaceFileEntry, 0, end-start),
	}
	for _, entry := range entries[start:end] {
		kind := protocol.WorkspaceFileEntryKindFile
		switch {
		case entry.IsLink:
			kind = protocol.WorkspaceFileEntryKindLink
		case entry.IsDir:
			kind = protocol.WorkspaceFileEntryKindDirectory
		}
		list.Items = append(list.Items, protocol.WorkspaceFileEntry{
			Name: entry.Name,
			Kind: kind,
			Size: entry.Size,
		})
	}
	if end < int64(len(entries)) {
		list.NextCursor = protocol.NewOptString(encodeFileCursor(end))
	}
	return list, nil
}

// GetWorkspaceFileContent implements
// GET /api/v1/workspaces/{id}/files/content.
func (h *Handler) GetWorkspaceFileContent(ctx context.Context, params protocol.GetWorkspaceFileContentParams) (*protocol.WorkspaceFileContent, error) {
	workspace, err := h.store.GetWorkspace(ctx, string(params.ID))
	if err != nil {
		return nil, notFound(err, "workspace_not_found", "workspace not found")
	}
	root, err := h.resolveWorkspaceFileRoot(ctx, workspace, params.Root.Or(""), string(params.SessionID.Or("")))
	if err != nil {
		return nil, err
	}
	jail, err := filesJail(root)
	if err != nil {
		return nil, err
	}
	target, err := jail.Resolve(params.Path)
	if err != nil || !target.Exists || target.IsDir || target.External {
		return nil, filesPathError()
	}
	file, _, err := target.Open()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notFound(err, "file_not_found", "file not found")
		}
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, filesPathError()
	}

	offset, err := decodeFileCursor(params.Cursor.Or(""))
	if err != nil || offset < 0 || (offset > 0 && offset >= info.Size()) {
		return nil, invalidCursor()
	}
	limit := int64(params.Limit.Or(defaultContentPage))
	if limit < 1 {
		limit = 1
	}
	if limit > maxContentPage {
		limit = maxContentPage
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	raw := make([]byte, limit)
	read, err := io.ReadFull(file, raw)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	out := &protocol.WorkspaceFileContent{
		Path: strings.TrimPrefix(target.Relative, "./"),
		Size: info.Size(),
		Text: strings.ToValidUTF8(string(raw[:read]), "\uFFFD"),
	}
	if next := offset + int64(read); next < info.Size() && read > 0 {
		out.NextCursor = protocol.NewOptString(encodeFileCursor(next))
	}
	return out, nil
}
