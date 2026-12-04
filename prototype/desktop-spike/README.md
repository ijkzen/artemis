# Desktop UI feasibility spike (PROTOTYPE)

Throwaway spike for wayfinder ticket **#25 — Desktop UI feasibility spike**,
on the amended desktop spec ([#15](https://github.com/ijkzen/artemis/issues/15#issuecomment-7411908869))
and [ADR-0007](https://github.com/ijkzen/artemis/blob/main/docs/adr/0007-one-mygo-ui-stack.md):
**MyGo v0.11.1 standard components only — no Onevra, no third-party UI library.**

The branch is never merged. Results are in [RESULTS.md](RESULTS.md).

## What the app exercises

| Page | Where |
|---|---|
| P1 shell parity | the whole window: rail, sidebar, session content, right Files/Changes/Todos panel, composer, terminal drawer, approval sheet, Cmd/Ctrl+K palette |
| P2 virtualized transcript | `P2` page: 200 turns, `ui.List` with `Key`/`FollowEnd`/`&ui.Smooth`, 50 KB stream at 100 tok/s, prepend 100 older |
| P3 composer/IME | `P3` page: `ui.TextArea` + `OnTextKey`, Enter sends, Shift+Enter newline, Cmd/Ctrl+Enter queues |
| P4 OS integration | `P4` page: tray, notifications, `artemis-dev://pair` parsing, close-to-tray, KeepRunning, single-instance |
| P5 managed artemisd | `P5` page + `cmd/fake-artemisd`: discovery file, health, attach, crash restart, graceful stop |
| P6 provider editor | `P6` page: app-owned form over a JSONC comment-preserving provider write |
| P7 terminal | `P7` page: `plugins/terminal` (libghostty-vt, no cgo) in a real PTY |
| P8 theme/locale/a11y | `P8` page: light/dark, en/zh-Hans, text scale, Reduce Motion, accessible names |

## Run

```sh
# headless checks (P1–P3, P5–P8; P7 downloads libghostty-vt on first run)
go test ./... -v

# the app window (unpackaged: no notifications/deep-link registration)
go run .

# packaged macOS app (notifications, URL scheme, signing)
go run github.com/egoist/mygo/cmd/mygo build
open "dist/darwin-arm64/Artemis Desktop Spike.app"

# packaged smoke test: prints tray/notification state and quits after 2 s
"dist/darwin-arm64/Artemis Desktop Spike.app/Contents/MacOS/Artemis Desktop Spike" -smoke
```

`P5` expects a fake child; build it once:

```sh
go build -o fake-artemisd ./cmd/fake-artemisd
```

Cross-builds (all pass; no cgo):

```sh
GOOS=windows GOARCH=amd64 go build -o /tmp/spike.exe .
GOOS=linux   GOARCH=amd64 go build -o /tmp/spike .
```

## Notes

- The state and artifacts are throwaway; no persistence beyond the P6 temp config.
- `go build` does not embed `mygo.json`; deep-link registration and macOS
  notifications need the packaged bundle from `mygo build`.
- In UI code use `c.Preferences()`, not `mygo.Theme.Preferences()`, which waits
  for `App.Run` and deadlocks a headless test.
- A killed child leaves `server.json`; the supervisor removes it before restart.
