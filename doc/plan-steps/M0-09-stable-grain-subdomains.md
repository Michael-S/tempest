# M0-09 - Stable grain view subdomains

Milestone: M0 - Correctness and security foundation
Plan item: not in the plan (defect found during review; see decision 6)
Depends on: M0-07 (host validation shares the label regex)
Blocks: M2-01, M4-01
Size: 1 day
Status: implemented

## Context

The shell builds the iframe URL as
`m.ServerAddr.Subdomain("ui-" + grain.Subdomain)` (`internal/browser/main/view.go:443`).
The server supplies `UiView.subdomain` in two places, both with a **fresh
random** value on every call:

```go
// external-api.go:114 (ExternalApi.Restore, share link)
throw(view.SetSubdomain(hex.EncodeToString(tokenutil.GenToken()[:16])))
// external-api.go:262 (viewsPuller.Sync, grain list refresh)
g.SetSubdomain(hex.EncodeToString(tokenutil.GenToken()[:16]))
```

Consequences:

1. Every keyring sync (which happens on login and on refresh) gives the same
   grain a new host. The grain session cookie is scoped to that host
   (`sandstorm-grain-session`, `internal/server/session/grain.go:29`), so a
   refresh forces a new `/_sandstorm-init` round trip through a new
   `sandstorm-sid` token. In-flight state and any per-host browser storage are
   lost.
2. The router matches `ui-{subdomain:[a-zA-Z0-9]+}` (`server.go:157`). Grain IDs
   are base64url: `newGrainID` (`external-api.go:348-355`) base64url-encodes 64
   random bytes and truncates the text to 22 characters, so a grain id can
   contain `-` and `_`. The Sandstorm convention `ui-<grainID>` therefore cannot
   be routed with the current pattern.

`c/sandbox-launcher.c:124-136` already validates grain IDs as base64url
(alnum plus `-` and `_`), so the ID alphabet is fixed.

## Goal

A grain's view host is a pure function of its ID, identical across syncs,
restores, restarts and server reboots, and the router accepts it.

## Requirements

R1. `UiView.subdomain` is the grain ID itself (no `ui-` prefix; the shell adds
   that). Set it as `string(grainID)` in both `Restore` and `Sync`, and in
   `pkgController.Create` (which currently does not set it at all - add it).
R2. Router pattern becomes `ui-{subdomain:[A-Za-z0-9_-]{1,64}}.` + root.
   Keep it anchored and bounded so a crafted label cannot match multiple
   labels.
R3. The `M0-07` host middleware validates the label with the same regex; share
   the compiled `*regexp.Regexp` from one place (e.g. `internal/server/main/host.go`).
R4. The subdomain must be stable even if the grain is opened via a share link
   (`ExternalApi.Restore`), so a recipient's host equals the owner's host for
   the same grain. That is intended: the cookie is what distinguishes users.
R5. No database column is needed - derive from the ID. Do not add one; a
   denormalised column would need an import mapping and can drift.
R6. Existing sessions survive: because the host is now stable, an existing
   cookie keeps working across refreshes. Test it.

## Design

```go
// external-api.go, both call sites
throw(view.SetSubdomain(string(info.ID)))   // was: random hex
```

`Create`:

```go
th(v.SetSubdomain(string(grainID)))
```

Router:

```go
r.Host("ui-{subdomain:[A-Za-z0-9_-]{1,64}}." + s.cfg.HTTP.RootDomain).HandlerFunc(...)
```

Shell: unchanged (`"ui-" + grain.Subdomain` now yields `ui-<grainID>`).

## Steps

1. `internal/server/main/external-api.go`: set the subdomain from the grain ID
   in `Restore`, `Sync`, `Create`.
2. `internal/server/main/server.go`: widen the host pattern; extract the label
   regex to a package-level var.
3. `internal/server/main/host.go` (created in `M0-07`): reuse the regex.
4. `make build`.

## Tests

- `TestSubdomainIsGrainID`: `Restore` and `Sync` produce `subdomain == grainID`.
- `TestSubdomainStableAcrossSyncs`: call `Sync` twice; identical value.
- `TestRouterAcceptsBase64URLGrainID`: create a grain ID containing `-` and `_`
  (construct one directly, e.g. `"ab-_cd..."` of length 22) and assert the
  router matches `ui-<id>.<root>` and dispatches to the grain handler.
- `TestRouterRejectsMultiLabelSubdomain`: `ui-a.b.<root>` -> no match.
- `TestGrainCookieSurvivesResync`: init a grain session, resync the keyring,
  assert the same host and that the cookie is still accepted.

## Definition of done

- `./scripts/run-tests.sh` passes.
- `make build` passes.
- Manual: open a grain, refresh the browser three times; the iframe URL host
  must be identical each time and the grain must not reload from scratch
  (visible in the app's own logs).

## Pitfalls

- The shell prefixes `"ui-"`, so setting `subdomain = "ui-"+id` server-side
  produces `ui-ui-<id>`. Pick one place to add the prefix; the shell is the
  existing convention.
- Grain IDs are 22 chars; `ui-` + 22 = 25, well under the 63-char DNS label
  limit. Do not truncate.
- Do not "fix" this by hashing the ID: `ui-<grainID>` matches Sandstorm's
  documented URL shape and makes debugging vastly easier.
- `hex.EncodeToString(tokenutil.GenToken()[:16])` is still used for the
  `sandstorm-sid` session token elsewhere - do not remove that.
- If you keep the random subdomain for any other view type later (M4 `openView`
  creates non-root views), derive those from the *view* identity, not a random
  value, and document the rule here.

## Implementation notes

Implemented on branch `step/M0-09-stable-grain-subdomains`, merged to `main`.

Post-step line numbers:

- `external-api.go`: `Restore` 70-131, subdomain set at `:116`; `Sync`
  232-282, subdomain set at `:263`; `newGrainID` 352-359; `pkgController.Create`
  361-448, subdomain set at `:416`.
- `host.go`: `uiSubdomainLabelPattern` (const) is the single source of the label
  alphabet/length; `uiSubdomainLabelRE = "^ui-" + pattern + "$"`.
- `server.go:157`: router Host matcher is now
  `"ui-{subdomain:" + uiSubdomainLabelPattern + "}." + RootDomain`. gorilla/mux
  handles the nested `{1,64}` quantifier braces (it counts brace depth), so the
  pattern is shared rather than duplicated.

Tests added in `internal/server/main/subdomain_test.go`: `TestSubdomainIsGrainID`
(Sync and Restore, using a 22-char id with `-` and `_`),
`TestSubdomainStableAcrossSyncs`, `TestRouterAcceptsBase64URLGrainID`,
`TestRouterRejectsMultiLabelSubdomain`, `TestGrainCookieSurvivesResync`. They
drive `viewsPuller.Sync` and `ExternalApi.Restore` through real capnp clients
and a fake `collection.Pusher`, so the same assertions cover the server-side
seam without a live server.

Deviation (bug found and fixed within this step, per user decision):
`viewsPuller.Sync` used to call `tx.Commit()` *before* the loop that calls
`setUiViewViewInfo(tx, ...)`, which reads `GrainViewInfo` through the same
transaction. Any non-empty keyring therefore failed with
`sql: transaction has already been committed or rolled back`; keyring sync was
broken end-to-end and had no integration test. The commit now happens after the
loop (a read-only transaction held slightly longer). This was required to run
M0-09's own `Sync` tests.

Manual DoD (open a grain, refresh three times, watch the iframe host) was not
run; it is covered by `TestSubdomainStableAcrossSyncs` and
`TestGrainCookieSurvivesResync`.
