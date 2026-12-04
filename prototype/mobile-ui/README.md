# Mobile UI feasibility spike (PROTOTYPE)

Throwaway spike for wayfinder ticket **#28** — validates the mobile UI spec
([#16](https://github.com/ijkzen/artemis/issues/16)) on MyGo v0.11.1 beyond
what ticket #23 had already proved. Not production code; this branch is
never merged.

Question: do the phone shell, approval sheet, composer/IME, QR + deep-link
pairing, secrets, lifecycle and the width-adaptive tablet shell hold on
MyGo v0.11.1?

## What the app exercises

| Piece | Where |
|---|---|
| Native tabs + stack | Sessions/Settings tabs; `Router.SystemStack` routes `/`, `/workspaces/{id}`, `/sessions/{id}`, `/pairing` |
| Server switcher | “Servers” sheet with status dots, switching, Add server |
| Approval/question sheet | Session page → Approval/Question/Required; detents `{0.5,0.92}`, drag dismiss, pending chip + tab badge, first-wins 409 |
| Composer + uploads | `ui.TextInput` with `ReturnSend` + `Composing()` guard; Photo (imagepicker), File (Dialog.Open), 1 MiB upload with progress |
| Pairing | `plugins/camera` preview + permission denial fallback; `artemis://pair` validation → `/meta` probe → `/pair` → token in `mygo.Secrets` + registry `0600` |
| Secrets | Settings → Write/Read/Delete; persistence after relaunch |
| Lifecycle | `Power.OnSuspend/OnResume`, `App.OnSaveState/RestoredState`, `OnMemoryWarning`, local notification |
| Tablet shell | ≥900 DIP: server rail + sidebar + content + Files/Changes/Todos panel; below: phone shell |
| Pinned widgets | Settings → `ui/editor.View`, `mobile.Zoomable`, `Window.Push/Pop` |

The local HTTPS server stands in for `artemisd`: 60 SSE events/s with IDs,
`/sync` gap fill, first-wins approvals, `/meta`/`/pair`, multipart upload.

## Run

```sh
# 1. local source (self-signed; the app skips verification in this spike)
go run ./cmd/sse-server

# 2. Android: build, install, launch with automation
/tmp/mygo-cli/mygo build -platform android -debug   # or: mygo build -platform android -debug
adb install -r dist/android/artemis-mobile-ui-spike-0.0.1.apk
adb shell "am start -n dev.artemis.mobileui/dev.mygo.MyGoActivity --es mygo.env 'MYGO_AUTOMATION=@mui'"
adb forward tcp:9000 localabstract:mui
mygo-automation open --socket tcp:localhost:9000

# 3. iOS simulator
mygo build -platform ios/simulator -debug
xcrun simctl install booted "dist/ios-simulator/Artemis Mobile UI Spike.app"
SIMCTL_CHILD_MYGO_AUTOMATION=/tmp/mui-ios.sock \
  xcrun simctl launch --console booted dev.artemis.mobileui
mygo-automation open --socket /tmp/mui-ios.sock
```

`mygo` and `mygo-automation` must be v0.11.1 (the module pins it). The app
uses `dev.artemis.mobileui`; `mygo build -debug` keeps the automation plugin.

Android reaches the Mac at `10.0.2.2:8443`; the iOS simulator at
`127.0.0.1:8443`. The deep-link payload for the host is printed in Settings →
Pairing and by `Paste test payload`.

## Files

- `app.go` — state, windows, lifecycle, registry, secrets bootstrap
- `phone.go` — tabs, router routes, workspace/session lists, server sheet
- `tablet.go` — width-adaptive three-pane shell
- `views.go` — transcript, composer, approval sheet, details — transcript, composer, approval sheet, details
- `settings.go` — M6/M7/M9 debug surfaces and M1 widgets
- `pairing.go` — payload validation, camera, probe/pair, registry
- `server.go` — SSE + sync + approvals + uploads
- `cmd/sse-server` — throwaway HTTPS source
- `RESULTS.md` — the verdict, numbers, and caveats
- `evidence/` — screenshots from both platforms
