# Mobile UI feasibility spike — results

Resolved 2026-12-04 for wayfinder ticket [#28](https://github.com/ijkzen/artemis/issues/28).
Throwaway app in this directory; MyGo **v0.11.1** (module and CLI v0.11.1),
Go 1.27.3.

**Verdict: feasible, with four limits to carry into the spec.** The phone
shell, approval sheet, composer, deep-link pairing, secrets, lifecycle and
the width-adaptive tablet shell all ran on both platforms. Live QR decoding
was not driven (no controllable camera feed); the deep-link path was. Three
findings need spec text: `Window.Pop` is called on the pushed child, a push
during the iOS navigation animation can blank the page, and three panes at
the 900 DIP breakpoint are cramped.

## Environments

| Target | Device | Size |
|---|---|---|
| Android | Android 16 (API 36) arm64 emulator, `medium_phone` | 411×914 DIP phone; tablet checked by overriding `wm size`/`wm density` to 1280×491 and 800×971 DIP |
| iOS phone | iPhone 17 Pro, iOS 26.3 simulator | 402×874 DIP |
| iOS tablet | iPad (A16), iOS 26.3 simulator | 820×1180 DIP (portrait) / 1180×820 (landscape) |

The local HTTPS source (`cmd/sse-server`) streams 60 events/s with IDs,
serves `/sync`, `/meta`, `/pair`, `/approvals` (first-wins) and `/upload`.
`InsecureSkipVerify` is prototype-only.

## M1–M9

| # | Item | Result | Evidence |
|---|---|---|---|
| M1 | Pin parity on MyGo v0.11.1: `NewTabs`, `Window.Push/Pop`, `Router.SystemStack`, `mobile.Sheet` detents, `ui/editor.View`, `mobile.Zoomable`, `markdown.Stream`, `mygo.Secrets` | **Pass** | Native tabs and system stacks on both OSes; sheet at 0.5/0.92; editor + zoomable render; push/pop works when the **child** calls `Pop`; secrets in Keychain/keystore |
| M2 | Phone shell: two tabs, server switcher + status dot, workspace→sessions→session stack, portrait lock, Android back, iOS edge swipe | **Pass, one manual gap** | Android back key pops; iOS nav bar/back button and stack snapshots render. Android portrait lock came from the device config; iOS Info.plist is portrait-only for iPhone. iOS edge-swipe itself is system UI and was not automatable |
| M3 | Approval sheet: detents, drag dismiss + badge restore, keyboard, 409, screen readers | **Pass, screen readers partial** | 0.5 sheet, swipe-down dismiss, pending chip + tab badge survive, required ask cannot be dismissed, Always disabled, 409 → “Handled on another device”, question options. Tree roles/labels present; no TalkBack/VoiceOver traversal |
| M4 | Composer/IME: CJK on both OSes, return-to-send after composition, photo + file upload | **Pass on iOS CJK; Android CJK untested** | iOS Pinyin: `composing=true`, Space → `你好`, Return during composition did not submit, Return after did (`submit chars=6`). Android: file picker (2,183 B) and photo picker (95,396 B) uploaded; 1 MiB upload with progress in 121 ms. Emulator has no CJK IME |
| M5 | Pairing: QR decode, camera denial, warm/cold deep link | **Partial (decode not driven)** | Camera preview + camera grant/deny; denial shows “Use deep link”; payload validation, `/meta` fingerprint check, `/pair`, token in Secrets and registry `0600`; artemis:// warm and cold on iOS and Android. Live QR frames could not be fed to the emulator/simulator |
| M6 | Secrets/registry: Keychain and Android keystore persistence; registry `0600` | **Pass** | iOS `secret present bytes=16` after relaunch; Android `secret present bytes=16` after force-stop; registry `mode=0600 bytes=216` on both |
| M7 | Lifecycle: suspend/resume reconnect+sync, memory warning, navigation restore, notification banner + tap | **Pass** | Android: save-state → suspend → resume → `resume synced missed=126 ms=124`; `am send-trim-memory` fired OnMemoryWarning. iOS: save-state mid-stream → suspend → resume → `resume synced missed=91 ms=2`. Android banner tapped → `notification click` → session + approval sheet; iOS `notification shown` then `notification click` with same navigation |
| M8 | Tablet shell: 900 DIP breakpoint, three-pane, rotation, right panel, no terminal drawer, Android orientation | **Pass with a density caveat** | Android live switch at 800 DIP (phone/tabs) ↔ 1280 DIP (tablet); iPad 820 → phone, 1180 → tablet three-pane. Terminal absent by the #16 amendment. At 900–975 DIP the content column is ~320 DIP wide |
| M9 | Budgets: cold start, idle memory, streaming CPU, resume | **Mostly pass; simulator limits** | See numbers below. Idle CPU was not isolated because the spike always streams |

## Numbers

| Metric | Budget (#16 §13) | Android 16 emulator | iOS 26.3 simulator |
|---|---|---|---|
| Ready / first frame | ≤ 400 ms | ready 18–25 ms; first frame 97–106 ms | ready 39–69 ms; first frame 112–188 ms |
| Idle memory | PSS ≤ 120 MB Android; footprint ≤ 120 MB iOS device | **TOTAL PSS 81.2 MB** (with SSE streaming); native heap 17.3 MB | RSS 227 MB iPhone / 325 MB iPad; Go heap 3–4 MB (simulator RSS is not device-representative) |
| Streaming CPU | ≤ 25% of one core | **4.3%** (top, 60 events/s) | iPhone 3.3%; iPad 28.2% host CPU (4-pane tablet, simulator overhead) |
| Idle CPU | ≤ 1% | 4.0% while the live stream continues (not a true idle test) | not isolated for the same reason |
| Resume → connected + synced | ≤ 2 s | **124 ms**, 126 missed events | **2 ms**, 91 missed events |
| QR decode → confirmation | ≤ 1 s | not measured (no feed) | not measured (no feed) |

Android memory was measured with `dumpsys meminfo`; CPU with `top -p`. iOS
CPU/RSS are host-process numbers from `ps`, useful only for relative
comparison; the device budgets still need a physical phone and tablet.

## What the spike showed about MyGo v0.11.1

- `mygo.NewTabs` gives UIKit/Material tabs with badges; `Router.SystemStack`
  gives the native bar, back gesture/button, and predictive back on Android.
- `mobile.Sheet` detents `{0.5, 0.92}` and drag-to-dismiss behave as documented;
  a required ask with `NoDismiss` really cannot be dismissed by a swipe.
- `ui.TextInput.Composing()` is the reliable return-to-send guard; the iOS
  Pinyin IME composed and committed without submitting.
- `mygo.Secrets` persists across relaunch (Keychain / Android keystore).
- `mygo.Power.OnSuspend`/`OnResume` fire on both OSes (this contradicts the
  #23 note that Android HOME did not fire them in v0.11.0); `App.OnSaveState`
  runs on background; `OnMemoryWarning` fires on Android low-memory trim.
- `Window.Push` works on both; **`Window.Pop` must be called on the pushed
  child**. Calling the parent's `Pop` logged but left the window open.
- Pushing a second route while the first iOS push is still animating can
  leave the new page blank. Waiting for the animation (or guarding double
  taps during navigation) avoids it.
- The tablet shell is a single window at ≥900 DIP; it can coexist with the
  hidden tab windows. A `ui.Router` must belong to one window only — sharing
  one router between the Sessions window and a hidden tablet window caused
  iOS navigation to render into the wrong surface.

## Blockers and caveats

1. **Live QR decode not demonstrated.** The camera preview and permission
   paths work, but neither the Android emulator's virtual scene nor the iOS
   simulator exposes a controllable camera feed. Replacing the emulator's
   `poster.png`/`default.mp4` assets had no effect (the scene is embedded).
   The deep-link fallback is fully proven; a physical-camera QR pass stays a
   release-checklist item.
2. **iOS custom-scheme confirmation.** `openurl`/Safari shows “Open in
   ‘Artemis Mobile UI Spike’?” before delivering the link. Cold delivery
   works after that tap; a QR-to-link handoff from another app may not prompt
   (untested). The onboarding copy should expect one confirmation tap.
3. **Simulator numbers are not device numbers.** iOS RSS and host CPU include
   the simulator runtime; only the Go heap and relative trends are meaningful.
   Android PSS is representative of the emulator, not a Pixel.
4. **True idle CPU not measured.** The spike's Sessions page always renders a
   live SSE transcript, so the 1% idle budget needs a separate test with the
   stream paused or no session focused.
5. **Android CJK IME absent.** The emulator only ships Latin and voice IMEs;
   CJK composition passed on iOS and remains a physical-device check on
   Android.
6. **Tablet density at the low end.** At 900–975 DIP, rail 62 + sidebar 270 +
   right panel 320 leaves ~320 DIP for the transcript. The right panel should
   collapse below ~1100 DIP (or the desktop spec's 240/280 minimums should be
   the defaults) before calling the tablet shell done.
7. **Screen-reader traversal not run.** The automation tree is the same tree
   assistive technology reads (roles, labels, values), but no VoiceOver/
   TalkBack pass was performed.
8. **Android notification prompt not exercised.** POST_NOTIFICATIONS was
   pregranted with `pm grant`; the iOS first-run prompt was exercised and
   accepted. Both platforms then showed and delivered a tap.
9. **No terminal.** Per the #28/#16 amendment, the tablet shell has no
   terminal drawer and the phone has no terminal page; the pane stays a note.

## Reproduce

See `README.md`. The app defaults to `https://10.0.2.2:8443` on Android and
`https://127.0.0.1:8443` on iOS.

## Evidence

Screenshots in `evidence/`:

- `android-phone-root.png`, `android-server-switcher.png`,
  `android-approval-sheet.png`, `android-pending-chip-badge.png`
- `android-camera-denied.png`, `android-camera-preview.png`,
  `android-notification-shade.png`
- `android-tablet-shell.png`, `android-phone-fallback.png`
- `ios-phone-root.png`, `ios-stack-push.png`, `ios-session-page.png`,
  `ios-approval-sheet.png`, `ios-ime-cjk.png`
- `ipad-tablet-shell.png`, `ipad-phone-fallback.png`
