# Artemis Go SDK

Two packages in the root module:

- `github.com/ijkzen/artemis/sdk` — a client for driving one Artemis server.
- `github.com/ijkzen/artemis/sdk/server` — an in-process embed facade that starts
  the same composition root as `cmd/artemisd`.

The godoc is the reference; ADR-0008 is the design rationale.

## Remote server

```go
pin, err := protocol.ParseFingerprint("sha256:...") // from the pairing QR
if err != nil {
	return err
}

client, err := sdk.NewClient(sdk.Config{
	Endpoint: "https://192.0.2.10:7443",
	Pin:      pin,
	Token:    sdk.StaticToken(loadToken()),
})
if err != nil {
	return err
}
defer client.Close()

if err := client.Connect(ctx); err != nil {
	return err
}
meta := client.Meta()
fmt.Println(meta.ProtocolVersion, meta.ServerVersion)
```

`NewClient` validates the configuration; `Connect` performs the `GET /meta`
handshake. Only after a successful handshake are authenticated calls allowed.
The low-level generated client is available through `Client.API()` for
operations the curated facade does not cover; it carries no stability promise.

There is no insecure-TLS option. A direct connection requires an `https`
endpoint and a certificate pin. The pin is checked in `VerifyConnection`, so it
applies to resumed TLS sessions too, and a mismatch is terminal — re-pair
instead of retrying.

`Connect` returns typed failures:

| Error | Meaning |
|---|---|
| `*sdk.PinMismatchError` | The presented certificate or the `/meta` fingerprint does not match the pin. |
| `*sdk.IncompatibleError` | The server's protocol major differs, or it requires a newer client. |
| `*sdk.MissingCapabilityError` | `RequiredCapabilities` are not all advertised. |
| `*sdk.APIError` | A non-success HTTP response, with status, code, and message. |

Tokens come from a `TokenSource`, are requested per call, and are never stored,
logged, or placed in a URL.

## Embedded server

```go
srv, err := server.Start(ctx, server.Options{StateDir: dir})
if err != nil {
	return err
}
defer srv.Shutdown(context.Background())

client, err := srv.Client()
if err != nil {
	return err
}
fmt.Println(client.Meta().ProtocolVersion)
```

Embedding defaults to no TCP listener: the client speaks to the same handler
over an in-memory transport, and even that path presents the local bearer
token. `Options.Listen` is opt-in for loopback parity; only then is a
`server.json` discovery file written with the endpoint and pin. `Shutdown` is
idempotent and bounded by 10 seconds.

## Workspaces, sessions, and events

A workspace is an explicitly registered directory, one per canonical path.
Registering the same root twice fails with `409 workspace_exists`, and
deleting a workspace removes only Artemis-managed data, never the root or its
files. A session belongs to one workspace and records every change in a
durable per-session event log with monotonic sequence numbers.

```go
workspace, err := client.CreateWorkspace(ctx, "/Users/me/repo")
session, err := client.CreateSession(ctx, sdk.CreateSessionRequest{
	WorkspaceID: workspace.ID,
	Title:       "Refactor",
})
_, err = client.RenameSession(ctx, session.ID, "Refactor the scheduler")
```

`ListWorkspaces` and `ListSessions` page with an opaque cursor. Failures are
`*sdk.APIError` values carrying the server's stable `Code`, such as
`workspace_exists` or `session_not_found`.

Events are read three ways, one per job:

- `SessionSync` returns the session record and the watermark its log is
  complete to. It is a consistent read, not a stream.
- `SessionLog(ctx, id, after, follow)` replays the durable events after
  `after`, emits exactly one `log.synced` control event carrying the
  watermark, and with `follow` keeps delivering live events until the session
  is deleted. It does not reconnect.
- `WatchSession(ctx, id, opts)` is the gap-free way to follow a session. It
  performs a sync read, attaches the log at the read's watermark, and after
  any drop, stall, or gap performs a fresh sync read and attaches again. Apply
  every `OnSync` sync read and every event in the order delivered and nothing
  is missed or repeated.

`Events(ctx)` is the global feed: a volatile notice that something happened,
scoped to its workspace and session. It starts live, never replays, and is
never the ledger. After a disconnect, rebuild from `SessionSync` and
`SessionLog`, or use `WatchSession`.

Streams are `iter.Seq2[protocol.EventEnvelope, error]` iterators that end
with the error that stopped them: an `*sdk.APIError` when the server refuses
the stream, `sdk.ErrStreamStalled` when the connection goes silent,
`sdk.ErrMalformedEvent` for a protocol violation, or an
`*sdk.UnknownEventVersionError` when a known event type arrives at a version
this SDK cannot interpret. An event type this SDK has never heard of is
delivered as-is, and unknown fields are ignored, so a newer server's additions
pass through an older client.

## Stability

Before application v1.0, the hand-written `sdk` and `sdk/server` API is
experimental and may change with a changelog entry. At v1.0 it freezes and
follows semver for the module. The generated `protocol` client, handler, and
request-option types, and `Client.API()`, are low-level and never covered by the
stability promise. The SDK major follows the protocol major.
