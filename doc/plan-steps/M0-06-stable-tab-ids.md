# M0-06 - Stable per-tab IDs

Milestone: M0 - Correctness and security foundation
Plan item: M0.6
Depends on: M0-02 (cookie carries account id; same schema file)
Blocks: M4-01, M4-02a
Size: 1 day
Status: implemented (2026-12-12); see Implementation notes. Context line
numbers below describe the tree before this step.

## Context

`internal/server/main/server.go:428` (as of M0-02; `:387` on `54663de`) hardcodes:

```go
p.SetTabId([]byte("TODO"))
```

`grain.UiView.newSession`'s `tabId` is documented (Sandstorm) as identifying the
browser tab so an app can implement per-tab behaviour (independent undo stacks,
"only one instance per tab", etc.). Every session currently shares the literal
`"TODO"`, so apps that key state by tab id collapse all tabs into one.

Additionally, `grainSessionKey` (`server.go:85-98` as of M0-02; `:84-92` on
`54663de`) does not include a tab
identity, so two browser tabs opening the same grain share one `WebSession`.
That is wrong: `UiSession`s are per-tab in Sandstorm, and sharing one means one
tab's navigation state leaks into the other.

The grain iframe is loaded from `ui-<subdomain>.<root>` with a one-time
`sandstorm-sid` token that the server exchanges for a `sandstorm-grain-session`
cookie (`server.go:131-147` as of M0-02; `:126-142` on `54663de`). That init request is the natural place to learn a
tab id: the shell can put it in the query string.

## Goal

Each browser tab gets a random, stable id for the lifetime of the tab. Sessions
created from that tab carry it, two tabs get two sessions, and a reload of the
same tab keeps its id.

## Requirements

R1. The shell generates a tab id once per browser tab and persists it in
   `sessionStorage` (survives reload, not tab duplication - duplicating a tab
   must produce a new id, which `sessionStorage` gives you).
R2. The id is a 128-bit random value, base64url-encoded (22 chars):
   `tokenutil.Gen128Base64()` returns exactly that (`internal/server/tokenutil`),
   and grain ids happen to use the same 22-char base64url shape.
R3. The iframe URL includes it: `.../_sandstorm-init?sandstorm-sid=<token>&path=<p>&sandstorm-tab=<id>`.
   Construct the URL in `internal/browser/main/view.go` around line 436 where
   `grainUrl := m.ServerAddr.Subdomain("ui-" + grain.Subdomain)` is built.
R4. `cookie.GrainSession` gains `tabId @3 :Text` (append after `accountId @2`
   from `M0-02`). `/_sandstorm-init` reads `sandstorm-tab`, validates it
   (base64url, 16..64 chars), and stores it in the sealed cookie. If absent,
   generate a random one server-side rather than rejecting - old bookmarks and
   share links still work.
R5. `getWebSession` sets `p.SetTabId([]byte(sess.TabID))`.
R6. `grainSessionKey` includes `tabID` so two tabs get two sessions.
R7. A missing/empty `TabID` (cookie minted before this change) is replaced by a
   freshly generated id and the cookie is rewritten on the next init; do not
   propagate `""` to apps.

## Design

Shell side (`view.go`):

```go
func tabID() string {
    if v := js.Global().Get("sessionStorage").Get("tempest-tab-id"); v.Truthy() {
        return v.String()
    }
    id := randomBase64URL22()          // crypto.getRandomValues
    js.Global().Get("sessionStorage").Set("tempest-tab-id", id)
    return id
}
```

Server side (`server.go`, `/_sandstorm-init` branch):

```go
tab := req.URL.Query().Get("sandstorm-tab")
if !validTabID(tab) { tab = tokenutil.Gen128Base64() }
sess.TabID = tab
err := sess.Unseal(...)   // note: Unseal replaces the struct; set fields after
```

Careful: `sess.Unseal` overwrites `sess` with the decoded payload, so read the
decoded values first, then set `TabID`, then `WriteCookie`.

## Steps

1. `internal/capnp/cookie.capnp`: `tabId @3 :Text`.
2. `internal/server/session/grain.go`: `TabID string \`capnp:"tabId"\``.
3. `internal/server/main/server.go`: parse/validate in `/_sandstorm-init`; add
   `tabID` to `grainSessionKey`; `SetTabId`.
4. `internal/browser/main/view.go`: build the iframe URL with the tab id.
5. `internal/browser/main/main.go` (or a small `tabid.go`): `sessionStorage`
   helper.
6. `make build`.

## Tests

- `TestTabIDFromQueryIsStored`: unseal the cookie after `/_sandstorm-init` with
  `?sandstorm-tab=abc...`; assert `TabID` round-trips.
- `TestTabIDGeneratedWhenAbsent`: no query param -> non-empty, valid id.
- `TestTabIDRejectsGarbage`: `?sandstorm-tab=<script>` -> a generated id is
  used, not the garbage.
- `TestTwoTabsTwoSessions`: two init requests with different tab ids for the
  same user+grain; `getWebSession` (with the M0-05 fake container) returns two
  distinct sessions and `state.grainSessions` has two entries.
- `TestSameTabReusesSession`: same tab id twice -> one entry, same session.

## Definition of done

- `./scripts/run-tests.sh` passes.
- `make build` passes.
- Manual: open the same grain in two tabs, check the app log (or a temporary
  debug line printing `tabId`) shows two different ids; reload one tab and
  confirm the id is unchanged.

## Pitfalls

- `SessionID` in the grain cookie comes from the *user* session, so it is the
  same across tabs. Only `tabId` distinguishes them. Do not key sessions on
  `SessionID` alone.
- `sessionStorage` is per-origin, and the grain iframe is a *different* origin
  (`ui-*.<root>`), so the id must be generated on the root origin (the shell)
  and passed in the URL. Do not try to read `sessionStorage` from inside the
  iframe.
- Duplicating a browser tab copies `sessionStorage` in most browsers. If
  strict per-tab uniqueness matters, also put a random value in
  `window.name` or use `performance.timeOrigin`; document whichever you choose.
- The `sandstorm-sid` token is single-use and the init request redirects to
  `path`; make sure the redirect preserves nothing else (the tab id is already
  in the cookie).

## Implementation notes

Post-step line numbers (after this 2026-12-12 change):

- R1/R2: `internal/browser/main/tabid.go` (new) mints the id with
  `crypto.getRandomValues` into 16 bytes, base64url (`RawURLEncoding`, 22
  chars), and memoises it in `sessionStorage["tempest-tab-id"]` behind a
  `sync.Once`. `validTabID` there mirrors the server check.
- R3: `viewGrainIframe` (`internal/browser/main/view.go:441`, now `:447`)
  sets `sandstorm-tab` on the `/_sandstorm-init` URL.
- R4: `cookie.GrainSession` gained `tabId @3 :Text` (`internal/capnp/cookie.capnp`);
  `session.GrainSession.TabID` (`internal/server/session/grain.go:12`).
  `/_sandstorm-init` (`server.go:164`) unseals the sid, then sets
  `sess.TabID = tabIDFromQuery(...)` (`server.go:180`) *after* unsealing,
  because `Unseal` replaces the struct. `tabIDFromQuery`/`validTabID`
  (`server.go:532-547`) replace a missing or malformed value with
  `tokenutil.Gen128Base64()` instead of rejecting.
- R5: `SetTabId([]byte(sess.TabID))` at `server.go:490` (was `"TODO"` at
  `:428` before this step).
- R6: `grainSessionKey.tabID` (`server.go:114-130`) is part of the cache key
  (`server.go:404`), so two tabs get two `WebSession`s.
- R7: `getWebSession` (`server.go:379`) generates an id when the cookie has
  none (never hands `""` to the app), and the grain handler's default branch
  (`server.go:204-214`) rewrites the cookie with the generated id so reloads
  keep one session. The old cookie also gets its `TabID` persisted on the
  first ordinary request, not just on the next init.
- Tests: `internal/server/main/tabid_test.go` adds
  `TestTabIDFromQueryIsStored`, `TestTabIDGeneratedWhenAbsent`,
  `TestTabIDRejectsGarbage`, `TestTwoTabsTwoSessions`,
  `TestSameTabReusesSession` and `TestGeneratedTabIDReachesTheApp`; the last
  one covers R7 (an empty `TabID` cookie produces a valid, non-empty tab id
  at the app). `fakeMainView` (`server_test.go`) now records `gotTabID` so
  the tests can assert what the app was told. `session/grain_test.go` gained
  a seal/unseal round-trip case carrying `TabID`.
- All six new tests were verified to fail with the fix reverted (session key
  without `tabID`, `"TODO"` tab id, no init/rewrite handling).
- Deviation from R1's parenthetical: browsers copy `sessionStorage` when a
  tab is duplicated, so a duplicated tab starts out sharing the original's
  tab id (and thus its `WebSession`). Strict per-tab uniqueness would need
  cross-tab coordination; `tabid.go` documents the trade-off. Nothing in the
  first release depends on duplicated tabs being distinct.
- No database schema change, so the legacy-import parity rule does not
  apply. The generated `*.capnp.go` files are gitignored; `make build`
  regenerated the cookie bindings.
- Manual DoD (two tabs in a live dev server, reload keeps the id) was not
  run because it needs `sudo make dev`; `TestTwoTabsTwoSessions`,
  `TestSameTabReusesSession` and `TestTabIDFromQueryIsStored` cover the same
  paths in-process.
