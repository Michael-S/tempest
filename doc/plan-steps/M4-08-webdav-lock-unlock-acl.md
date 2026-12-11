# M4-08 - Remaining WebDAV methods: LOCK, UNLOCK, ACL, OPTIONS

Milestone: M4 - App platform APIs
Plan item: M4.8
Depends on: M4-01
Blocks: nothing
Size: 2-3 days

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
   refresh), the `Depth` header (`0` or `infinity`), and `Timeout`; calls
   `Session.Lock(path, xmlContent, shallow, context)`; maps the response with
   the same machinery as `doPropfind` (status codes, headers, body). On success,
   forward the `Lock-Token` response header (it is an app-provided
   `additionalHeaders` entry - verify it survives the response whitelist; if
   not, add `lock-token` to `Response_headerWhitelist` in
   `capnp/web-session.capnp:443-453`).
R2. `UNLOCK`: reads the `Lock-Token` request header (angle-bracketed URI) and
   passes the token (without angle brackets) to `Session.Unlock`.
R3. `ACL`: `doAcl` passes the body through; returns the app's response verbatim.
   Do not attempt to interpret ACLs on the platform side.
R4. `OPTIONS`: returns 200 with `Allow` and `DAV` headers derived from
   `Session.Options(path, context)`: `DAV: 1, 2` if `davExtensions` contains the
   relevant tokens, `Allow` from the app's extensions, plus `MS-Author-Via: DAV`
   for Windows clients. Do not invent extensions the app did not declare.
R5. `Allow` for OPTIONS must include the methods this handler actually
   implements (GET, HEAD, POST, PUT, DELETE, PATCH, PROPFIND, PROPPATCH, MKCOL,
   COPY, MOVE, REPORT, LOCK, UNLOCK, ACL, OPTIONS), minus any the app refuses.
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
  -> `shallow=false`.
- `TestLockTokenHeaderForwarded`.
- `TestUnlockStripsAngleBrackets`.
- `TestAclPassThrough`.
- `TestOptionsAdvertisesDavClasses`: fake returns `["1","2","extended-mkcol"]` ->
  `DAV: 1, 2` and `Allow` includes MKCOL.
- `TestOptionsNoExtensions`: `DAV: 1` only.
- `TestBadDepthRejected`.
- `TestOversizeLockBodyRejected`.

## Definition of done

- `./scripts/run-tests.sh ./pkg/exp/websession/` passes; `make build` passes.
- Manual: `curl -X OPTIONS` against a Davros grain returns `DAV: 1, 2`; a
  `LOCK` via `cadaver` succeeds and `UNLOCK` releases it.

## Pitfalls

- The response header whitelist (`Response_headerWhitelist`) filters app-provided
  headers. `Lock-Token` is not in it today, so a LOCK response would lose the
  token and the client could never UNLOCK. Add it, and add a test.
- `OPTIONS` must not require a session body; it is a safe method and clients
  send it before authentication in some flows.
- Do not implement lock state on the platform: the app owns locks. The platform
  only forwards.
- `shallow` is `Depth: 0`; `infinity` is `shallow=false`. Do not invert.
