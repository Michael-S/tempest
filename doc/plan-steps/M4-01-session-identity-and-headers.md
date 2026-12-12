# M4-01 - Session identity: UserInfo, identityId, and the header question

Milestone: M4 - App platform APIs
Plan item: M4.1
Depends on: M0-02, M0-06, M3-03
Blocks: M4-02a, M4-03a, M4-04a, M4-06a
Size: 2-3 days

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
