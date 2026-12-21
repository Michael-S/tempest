# M12-13 - Build the JS share-link redemption route

Milestone: M12 - JavaScript web client migration
Plan item: M12.13
Depends on: M12-05, M12-11
Blocks: M12-20
Size: half a day
Status: implemented

## Context

The wasm shell handles `#/shared/<token>` in `internal/browser/main/message.go`:
`Navigate` sets `FocusLoadShared`, calls `ExternalApi.restore` with the sturdy
ref bytes, wraps the returned getter into a `Grain`, attaches the controller
to the visitor keyring (`VisitorSession.views().attach`) when a visitor session
exists, sends `UpsertGrain`, and `UpsertGrain.Update` navigates to
`#/grain/<id>` when the current focus is `FocusLoadShared`. A guest identity
is minted by the shell connection (`/_capnp-api`) before this, so the redeem
request has a guest credential. Errors append to the error list. The page
shows `common.loading` while loading (`title.loading_shared` for the title).

M12-11 provides `POST /shell/api/share-links/redeem` with `{"sturdyRef":"..."}`
which performs the same `Restore` sharing-token branch (attach-on-redeem,
org policy, fresh grain DTO) and returns `{"grain": grainDTO}`. A guest is a
valid session (`hasUser=false`); bootstrap in M12-03 mints it.

## Goal

Opening `#/shared/<token>` in the JS shell redeems the link through the bridge,
merges the returned grain into state, navigates to its grain page, and leaves
the keyring snapshot consistent; invalid/expired/revoked links and policy
refusals show a clear error without breaking the shell.

## Requirements

R1. Route handling: `parseHash` already recognizes `#/shared/<token>` as
   `{name: "load-shared", token}` (M12-03). On entering this route:
   - set focus `load-shared` and render `common.loading` in the content area
     (and page title `title.loading_shared`), closing any open modal as
     navigating away does in M12-03;
   - call `POST /shell/api/share-links/redeem` with `{sturdyRef: token}` only
     once per (token, session) attempt; if the bootstrap guest mint failed the
     user sees the login shell and no redeem call is possible;
   - on success: merge `response.grain` into `grains` state, store any
     open-tab state as needed, then `loadGrains` to refresh the authoritative
     snapshot (the redeemed grain must appear there), and navigate to
     `#/grain/<grain.id>` (which focuses/opens the grain iframe as in M12-06);
   - on failure: append `response.error` (or a localized generic
     `errors.restore_failed` for malformed/unexpected bodies) to the error
     list, leave the user on a readable page (render an error/placeholder
     with the loading title or the grain list; do not loop/retry the redeem).
     Unknown/expired/revoked all show the server's generic
     `ErrSharingLinkInvalid` message.
   - Reloading the same `#/shared/<token>` URL may call redeem again; a
     revoked/expired link then fails. A hash change away before the response
     arrives must not navigate the user: ignore the late response unless the
     route/focus is still `load-shared` for that token.

R2. Ensure the guest case works end-to-end in the JS client:
   - `main.js` bootstraps first (guest cookie minted by
     `GET /shell/api/bootstrap`), then handles the initial hash route,
     including `#/shared/<token>`. Do not start the route before bootstrap
     resolves.
   - After redemption, `hasUser` remains false for a guest; the grain list and
     iframe work as a visitor, while account-only controls stay hidden (the
     existing M12-03 gating).

R3. Tests in `internal/server/embed/jstest/redeem.test.js`:
   - route `#/shared/<token>` renders loading, posts the redeem payload with
     the exact token, on success merges the grain, calls the grain snapshot
     refresh and navigates to `#/grain/<id>`;
   - failure response appends the server error and does not navigate;
   - a late success after the route changed to `#/grains` is ignored;
   - a guest bootstrap (`hasUser=false, isAnonymous=true`) still redeems and
     shows the guest banner after navigation;
   - no redeem request is sent before bootstrap completes.

## Design

Redemption is a POST because it mutates the caller's keyring (attach-on-redeem);
the token is a bearer secret carried in the URL fragment, which never reaches
the server in the HTTP request line (the fragment stays client-side). The JS
sends it in the JSON body with the CSRF header. The server-side helper is the
same code as `ExternalApi.Restore`, so an old link continues to work for both
shells during migration; the old wasm shell's `#/shared/<token>` path was
unchanged until M12-22 removed the old shell.

## Steps

1. Add the `load-shared` route action in the state/router and the redeem call.
2. Integrate success/failure/late-response handling and the loading view.
3. Add `redeem.test.js`; run the JS suite.
4. Manually test a share link in a private window with `WEBUI_SHELL=js` if a
   dev server is available (guest identity, grain opens); record it.
5. Run the Definition of done, commit on `step/M12-13-js-redeem`, flip the
   index row, merge to `main`.

## Tests

JS: `redeem.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-13: add JS share-link redemption route` on branch
  `step/M12-13-js-redeem`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Bootstrap must complete before redeeming; the guest cookie is created there.
  A redeem before bootstrap has no session cookie and would 401.
- The token is in the URL fragment; do not move it into a query parameter
  (server logs) or log it from JS.
- On a successful redeem the server already attached the keyring grant; the
  following `GET /shell/api/grains` must include the grain. If the JS only
  merges the DTO without refreshing, a later resync is still required but the
  immediate UI works; do both to stay consistent with the old shell's
  `UpsertGrain` + keyring attach.
- Attach-on-redeem unions permissions; do not attempt to replace or clear an
  existing grant in the client.
- Redirect to `#/grain/<id>` only if the user is still on the load-shared
  route for that token; otherwise a slow response yanks them off another page.

## Implementation notes

- Status: implemented. New
  `internal/server/embed/shell/views/redeem.js` registers `Navigate` and
  `BootstrapLoaded` handlers (after `state.js`'s own handlers) that call
  `redeemShareLink` once per `(token, session)`: `state.redeemAttempt` holds
  `{token, session}` and is recorded synchronously before the POST. The action
  lives in `state.js` (`redeemShareLink`, `ShareLinkRedeemed` handler,
  `redeemAttempt` in `initialState`); `main.js` side-effect imports the module.
  On success the shell dispatches `ShareLinkRedeemed` (merges the DTO into
  `state.grains`, spreading over any existing entry and clearing a trashed
  duplicate), awaits `loadGrains()`, then navigates and dispatches `Navigate`
  to `#/grain/<id>`. On failure it appends the server error (or the localized
  `errors.restore_failed` for a malformed/200 body) and stays on the route.
  The token is sent only in the JSON body with `X-Tempest-CSRF`, never in the
  URL.
- Deviations/corrections:
  1. R1 names the focus `load-shared`, but M12-03's `parseHash` returns
     `{name: "shared", params: {token}}` (asserted by `router.test.js`) and
     `views/shell.js` already maps `shared` to `title.loading_shared`. The
     route name stays `shared`.
  2. No new route view was added: M12-03's default
     `.shell-placeholder[data-route="shared"]` already renders
     `common.loading` with the loading title, and the shell's error list
     renders the appended notice, so failure leaves a readable placeholder
     plus error (R1's allowed fallback).
  3. A 200 response carrying `{error: "..."}` uses that error string; any
     other body without a `grain.id` uses `errors.restore_failed`.
  4. A redeem that is in flight when the hash changes is dropped entirely
     (success and failure) unless focus is still `shared` for the same token;
     the check is repeated after the snapshot refresh, and a failed
     `loadGrains` still navigates to the locally merged grain.
  5. A repeated `Navigate` for the same token in the same session does not
     POST again; a new session object (reload or re-login) may attempt again.
- Tests: `internal/server/embed/jstest/redeem.test.js` (7 tests): loading
  placeholder/title and modal-state reset, exact redeem payload/CSRF and
  body-only token, merge-before-refresh and navigate-after-refresh, server
  error without navigation, malformed-body localized error, late success
  ignored after route change, guest bootstrap redemption with guest banner and
  hidden account links, no POST before bootstrap, and once-per-(token, session)
  attempts. RED proven by 8 compiling mutations (merge dispatch, snapshot
  refresh, late guard, attempt guard, session guard, payload token, generic
  error localization, navigation target); each failed the expected test and
  was restored.
- DoD: `./scripts/run-js-tests.sh` passes (86 tests), `make build` passes,
  `./scripts/doc-check.sh` passes (67 commands, 299 references). `./scripts/run-tests.sh
  -count=1 -timeout 30m` passed all packages except the since-fixed
  `TestConnectProxiesBytes` `TempDir RemoveAll cleanup: directory not empty`
  flake in `internal/server/main` (passes standalone, 3/3; unrelated to this
  JS-only change). The manual browser check was not run (no dev
  server/browser); the route, guest flow and error paths are covered by the
  JS tests. No database schema change, no legacy-import parity mapping.
  `M12-14` and `M12-15` have since been implemented, and `M12-16` has since
  been implemented; `M12-17` has since been implemented, `M12-18` has since
  been implemented, `M12-19a` has since been implemented, and `M12-19b` has
  since been implemented; `M12-21` and `M12-22` followed and closed the M12
  plan.
