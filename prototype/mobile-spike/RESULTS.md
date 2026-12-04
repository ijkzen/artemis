# Mobile feasibility spike — results

Resolved 2026-12-04 for wayfinder ticket #23, with MyGo **v0.11.1** and its CLI
v0.11.1. Both runs use the throwaway app in this directory.

**Verdict: feasible.** Every piece Artemis' mobile client needs built and ran on
an Android 16 (API 36, arm64) emulator and an iOS 26.3 simulator. The remaining
gaps are device signing (needs an Apple team/profile) and CJK IME composition
(no CJK keyboard on the emulator), both environmental rather than MyGo limits.

## What ran

| Piece | Android 16 emulator | iOS 26.3 simulator |
|---|---|---|
| Build | `mygo build -platform android` | `mygo build -platform ios/simulator` |
| App artifact | 42.8 MB APK (4 ABIs), 18.2 MB AAB | 13.9 MB `.app` |
| arm64-only artifact | 15.3 MB APK, 7.3 MB AAB | — |
| Cold build | 2 m 30 s (Gradle cold); 7–17 s after | 20.5 s cold; 5–12 s after |
| Signed artifact | debug key by default; **release keystore verified** with a generated `upload.jks` (`apksigner`: `CN=Artemis Spike`) | simulator ad hoc; `.ipa` refused without a provisioning profile |
| Startup (app log) | ready 34–50 ms, first frame 55–159 ms | ready 48–56 ms, first frame 174–207 ms |
| Cold Activity start | 286 ms (release), 711–794 ms (debug) | — |
| Idle memory | **PSS 68 MB / RSS 169 MB** (release); Go heap 4.4–7.6 MB | **Go heap 4.5 MB**; simulator process RSS 346 MB (includes UIKit/simulator runtime, not device-representative) |
| SSE over HTTPS | connected; 64 markdown events; reconnects on server kill/restart | same |
| Reconnect | server kill → `reconnecting`, retries; restart → `connected`, events resume (reconnects 3) | same (reconnects 4) |
| 10k virtualized list | `ScrollTo(9499)`: only ~18 rows in the tree | only ~13 rows in the tree |
| Markdown + code | heading, bold, bullets, fenced Go code with Copy, table | same |
| IME | keyboard shown (`mInputShown=true`), text edited through it | software keyboard shown, text edited |
| File picker | DocumentsUI opened; picked `artemis-spike-test.md`; app received a **2183-byte copy** and read its content | `UIDocumentPicker` opened; no file selected (no touch injection into system UI) |
| Background/resume | HOME + relaunch: SSE stayed connected, `activate visible=true`; power suspend/resume did not fire | not tested (no simctl home-button equivalent) |

## Screenshots

- `evidence/android-stream.png`, `evidence/ios-stream.png` — markdown, code, table, SSE status.
- `evidence/android-list.png`, `evidence/ios-list.png` — 10k list.
- `evidence/android-ime.png`, `evidence/ios-ime-keyboard.png` — system keyboard over the text field.
- `evidence/android-picker.png` — Downloads picker with the test file.

## Blockers and caveats

1. **iOS device/App Store signing not verified.** `mygo build -platform ios`
   fails with a clear message until `ios.team` / `ios.provisioningProfile` is
   set and an Apple profile exists. Simulator builds sign ad hoc.
2. **CJK IME composition not exercised.** The emulator has only the Latin
   Gboard and a voice IME; the keyboard and text editing were verified, but not
   pinyin composition. Needs a device or a CJK IME.
3. **System UI is outside the automation socket.** MyGo's automation plugin
   drives app windows only; the native tab bar and the OS file pickers need
   manual taps. In-app buttons were added to switch tabs for the test.
4. **Debug builds add inspector + automation overhead.** The 61 MB debug APK
   and its 79 MB PSS are upper bounds; release numbers are above.
5. **iOS simulator RSS is not a device number**; only the Go heap is comparable.
6. **First-run Xcode setup** had to be completed (`xcodebuild -runFirstLaunch`)
   and an 8.39 GB iOS 26.3.1 runtime downloaded; one-time environment work.

## Reproduce

See `README.md`. The SSE server uses a self-signed certificate and the spike
sets `InsecureSkipVerify`; real Artemis uses pinned self-signed TLS (#7/#21).
