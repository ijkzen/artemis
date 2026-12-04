# Public Go SDK: a stable facade over an unstable wire client

**Status:** accepted (2026-12-04)

The charter retains "public Go typed client + embeddable Go SDK" as an OpenCode V2 capability, and #20 reserved `sdk/` while making `protocol/` the public wire package. #26 fixes what that promise actually buys a Go caller.

The SDK is **two packages in the one root module**:

- `sdk` — a client facade for driving a server: connection, pairing, direct/relay/in-process transports, typed calls, event streams, approvals, and a run helper.
- `sdk/server` — a narrow embed facade: start a server in-process, get its `http.Handler`, get an authenticated client, shut it down.

The generated ogen client is **not** the public surface. `protocol/` stays public for the schema-derived **data types**, the hand-written event decoder, the version constants, and `protocol/relay` types. The ogen-generated `Client`, `Handler`, `Server`, and request-option types are exported only because they share that package; they are documented as low-level, track the wire schema, and carry no stability promise. `sdk.Client.API()` exposes the configured generated client as an escape hatch for operations the curated facade does not cover.

This follows OpenCode V2 only in contract, not in surface: V2 publishes its generated Effect client as the SDK because its generator emits idiomatic clients. Ogen's client is schema-bound (request structs, response wrappers, no reconnect policy, no typed domain errors), so Artemis wraps it. Copying the generated client as the surface would make every schema rename a public breaking change and leave the #14 reconnect/sync policy outside the SDK.

## The client

One `sdk.Client` owns one server connection. Construction validates config; `Connect(ctx)` performs the `GET /meta` handshake, checks the protocol major and required capabilities, and only then permits authenticated calls. Construction and connection are separate so callers can report readiness and typed failures.

```go
type Config struct {
    Endpoint string        // direct link; ignored when Transport is set
    Token    TokenSource   // required; never stored, never logged
    Pin      [32]byte      // SHA-256 of the server certificate
    Transport http.RoundTripper // relay or in-process transport
    UserAgent string
}

type TokenSource interface {
    Token(ctx context.Context) (string, error)
}

func NewClient(cfg Config) (*Client, error)
func (c *Client) Connect(ctx context.Context) error
func (c *Client) Close() error
func (c *Client) API() *protocol.Client // low-level escape hatch
```

Built-in transports are pinned-TLS direct, relay (#17), and an in-process handler transport. There is no insecure-TLS option and no unauthenticated path: even the in-process transport presents a local device token, so a handler mounted through the SDK is never an auth bypass.

Streams are `iter.Seq2[Event, error]`, not channels (Go 1.23+ range-over-func; the module floor is 1.27.3). No public channels, no callback-only token streams. Two stream shapes:

- `Events(ctx)` — the global SSE fast path. One connection per `Client`, lazily opened and multiplexed to subscribers, bounded per subscriber (4,096 events), with a slow subscriber dropped and told to resync. Volatile: no replay, per #7/#14.
- `WatchSession(ctx, id)` — the gap-free path. A `GET /sessions/{id}/sync` read, then the durable log `after=<watermark>&follow=true`, with #14 backoff (500 ms ×1.5, jitter, 30 s cap), heartbeat watchdog, gap detection, and reconnect that always ends in a full sync. An unknown durable `(type, version)` is terminal for that watch, not silently ignored.

_Amended 2026-12-05, with #33:_ a third public stream, `SessionLog(ctx, id, after, follow)`. It is the raw durable-log read the other two are built on: it replays the events after a sequence, emits one `log.synced` watermark, and with `follow` stays live. It never reconnects, like `Events`. `WatchSession` folds events committed while a client was disconnected into its next sync read, which hides them from a caller that reduces the ledger into a projection of its own; that caller needs the replay.

The convenience layer is `Run(ctx, sessionID, prompt, RunOptions)`: submit an admission, follow the durable log to the terminal execution event, dispatch pending permissions and questions to caller-supplied handlers, and return the final result. A `Run` with no handler for an ask **fails closed** with `ErrApprovalRequired`; the SDK never auto-approves, because #14/#21 forbid it. Low-level `Prompt`, `SessionSync`, `ReplyPermission`, and `ReplyQuestion` remain available for callers that own their loop.

Probe and Pair mirror #14 so a third-party Go client can do what the desktop does — read `/meta`, show the server identity and fingerprint, redeem a pairing code, and return credentials for the caller to store. The SDK stores no tokens, no registry, and no conversation state.

Errors are typed and redacted: `*APIError{Status, Code, Message, RetryAfter}`, `*PinMismatchError`, `*IncompatibleError`, `*AlreadyRepliedError` (carrying the winning decision), and `ErrApprovalRequired`. No error value ever contains a token, a credential, or a server-internal path.

## The embed

`cmd/artemisd` and `sdk/server` share one composition root in `internal/daemon`: config load, state directory, storage, TLS certificate, listener, discovery file, signal handling, and the #8 graceful shutdown. The binary is a thin flag parser over it.

```go
type Options struct {
    StateDir   string
    ConfigPath string        // optional override
    Listen     string        // "" = in-process only
    Logger     *slog.Logger
}

func Start(ctx context.Context, opts Options) (*Server, error)
func (s *Server) Handler() http.Handler
func (s *Server) Endpoint() string
func (s *Server) Client() (*sdk.Client, error)
func (s *Server) Shutdown(ctx context.Context) error
```

Embedding defaults to **no TCP listener**: the in-memory handler transport drives the same handler, as OpenCode's SDK does. A listener is opt-in for integrations that want loopback parity; the discovery file is written only when one exists. Shutdown is idempotent and context-bounded (10 s, #8), with a root context that every SSE stream derives from so a long-lived stream cannot hold shutdown open.

The desktop keeps its **managed child process** (#15): crash isolation, independent updates, and a supervisor that survives UI restarts. `sdk/server` exists for Go integrators, not to replace the desktop process model.

## Internals and boundaries

The connection engine is shared rather than duplicated:

- `internal/clientkit` — pinned-TLS and relay transports, handshake/version check, reconnect state machine, global SSE follower, per-session sync-read/log-attach/gap-fill, and error mapping. No registry, no token persistence, no notifications, no UI projections.
- `internal/clientcore` — what the desktop and mobile apps need on top: server registry, injected `TokenStore`/`Paths`, state projections, revisions, attention intents, and focus management.
- `sdk` — the public facade over `protocol` and `internal/clientkit`; its own minimal state only.
- `sdk/server` — the public facade over `internal/daemon` and the server packages.

Depguard gains the rules the #20 matrix implies: `sdk` may import `protocol` and `internal/clientkit` but never MyGo, the UI packages, or another client's shell; `sdk/server` may import the server-side packages but still never MyGo or the UI packages. `protocol` keeps importing nothing under `internal/`.

## Stability

Two tiers, stated in `sdk` godoc and `docs/sdk/`:

1. **Stable from application v1.0:** the hand-written `sdk` and `sdk/server` exported API. Before v1.0 the package is experimental and may break with a changelog entry; at v1.0 it freezes and follows semver for the module (deprecations get one minor release and a `Deprecated:` note; removal needs a major).
2. **Not promised:** the ogen-generated client, handler, and request-option types, and `Client.API()`. They track the OpenAPI schema; schema additions are compatible, schema breaks require a protocol major.

The SDK major follows the protocol major: `Connect` rejects a different major with `*IncompatibleError`, and the SDK surfaces `426` and `minClientVersion` failures rather than guessing. The SDK reports its own version from build info.

The SDK stays in the root module. A separate module was considered because SDK-only consumers would resolve fewer dependencies, but the charter fixes one module and a submodule could not import the root `internal/` packages the facade is built on without promoting client-kit and daemon to public paths. The mobile split (#16/ADR-0007 era) was forced by a MyGo version divergence, not by convenience; no such constraint exists here. If third-party adoption later makes dependency size or independent API versioning a real problem, splitting `sdk/` and promoting `clientkit/` is a layout move, not a rewrite.

## Docs, examples, tests

- `docs/sdk/README.md` (quickstart, remote and embedded modes, approvals, stability tiers, protocol compatibility) plus godoc; the godoc is the reference, the README is the tour.
- `examples/sdk/embed` and `examples/sdk/remote` are compiled by `make check`; the embedded example starts a server in a temp state dir, lists sessions, and shuts down; the remote example takes endpoint/token/pin flags.
- Tests: unit tests with a fake handler for error mapping and stream framing; integration tests over the in-memory transport for prompt → tool call → permission ask → reply → terminal event, and for reconnect/gap-fill (a transport that fails on schedule); tagged integration tests for real TLS pairing/pin mismatch and the #17 relay loopback.
- No API-surface gate before v1.0. At the v1.0 freeze, add an `apidiff` (or equivalent) check against the previous stable tag to the CI lint job.

## Rejected alternatives

- **Generated client as the public surface** (OpenCode V2's shape): wrong ergonomics for ogen, no reconnect policy, no typed domain errors, and every schema rename becomes a public break.
- **Hand-written SDK types duplicating the schema:** hundreds of types to keep in sync; `protocol` data types are the schema and are already public.
- **A separate `sdk` Go module now:** charter's one-module constraint and the `internal/` import rule; revisit only on real adoption pressure.
- **Channels for event streams:** official Go SDKs converged on iterators; channels hide backpressure and cancellation.
- **Auto-reconnect inside the raw stream:** silently retrying a volatile global SSE misleads callers; `WatchSession` owns reconnection and resumption, `Events` stays honest.
- **TCP-only embedding:** forces port allocation, TLS pinning, and token-file bootstrapping on in-process callers; in-memory transport removes all three.
- **Embedding via the child process:** loses crash isolation and independent updates; that is the desktop's job, not the SDK's.
- **Auto-approve helpers or an unauthenticated local path:** #14/#21 forbid both.
- **Multi-language SDKs:** charter out of scope.

## Sources

Verified 2026-12-04:

- OpenCode V2 SDK: <https://opencode.ai/docs/sdk/>, <https://github.com/anomalyco/opencode/blob/dev/packages/sdk/README.md>, generated-client rules at <https://github.com/anomalyco/opencode/blob/dev/packages/httpapi-codegen/README.md>, shared event fan-out at `packages/client/src/shared-events.ts`.
- Claude Agent SDK (`query()` async generator, `canUseTool` callback, persistent client): <https://code.claude.com/docs/en/agent-sdk/overview>, <https://code.claude.com/docs/en/agent-sdk/typescript>, <https://code.claude.com/docs/en/agent-sdk/python>.
- Codex SDK (JSONL over stdio; `runStreamed` generator): <https://github.com/openai/codex/blob/main/sdk/typescript/README.md>.
- Go range-over-func semantics: <https://go.dev/blog/range-functions>; `go doc iter.Seq2` on Go 1.27.3.
- Go streaming surfaces: Google GenAI `iter.Seq2[*GenerateContentResponse, error]` (<https://github.com/googleapis/go-genai/blob/main/models.go>); OpenAI Go `*Stream[T]` with `Next/Current/Err/Close` (<https://github.com/openai/openai-go/blob/main/README.md>); Anthropic Go `*ssestream.Stream[T]` plus `All() iter.Seq[T]` (<https://github.com/anthropics/anthropic-sdk-go/blob/main/message.go>, `packages/ssestream/ssestream.go`).
- Semver practice: Stripe (<https://docs.stripe.com/sdks/versioning?lang=go>), OpenAI Go (<https://github.com/openai/openai-go/blob/main/README.md>), Go major-version suffixes (<https://go.dev/ref/mod#major-version-suffixes>).
- In-process server patterns: Caddy (`caddy.Load`/`Run`/`Stop`, <https://pkg.go.dev/github.com/caddyserver/caddy/v2>), etcd embed (`StartEtcd`, `ReadyNotify`, `Err`, <https://pkg.go.dev/go.etcd.io/etcd/server/v3/embed>), Prometheus web handler/listener split (<https://pkg.go.dev/github.com/prometheus/prometheus/web>), tsnet listener (<https://pkg.go.dev/tailscale.com/tsnet>), `http.Server.Shutdown` and hijacked/streaming connections (<https://pkg.go.dev/net/http#Server.Shutdown>).
- Prior decisions: charter #1, protocol #7, clientcore #14, desktop #15, relay #17, skeleton #20, security #21, core tools #24.
