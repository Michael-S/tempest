# M4-08 - Remaining WebDAV methods: LOCK, UNLOCK, ACL, OPTIONS

Milestone: M4 - App platform APIs
Plan item: M4.8
Depends on: M4-01
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

`pkg/exp/websession/handler.go:36-73` dispatches:

```go
case "PROPFIND": ... case "PROPPATCH": ... case "MOVE": ... case "COPY": ...
// TODO:
// - lock
// - unlock
// - acl
// - options
default: 405
```

The capnp schema already has the methods (`capnp/web-session.capnp:81-96`):
`lock @12 (path, xmlContent, shallow, context)`, `unlock @13 (path, lockToken,
context)`, `acl @14 (path, xmlContent, context)`, `options @16 (path, context)
-> Options`, plus `report @15` (already routed through the POST-like path).

`Options` returns `davExtensions :List(Text)` (line 612).

So this is a pure handler gap, not a protocol design task.

## Goal

A WebDAV client (Davros, OwnCloud/Nextcloud clients) can LOCK/UNLOCK files, ask
OPTIONS for capabilities, and PROPFIND still advertises what the app supports.
ACL is passed through and its result returned (most apps reject it).

## Requirements

R1. `LOCK`: `doLock` reads the request body (XML lockinfo, may be empty for a
   refresh) and the `Depth` header (`0` or `infinity`); calls
   `Session.Lock(path, xmlContent, shallow, context)`; maps the response with
   the same machinery as `doPropfind` (status codes, headers, body). On success,
   forward the `Lock-Token` response header (it is an app-provided
   `additionalHeaders` entry - verify it survives the response whitelist; if
   not, add `lock-token` to `Response_headerWhitelist` in
   `capnp/web-session.capnp:443-453`). The `Timeout` request header has no
   field in `lock @12`, so it cannot be forwarded; the platform ignores it.
R2. `UNLOCK`: reads the `Lock-Token` request header and passes it to
   `Session.Unlock`. The value is forwarded verbatim, angle brackets included,
   because that is what the reference bridge does (`web-session-bridge.c++`
   copies the header) and what a WebDAV server's own socket would receive;
   real apps (Go `x/net/webdav`, SabreDAV) strip the brackets themselves.
R3. `ACL`: `doAcl` passes the body through; returns the app's response verbatim.
   Do not attempt to interpret ACLs on the platform side.
R4. `OPTIONS`: returns 200 with `DAV` and `Allow` headers derived from
   `Session.Options(path, context)`: `DAV` lists the app's `davClass1/2/3`
   booleans followed by every `davExtensions` token verbatim (`DAV: 1, 2,
   extended-mkcol`), plus `MS-Author-Via: DAV` for Windows clients. Do not
   invent extensions the app did not declare; an app that declares nothing
   gets no `DAV` header.
R5. `Allow` for OPTIONS is the fixed list of the methods this handler
   implements (GET, HEAD, POST, PUT, DELETE, PATCH, PROPFIND, PROPPATCH, MKCOL,
   COPY, MOVE, REPORT, LOCK, UNLOCK, ACL, OPTIONS). Which ones the app "refuses"
   is not observable: a WebSession either implements a method or the call fails
   at request time.
R6. Request body size limits: same as PROPFIND/PROPPATCH (reuse the existing
   constant); reject larger with 413.
R7. `Depth` parsing: `0`, `1`, `infinity`; anything else -> 400.
R8. Errors from the app map through `status-code-maps.go` as usual.

## Design

```go
case "LOCK":    h.doLock(w, req)
case "UNLOCK":  h.doUnlock(w, req)
case "ACL":     h.doAcl(w, req)
case "OPTIONS": h.doOptions(w, req)
```

Each is a near-copy of `doProppatch` with a different session call; factor the
common "build Context, call, render Response" into a helper to avoid four
copies.

## Steps

1. `pkg/exp/websession/handler.go`: dispatch + four methods + helper.
2. `capnp/web-session.capnp`: add `lock-token` to the response whitelist if
   needed (append only; regenerate).
3. `pkg/exp/websession/handler_test.go`: tests.
4. `make build`.

## Tests

- `TestLockForwardsBodyAndDepth`: fake session records args; `Depth: infinity`
  -> `shallow=false`, `Depth: 0` -> `shallow=true`; the XML body is forwarded.
- `TestLockTokenHeaderForwarded`.
- `TestUnlockForwardsLockToken`: the header value reaches `Unlock` verbatim.
- `TestAclPassThrough`.
- `TestOptionsAdvertisesDavClasses`: fake returns classes 1+2 and
  `extended-mkcol` -> `DAV: 1, 2, extended-mkcol` and `Allow` includes MKCOL.
- `TestOptionsNoExtensions`: class 1 only -> `DAV: 1`.
- `TestOptionsUnimplemented`: a WebSession that answers `capnp.Unimplemented`
  still gets 200 with `Allow` and no `DAV`.
- `TestBadDepthRejected`.
- `TestOversizeLockBodyRejected`.

## Definition of done

- `go test ./pkg/exp/websession/` (or the full `./scripts/run-tests.sh`) passes;
  `make build` passes.
- Manual: `curl -X OPTIONS` against a Davros grain returns `DAV: 1, 2`; a
  `LOCK` via `cadaver` succeeds and `UNLOCK` releases it. **Not run** (needs an
  installed launcher); covered by the tests above at the handler seam.

## Pitfalls

- The response header whitelist (`Response_headerWhitelist`) filters app-provided
  headers. `Lock-Token` was not in it, so a LOCK response lost the token and the
  client could never UNLOCK; this step appends it (and the test proves it).
- `OPTIONS` must not require a session body; it is a safe method and clients
  send it before authentication in some flows.
- Do not implement lock state on the platform: the app owns locks. The platform
  only forwards.
- `shallow` is `Depth: 0`; `infinity` is `shallow=false`. Do not invert.
- Only `capnp.Unimplemented` is detectable as "the app has no options()". A Go
  server method that returns a plain `error` arrives as a generic failed
  exception, which maps to 500 like every other method.

## Implementation notes

Status: implemented on `step/M4-08-webdav-lock-unlock-acl`, merged to `main`.
`./scripts/run-tests.sh` and `make build` pass. The manual Davros/cadaver DoD was
**not run** (no installed launcher); the args and headers are asserted at the
handler seam instead.

### What exists now

Post-step line numbers in `pkg/exp/websession/handler.go` (999 -> 1196 lines):

- `ServeHTTP` 45-87 dispatches the four new methods; the TODO block is gone.
  Every method in `web-session.capnp` is now routed.
- `doLock` 285, `doUnlock` 307, `doAcl` 316, `doOptions` 330.
- `davHeader` 393 (classes + extensions -> `DAV` value, duplicates dropped),
  `davShallow` 416 (`Depth` -> `shallow`, 400 on anything else),
  `callResponseMethod` 432 (shared body of LOCK/UNLOCK/ACL, generic over the
  params struct), `readBodyOrFail` 452 (413 on oversize, 500 otherwise).
- `placePathContext` moved 269 -> 466; `makeResponseStream` 488;
  `readNonStreamingBody` 547 now wraps the new `errBodyTooLarge`;
  `relayResponse` 681; `replyErr` 1047; `placeContext` 1066. Earlier callers
  (`doPropfind` 166, `doProppatch` 198, `doMove` 239, `doCopy` 260, `doGet` 495,
  `doDelete` 507) are otherwise unchanged.
- `errBodyTooLarge` and `allowedMethods` are package-level declarations above
  `ServeHTTP`.
- `capnp/web-session.capnp`: `"lock-token"` is the third entry of
  `Response.headerWhitelist` (no ordinal involved; the const is a list). The
  generated `capnp/web-session/web-session.capnp.go` is gitignored.

Tests added to `pkg/exp/websession/handler_test.go`: the nine named above plus
the `fakeDAVSession` recording double, `davOptions`, and `noOptionsSession`.
`doRequest` now delegates to the new `doRequestWithServer`.

### Deviations

1. **R2 (Lock-Token form).** The step said to strip the angle brackets; the
   header is forwarded verbatim instead. The reference bridge
   (`src/sandstorm/web-session-bridge.c++` copies the header into `lockToken`,
   and `sandstorm-http-bridge.c++` re-emits it as `Lock-Token: <value>`)
   preserves them, so an app under Sandstorm sees the bracketed form. Keeping
   the brackets therefore preserves parity, and the apps in the compatibility
   matrix (`x/net/webdav` in Davros, SabreDAV) strip them themselves. The test
   was renamed `TestUnlockStripsAngleBrackets` ->
   `TestUnlockForwardsLockToken`.
2. **R4 (DAV header).** The step's test expected `extended-mkcol` to be dropped
   from `DAV`; every `davExtensions` token is emitted instead, which is what
   the reference bridge does (`web-session-bridge.c++` appends each extension
   after the class tokens). `TestOptionsAdvertisesDavClasses` asserts
   `DAV: 1, 2, extended-mkcol`. Extension tokens equal to `1`/`2`/`3` are
   de-duplicated against the class booleans.
3. **R1 (Timeout).** `lock @12` has no timeout field, so the header cannot be
   forwarded. It is ignored, and nothing was appended to the schema for it:
   locks are the app's business (last Pitfall), and upstream does not forward it
   either.
4. **R5 ("minus any the app refuses").** Not observable: the handler can only
   learn that a method is unsupported by calling it. `Allow` is the fixed list
   of routed methods; an app that reports `options()` unimplemented still gets
   200, `Allow`, and no `DAV` header (reference behaviour), and an app that
   fails any other method maps through `status-code-maps.go` as usual.
5. **R6 (413).** `readNonStreamingBody`'s oversize error is now the
   `errBodyTooLarge` sentinel and LOCK/ACL answer 413. PROPFIND/PROPPATCH keep
   their old 500 for an oversize body; changing them was out of scope and no
   step asks for it.
