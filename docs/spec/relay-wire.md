# Relay wire protocol

`artemis-relay` is a self-hosted WSS forwarder: one process serves many
servers, holds no database or traffic payloads, and forwards opaque bytes.
When optional self-enrollment is configured it persists only enrolled server
`token_hash` records in a JSON file (see Operation); otherwise it is stateless. Server and client
legs are outbound-only; end-to-end TLS 1.3 to the server's pinned certificate
runs inside the relay, so the relay never sees plaintext API content, device
tokens, or PTY bytes. The hand-written types live in `protocol/relay`; the
service lives in `internal/relay`.

## Transport

- WSS over HTTP/1.1, TLS 1.3 minimum, subprotocol `artemis-relay.v1`. Data
  paths are binary-only; control paths are JSON text-only. Permessage-deflate
  is disabled: the carried bytes are TLS ciphertext. Requests carrying an
  `Origin` header are refused (native clients only), and there are no
  redirects.
- Every `/v1` request carries `X-Artemis-Relay-Version: 1`. A missing or
  different major is refused with `426 relay_version_unsupported`. The three
  WebSocket routes require the `artemis-relay.v1` subprotocol; the plain-HTTP
  `POST /v1/enroll` route does not.
- The relay terminates its own TLS with its config's certificate. Relay
  certificates are not pinned — links are immutable and rotation must not
  break them — because the inner server pin is the integrity boundary.
  Behind a TLS-terminating proxy the listener serves plain HTTP and
  `trusted_proxies` names whose `X-Forwarded-For` is trusted.

## Identities and credentials

- **Relay ID** `rly_…`: the stable key a server registers with. Not a secret.
- **Server token**: 32 random bytes presented on both server legs; the relay
  stores only its SHA-256 (config: `sha256:` + 64 hex).
- **Relay ticket**: 32 random bytes a client presents on `/v1/connect`, compared
  by SHA-256 in constant time. A `pair` ticket (5 minutes, 8 streams)
  authorizes the pairing claim; a `device` ticket (16 streams) authorizes
  streams for one paired device. Tickets authorize transport only — API calls
  still require the device token inside the end-to-end TLS session.
- **Grant** `grt_…`: the server-owned record behind a ticket, carried on the
  wire as `{grantID, ticketHash (base64url), purpose, expiresAt (unix ms, 0 =
  never), maxStreams}`. The relay stores hashes only, in memory.

## Paths

- `GET /v1/server` — server control. `Authorization: Bearer <serverToken>` and
  `X-Artemis-Relay-ID`. JSON text messages, at most 64 KiB:
  - `hello {relayID, serverID, name, version, relayVersion, grants[]}` — the
    grant list is authoritative: the relay replaces the server's grants with
    it. The relay answers
    `hello_ok {heartbeatMs, smux {version, maxFrameSize, maxStreamBuffer,
    maxReceiveBuffer, keepAliveInterval, keepAliveTimeout}}` and dictates the
    smux settings; smux has no version negotiation and the server must use
    them exactly.
  - `grant.add {grants[]}` — acked per grant with `grant.ack {grantID}`; a
    server returns a QR or claim response only after the ack.
  - `grant.revoke {grantID, closeStreams}` — acked. `closeStreams:false` stops
    new connects and keeps established streams (the pairing claim);
    `closeStreams:true` also closes the grant's streams (device deletion).
  - `goaway {retryAfterMs}` — the relay asks the server to disconnect and
    reconnect.
  - Unknown fields and unknown types are ignored. A duplicated registration
    replaces the older connection, which is closed with `1012
    server_replaced`.
  - Liveness: the relay sends a WebSocket ping every `heartbeatMs` (20 s
    default). Four heartbeats without any frame — text message, ping, or
    pong — close the control leg and its data tunnel on both ends. Pings and
    pongs count toward liveness; closing an unresponsive peer closes TCP
    immediately rather than waiting for a close-frame echo.
- `GET /v1/tunnel` — the server's data tunnel, opened only after `hello_ok`,
  same credentials. The relay wraps the WSS in a `net.Conn` and runs smux v2
  as the client; the server runs smux.Server and accepts streams. One tunnel
  per server; a duplicate replaces the old one and closes its streams.
- `GET /v1/connect` — one raw WSS per client TCP connection,
  `Authorization: Bearer <ticket>` and `X-Artemis-Relay-ID`. The relay
  validates the ticket, reserves slots, opens one smux stream, and only then
  completes the upgrade, so every failure before the stream opens is a normal
  HTTP response in the error envelope. One binary WebSocket message is one
  byte chunk, bounded by 1 MiB; the relay closes a leg that makes no write
  progress for 30 seconds and closes both sides when the second direction
  finishes.

- `POST /v1/enroll` — controlled self-enrollment of a new server identity.
  This is the **only non-WebSocket `/v1` endpoint**: a plain JSON HTTP `POST`
  with `Content-Type: application/json`, `X-Artemis-Relay-Version: 1`, empty
  `Origin`, and `Authorization: Bearer <enrollmentKey>` — **no**
  `Sec-WebSocket-Protocol` header. Body is at most 16 KiB with unknown fields
  rejected: `{ "relayId": "rly_…", "name": "…", "tokenHash": "sha256:<64 lowercase hex>" }`.
  `tokenHash` is the SHA-256 of the server's 32-byte base64url relay token; the
  raw token never crosses this request. Success is `201` with
  `{ "relayId": "rly_…", "created": true }` or `200` with `created: false` on an
  idempotent replay of an identical `(relayId, tokenHash)`. Requires
  `enrollment` configured on the relay; otherwise `403 relay_enrollment_disabled`.

## Refusals

Failures use the documented error envelope `{type, code, message, status?}`:

| Status | Codes |
| ------ | ----- |
| 401 (terminal) | `relay_ticket_invalid`, `relay_ticket_expired`, `relay_ticket_used` |
| 403 (terminal) | `relay_grant_revoked`, `relay_origin_refused` |
| 404 (retryable) | `relay_unknown_server` |
| 429 (retryable, `Retry-After`) | `relay_rate_limited` |
| 503 (retryable, `Retry-After`) | `relay_server_offline`, `relay_tunnel_down`, `relay_not_ready`, `relay_capacity` |
| 426 | `relay_version_unsupported` |

A `used` pair ticket means the pairing was already claimed; a revoked device
grant means the device was deleted. Both are terminal for the client. A
carried `Origin` header means a browser, and the relay serves native clients
only: `relay_origin_refused` is terminal too, and the refused request carries
no ticket, so grant semantics must not be implied. 404, 429, 503, and network
errors retry with backoff and honor `Retry-After` (`Retry-After` is a
minimum wait; clients add positive jitter so refused streams do not all
retry on one exact tick).

Enrollment (`POST /v1/enroll`) refusals use the same JSON error envelope and
version-header rules, with these additional codes:

| Status | Codes |
| ------ | ----- |
| 400 | `relay_enroll_invalid` (malformed JSON, unknown fields, >16 KiB, bad `relayId`/`tokenHash`, name >64 runes or control characters) |
| 401 | `relay_enrollment_unauthorized` (missing or wrong enrollment bearer key) |
| 403 | `relay_enrollment_disabled` (enrollment not configured), `relay_origin_refused` (`Origin` header present) |
| 405 | `method_not_allowed` (method other than `POST`) |
| 409 | `relay_already_enrolled` (`relayId` already enrolled with a different `tokenHash` — never overwrites an existing identity) |
| 429 | `relay_rate_limited` (dedicated per-IP enrollment limit: 20/min, burst 5, applied before body read/auth) |
| 503 | `relay_capacity` (dynamic enrollment count would exceed `max_servers`), `relay_not_ready` |

Clients generating a fresh random 128-bit `relayId` retry a timeout/transport
failure once with the same identity (idempotent `200` on a request the relay
already persisted), and mint a fresh identity on an explicit `409` (bounded).

## Limits

Documented defaults, all configurable under `limits`: 64 streams per server,
16 per grant, 512 global, 128 pending connects, 600 connect attempts per
minute per IP with burst 60, 256 grants per server, 64 KiB control messages,
1 MiB client messages, 10-second handshake and pending timeouts, 30-second
no-progress close.

## Operation

- `artemis-relay --config artemis-relay.jsonc [--check]`. `--check` validates
  the config: unknown keys are refused, and every limit must stay positive.
  Config keys: `listen`, `public_url`, `tls {cert_file, key_file}`,
  `servers [{relay_id, name, token_hash}]`, `enrollment`, `trusted_proxies`,
  `limits`, `metrics {listen}` (default loopback, empty disables), `log`
  `{level, format}`. Static servers register with their configured
  `token_hash`; when `enrollment` is configured, new servers may also
  self-enroll over `POST /v1/enroll` (ADR-0028).
- `enrollment` is optional: `{ "token_file": "/abs/path/key", "store_file": "/abs/path/enrollments.json", "max_servers": 256 }`.
  Paths must be clean absolute paths; `max_servers` defaults to 256 and bounds
  dynamic entries only. `token_file` must be a regular 0600 (or stricter) file
  holding at least 32 trimmed bytes (at least 32 random bytes recommended);
  the relay keeps only its SHA-256 in memory. `--check` validates `token_file`
  and `store_file` existence/permissions/schema when `enrollment` is set, so
  `--check` must run where those mounted paths exist (inside the container).
- Dynamic store schema is `{ "version": 1, "servers": [{ "relay_id", "name", "token_hash" }] }`
  (snake_case keys like relay config). Writes are serialized under `enrollMu`
  and committed to a 0600 sibling temp file → fsync → atomic rename into a
  0700 directory **before** inserting into `s.enrolled`, so a failed write
  leaves memory unchanged and survives container restart. Static `servers`
  load first; a dynamic record whose ID collides with a static ID is skipped
  on startup (warning naming only `relay_id`) and can never overwrite a static
  entry via the API. Persist dynamic store files outside the release/compose
  directory so redeploys do not erase them.
- `/healthz` (liveness) and `/readyz` (config loaded, serving) are
  unauthenticated and detail-free. The Prometheus exposition is served on the
  metrics listener: gauges for connected servers, tunnels, active streams,
  and pending connects; counters for opened/closed streams by reason, bytes
  by direction, connect results, and auth failures; a connect-latency
  histogram. No relay or grant IDs are ever labels.
- Logs are structured `slog`: no authorization values, no tickets, no
  payloads; client IPs are truncated to /24 (IPv4) or /48 (IPv6) outside
  debug level.
- Shutdown: SIGTERM stops accepting, sends `goaway`, closes the legs, and
  drains up to 30 seconds.

## Failure behavior

The server reconnects control and tunnel with exponential backoff and re-syncs
grants in `hello`. Relay restart closes all streams; clients reconnect and the
servers re-register. There is no stream resumption: recovery belongs to HTTP
retries, SSE/log `after`, and PTY reattach, above the relay. A stream pipe on
the leg stays open while both directions are open (so long-lived SSE streams
are not bounded by a fixed lifetime); the 30-second no-progress grace bounds
only the remaining direction after one direction has already ended.
