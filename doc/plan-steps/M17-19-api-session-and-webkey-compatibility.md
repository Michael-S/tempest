# M17-19 - ApiSession and legacy WebKey compatibility

Milestone: M17 - Sandstorm parity completion
Plan item: M17.19
Depends on: M6-03a, M6-03b
Blocks: nothing
Size: 3-4 days
Status: planned

## Context

`capnp/api-session.capnp` and `hack-session.capnp` define the legacy
`ApiSession`/HackSession surface. Tempest implements API tokens through shell
HTTP routes (`internal/server/main/apitokens.go`, `apitoken.go`), but the
capnp API session is a stub and old Sandstorm WebKeys/API session clients may
call it. The capability lifecycle helpers exist. M17-12 adds a provider-side
powerbox `ApiSession` capability (`internal/server/main/powerbox_api_session.go`
wrapping a provider grain's `WebSession`) returned through `claimRequest`;
this step owns the token-scoped API session clients and any consumer-side
HTTP/bridge transport of those capabilities. Line numbers are as of commit
`dedc02f`.

## Goal

Legacy API-session clients can connect to a server with an API token, retrieve
the allowed grain list, and obtain session/context capabilities for permitted
grains, with the same authorization and permission caps as HTTP API tokens.

## Requirements

R1. Inspect `capnp/api-session.capnp` and implement the capability methods over
   the existing API-token validation/account lookup. Support the token delivery
   modes clearly documented for Sandstorm (`Authorization: Bearer` and/or
   legacy query parameter only if policy allows; prefer bearer). Verify token
   hash, expiry, revocation, scope, and account disabled state on every call.
R2. Implement session creation for permitted grains using the existing
   `sessionCtxImpl` and permission-cap machinery; never give a legacy session
   broader permissions than its token. Release all created capabilities on
   close/connection teardown. If a method in the schema has no corresponding
   Tempest model, return a documented Unimplemented with a safe message rather
   than a permissive stub.
R3. Add routes/transport needed by the existing `_capnp-api` server (or a
   dedicated endpoint if Sandstorm's protocol requires it), with origin/CSRF
   rules appropriate to capability clients. Do not let browser cookies bypass
   token scope.
R4. Implement the capability API-session token flow over existing API tokens;
   gate legacy query-token authentication behind a setting that is off by
   default. Document unsupported legacy WebKey formats. Audit token use and
   denied calls (no raw token).
R5. Tests cover valid token, wrong scope, revoked/expired token, disabled
   account, cross-account grain denial, permission cap, and cleanup. Update
   `doc/develop/api-compat.md` and `doc/configure.md`.

## Design

Keep one authorization helper shared by HTTP token routes and the capnp
implementation so a permission fix cannot apply to only one path. Build a
capnp server returning existing `grain.UiView`/session contexts; use the
capability registry from M17-16 when available for cleanup. A full legacy
WebKey format may be too broad; implement the schema's token-based session
flow and document any unsupported legacy client step in compat notes.

## Steps

1. Map schema methods to current APIs and implement token/session lookup.
2. Implement grain listing/permission-scoped session creation and teardown.
3. Wire transport/routes and optional setting.
4. Add tests and docs.

## Tests

- `TestApiSessionListsOnlyTokenScope`.
- `TestApiSessionTokenRevokedOrExpiredRefused`.
- `TestApiSessionPermissionCapEnforced`.
- `TestApiSessionReleasesCapabilitiesOnClose`.
- `TestApiSessionDisabledAccountRefused`.
- `TestApiSessionCannotUseBrowserCookie`.

## Legacy import parity

No database schema change; uses existing apiTokens/accounts/grains. No new
import mapping. Document that imported bearer tokens keep working through the
same scoped permission rows.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
A capability test uses an in-process capnp connection and closes it to assert
no leaked clients.

## Pitfalls

- An API token with a grain scope must not obtain a shell/account session
  capability for other grains.
- Never accept a token from a query string if logs may record it; if legacy
  requires it, redact at every logging boundary.
- Cap'n Proto method names/ordinals are wire contracts; append, never renumber.
