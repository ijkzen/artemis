# Mobile feasibility spike (PROTOTYPE)

Throwaway spike for wayfinder ticket **#23 — MyGo mobile feasibility spike**.
It is not production code and this branch is never merged.

Question: can MyGo's mobile backend (iOS/Android, ~2 weeks old) build and run
the pieces Artemis needs — a signed app, SSE streaming over HTTPS, a
virtualized 10k-row list, markdown + code rendering, IME text input, a file
picker, and background/reconnect behavior?

## What the app exercises

| Piece | Where |
|---|---|
| HTTPS SSE + reconnect | `Stream` tab; a Go `net/http` client against the local spike server, exponential backoff, server-restart and resume reconnects |
| Virtualized 10k-row list | `10k List` tab (`ui.List`, jump to row 9,500) |
| Markdown + code | `Stream` tab (`ui/markdown.Stream`: headings, list, table, fenced Go code, math) |
| IME text input | `Stream` tab (`ui.TextInput`; type Chinese/emoji with the system keyboard) |
| File picker | `Stream` tab → `Pick file…` (`mygo.Dialog.Open`, reports the copied file's name/size) |
| Lifecycle | suspend/resume logged and shown; reconnect on resume |
| Startup/heap | `SPIKE first-frame`, `SPIKE heap` log lines |

## Run

```sh
# 1. start the local HTTPS SSE source (self-signed; the app skips verification)
go run ./cmd/sse-server

# 2. build and run on Android (emulator reaches the host at 10.0.2.2)
mygo dev -platform android

# 3. build and run on the iOS simulator (needs an installed iOS runtime)
mygo dev -platform ios
```

The app defaults to `https://10.0.2.2:8443` on Android and
`https://127.0.0.1:8443` on iOS. A physical phone needs the server's LAN
address; change `defaultServerURL` in `main.go` for that run.

Manual production-style builds:

```sh
mygo build -platform android        # dist/android/*.apk and *.aab (debug key without a keystore)
mygo build -platform ios/simulator  # dist/ios-simulator/*.app
mygo build -platform ios            # signed .ipa (needs a team + provisioning profile)
```

## Notes

- The self-signed TLS certificate and `InsecureSkipVerify` exist only to make
  the local spike runnable; real Artemis uses pinned self-signed TLS (ticket #7/#21).
- State is in memory only.
