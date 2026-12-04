# Two Go modules: desktop and mobile pin different MyGo versions

**Status:** superseded by [ADR-0007](0007-one-mygo-ui-stack.md) (2026-12-04)

The desktop UI is built on Onevra (`source/v0.2026.19`, the newest release), which declares MyGo v0.10.0 and is pinned as a pair because Onevra is a thin composition layer over a 0.x renderer: mixing it with a MyGo it does not declare is unsupported. The mobile client needs MyGo v0.11.1 APIs — `mygo.NewTabs`, `Window.Push`, `ui.Router.SystemStack`, `ui/mobile.Sheet` with detents, and QR decoding in `plugins/camera` — and v0.10.0's camera plugin has no QR support. No Onevra release declares a v0.11 MyGo, and Onevra does not support mobile at all.

The repository therefore holds **two Go modules**: the root module (server, protocol, clientcore, desktop UI) keeps the Onevra/MyGo v0.10.0 pair, and `mobile/` pins MyGo v0.11.1, requiring the root module with a local `replace`. This amends the single-module convention of #20. The split is clean because the dependency rule is **UI → clientcore → protocol** and `clientcore` imports neither MyGo nor Onevra; module paths place mobile under the root, so Go's internal-package rule still lets it import root `internal/...`.

Consequences: the two apps can take MyGo fixes independently, at the cost of a second toolchain in CI and deliberate version drift. When Onevra ships a release built on a v0.11 MyGo, the mobile module can be merged back into the root without moving `clientcore` or the protocol. Mobile ships no shared UI code, only shared client logic.
