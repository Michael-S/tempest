# M17-19 - ApiSession and legacy WebKey compatibility

Milestone: M17 - Sandstorm parity completion
Plan item: M17.19
Depends on: M6-03a, M6-03b
Blocks: nothing
Size: 3-4 days
Status: implemented

## Context

`capnp/api-session.capnp` and `hack-session.capnp` define the legacy
`ApiSession`/HackSession surface. Tempest implements API tokens through shell
HTTP routes (`internal/server/main/apitokens.go`, `apitoken.go`), and
`ApiSession` has no server implementation of its own: it only extends
`WebSession` with a type id and `Params`/`PowerboxTag` structs, and neither
Tempest nor upstream Sandstorm has a capnp RPC to open an `ApiSession` with a
token, list permitted grains or obtain a `SessionContext` capability. Upstream
Sandstorm's legacy WebKey/API-token client path is HTTP
(`sandstorm_code/src/sandstorm/gateway.c++`): the gateway reads the token from
`Authorization: Bearer`, HTTP `Basic` (token as password) on a dedicated host,
or the legacy `/.sandstorm-token/<token>/<path>` path prefix; it serialises
`ApiSession.Params` (with the client's remote address only under
`X-Sandstorm-Passthrough: address`) and asks the grain's `UiView.newSession`
for session type `ApiSession`, falling back to `WebSession` with `basePath =
"https://sandbox"` when the app refuses. `HackSessionContext`'s obsolete
token-creating methods are removed in the schema.

Before this step Tempest served tokens only by `Authorization: Bearer` on the
root host and the host label at `<token>.<root>` (`M6-03b`), always opened the
app with session type `WebSession` (`getWebSessionWithOptions` in
`internal/server/main/server.go`), ignored `BridgeConfig.apiPath`, and had no
Basic or `/.sandstorm-token/` transport. M17-12 added a provider-side powerbox
`ApiSession` (`internal/server/main/powerbox_api_session.go` wrapping a
provider grain's `WebSession`), claimed by the requesting grain through
`claimRequest`; the consumer-side transport (an app's bridge routing outbound
HTTP to an `ApiSession`) was left to this step. In the sandbox the real
`sandstorm-http-bridge` proxy takes `Authorization: Bearer <token>` and calls
`SandstormApi.restore(token)`, casting the result to `ApiSession`
(`sandstorm_code/src/sandstorm/bridge-proxy.c++`), so the app-facing flow is
entirely `SandstormApi.save` -> bearer token -> `SandstormApi.restore`. A
claimed `apiSessionImpl` was a `WebSession` server only and not saveable through
`SandstormApi.save` (which calls the capability's `AppPersistent.save`);
`restore` only asked the app's `MainView.restore` for grain-owned sturdyRefs.

## Goal

Legacy HTTP API-session/WebKey clients keep working against a server's API
tokens with the same authorization and permission caps as HTTP API tokens, and
an app's `sandstorm-http-bridge` proxy can route outbound HTTP to a claimed
powerbox `ApiSession`.

## Requirements

R1. Token requests open the grain session with the `ApiSession` session type
   and `ApiSession.Params`, using the existing API-token validation, account
   lookup, expiry/revocation/scope/disabled-account checks and delivery forms.
   Pass `ApiSession.Params.remoteAddress` only when the request carries
   `X-Sandstorm-Passthrough: address`, using the real peer address (never a
   header value). Use the package's `BridgeConfig.apiPath` as the session base
   path when non-empty. When the app refuses the `ApiSession` session type,
   retry once with `WebSession` and `basePath = "https://sandbox"`, as
   Sandstorm's gateway does.
R2. Implement session creation for permitted grains through the existing
   `sessionCtxImpl` and permission-cap machinery; never give a legacy session
   broader permissions than its token. A token is never able to use browser
   cookies to widen or replace its scope. Release the `WebSession` reference on
   teardown (grain runtime drop, drop, revocation).
R3. Keep the root-host `/_capnp-api` websocket unreachable through a token (and
   through a stripped legacy path prefix). No token-authenticated capnp grain
   list or session RPC exists upstream; do not invent one.
R4. Accept the legacy WebKey token delivery forms on token hosts only when the
   new live setting `API_TOKEN_LEGACY_AUTH` is on (off by default): HTTP
   `Basic` with the token as the password and the
   `/.sandstorm-token/<token>/<path>` path prefix, stripped before the app sees
   the request with the query string preserved. The presented token must match
   the token host's label and be a host-delivery token. The root host never
   accepts these forms and no query-string token is accepted. Audit refused
   token calls as `apitoken.denied` without the raw token (target is the
   token's full sha256 hex when it resolves, detail is reason + method + path).
   Document unsupported legacy formats (legacy share-link WebKeys,
   query-string tokens).
R5. Implement the consumer-side HTTP exposure of the powerbox `ApiSession`
   capability through `SandstormApi.save`/`restore` so the sandbox bridge
   proxy's bearer flow works: saving a claimed `ApiSession` records a
   `system.PlatformObjectId` sturdyRef and keeps the live capability in a
   per-server registry; restore returns it through a revocable membrane; drop,
   revocation and grain teardown release it. The saved capability is live-only
   (not persisted across a server restart). Tests cover token scope, revoked/
   expired token, disabled account, permission cap, teardown cleanup, legacy
   forms and the platform save/restore round trip. Update
   `doc/develop/api-compat.md`, `doc/powerbox.md` and `doc/configure.md`.

## Design

One authorization helper (`authenticateAPIToken`) serves both delivery forms
and reports a non-secret reason for the denied audit. Token sessions share the
existing web-session cache and permission resolution; the cache key includes
the `apiSession` flag and the passthrough peer address so an ApiSession never
collides with a cookie session and a per-IP passthrough session never shares a
cached WebSession with another client. `ApiSession` inherits `WebSession`'s
method ordinals, so the existing `websession.WebSession_Server` implementations
serve ApiSession calls unchanged.

For consumer-side exposure, `SandstormApi.save` recognises a live platform
`apiSessionImpl` by brand, also when wrapped by the claim's `tiedHook`
membrane. The object id is a canonical `system.PlatformObjectId` struct
(`magic` constant plus a per-capability nonce), stored in the existing
`sturdyRefs.objectId` column under the grain's `ownerType='grain'` row so
repeat saves dedupe and `drop`/`deleted` work unchanged. The live capability
(ref to the claimed tied client) stays in a server map keyed by the nonce; the
entry is registered in the M17-16 capability registry under the same
`(grain, objectId)` key as restored references, so `drop`, grain trash/purge
and server shutdown release everything. `restore` checks the platform marker
before delegating to `MainView.restore`.

## Steps

1. Map schema methods to current APIs and implement token/session lookup
   (turned out to be the HTTP declaration: there are no token methods in the
   schema).
2. Open token sessions with the `ApiSession` session type, `ApiSession.Params`,
   `X-Sandstorm-Passthrough: address`, `BridgeConfig.apiPath`, and the
   WebSession fallback.
3. Add the gated legacy Basic/path-prefix transports and `apitoken.denied`
   audit.
4. Make a claimed `ApiSession` saveable/restorable through `SandstormApi`.
5. Add tests and docs.

## Tests

- `TestAPITokenOpensApiSessionType`.
- `TestAPITokenPassesRemoteAddressWhenRequested`.
- `TestApiSessionFallsBackToWebSession` and
  `TestApiSessionFallsBackOnAppRefusal`.
- `TestAPITokenLegacyAuthDisabledByDefault`.
- `TestLegacyBasicTokenAuth`.
- `TestLegacyPathTokenAuth`.
- `TestAPITokenIgnoresBrowserCookie`.
- `TestAPITokenDeniedAudit`.
- `TestAPITokenSessionReleasedOnClose`.
- `TestPlatformApiSessionSaveRestoreRoundTrip`,
  `TestPlatformApiSessionSaveRefusedWhenRevoked`,
  `TestPlatformApiSessionRevokedByGrainTeardown`,
  `TestPlatformApiSessionDetectedThroughTiedHook`.
- Existing `TestRevokedToken403`, `TestExpiredToken403`,
  `TestDisabledAccountToken403`, `TestTokenPermissionsEnforced`,
  `TestAccountWideTokenChecksPerGrainPermissions`,
  `TestTieToUserCappedByTokenPermissions` cover the remaining named scenarios.

## Legacy import parity

No database schema change; uses existing apiTokens/accounts/grains rows.
Platform saved capabilities reuse `sturdyRefs` with a platform object id and
are live-only (not imported or persisted across restart). Imported bearer
tokens keep working through the same scoped permission rows and now open
`ApiSession` sessions.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
A capability test uses an in-process capnp connection and closes it to assert
no leaked clients (platform save/restore/drop tests are in-process; the
existing M17-16 registry tests cover the open-connection revocation boundary).

## Pitfalls

- An API token with a grain scope must not obtain a shell/account session
  capability for other grains.
- Never accept a token from a query string if logs may record it; if legacy
  requires it, redact at every logging boundary. Upstream's legacy form is the
  `/.sandstorm-token/` path prefix, not a query parameter, and Tempest accepts
  no query-string token.
- Cap'n Proto method names/ordinals are wire contracts; append, never renumber.

## Implementation notes

Implemented on branch `step/M17-19-api-session-and-webkey-compatibility` from
`main` (`d0b6d85`). Design choices were resolved in `design_choices.md` and the
file deleted; the recommendation for every question was accepted (the fourth
question was conditional on a capnp endpoint and did not apply).

What landed:

- `internal/server/main/apitoken.go`
  - `authenticateAPIToken` returns a non-secret refusal reason (used only for
    the denied audit); delivery, revoked, expiry, disabled account and grain
    scope are checked separately with distinct reasons.
  - `recordAPITokenDenied` writes one `apitoken.denied` audit row per refused
    token request (target = full sha256 hex when the presented token resolves
    to an apiTokens row, else empty; detail = folded reason + method + path;
    never the raw token or header). New action constant in `admin.go`.
  - `basicTokenFromRequest`, `legacyPathToken`, `applyLegacyTokenAuth`: HTTP
    Basic (token as password) and `/.sandstorm-token/<token>/<path>` on token
    hosts only, gated by `API_TOKEN_LEGACY_AUTH`; the extracted token must
    equal the host label (constant-time) and be host delivery; the path prefix
    is stripped (query preserved) before the app sees the request. When the
    setting is off, a request carrying either legacy form is refused (403).
  - `apiTokenRemoteAddress`: parses `X-Sandstorm-Passthrough: address` and
    returns the real peer address (`req.RemoteAddr`), never a header value;
    `encodeIPAddress` encodes it into the schema's big-endian layout.
  - `grainAPIPath`: reads the package's `sandstorm-http-bridge-config`
    `apiPath` on demand; errors/absence are treated as empty and never fail the
    request. `serveAPIToken` uses it as `webSessionParams.BasePath`.
  - `serveAPIToken` sets `webSessionOptions{apiSession: true, remoteAddress}`
    for every token request.
- `internal/server/main/server.go`
  - `webSessionOptions.apiSession` / `remoteAddress`; `grainSessionKey` gains
    `apiSession` and `remoteAddress` so token sessions never collide with
    cookie sessions and per-IP passthrough sessions do not share a cached
    session.
  - `getWebSessionWithOptions` default branch snapshots the session context so
    an `ApiSession` attempt and its `WebSession` fallback each get their own
    reference; token sessions call `UiView.newSession` with
    `apisession.ApiSession_TypeID` and `ApiSession.Params` (remote address when
    set), and retry with `websession.WebSession_TypeID` + `basePath =
    "https://sandbox"` when the app refuses.
  - `server` gains `platformSavedMu` / `platformSaved` for the platform
    capability registry.
- `internal/server/main/platform_saved.go` (new)
  - `system.PlatformObjectId` marker (`platformObjectIDMagic` + nonce),
    `registerPlatformSaved`/`releasePlatformSaved`/`platformSavedClient`, and
    `platformApiSessionImpl` (brand walk through `*apiSessionImpl` and the
    claim's `*tiedHook`).
- `internal/capnp/system.capnp`
  - Appended `struct PlatformObjectId { magic @0 :UInt64; nonce @1 :Data; }`
    (new struct, no existing ordinal moved; generated Go is gitignored).
- `internal/server/main/powerbox_api_session.go`
  - `apiSessionImpl.savedNonce` + `platformNonce()`: stable nonce per claimed
    ApiSession so repeated saves dedupe to one sturdyRef row.
- `internal/server/main/sandstorm-api.go`, `schedule.go`
  - `savePersistentCap` recognises a platform `ApiSession` before calling
    `AppPersistent.save`; `savePlatformCap` registers the live tied client,
    builds the platform object id and stores the sturdyRef via the extracted
    `storeSavedObject`; `appSavedObjectID` keeps the existing app path.
  - `Restore` resolves `PlatformObjectId` rows through `restorePlatformCap`
    (server registry -> revocable membrane keyed by object id) instead of
    `MainView.restore`. `drop`/`deleted`/revocation/grain teardown release the
    saved entry through the same M17-16 filter as restored references.
- `capnp/settings.capnp`: appended `API_TOKEN_LEGACY_AUTH` (bool, default
  false, read live). `doc/configure.md` row and `env.sh.example` entry added.
- Docs: `doc/develop/api-compat.md` (publishing/tokens bullet and the two
  powerbox/`ApiSession` rows), `doc/powerbox.md` (manifest HTTP APIs
  consumer-side paragraph).
- Tests: `internal/server/main/apitoken_apisession_test.go` and
  `internal/server/main/platform_saved_test.go` (helpers extended in
  `server_test.go` and `apitoken_serving_test.go`).

Deviations (numbered):

1. **No capnp API-session client endpoint.** The original Goal/R1/R2/R3 named a
   capnp-session implementation, token delivery modes and the six
   `TestApiSession*` tests, but `capnp/api-session.capnp` has no token or
   grain-list methods and upstream Sandstorm has no such RPC either. Per the
   accepted design choice (option A), the legacy compatibility work is HTTP:
   the `ApiSession` session type + `ApiSession.Params`,
   `X-Sandstorm-Passthrough: address`, `BridgeConfig.apiPath`, the `WebSession`
   fallback, the gated Basic/path transports and the denied audit.
   `/_capnp-api` remains cookie-only and token requests to it stay 404 (now
   also after a stripped legacy prefix). The named tests were replaced by the
   HTTP tests above; permission-cap and disabled/revoked/expired coverage
   reuses the existing token tests.
2. **Legacy transport is Basic + path prefix, not a query parameter.**
   Upstream's legacy form is `/.sandstorm-token/<token>/<path>` (plus HTTP
   Basic on dedicated hosts); it has no query-string token. Tempest accepts
   only the two forms, on the token's own host where the presented token must
   match the host label, and refuses both when `API_TOKEN_LEGACY_AUTH` is off.
3. **Fallback keyed on any refusal, like upstream.** The accepted design choice
   said to fall back on `Unimplemented`; a real `sandstorm-http-bridge` without
   an `apiPath` refuses the `ApiSession` session type with a plain failure
   ("Unsupported session type."), which would have broken token requests to
   such apps. The implementation retries `WebSession` on any error from the
   `ApiSession` attempt, matching Sandstorm's gateway catch-all; both an
   `Unimplemented` refusal and a plain failure are covered by tests.
4. **Platform saved capabilities are live-only.** A claimed powerbox
   `ApiSession` cannot be reconstructed after a server/container restart (its
   underlying provider `WebSession` is live-only too), so the marker row lives
   in `sturdyRefs` for dedupe/drop/refcount semantics but `restore` fails with
   "request it again" once the registry entry is gone. This matches M17-12's
   live-only provider sessions and is documented in `doc/develop/api-compat.md`
   and `doc/powerbox.md`.
5. **Platform object id is a marker, not an `AppPersistent` object id.** The
   capability is recognised by brand (through the claim's `tiedHook`) instead
   of asking it to implement `AppPersistent.save`; this keeps the claimed
   capability's refcounting/revocation wrapper intact and avoids a second
   server wrapper around the same `apiSessionImpl`.

Post-step line reference map: `authenticateAPIToken` is at
`internal/server/main/apitoken.go:126`, `serveAPIToken` at `:410`,
`getWebSessionWithOptions` at `internal/server/main/server.go:1219`,
`savePersistentCap` at `internal/server/main/sandstorm-api.go:85`, `Restore` at
`:327`. No database migration; next free migration version stays **26**.
