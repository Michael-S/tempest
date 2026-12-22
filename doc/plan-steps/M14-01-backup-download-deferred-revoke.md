# M14-01 - Defer backup download object-URL revocation

Milestone: M14 - Security audit follow-ups
Plan item: M14.1 (follow-up audit finding 1)
Depends on: M13-02
Blocks: M14-02
Size: half a day
Status: implemented

## Context

Follow-up security audit of the M13 hardening fixes at commit `53d983d`
(2026-12-22). `M13-02` moved the grain backup from a GET navigation to a
CSRF-protected `POST /grain/{id}/backup` and made the JS shell download the
zip with `fetch` + `response.blob()`.

`downloadBackup(id)` in `internal/server/embed/shell/state.js:1835-1894`
creates the object URL, appends and clicks an anchor, **then revokes the
object URL synchronously in the same tick** (`state.js:1877-1890`):

```js
const objectURL = URL.createObjectURL(blob);
const link = document.createElement("a");
link.href = objectURL;
link.download = (title !== "" ? title : id) + ".zip";
if (document.body && typeof document.body.appendChild === "function") {
  document.body.appendChild(link);
}
link.click();
if (typeof link.remove === "function") {
  link.remove();
} else if (link.parentNode && typeof link.parentNode.removeChild === "function") {
  link.parentNode.removeChild(link);
}
URL.revokeObjectURL(objectURL);
```

Browsers fetch the `blob:` URL asynchronously after `a.click()`. Revoking the
URL synchronously races that fetch and can cancel the download with no error
on the page — Firefox bug 1282407 documents exactly this for a blob download
with the `download` attribute, and common practice (e.g. FileSaver.js) waits
tens of seconds before revoking. The result is a silent no-op when the user
clicks **Download backup** in Firefox or Safari (and intermittently
elsewhere, worse for large blobs).

The JS test in `internal/server/embed/jstest/open_grains.test.js:565-595`
asserts the menu button and that clicking it calls `POST /grain/<ID>/backup`
with `credentials: "same-origin"` and `X-Tempest-CSRF: csrf-token`, and that a
500 response records `backup download failed`. It never observes
`URL.createObjectURL`/`URL.revokeObjectURL`, so this escaped CI. The DOM stub
(`internal/server/embed/jstest/dom_stub.js`) supports `createElement`,
`appendChild` and `remove`; other shell tests already capture long
`setTimeout` callbacks by temporarily wrapping `globalThis.setTimeout` (see
`internal/server/embed/jstest/activity.test.js:165-180` and
`grain_panels.test.js:699-713`).

Line numbers are as of commit `53d983d`.

## Goal

A backup download started from the shell opens correctly in browsers that
fetch blob URLs asynchronously: the object URL and anchor are cleaned up after
a delay, never synchronously in the click handler. Existing fetch/CSRF/error
behavior is unchanged until `M14-02` replaces the blob path with a streaming
form POST (`M14-02` has since done so).

## Requirements

R1. In `downloadBackup` (`internal/server/embed/shell/state.js`), keep the
   existing fetch, blob, anchor creation and click order, but do **not**
   remove the anchor or call `URL.revokeObjectURL` synchronously after
   `link.click()`. Define a module-level delay constant (for example
   `const BACKUP_DOWNLOAD_REVOKE_DELAY_MS = 60000;`) and schedule one cleanup
   callback with `setTimeout` that:
   - removes the anchor (same `link.remove()` / `parentNode.removeChild`
     fallback as today);
   - calls `URL.revokeObjectURL(objectURL)`.

   If `typeof setTimeout !== "function"`, do nothing further (never fall
   back to a synchronous revoke). Keep the guard that only does this when
   `document` and `URL.createObjectURL` exist; keep the returned
   true/false semantics and the `errors.backup_failed` dispatches unchanged.

R2. Do not change the URL, method, headers, credentials, error handling or
   the `errors.backup_failed` key in this step. `M14-02` replaces the
   fetch/blob download with a streaming form POST; this step is the small
   correctness fix that can land first on its own.

R3. Extend the download test in
   `internal/server/embed/jstest/open_grains.test.js` (the test currently
   around lines 565-595) to prove the timing contract:
   - install spies on `globalThis.URL.createObjectURL` and
     `globalThis.URL.revokeObjectURL` (save the originals and restore them in
     a `try/finally` or `t.after` hook so later tests are unaffected);
   - capture the long timer scheduled by the cleanup by wrapping
     `globalThis.setTimeout` for delays `>= 1000` ms and passing short
     (`0` ms) timers through unchanged, following the existing
     `captureLongTimers` pattern in `activity.test.js`;
   - click the download button, `await settle()`, and assert
     `revokeObjectURL` has **not** been called yet and the anchor is still
     attached;
   - invoke the captured cleanup and assert `revokeObjectURL` is called with
     the object URL that was created and that the anchor is detached.

   Also keep the existing assertions that the request is `POST` with
   `credentials: "same-origin"` and the CSRF header, and that a 500 response
   records `backup download failed`.

## Design

```js
const BACKUP_DOWNLOAD_REVOKE_DELAY_MS = 60000;

// ... inside downloadBackup, after link.click():
const cleanup = () => {
  if (typeof link.remove === "function") {
    link.remove();
  } else if (link.parentNode && typeof link.parentNode.removeChild === "function") {
    link.parentNode.removeChild(link);
  }
  URL.revokeObjectURL(objectURL);
};
if (typeof setTimeout === "function") {
  setTimeout(cleanup, BACKUP_DOWNLOAD_REVOKE_DELAY_MS);
}
```

The delay is intentionally generous (60 s; FileSaver.js commonly uses ~40 s):
the browser may begin reading the blob long after the click handler returns.

## Steps

1. Edit `downloadBackup` in `internal/server/embed/shell/state.js` to defer
   the anchor removal and `URL.revokeObjectURL` call.
2. Update/extend the download test in
   `internal/server/embed/jstest/open_grains.test.js` with the URL spies and
   captured long timer, restoring globals afterwards.
3. Run `./scripts/run-js-tests.sh` and the Go suite/`make check`.

## Tests

- `open_grains.test.js` download test (existing, extended): button click
  issues `POST /grain/<ID>/backup` with the CSRF header and does not revoke
  the object URL synchronously; firing the captured cleanup revokes the
  created object URL and detaches the anchor; a 500 response still records
  `backup download failed`.
- Existing JS suite tests continue to pass (no other module changed).

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `gofmt -l` is not needed for this step (JS only), but the working tree has
  no unrelated edits.
- `make check` passes (doc-check, Go suites, JS suite, e2e).
- Manual browser check if available: clicking **Download backup** in Firefox
  saves the zip; if no browser is available, record that the test covers the
  deferred-revoke contract only (the 1282407 bug is browser behavior).

## Pitfalls

- Do not "fix" this by keeping `URL.revokeObjectURL` synchronous with a
  comment; the race is the bug.
- `settle()` in `open_grains.test.js` uses `setTimeout(..., 0)`; any timer
  wrapper must pass short timers through or the test's own `await settle()`
  will hang.
- Node's `URL` may already have `createObjectURL`/`revokeObjectURL`; spy on
  and restore the exact original properties rather than assuming they are
  absent.
- Keep the anchor appended to `document.body` before `click()`; some engines
  require it for a programmatic download.
- Do not add an unguarded `setTimeout` reference that breaks environments
  where `setTimeout` is absent; the existing DOM/URL guards are what keep the
  Node test stub working.
- `M14-02` will remove the blob path; do not entangle this small fix with
  server or form-POST changes (done after this step landed).

## Implementation notes

- `internal/server/embed/shell/state.js`: `downloadBackup` now schedules one
  `setTimeout(cleanup, BACKUP_DOWNLOAD_REVOKE_DELAY_MS)` (60 s, module-level
  constant) after `link.click()`; `cleanup` detaches the anchor and calls
  `URL.revokeObjectURL(objectURL)`. There is no synchronous remove/revoke and
  no synchronous fallback when `setTimeout` is absent. The fetch, CSRF header,
  error handling and `errors.backup_failed` key are unchanged.
- `internal/server/embed/jstest/open_grains.test.js`: extended the download
  assertions in `focused open-grain tab renders the menu and rename form and
  renames it in place` with `URL.createObjectURL`/`revokeObjectURL` spies
  restored via property descriptors, and a `captureLongTimers()` helper
  (same pattern as `activity.test.js`) that passes `< 1 s` timers through so
  `settle()` still runs. It asserts no revoke and an attached anchor right
  after the click, then fires the captured 60000 ms cleanup and asserts the
  revoke uses the created URL and the anchor is detached. The 500-response
  `backup download failed` assertion is kept.
- The DOM stub sets `href`/`download` as plain element properties rather than
  attributes, so the test finds the anchor by its `href` property.
- RED proven by restoring the pre-step `state.js` for one run: the extended
  test fails on the synchronous-revoke assertion; restored afterwards.
- `make check` passes (doc-check, fixmes, Go suites, JS 158/158, e2e). No
  schema change; importer and `M7-05a` parity table untouched. The manual
  browser DoD was not run; the deferred-revoke timing contract is covered by
  the JS test (the Firefox 1282407 behaviour itself is browser-side).
- Follow-up: `M14-02` (implemented) has since replaced this fetch/blob path
  with the hidden form/iframe POST. `BACKUP_DOWNLOAD_REVOKE_DELAY_MS`, the URL
  spies and the object-URL cleanup are gone; the cleanup delay constant is
  now `BACKUP_DOWNLOAD_CLEANUP_DELAY_MS` for removing the hidden iframe.
