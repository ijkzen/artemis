# Workspace image media endpoint

`GET /api/v1/workspaces/{id}/files/media` backs transcript image thumbnails and the
lightbox when the image file lives on the Artemis server (remote or relayed
workspaces, or the desktop's managed child).

## Request

- Path parameter: `id` (workspace ID).
- Query parameters:
  - `path` (required, max 4096 chars): workspace-relative image path or an absolute
    path inside the approved root. Supported extensions: `.png`, `.jpg`, `.jpeg`,
    `.gif`, `.webp`, `.bmp`, `.svg` (case-insensitive).
  - `root` (optional): approved project root override (`WorkspaceRootQuery`).
  - `sessionID` (optional): session context allowing `root` to be the session's
    own `Directory` (e.g. a worktree session) (`SessionContextQuery`).

## Response

- `200`: raw image bytes with `Content-Type: application/octet-stream`; decoded by
  content on the client (`ui.DecodeImage`).
- `400`: `invalid_path` (outside root, symlink escape, directory, non-regular file,
  or empty/NUL path), `invalid_root` (unapproved root), or `unsupported_image`
  (extension outside the image list).
- `404`: `workspace_not_found` or `file_not_found`.
- `413`: `image_too_large` past the 20 MiB bound.

## Security and client behavior

Paths resolve through the read-only `pathjail` jail and open through `os.Root`
(`target.Open()`), with `fstat` regular-file and size checks before bounded reads.
Bearer tokens never leave `clientkit`'s connection transport; model-supplied remote
`http(s)` image URLs are fetched by a separate client that never sends server
tokens and caps downloads at 20 MiB and 30 seconds.
