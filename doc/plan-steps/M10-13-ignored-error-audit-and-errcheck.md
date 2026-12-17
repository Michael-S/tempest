# M10-13 - Audit ignored errors and add an `errcheck` gate

Milestone: M10 - Best-practices review
Plan item: M10.13 (review finding 13)
Depends on: M10-06 (golangci-lint toolchain/config)
Blocks: nothing
Size: 1 day
Status: implemented

## Context

A grep for ignored results (commit `a39ffae`) finds ~143 sites matching
`^\s*(_ = |[a-zA-Z0-9_.]+\.(Close|Rollback|Write)\(\))` in non-test Go code,
plus many `defer x.Close()` / `defer tx.Rollback()` / bare calls whose error
is silently discarded. Most are deliberate best-effort cleanup, but a few are
on user-visible response paths:

- `internal/server/main/invites.go:651-658` (`renderHTML`):
  ```go
  if cloned, err := tmpl.Clone(); err == nil {
      _ = cloned.Funcs(templateFuncMap(requestL10N(req))).Execute(w, data)
  }
  ```
  A template execute error silently truncates the page. 16 call sites.
- `internal/server/main/auth.go:345-352` (`authErrorPage`):
  `_ = tmpl.Funcs(...).Execute(w, msg)` — same, 11 call sites.
- `internal/server/main/health.go:19-29`: `_ = json.NewEncoder(w).Encode(...)`
  after `WriteHeader` (health payload).
- `internal/server/main/restore.go:139-144`:
  `_ = json.NewEncoder(w).Encode(...)` after `WriteHeader(201)`.
- `internal/server/main/server.go:476` (`475` at `a39ffae`; shifted by
  `M10-01`):
  `session.WriteCookie(...)` result ignored (near the `M10-01` path).
- `internal/server/main/invites.go:301`:
  `session.WriteCookie(...)` result ignored.
- `internal/server/update/apply.go:273,313,333,380,382,395`: ignored cleanup
  `os.RemoveAll`/`os.Rename`/`svc.Stop()` errors in update apply/rollback
  paths (some may need only logging).
- `internal/server/main/admin_ops.go:223`: `_ = filepath.WalkDir(...)` (best
  effort disk stats; WalkDir errors inside callback deliberately ignored).
- `internal/server/main/ipnetwork.go:586`: `_ = c.conn.Close()` (cleanup).
- `internal/server/main/restore.go:142`, `admin_ops.go`, `cmd/test-app/main.go:165`
  (`_ = buf`), `internal/e2e/app.go:197` (`ce.SetDescriptionHtml` in test
  harness).
- `cmd/test-app/main.go`/tests: do not change test harness behavior broadly.

`M10-06` adds golangci-lint and enables staticcheck/gosec/etc. but explicitly
leaves `errcheck` disabled until this step. Note golangci-lint's `errcheck`
by default ignores errors explicitly assigned to `_` when `check-blank: false`
(the default), so `_ = ...` lines are usually not reported; it reports calls
whose returned error is discarded without assignment (e.g.
`session.WriteCookie(...)`, `http.Error`? no; `defer f.Close()` may be
reported depending on configuration). Run it first to get the real list rather
than guessing from regexes.

## Goal

`errcheck` is enabled in `golangci-lint`, errors on user-visible response paths
are handled (logged with context), deliberate best-effort cleanup is either
explicitly annotated or configured as an allowed exclusion with a reason, and
CI prevents new silently dropped errors.

## Requirements

R1. **Enable `errcheck` in `.golangci.yml`** (from `M10-06`) with:
   - `errcheck` enabled; set `check-type-assertions`? keep default or false
     with comment; `check-blank: false` (explicit `_ =` remains allowed).
   - a short, documented `exclude-functions` list only for provably safe
     best-effort cleanup where ignoring is the contract, e.g.:
     - `(*database/sql.Tx).Rollback` (error paths; the commit is checked; use
       a comment pointing at the convention)
     - `(*os.File).Close` on read-only temp files? Prefer not to exclude
       broadly; instead `//nolint:errcheck // ...` at the specific cleanup
       lines if the list is small.
     Review the real errcheck output and choose the smallest exclusion list;
     every exclusion needs a one-line reason in the YAML comment. Do not
     exclude `Write`, `Encode`, `Execute`, `WriteCookie`, or anything that
     feeds a response body.
   - run it in `scripts/ci-lint.sh` via the existing `golangci-lint run`
     invocations from M10-06 (nothing new to wire if errcheck is in the
     enabled list).

R2. **Fix the user-visible/stream errors** (handle and log, or return before
   headers if possible):
   - Change `renderHTML` (`invites.go:651`) to a method/helper that can log:
     e.g. `func (s *server) renderHTML(req *http.Request, w http.ResponseWriter,
     status int, tmpl *template.Template, data any)` and on `Execute` error
     call `s.log.Error("rendering page", "template", tmpl.Name(), "error", err)`.
     Update the 16 call sites (all in `servermain` handlers where `s` is in
     scope; verify each, some may be in functions without `s` — pass the
     logger explicitly if so). Keep `Cache-Control: no-store`, `Vary`, and
     status behavior; if `Execute` fails after `WriteHeader`, only logging is
     possible (state that in a comment). Also log the `Clone` error rather
     than silently skipping rendering.
   - Change `authErrorPage` (`auth.go:345`) similarly to accept/take a
     `*slog.Logger` or become `(s *server)`; log execute/clone errors; update
     11 call sites.
   - `health.go`: check `Encode` error; log via `s.log.Error`/`Debug`; the
     status/body are already committed by `WriteHeader` so logging is the
     best available behavior (or encode to a buffer first and write once, if
     you prefer a 500 on encode failure — but the JSON is static and cannot
     fail; choose check+log).
   - `restore.go` 201 JSON: check `Encode` and log; the restore has already
     committed, so log is acceptable; do not change the response contract.
   - `server.go:476` (`475` at `a39ffae`): check `session.WriteCookie` errors
     and log (server.bug fix at server.go:475 may already be touched by
     M10-01; coordinate). A failed cookie write should be logged with context
     (`grainID`/`accountID` or invite context as available; never log the
     session payload/token).
   - `internal/server/update/apply.go` cleanup errors: inspect each; at
     minimum log `os.Rename` failures in rollback/staging paths (they affect
     recovery) and `svc.Stop()` errors in the rollback path; `RemoveAll`
     best-effort cleanup may stay ignored with a justified comment/`//nolint`.
     Be careful not to change the returned error semantics of the update
     transaction unless it is clearly a bug; log and continue is the default
     for cleanup.
   - `invites.go`/`admin_ops.go`/`ipnetwork.go`/e2e/test-app `_ =` lines:
     these are explicit `_ =` and errcheck default won't flag them; do not
     churn them except where a real user-visible error is being swallowed
     (e.g. template rendering above). For `ipnetwork.go:586` Close in a
     defer/cleanup path, leaving it is acceptable; annotate if errcheck
     reports it.

R3. Run `golangci-lint run` (host + wasm) and resolve all `errcheck` findings
   reported (not just the listed ones). For genuinely best-effort patterns,
   use a line-level `//nolint:errcheck // <reason>` or the small
   `exclude-functions` list; never disable the linter. Re-run until clean.

R4. **Tests:**
   - Existing tests cover rendering paths; add focused tests where behavior
     changes are observable:
     - `TestRenderHTMLStillRenders` (optional; existing handler tests cover
       successful rendering). To prove error instrumentation, a test with a
       template whose execution fails (e.g. a template calling a function that
       errors, or write to a failing `ResponseWriter`) asserting the log/error
       path does not panic and no 500 is attempted after headers. If a
       failing `ResponseWriter` is used, `Execute` returns a write error; feed
       a `http.ResponseWriter` wrapper that returns an error from `Write` and
       capture the slog output via a test logger/handler to assert an error was
       logged. If that is awkward, verify the helper returns/logs via a unit
       call with a deliberately broken template (parse a template that calls a
       missing key? `Execute` error) and keep the handler path test simple.
     - `TestWriteCookieErrorIsLogged` if you add logging at `invites.go:301`
       (construct a session store that errors on seal or a ResponseWriter
       that fails — if seal cannot fail easily, this is optional; do not add
       contrived tests).
   - DoD includes the RED proof: temporarily revert one `Execute` error check
     (e.g. make `renderHTML` ignore the error) and confirm the new test or
     errcheck fails.

## Design

Logging is the only recovery option once headers are written, but logging
makes template/encoding failures visible instead of producing a silently
truncated page/JSON. Use the existing `s.log` (`slog`) with structured fields;
do not log response bodies or secrets. `renderHTML` already has a `req` and
`w`; changing it to a method is mechanical (16 call sites). `authErrorPage` is
called from handlers (11 sites), all in `servermain`; convert it similarly. If
some call sites are package-level helpers without `s`, pass the logger as the
first parameter instead of making a method; choose one convention and keep it
consistent.

Errcheck configuration: prefer fixing over exclusions. The only common
ignored error in Go servers that is routinely accepted is `defer tx.Rollback()`
after a checked `Commit`; if errcheck reports deferred `Rollback`, either
wrap it (`defer func() { _ = tx.Rollback() }()`) or exclude
`(*database/sql.Tx).Rollback` with a comment. Do not add a global exclusion
for `Close` or `Write`.

## Steps

1. Enable errcheck in `.golangci.yml`; run `golangci-lint run` on host and wasm
   packages to get the exact findings list.
2. Fix `renderHTML`, `authErrorPage`, health/restore JSON encodes,
   WriteCookie calls, and inspect `update/apply.go` cleanup paths per R2.
3. Resolve any remaining errcheck findings with fixes or justified nolint/
   minimal excluded functions.
4. Add tests as in R4; prove RED by reverting one handling change.
5. Run all checks; commit on `step/M10-13-errcheck` as
   `M10-13: handle user-visible errors and enable errcheck`.

## Tests

- New/extended tests: `TestRenderHTMLLogsExecuteError` (or equivalent),
  `TestHealthEncodeErrorIsLogged` only if straightforward; otherwise the
  Logger assertion via a broken template/ResponseWriter is enough. Do not add
  tests that cannot deterministically trigger the error.
- RED proof: revert one error check and observe errcheck or the new test
  failing; note it in Implementation notes.
- Existing main/server tests, session tests, update tests all pass.

## Legacy import parity

No database schema or column change; importer untouched. Any `tx.Rollback`
annotations do not alter transaction behavior.

## Definition of done

- `./scripts/ci-lint.sh` runs golangci-lint with errcheck enabled and passes.
- `golangci-lint run` produces no errcheck findings (host and wasm package
  lists).
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` pass.
- `doc/develop/ci.md` mentions errcheck is enabled and the exclusion policy.
- Branch `step/M10-13-errcheck` merged to `main`; update `Status:` and the
  `M10-13` row in `00-index.md`.

## Pitfalls

- `errcheck` with default `check-blank: false` does not flag `_ = foo()`;
  enabling `check-blank: true` would flag all ~143 explicit blanks and create
  a huge noisy change. Keep it false and document that explicit `_ =` is an
  intentional marker; the gate catches calls whose result is silently dropped
  without even an assignment.
- Do not log secrets or session cookie values when adding error logs; log the
  error and contextual ids only.
- `renderHTML` may be called before `WriteHeader`; if `Clone`/`Parse` fails
  before any write, you could return 500, but the template is parsed at package
  init and `Clone` should not fail; keep behavior simple (log) unless a test
  demands otherwise.
- `server.go:476` (`475` at `a39ffae`) is also edited by `M10-01`; merge/rebase
  carefully. This step checks the `WriteCookie` error (logging); M10-01 adds
  the missing `return` on the unseal failure path.
- `s.log` may be nil in minimal `&server{}` tests; use guards or ensure the
  changed helpers are called only on servers built by `newTestServer`; check
  existing tests before assuming.
- Do not change the update apply/rollback return semantics casually; those
  paths are sensitive (release updates). Logging cleanup failures is safe;
  turning cleanup failures into primary errors may change rollback behavior.
- Template `Execute` errors can be nil even when the response writer fails
  late; do not over-engineer a fatal 500 after headers are sent.

## Implementation notes

- **Scale and policy (chosen with the user).** Enabling `errcheck` reported 918
  findings (608 non-test, 304 in tests), far above the Context's ~143 grep
  estimate. The user chose the strict policy: exclude only `Rollback` and
  `fmt.Fprint*`, resolve every other finding, and mark deliberate best-effort
  cleanup with explicit `_ =` / wrapped `defer func() { _ = ... }()` (not
  line-level `//nolint`). `.golangci.yml` enables `errcheck` with
  `check-blank: false` and an `exclude-functions` list of
  `(zenhack.net/go/tempest/internal/server/database.Tx).Rollback`,
  `(*database/sql.Tx).Rollback` (the migration runner uses `*sql.Tx` directly),
  `fmt.Fprint`, `fmt.Fprintf` and `fmt.Fprintln`; each has its reason inline.
  No `Close`/`Remove`/`Write` exclusion was added, and `check-blank` stays
  false so `_ =` is the documented marker for an intentional ignore. After the
  exclusions, ~451 findings remained (291 non-test, 161 test), all resolved
  (mechanical cleanup markers plus the real handling below).
- **R2 user-visible handling.** `renderHTML` (`invites.go:655`) and
  `authErrorPage` (`auth.go:346`) are now `(s *server)` methods that log
  template `Clone`/`Execute` errors with `tmpl.Name()` and status (guarding
  `s.log != nil` for minimal test servers); all 16 and 11 call sites became
  `s.renderHTML`/`s.authErrorPage`. `health.go` checks both JSON encodes and
  logs at Error; `restore.go` checks the 201 JSON encode and logs with the new
  grain id; `server.go` (init cookie) and `invites.go` (signup cookie) check
  `session.WriteCookie` and log the error with grain id / signup context
  (never the cookie payload); `update/apply.go` logs `svc.Stop`, `os.Rename`
  and `os.RemoveAll` failures in the rollback/staging paths (`rollback` now
  takes the apply logger). Other response-body writes the linter found
  (`avatar.go`, `icons.go`, `orgs.go` branding, the two `server.go` token
  error bodies) check the error and log at Debug; the websession adapter and
  test writes use explicit `_, _ = w.Write(...)`.
- **Other real fixes.** `internal/make/make.go` wraps `r.RecordFile` in
  `chkfatal` (`fs.Parse` is `flag.ExitOnError`, so `_ =` is explicit intent;
  the informational `du` call is `_ =`); `powerbox.go`'s `out.Set` and the
  shell's `p.SetInto`/`p.SetTitle` propagate their errors; the shell's
  `json.Unmarshal` of the revoke response is explicitly `_ =` (a missing body
  is documented as success). `responsestream.go` ignores the documented
  idempotent `commitSize` result explicitly. All remaining findings, including
  test files, convert `defer x.Close()`/`defer os.Remove(...)` to wrapped
  defers and bare cleanup calls to `_ =` markers; no behavior was changed.
- **Tests / RED.** Added `internal/server/main/render_logging_test.go`
  `TestRenderHTMLLogsExecuteError` (write-failure and execute-failure
  subcases, capturing slog output). Reconstructing RED by reverting the
  `Execute` check in `renderHTML` to `_ = ...` made both subcases fail with no
  logged error; restoring it passes. No schema change, so the legacy importer
  and `M7-05a` parity table are untouched.
- **DoD.** `GOVULNCHECK_OFFLINE=1 ./scripts/ci-lint.sh` passes (both
  golangci-lint invocations report 0 issues; shellcheck is not installed on
  this host and was skipped by the script), as do `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh` and
  `scripts/check-fixmes.sh`. `doc/develop/ci.md` records that `errcheck` is
  enabled and the exclusion policy. This was the last planned step; branch
  `step/M10-13-errcheck` was merged into `main`.
