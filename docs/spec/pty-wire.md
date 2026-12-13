# PTY wire protocol

Status: locked with [ticket #39](https://github.com/ijkzen/artemis/issues/39).
This document is the hand-written half of the protocol: the PTY WebSocket and
the HTTP exchanges around it. The REST operations are in
[`api/openapi.yaml`](../../api/openapi.yaml); this document wins for frames,
close codes, replay, and the attach ticket.

PTYs are workspace-owned and memory-only. They exist for the desktop terminal
drawer; the model has no PTY tool. A PTY survives a client detaching. Deleting
its session clears the association but does not kill the PTY, because the
workspace owns it; deleting the workspace kills it. A server restart drops
every PTY.

## 1. Lifecycle

1. `POST /api/v1/workspaces/{id}/ptys` starts a PTY. The body optionally names
   a session (whose directory becomes the working directory), a title, a
   one-shot `command`, and the initial `cols`/`rows` (default `80`/`24`).
   Without `command` the PTY runs an interactive shell.
2. `GET /api/v1/workspaces/{id}/ptys` lists the workspace's PTYs, newest first;
   `?sessionID=` narrows the list. `GET .../ptys/{ptyID}` reads one.
3. `POST .../ptys/{ptyID}/resize` applies a window size over **HTTP**, never
   over the WebSocket.
4. `POST .../ptys/{ptyID}/attach` returns a single-use attach token:
   `{token, expiresAt, wsPath}`. The token expires after 60 seconds and is
   consumed by one WebSocket connection.
5. `DELETE .../ptys/{ptyID}` terminates the process group and removes the PTY.

Limits: eight PTYs per workspace and sixteen server-wide; a create above
either returns `429 pty_limit`. A platform that cannot allocate a PTY returns
`501 pty_unsupported`.

## 2. Attach ticket

- The token is 32 random bytes, base64url-encoded. It is a secret and is never
  written to the database or logs.
- `wsPath` is `/api/v1/ptys/attach?token=<token>`.
- The attach route is **outside** the bearer-token middleware: a WebSocket
  client cannot always set an `Authorization` header. The ticket is the
  credential for that one connection.
- Redemption is atomic and deletes the ticket before the upgrade, so a second
  connection with the same token is refused. An unknown, expired, or reused
  token gets `401 invalid_attach_token` as the normal JSON error envelope and
  no upgrade.
- A request carrying an `Origin` header is refused with `403
  forbidden_origin`; native clients must not send one.
- The WebSocket runs over the server's pinned TLS 1.3 certificate, like every
  other connection. There is no plaintext or unpinned PTY path.

## 3. WebSocket

The wire is RFC 6455 over HTTP/1.1. Text frames carry terminal bytes. The
server never masks; client frames must be masked.

### 3.1 Replay

On attach the server sends, in order:

1. Zero or more **text frames** holding the replay ring in 64 KiB chunks.
   Chunks are aligned to UTF-8 rune boundaries and invalid bytes become
   U+FFFD. The ring holds the last 2 MiB of output, so a reattach always sees
   the recent terminal state.
2. Exactly one **cursor frame**: a text frame whose payload is a single
   `0x00` byte. It marks the end of replay; everything after it is live.

Live output follows as text frames of at most 32 KiB. A multi-byte character
split across a read is held back and sent with the next frame, so the text is
never corrupted. There is no sequence number and no client-side resume: a
client that missed output reattaches with a new ticket and replays the ring.

If the PTY already exited, the server replays, sends the cursor frame, and
closes with `1000`.

### 3.2 Input

Client **text frames** are written to the PTY as-is. Binary frames are
accepted and treated the same way for robustness. One message may carry at
most 1 MiB. Input does not need approval and never reaches the model.

The client does not resize over the WebSocket; resize is HTTP. The shell's
line discipline handles echo and editing.

### 3.3 Liveness

The server answers a client `ping` with a `pong` carrying the same payload. It
does not send periodic pings; an idle terminal is normal.

## 4. Close codes

| Code | Meaning |
|---|---|
| `1000` | Normal: the client detached, the PTY process exited, or the PTY was deleted. Detaching never kills the PTY. |
| `4404` | The ticket was valid but the PTY no longer exists. |
| `1012` | The server is shutting down. |

An invalid, expired, or reused ticket never reaches a WebSocket: it is a
`401` HTTP response. A protocol violation (unmasked client frame, oversized
message, fragmented control frame) ends the socket without a PTY side effect.

## 5. Environment

A PTY child uses the same sanitized environment builder as shell and jobs,
with `TERM=xterm-256color` instead of `TERM=dumb`; an inherited `NO_COLOR` is
stripped so the terminal is colored.

The interactive shell is the user's own, as the reference terminal's: the
layered configuration's `shell.path` when set, else the login shell
(`$SHELL`), else the platform's usual shell (`/bin/zsh`, `/bin/bash`,
`/bin/sh` on Unix; `pwsh`, `powershell`, `%ComSpec%`, `cmd` on Windows). It
starts without flags on its terminal, so the user's startup files
(`.zshrc`, `.bashrc`) load and bring their prompt, aliases, and PATH. The
agent's `shell` tool is separate: it resolves the configured shell (else
bash then sh) and always runs profile-free, so tool behavior stays
deterministic.

Every PTY child gets its own process group; closing a PTY sends `SIGTERM`,
waits two seconds, then `SIGKILL`.

## 6. Reference implementation

`internal/pty` owns the manager, the Unix PTY allocation, the replay ring, and
the hand-written WebSocket in `internal/pty/websocket.go`. The attach route is
mounted in `internal/daemon` before the bearer-token middleware.
