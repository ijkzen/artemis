# One MyGo UI stack: both clients on MyGo standard components

**Status:** accepted (2026-12-04)

The user decided that Artemis uses **no third-party UI component library**. A survey of the MyGo ecosystem found no library that supports both desktop and mobile: Awesome MyGo lists 28 UI libraries and none carries a mobile/Android/iOS tag; Onevra, Lobe MyGo, and frostui all describe themselves as desktop-only, and the one MyGo app shipping Android (`21stware/bowel`) uses Flutter there. The fallback the user specified is MyGo's own standard components: `ui` for desktop and `ui/mobile` for the mobile shells.

This supersedes [ADR-0004](0004-two-go-modules-desktop-and-mobile.md). ADR-0004 kept Onevra on desktop and split the repository into two Go modules because Onevra `source/v0.2026.19` pins MyGo v0.10.0 while the mobile client needs MyGo v0.11.1 APIs (`mygo.NewTabs`, `Window.Push`, `ui.Router.SystemStack`, `ui/mobile.Sheet`, QR decoding in `plugins/camera`). With Onevra gone, both clients pin **MyGo v0.11.1** and the version divergence disappears.

The repository returns to **one Go module** (the convention of #20): server, protocol, `clientcore`, desktop UI, and the mobile app all live in the root module, with mobile as a subdirectory and GOOS build tags on the platform-specific code. The dependency rule stays **UI → clientcore → protocol**; `clientcore` imports neither MyGo nor `ui`.

Consequences:

- The desktop shell, chat turn chrome, composer, approval sheet, command palette, settings window, and provider editor are **app-owned widgets** in `internal/ui` (with reusable pieces in `internal/ui/components`), built from MyGo `ui` primitives. There is no `internal/ui/kit` wrapper layer and no upstream component churn.
- Icons are vendored (Lucide SVG paths, ISC/MIT) under `internal/ui/icons` and rendered with `ui.SVG`; light/dark palettes are app-owned `ui.Theme` values; accessibility labels, focus order, and announcements are app-owned.
- One toolchain in CI, one MyGo version to upgrade, and no Onevra/MyGo joint-upgrade task. The cost is that desktop chrome the library used to provide is now implementation work, and every platform's native behavior (tray, notifications, deep links, IME, terminal) is verified by the desktop spike and release checklist.
- Mobile keeps `ui/mobile` shells and shares only client logic and protocol with desktop; no UI code is shared across the two form factors.
