# RESULTS — desktop UI feasibility spike (#25)

**Date:** 2026-12-04
**Stack:** MyGo v0.11.1, Go 1.27.3, no Onevra. Single Go module per ADR-0007.
**Machine:** macOS 24.6.0 arm64; Go 1.27.3 darwin/arm64.
**Branch:** `prototype/desktop-spike` (throwaway, never merged).

`go test ./...` passes in ~2.2 s (libghostty-vt cached after the first run).

## Verdict

**The MyGo v0.11.1 standard-component stack is feasible for the desktop client.**
No Onevra fallback and no library change are needed. All six desktop targets build
(darwin/windows/linux × amd64/arm64); the shell and every automated spike pass on
macOS. The remaining items are **native smoke checks on real Windows/Linux
hardware** and **human IME/AT passes**, which are release-checklist items, not
stack blockers.

The only fallback kept open is the spec's **minimal VT grid renderer** for
Windows/Linux if the terminal plugin's runtime fails there; it is not needed on
macOS.

## Results

| # | Spike | Result | Evidence |
|---|---|---|---|
| P1 | MyGo standard-component shell parity | **Pass** | Shell built from `ui.Row`/`Column`/`Box`/`List`/`Tabs`/`Modal`/`TextArea`; command palette `ui/command`; `ui/editor.View`/`DiffView`/`ui.Icon`/`ui.DialogBase`/`ui.Modal` compile refs; six targets build; packaged app launched |
| P2 | Virtualized transcript, 200 turns, 50 KB @ 100 tok/s | **Pass (headless)** | `TestP2Transcript`: frame p95 **4.99–5.39 ms** over 120 frames (≤ 16 ms); stick-to-bottom held; prepend 100 older kept the anchor turn id; 300 turns after prepend |
| P3 | Composer/IME, Enter/Shift+Enter, queue | **Pass (headless)** | `TestP3ComposerIME`: `Compose("にほん")` + Enter sent nothing; Enter after composition sent `hello`. `TestP3Queue`: Cmd+Enter queued. CJK IME on real macOS still a human check |
| P4 | Tray, notifications, deep links, lifecycle | **Partial — automated parts pass** | Packaged app: `notifications=true`, `tray=true`, `artemis-dev` scheme registered (no error). `TestP4PairLink`: scheme/version/https-or-loopback/code/fingerprint validation passes; bad links rejected. Remaining manual: tray menu/click, notification click, close-to-tray, Dock activate, cold/warm link, second-instance forwarding, KeepRunning while hidden |
| P5 | Managed artemisd | **Pass** | `TestP5ManagedServer`: spawn → `server.json` (0600, atomic) → `/health` → crash (SIGKILL) → restart with a new pid → SIGTERM removed the discovery file; attach after stop fails. Plain HTTP here; TLS/token is implementation |
| P6 | Provider editor / JSONC write | **Pass (primitive)** | `TestP6ProviderJSONC`: two saves, **4/4 comments preserved**, result parses, `existing` and `custom-openai` both present; `409 config_revision_conflict` path simulated. Form wires MyGo inputs; real write API belongs to the server |
| P7 | Terminal plugin | **Pass on macOS** | `TestP7Terminal`: libghostty-vt loaded (darwin-arm64, first-run download 77 s; cached after), PTY ran `/bin/sh -c 'printf terminal-spike-ok'`, 80×24, exit 0, text matched. Plugin manifest ships 6 platform-arch libraries (darwin/linux/windows × amd64/arm64, no cgo); **Windows/Linux runtime is manual** |
| P8 | Theme, locale, accessibility | **Pass (headless)** | `TestP8ThemeLocaleA11y`: dark theme + `zh-Hans` + text scale 1.5 + high contrast + Reduce Motion rendered; icon-only control found by accessible name `Close panel`. VoiceOver/NVDA/Orca traversal is manual |

## Build matrix

| Target | Result |
|---|---|
| darwin/arm64 | build OK; app launched (`-smoke`) |
| darwin/amd64 | build OK |
| windows/amd64 | build OK |
| windows/arm64 | build OK |
| linux/amd64 | build OK |
| linux/arm64 | build OK |

## Findings for implementation

1. **Packaging changes behavior.** `go build` produces a binary that cannot
   register `artemis-dev` and reports `NotificationsSupported()=false`. The
   packaged `mygo build` bundle reports both true. The desktop spec's
   "macOS notifications require a packaged app" is confirmed; the dev loop
   must use `mygo dev`/`mygo build` for P4.
2. **`c.Preferences()`, not `mygo.Theme.Preferences()`, in views.**
   The latter waits for `App.Run` and deadlocked a headless tester; `Context`
   already carries the desktop preferences.
3. **Stale discovery files.** SIGKILL leaves `server.json`; the supervisor must
   remove or ignore it before restart, or it probes a dead endpoint. The real
   `artemis` should also verify the pid/instance before attaching.
4. **Terminal packaging.** The plugin downloads libghostty-vt under `go test`/
   `go run` (77 s first run, SHA-256 checked). CI must pre-seed or skip the
   runtime test; `mygo build` embeds the library into the app.
5. **The shell is cheap.** The rail/sidebar/content/right-panel/composer/
   drawer/sheet plus palette fit in ~700 lines of app code; `ui.List` handled
   the transcript without tuning. The fallback/containment layer Onevra would
   have needed is not missed.
6. **Virtualized turn rows need a keyed List.** `ui.List`'s `Key` is what makes
   prepend anchoring work; `FollowEnd` + `&ui.Smooth` gives stick-to-bottom.
   Selection survival across streaming is app-owned (text nodes are rebuilt
   only for the open markdown block) and was not exercised by the headless
   test.
7. **`TextArea.OnTextKey` is the composer seam.** Enter during IME composition
   is consumed by the input before `OnTextKey`; Enter afterwards reaches the
   callback. This is exactly the spec's send rule.

## Manual checklist still owed (native, per OS)

- **macOS:** tray menu and attention icon; notification permission + click
  (warm/cold); close-to-tray then Dock activate; `open artemis-dev://pair?...`
  warm and cold; second-instance forwarding; CJK IME in the composer;
  VoiceOver pass; hidden-window streaming with KeepRunning.
- **Windows 10/11:** tray (notification area/overflow), notifications,
  `HKCU\Software\Classes` deep link, single-instance forwarding, IME,
  NVDA, terminal runtime.
- **Linux (GTK3/WebKitGTK 4.1, AppIndicator):** tray caveat (`Bounds` empty),
  D-Bus notifications, `.desktop` scheme registration, Orca, Wayland/X11,
  terminal runtime.
