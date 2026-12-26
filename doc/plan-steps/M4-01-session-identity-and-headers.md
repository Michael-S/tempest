# M4-01 - Session identity: UserInfo, identityId, and the header question

Milestone: M4 - App platform APIs
Plan item: M4.1
Depends on: M0-02, M0-06, M3-03
Blocks: M4-02a, M4-03a, M4-04a, M4-06a
Size: 2-3 days
Status: implemented

## Context

`grain.UiView.newSession` takes `UserInfo` (`capnp/identity.capnp:92+`):
`displayName`, `preferredHandle`, `pictureUrl`, `pronouns`, `permissions`,
`identityId` (and a deprecated permissions blob). `server.go:410-439` as of
M0-02 (`:366-395` on `54663de`) fills only
`permissions`.

This matters more than it looks: **`sandstorm-http-bridge`, which every real app
bundle ships, derives the `X-Sandstorm-*` headers from `UserInfo`.** The bridge
is inside the sandbox, between Tempest's `WebSession` RPC and the app's HTTP
server. It is not part of Tempest (`pkg/exp/websession/handler.go` is the
*platform* side of the same interface, browser -> app). So:

- Filling `UserInfo` correctly is what makes `X-Sandstorm-User-Id`,
  `X-Sandstorm-Username`, `X-Sandstorm-Permissions`,
  `X-Sandstorm-User-Picture`, `X-Sandstorm-Pronouns`,
  `X-Sandstorm-Tab-Id` appear in the app. There is no header code in Tempest to
  write for those.
- The plan's "add `X-Sandstorm-*` headers in the WebSession bridge" must **not**
  be implemented by injecting them from `pkg/exp/websession/handler.go`. Doing
  so would (a) duplicate the bridge's headers (headers are `List(Header)`; both
  would append) and (b) create a spoofing surface, because request headers from
  the browser are filtered by `websession.Context_headerWhitelist`
  (`capnp/web-session.capnp:242-266`) and `x-sandstorm-*` (identity headers) is
  deliberately **not** whitelisted - only `x-sandstorm-app-*` is.

So this step is about identity data, plus a test that the whitelist still
refuses spoofed identity headers.

## Goal

Every app session receives a complete `UserInfo` with a stable `identityId`, and
a browser cannot spoof identity headers. A real app (test-app) observes the
correct `X-Sandstorm-*` headers, proving the bridge path works end-to-end.

## Requirements

R1. `UserInfo.identityId` = the account id (the same value `getIdentityId`
   returns, `M3-03` R6). It must be stable across sessions and logins.
R2. Fill `displayName` (LocalizedText), `preferredHandle`, `pronouns`,
   `pictureUrl` from the account profile. Reuse the helper from `M3-03` (one
   source of truth; do not re-read the profile twice).
R3. `permissions` from `M0-02`'s resolution. No change here beyond passing the
   same slice to both `UserInfo` and `sessionCtxImpl` (`M0-03`).
R4. Tab id: `newSession`'s `tabId` from `M0-06`; nothing else to do.
R5. `sessionType` = `websession.WebSession_TypeID` (already set, `server.go:426`
   as of M0-02; `:385` on `54663de`).
R6. Add a header-whitelist regression test: a request with
   `X-Sandstorm-User-Id: attacker` must not reach the app (the filter drops it).
   Put it in `pkg/exp/websession/handler_test.go`, asserting on the
   `additionalHeaders` the fake `WebSession` receives.
R7. Extend `cmd/test-app` to log `X-Sandstorm-*` request headers (it already logs
   all headers, `cmd/test-app/main.go:9-18`) and add
   `GET /whoami` returning JSON of those headers, so tests and manual checks
   have a stable endpoint.
R8. Add an end-to-end test: install test-app, create a grain, open a session as
   a user with a profile, request `/whoami`, assert the id matches the account
   id and the permissions string matches the grant.

R9. Follow-up from `M1-01` R5: a renamed grain's title is not yet visible to
   the app. `capnp/grain.capnp`'s `SandstormApi` has a TODO about exposing it.
   Decide here whether to pass the grain title to the app (e.g. via
   `UserInfo`/`SessionContext` or an app-facing `GrainInfo`), or record an
   explicit decision that the app keeps the title it was created with. Do not
   invent a new capability in `M1-01`.

## Design

```go
info, err := p.NewUserInfo()
profile, err := tx.AccountProfile(accountID)      // M3-03 helper
info.SetIdentityId([]byte(accountID))
dn, _ := info.NewDisplayName(); dn.SetDefaultText(profileDisplayName(profile))
info.SetPreferredHandle(profile.PreferredHandle())
info.SetPronouns(profile.Pronouns())
info.SetPictureUrl(avatarURL(accountID, 64))
info.SetPermissions(perms)                        // copy
```

Note `identityId` is `Data`, so it is `[]byte(accountID)`.

## Steps

1. `server.go`: fill `UserInfo` (R1-R4).
2. `pkg/exp/websession/handler_test.go`: whitelist test (R6).
3. `cmd/test-app/main.go`: `/whoami` (R7).
4. `internal/server/main/identity_headers_e2e_test.go`: R8.
5. `make test-app && make build`.

## Tests

- `TestUserInfoPopulated`: fake MainView records params; assert every field.
- `TestIdentityIdStable`: two sessions, same id.
- `TestClientCannotSpoofIdentityHeaders`: whitelist test.
- `TestWhoAmIShowsBridgeHeaders` (e2e, needs test-app): asserts
  `X-Sandstorm-User-Id`, `X-Sandstorm-Permissions`, `X-Sandstorm-Tab-Id`.

## Definition of done

- `make test-app && ./scripts/run-tests.sh` passes.
- Manual: open test-app, `curl` `/whoami` through the grain URL (or read its
  log) and see the identity headers.

## Pitfalls

- `X-Sandstorm-Permissions` is a comma-separated list of permission *names*, not
  booleans. The bridge builds it from `ViewInfo.permissions[i].name` plus the
  granted bits. That means `ViewInfo` must be available to the app at
  `newSession` time - it is, because `getWebSession` already calls
  `GetViewInfo`. If a permission has an empty `name`, the bridge emits an empty
  entry; do not "fix" the app's names server-side.
- `X-Sandstorm-Username` historically carries the display name, not the handle.
  Do not second-guess the bridge.
- `pictureUrl` must be an absolute URL the sandbox can fetch through the
  platform (it is rendered by the app, not proxied). `M3-03`'s
  `https://<root>/avatar/<id>/64` is correct; `http://` will be blocked by the
  app's CSP in some cases.
- If test-app's `/whoami` shows no `X-Sandstorm-*` headers, the app bundle is not
  using the bridge (check `cmd/test-app/sandstorm-pkgdef.capnp`). That is an app
  bug, not a platform bug - do not add header injection to compensate.

## Implementation notes

Implemented 2026-12-13. R2, R3 and R5 were already in place: `M3-03` had filled
`displayName`/`preferredHandle`/`pronouns`/`pictureUrl` through
`applyProfileToUserInfo` and set `sessionType`, and `M0-02`/`M0-03` supplied the
permission slice. The code change in this step is therefore `identityId`; the
rest is tests and the app endpoint.

**R1 (the one real deviation).** `UserInfo.identityId` must be exactly 32
bytes: `sandstorm-http-bridge` asserts that (`textIdentityId()` in
`sandstorm-http-bridge.c++`) and hex-encodes the first 16 bytes into
`X-Sandstorm-User-Id`. Tempest account ids are 22-character base64url strings
(`tokenutil.Gen128Base64`), so the step's literal "identityId = the account id"
would abort the bridge for every app session. The id is instead

- `identityIDForAccount` (`internal/server/main/identity.go:29`):
  `sha256(accountID)` as 32 bytes, stable for the life of the account and a
  one-way function of it;
- used by both `UserInfo` (`server.go:739`) and `SandstormApi.getIdentityId`
  (`sandstorm-api.go:70`), so apps that compare the two stay consistent.

`TestGetIdentityIdRoundTrip` (`profile_test.go:256`) now asserts the digest and
its length instead of the account id. The bridge's `X-Sandstorm-User-Id` is
therefore `hex(sha256(accountID)[:16])`, not the account id.

**R4/R5.** The tab id reaches `newSession` unchanged, and the permissions slice
is passed to both `UserInfo` and `sessionCtxImpl` as before.

**R6.** `TestClientCannotSpoofIdentityHeaders` (`pkg/exp/websession/handler_test.go:86`)
drives `placeContext` with a fresh `websession.Context` and a request carrying
`X-Sandstorm-User-Id`, `-Username`, `-Permissions`, `-Tab-Id`, `-User-Picture`,
`-User-Pronouns` and `-Session-Id`: none may appear in
`Context.additionalHeaders`. The whitelisted `X-Sandstorm-App-Custom` control
header must survive, so the test fails if the filter is over-restrictive.

**R7.** `cmd/test-app/main.go:128` adds `GET /whoami` (registered at `:162`):
JSON object of the request's `X-Sandstorm-*` headers. It reports what the
bridge injected; the app sets none of them.

**R8.** `TestWhoAmIShowsBridgeHeaders`
(`internal/server/main/identity_headers_e2e_test.go:25`) reuses `startSandbox`
and asserts `X-Sandstorm-User-Id == hex(digest[:16])`,
`X-Sandstorm-Permissions == "editor"` (test-app's only permission, held by the
owner) and a non-empty `X-Sandstorm-Tab-Id`. Like the rest of the sandbox
suite it is gated on `TEMPEST_PRIVILEGED_TESTS=1` plus `make install`, so it
skips on an uninstalled tree. It was **not run here** (no installed launcher on
this machine), and the manual `/whoami` DoD check was not run for the same
reason. Everything it asserts is also covered at the capnp level by
`TestUserInfoMatchesProfile` (identity id, tab id and permissions) and
`TestIdentityIdStable`.

**R9 (recorded decision): the app keeps the title it was created with.** The
grain title is not passed to the app. Upstream Sandstorm has the same open TODO
(`capnp/grain.capnp:41` in Tempest's copy, inherited from Sandstorm), no
`UserInfo`/`SessionContext` field carries it, and inventing an app-facing
`GrainInfo` capability here would be a new API mid-step. A rename is visible in
the shell and in the grain list, which is where users expect it. `GrainInfo`
(backup metadata, `capnp/grain.capnp:711`) remains the only place the title is
exported. If a later step needs it app-side (M4-04's powerbox work is the
natural place), it can add a field to `SessionContext` with a new ordinal.

**Tests.** `TestUserInfoMatchesProfile` (`profile_test.go:157`) already covered
the profile fields, so it was extended with `identityId` (digest + 32 bytes),
a non-empty tab id and the owner's permission bits, rather than adding the
near-duplicate `TestUserInfoPopulated` the step's test list proposed.
`TestIdentityIdStable` (`session_identity_test.go:15`) opens two sessions in
different tabs and asserts the id is identical, 32 bytes, and not the account
id text.

Post-step line map: `identity.go:29` (`identityIDForAccount`),
`server.go:739` (`SetIdentityId`), `sandstorm-api.go:70` (`getIdentityId`),
`profile.go:292` (`applyProfileToUserInfo`, unchanged from M3-03).

No `.capnp` change, so no schema or importer work. `UserInfo.identity @7`
stayed unset here: the bridge only consults it for request sessions and
`saveIdentityCaps`, which is powerbox territory (`M4-04`); `M17-15` later set
it to the acting user's session-scoped Identity capability. `make test-app` and
`./scripts/run-tests.sh` pass.
