# M12-01 - Add the switchable JS shell scaffold and test harness

Milestone: M12 - JavaScript web client migration
Plan item: M12.1
Depends on: nothing
Blocks: M12-03
Size: half a day
Status: implemented

## Context

The browser shell is a Go program compiled to WebAssembly by TinyGo:
`cmd/webui/main.go` calls `internal/browser/main.Main`, `internal/make/make.go`
builds `internal/server/embed/webui.wasm` (and copies `wasm_exec.js`), and
`internal/server/embed/index.html` instantiates it. The root host's static files
are served by `http.FileServer(http.FS(embed.Content))`
(`internal/server/main/server.go`, `Handler()`). `internal/server/embed/embed.go`
embeds `*.wasm`, `*.js`, `*.html`, `*.css`, `_dev/*`, `icons/*`.

The resource-options document (`doc/frontend-client-resource-options.md`,
option 8) proposed replacing the shell with a lighter stack, and the user chose
the design decisions recorded in `00-index.md` under "M12 JavaScript web client
migration": a server-side JSON/SSE bridge, parallel rollout behind a selector,
vanilla ES modules with direct DOM updates, Node's built-in `node:test` plus an
in-repo DOM stub, and sources embedded directly under
`internal/server/embed/shell/`.

No JavaScript build step or package manager exists yet. The repo has no
`package.json`, and `node` is used only for the wasm tests in
`scripts/run-wasm-tests.sh`. Node on the development host is v26.

## Goal

A new, empty JS shell can be served alongside the existing wasm shell, selected
by `WEBUI_SHELL=js`, with the embedded module, CSS and HTML loading in a
browser; its unit-test runner (`node --test` + an in-repo DOM stub) runs from
`make check`; no feature code has moved yet and the default shell is unchanged.

## Requirements

R1. Add `internal/server/embed/shell/` with these initial ES modules:
   - `dom.js`: a small helper module (at minimum `el(tag, attrs, children)`
     creating elements with attributes/text, `setText(node, text)`,
     `clear(node)`, and `on(node, event, fn)`). No `innerHTML` assignment.
   - `main.js`: boots by importing `dom.js`, finding `document.body`, and
     rendering a placeholder `<div class="main-ui"></div>` with a loading text
     node. It must not touch the DOM merely by being imported (only when boot
     runs, and import stays side-effect free for Node tests).
   Do not create feature files yet. Keep each file small and commented.

R2. Add `internal/server/embed/index-js.html`:
   ```html
   <!doctype html>
   <html>
     <head>
       <meta charset="utf-8">
       <title>Tempest</title>
       <link rel="stylesheet" href="style.css">
       <script type="module" src="shell/main.js"></script>
     </head>
     <body></body>
   </html>
   ```
   Keep the existing `internal/server/embed/index.html` unchanged (wasm loader).

R3. Update `internal/server/embed/embed.go` to embed the shell directory
   (`//go:embed shell`) in addition to the existing patterns. Do not embed
   `internal/server/embed/jstest/` (tests must not be served).

R4. Add `internal/server/embed/package.json` containing exactly
   `{"type": "module", "private": true}` (no dependencies). It is not embedded.

R5. Add `scripts/run-js-tests.sh`, executable (`chmod +x`), mirroring
   `scripts/run-wasm-tests.sh`:
   - `#!/usr/bin/env bash`, `set -euo pipefail`, `cd` to repo root.
   - Require `node` on `PATH`; if missing print a clear message and exit 2
     locally, or exit 1 when `CI` is set. (No Go wasm wrapper is needed.)
   - Run `node --test internal/server/embed/jstest` (forward extra args if
     harmless; do not use npm or any downloaded package).
   - Keep `scripts/run-wasm-tests.sh` working unchanged while the wasm shell
     exists.

R6. Add `internal/server/embed/jstest/dom_stub.js` and at least two tests
   (`dom.test.js`, `scaffold.test.js`):
   - The stub provides a minimal `document`-like object for Node: `createElement`
     returning an object with `tagName`, `attributes`, `className`, `classList`
     (`add`/`remove`/`contains`), `textContent`, `children`, `parentNode`,
     `appendChild`, `removeChild`, `setAttribute`, `getAttribute`,
     `removeAttribute`, `addEventListener`, `dispatchEvent`, `querySelector`,
     `querySelectorAll`, and `style` object. Also minimal `window` with
     `location` (`hash`, `pathname`, `host`, `protocol`), `localStorage`,
     `sessionStorage`, `confirm`, `addEventListener`, and `fetch` stub only
     where a test needs it. Use only Node built-ins (`node:test`, `node:assert/strict`).
   - Tests assert `el` creates the requested tag/attributes/children, `setText`
     updates text, `on` attaches a listener that fires with the event, and no
     module uses `innerHTML`. Tests must not open a network connection.

R7. Add the shell selector:
   - Add `Shell string` to `HTTPConfig` in `internal/server/main/config.go`
     (`"wasm"` or `"js"`). Populate it in `HTTPConfigFromSettings` from
     `os.Getenv("WEBUI_SHELL")`: trimmed, lowercased; empty -> `"wasm"`; an
     unknown value logs one warning and uses `"wasm"`. Do not add a
     `settings.capnp` setting (no schema/doc-check page change).
   - In `server.go`'s `Handler()`, before the catch-all static file route,
     register `GET /` and `GET /index.html` on the root host to serve embedded
     `index.html` when `s.cfg.HTTP.Shell != "js"` and `index-js.html` when it
     is `"js"`, with `Content-Type: text/html; charset=utf-8` and
     `Cache-Control: no-cache`. All other paths stay on the existing
     `http.FileServer(http.FS(embed.Content))`.
   - Keep the default (`wasm`) behaviour byte-for-byte equivalent for existing
     pages and tests.

R8. Add `./scripts/run-js-tests.sh` to the `check` target of `Makefile` (next
   to `run-wasm-tests.sh`). Document the command in `doc/develop/testing.md`
   in one short paragraph (Node built-in test runner, no npm dependencies; the
   wasm shell suite existed until M12-22 removed it).

## Design

The JS shell is a static ES-module tree in the same embedded filesystem as the
current shell assets, so Go's server serves it with no build step. The only
server change in this step is choosing which HTML document answers `/`; the
module graph is fetched by the browser from `/shell/*.js` through the existing
file server. `dom.js` is intentionally tiny: later view modules use it instead
of a framework, and view tests import the same module against the Node DOM stub.

`package.json` with `"type": "module"` makes Node treat the `.js` files as ES
modules for `node --test`; it has no `dependencies` or scripts. The test
directory lives outside the embedded `shell/` directory so server responses
never expose tests.

## Steps

1. Create `internal/server/embed/shell/dom.js` and `main.js`; create
   `index-js.html`; update `embed.go`; create `package.json`.
2. Create `internal/server/embed/jstest/dom_stub.js`, `dom.test.js`,
   `scaffold.test.js`; create `scripts/run-js-tests.sh` and run it.
3. Add `HTTPConfig.Shell`, env parsing and the root HTML route in
   `internal/server/main/config.go` and `server.go`; add server tests in
   `internal/server/main/shell_selector_test.go`.
4. Add `run-js-tests.sh` to the `Makefile` `check` target and update
   `doc/develop/testing.md`.
5. Run the Definition of done, commit on
   `step/M12-01-js-shell-scaffold`, and merge to `main` as described in
   `00-index.md`.

## Tests

- `dom.test.js`: `el` builds a node with tag, attributes (including `class`
  and boolean `disabled`), text and children; `setText` replaces text; `on`
  invokes the handler; `clear` removes children.
- `scaffold.test.js`: importing `main.js` does not throw or touch the DOM;
  the module exposes a boot function (or an equivalent documented entry point)
  that renders the placeholder into the stub body.
- Go `TestShellSelector` (`internal/server/main/shell_selector_test.go`):
  `GET /` returns the wasm document by default and the JS document when
  `HTTPConfig.Shell = "js"`; `GET /index.html` follows the same selector;
  other assets (`style.css`, `shell/main.js`) are still served by the file
  server with their content types.
- Go `TestHTTPConfigShellFromEnv`: unset/empty -> `wasm`, `js`/`JS` -> `js`,
  invalid value -> `wasm`.

## Definition of done

- `./scripts/run-js-tests.sh` passes and fails (exit non-zero) if a test is
  deliberately broken.
- `go test ./internal/server/main -run 'TestShellSelector|TestHTTPConfigShellFromEnv' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-wasm-tests.sh` still passes (the old shell is untouched).
- `make build` passes.
- `./scripts/doc-check.sh` passes after the `doc/develop/testing.md` edit.
- Commit `M12-01: add switchable JS shell scaffold and test harness` on branch
  `step/M12-01-js-shell-scaffold`, update the index Progress row to
  `implemented`, and merge to `main` when done.
- No schema change, so no legacy-import parity mapping is required.

## Pitfalls

- The default `http.FileServer` redirects `/index.html` to `/`; register the
  explicit root HTML routes before the catch-all or tests will see a redirect
  instead of the selected document.
- `go:embed` patterns are relative to `embed.go`'s directory; `//go:embed shell`
  embeds the directory recursively and would embed `jstest` if tests were put
  inside `shell/`. Keep tests in `internal/server/embed/jstest/`.
- Node treats `.js` as CommonJS without a `package.json`; do not rely on
  `--experimental-default-type` flags. `package.json` must be at
  `internal/server/embed/` so both `shell/` and `jstest/` are covered.
- Do not call `document`/`window` at module top level in `main.js`; tests import
  modules under Node, and the wasm shell's old main also waited for `Main()`.
- Do not add npm scripts, lockfiles or dependencies. `scripts/run-js-tests.sh`
  must never run `npm install`.

## Implementation notes

Implemented on `main` (commit `7f109c4` plus this docs commit).

- `internal/server/embed/shell/dom.js` exports `el`, `setText`, `clear`, `on`;
  `el` accepts `[{class: "..."}]` attributes, boolean `true` as an empty
  attribute, and strings/numbers/nodes as children (strings become text nodes
  via `createTextNode`). `internal/server/embed/shell/main.js` exports `boot`
  (returns `null` when no document body exists) and calls it on import only
  when a browser document with a body is present, so Node imports are
  side-effect free.
- `dom_stub.js` exports `createDocument`, `createWindow` and `installDOM`; it
  adds a few helpers beyond the required surface (`createTextNode`,
  `firstChild`, `childNodes`, `hasAttribute`, `removeEventListener`, `click`,
  `toggle`) that the later view modules need. Tests live in `jstest/dom.test.js`
  and `jstest/scaffold.test.js`; the innerHTML ban test strips comments before
  scanning (`dom.js`'s own comment mentions the word).
- `scripts/run-js-tests.sh` forwards extra arguments to `node --test` before
  the test directory. `Makefile` `check` runs it after `run-wasm-tests.sh`;
  `doc/develop/testing.md` documents it.
- Server selector: `HTTPConfig.Shell` is populated from `WEBUI_SHELL` in
  `HTTPConfigFromSettings` (trimmed, lowercased; empty/`wasm` -> `wasm`, `js`
  -> `js`, unknown logs one warning and uses `wasm`). `server.go`'s root
  routes `GET /` and `GET /index.html` call `handleShellIndex` before the
  `http.FileServer` catch-all, serving `index.html` or `index-js.html` with
  `Content-Type: text/html; charset=utf-8` and `Cache-Control: no-cache`.
- Tests: `internal/server/main/shell_selector_test.go`
  (`TestShellSelector`, `TestHTTPConfigShellFromEnv`); JS suite has 7 tests.
  RED proven by temporarily disabling `setText` and forcing the wasm document.
- DoD: `./scripts/run-js-tests.sh`, the named Go tests,
  `./scripts/run-tests.sh -count=1`, `./scripts/run-wasm-tests.sh`,
  `./scripts/doc-check.sh` and `make build` all pass.
- No schema change, so no legacy-import parity mapping is required.
