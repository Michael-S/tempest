# M12-21 - Verify browser parity and fix gaps before cutover

Milestone: M12 - JavaScript web client migration
Plan item: M12.21
Depends on: M12-20 (and all JS feature steps above)
Blocks: M12-22
Size: one to two days
Status: planned

## Context

The JS shell is feature-complete behind `WEBUI_SHELL=js`: shell core/auth
(M12-03), grains/tabs/backup (M12-05/06), Apps (M12-08), grain panels/settings
(M12-10), sharing/redeem (M12-12/13), activity/notifications (M12-15), powerbox
(M12-17), Market (M12-18), account pages (M12-19a/b), i18n/a11y gates
(M12-20). The wasm shell is still the default and still exists so a side-by-side
comparison is possible. The old shell's behaviour is the parity reference; its
code is `internal/browser/main` and the styling contract is
`internal/server/embed/style.css`.

The project has a dev server workflow (`make dev`, privileged), existing Go
e2e (`scripts/run-e2e.sh`, `internal/e2e`), and a browser automation tool is
available in the agent environment when a real browser can run. Some
environments may have no browser or no installed sandbox launcher; the step
must record exactly what was verified and what was not (see
`00-index.md` and the `plan-step-execution` skill guidance on honest
coverage).

## Goal

Every route and user-visible action works with `WEBUI_SHELL=js`, and the DOM
classes/ARIA/labels/strings match `style.css` and the wasm shell; any gaps
found are fixed in this step (or split out and noted), with a written parity
checklist in the step's Implementation notes. After this step, the JS shell is
ready to become the only shell in M12-22.

## Requirements

R1. Route and flow audit (manual browser when available; otherwise traced
   through the JS tests and server tests and explicitly noted): verify each of
   - `/` default: shell boots, bootstrap (live, guest, rejected cookie), login
     dev form, email login send+token navigation, logout form;
   - `#/grains`, `#/trash`: list, rename (no iframe reload), trash/restore/
     delete, restart, update app, backup download, backup restore upload;
   - `#/grain/<id>[/path]`, `#/share-grain/<id>`, `#/grain-settings/<id>`:
     iframe src params, tab strip/focus/close, tab persistence across reload,
     usage panel polling, debug log open/poll/copy/scroll, capabilities list
     and revoke modal;
   - `#/apps`: cards/icons/warnings, create grain, upload `.spk`, global
     checkbox (admin), uninstall refusal inline;
   - `#/sharing` and share dialog: role/permission picker, link creation one-
     shot + copy, grants add/autocomplete/remove, shared-links revoke;
   - `#/shared/<token>`: guest redemption, error cases, navigation;
   - `#/activity`: bell count, feed grouping, mark read, notification strip
     dismiss; `#/market`: load/refresh/search/category/install/update/
     reinstall/offline; `#/account/sessions`, `#/account/profile`,
     `#/published`, `#/api-tokens`: all actions and error paths;
   - powerbox: offer push via SSE + pending catch-up, add/open/save/dismiss,
     request from an app iframe (test-app can emit one if available), picker,
     network candidate, exact-origin replies.
   For every route compare against the wasm shell's markup/classes/strings
   using `style.css` and the Go view files as the checklist.

R2. Verify server/session behavior in the real server:
   - CSRF enforcement on all bridge mutations (missing/wrong header 403);
     GET reads work with guest cookie; bootstrap guest cookie survives reload;
   - `WEBUI_SHELL=wasm` still serves the old shell and its tests still pass
     (no regression before removal);
   - static asset cache headers/content types for `/shell/*.js`, `index-js.html`,
     `style.css`, icons (the file server's existing behavior; no accidental
     `text/html` for JS modules).

R3. Automated checks:
   - Run the full suite with the JS shell exercised by tests: `make build`,
     `./scripts/run-tests.sh -count=1`, `./scripts/run-js-tests.sh`,
     `./scripts/doc-check.sh`, `./scripts/ci-lint.sh` (or the available subset
     with `GOVULNCHECK_OFFLINE=1` if network is unavailable; record env
     blockers as pre-existing);
   - `./scripts/run-e2e.sh` if the environment has the required packages/
     sandbox; if not, record the skip reason; do not claim it ran;
   - if a browser/automation is available, exercise the login/grain/share/
     powerbox flows and record the exact checks; if not, state "manual browser
     check not run" and list the JS tests standing in for each flow.

R4. Fix every gap found in this step in the appropriate JS/bridge file with a
   test (do not defer silently). Update `doc/develop/shell-bridge.md` with any
   endpoint/DTO changes and update `doc/develop/testing.md` if commands
   changed. If a gap needs a new step, add it to `00-index.md` rather than
   hiding it.

R5. Write a **Parity checklist** in the step's Implementation notes covering
   every R1 route/flow with status (verified in browser / covered by test /
   not run + reason). Include the exact commands and any environment blockers
   observed.

## Design

This is a verification/audit step, not a new architecture. Use the wasm
shell side by side with `WEBUI_SHELL=wasm` vs `=js` on the same account and
data where possible; a discrepancy in class names, ARIA, text or action
behavior is a bug in the JS shell (or a missing bridge field). Prefer fixing
the JS shell to match existing CSS/markup rather than changing `style.css`.

## Steps

1. Run the automated suites and record baseline results/blockers.
2. Start a dev server if the environment supports it (`WEBUI_SHELL=js`); walk
   the R1 routes and actions, comparing with the wasm shell where possible.
3. Fix each discrepancy with a JS/Go test; re-run the affected suites.
4. Write the parity checklist and update docs/index notes.
5. Run the Definition of done, commit on `step/M12-21-browser-parity`, flip
   the index row, merge to `main`.

## Tests

Any new regression tests added for gaps found; the step's parity checklist
names the existing tests that cover each flow. No minimum new test count is
prescribed, but each fixed gap must have one.

## Definition of done

- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-js-tests.sh` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- `./scripts/ci-lint.sh` passes (or documented environment blockers only).
- `./scripts/run-e2e.sh` run or explicitly recorded as not run with the
  environment reason; never silently skipped.
- Browser walkthrough recorded (or explicitly not run with the JS test
  coverage named for each R1 flow) in the step's Implementation notes.
- Commit `M12-21: verify browser parity and fix JS shell gaps` on branch
  `step/M12-21-browser-parity`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- `make check` may fail on a host with an active `tempest` service or missing
  `spk`; that is an environment fact, not a JS shell failure. Record the
  baseline/blocker honestly and do not weaken tests (see the project notes on
  hermetic backup/e2e tests).
- Do not claim a browser check ran if no browser was available; name the
  tests that cover the path and mark the manual check "not run".
- A route hash can be correct while a nested view's class or aria-label
  differs; compare the generated DOM structure against the Go view files, not
  just the presence of text.
- The SSE event stream can buffer behind a proxy or not flush in a test server;
  when verifying offers, check the `Content-Type`/flush and that `pendingOffers`
  catches up on reload.
- Any fix that changes a bridge DTO must update the corresponding Go bridge
  test and `doc/develop/shell-bridge.md` in the same commit.
