# M13-06 - Require explicit confirmation for email login links

Milestone: M13 - Security audit hardening
Plan item: M13.6 (audit finding 7)
Depends on: M13-04
Blocks: nothing
Size: one day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). The email magic-link route
`GET /login/email/{token}` (`internal/server/main/server.go:653-715`) reads and
deletes the single-use sturdy ref, then immediately calls `loginWithCredential`
and redirects to `/`. There is no confirmation page and no state binding. An
attacker can request a login email for their own address, obtain their own
token (from their mailbox), and send the victim a link to
`/login/email/<attacker-token>`; the victim's browser is silently logged into
the attacker's account (login CSRF / session swap). The shell's login form
navigates to the same URL for a manually entered token
(`internal/server/embed/shell/state.js:357`).

The link is delivered in an email (`shell_bridge_auth.go:114-123`), so a GET
must remain the entry point; an HTML mail client cannot POST. The repo has
server-rendered templates under `internal/server/main/templates/` (see
`login-dev.html`, `login-error.html`), parsed with `parsePage` /
`templateSource` and rendered with `s.renderHTML` (`invites.go:652-670`). The
translation catalog is `internal/browser/intl/locales/en.json`, gated by
`scripts/ci-lint.sh` (`go generate ./internal/browser/intl/...` must be a
no-op). `session.Store.SealToken` / `UnsealToken` already exist for
purpose-bound encrypted tokens (`internal/server/session/store.go:63-91`).

The existing flow test is `TestEmailLinkStillWorks` in
`internal/server/main/auth_test.go:311-360`; it currently expects a `GET` to
303 with a session cookie and consume the token. That test must change to
match the two-phase flow.

Line numbers are as of commit `1efc46f`.

## Goal

A navigation to the email link no longer logs the browser in or consumes the
token. It renders a localized confirmation page with a POST form. Only a
same-origin POST with the intent cookie set by that page consumes the token
and creates the session; a POST without/mismatching that cookie is refused and
leaves the token intact.

## Requirements

R1. Split the handler into two methods on the same path:

   - `GET /login/email/{token}`: look up the sturdy ref **without deleting
     it** (read-only transaction, `defer tx.Rollback`), validate that its
     object is an `emailLoginToken`, and render a new template
     `internal/server/main/templates/login-email.html` with status 200,
     `Cache-Control: no-store`, `Vary: Accept-Language, Cookie` (use
     `s.renderHTML`). The form posts to the same path:
     `<form method="post" action="{{.Action}}"><button type="submit">...`.
     `Action` is `/login/email/` + `url.PathEscape(token)`; do not build HTML
     by string concatenation. An unknown/expired/wrong-type token keeps the
     existing 400 plain response or error page and sets no cookie.
   - `POST /login/email/{token}`: verify the intent cookie (R2), then run the
     existing consume-and-login logic (`RestoreSturdyRef`,
     `DeleteSturdyRef`, commit, type check, `loginWithCredential`, redirect
     to `/` with 303). Clear the intent cookie on success and on rejection.

   Register both methods in `server.go:653` (`GET` and `POST`); keep the
   existing route path.

R2. Intent binding: on a valid GET, set a short-lived host-only cookie, e.g.
   `tempest-email-login-intent`, containing
   `base64.RawURLEncoding.EncodeToString(sealed)` where `sealed` is
   `s.sessionStore.SealToken([]byte(token))`. Attributes: `Path=/login/email`,
   `MaxAge=600`, `HttpOnly`, `SameSite=Lax` (the link is a cross-site top-level
   navigation, so Strict would drop it on the POST if the user comes from an
   external context; Lax is required here), `Secure` from
   `s.cfg.HTTP.isHTTPS(req)`. On POST, read the cookie, unseal, decode and
   compare to the path token with `subtle.ConstantTimeCompare`; if absent,
   invalid, or mismatched, return 400 (or 403) with a generic error and do not
   touch the sturdy ref. `M13-01`'s Origin gate additionally blocks
   cross-origin form POSTs on the root host.

R3. Template text and catalog: add the needed keys to
   `internal/browser/intl/locales/en.json` (e.g. `login_email.confirm_title`,
   `login_email.confirm_body`, `login_email.confirm_button`,
   `login_email.invalid`), use `{{T "login_email.confirm_title"}}`-style
   calls in the template, and run
   `go generate ./internal/browser/intl/...` so `scripts/ci-lint.sh`'s
   normalization check passes. Keep the page accessible (heading, form,
   submit button; mirror `login-dev.html`'s `<!doctype html>`/`lang`/viewport
   structure as appropriate).

R4. The `POST` handler must not write a session cookie before the intent
   check passes. A rejected POST must leave the token restorable by the
   legitimate user (verify by retrying a valid GET+POST in a test).

R5. Audit log/debug entries must not log the raw token or the email address
   at info level. Reuse existing error handling style.

R6. Do not change the email body, the token lifetime (10 minutes in
   `sendEmailAuthToken`), or the shell's manual-token navigation
   (`state.js:357`); the GET page is the new intermediate for both the email
   link and manual entry.

## Design

Factor the current lookup/consume body into helpers, for example:

```go
func (s *server) emailLoginTokenAddress(tx database.Tx, token string) (string, error)
func (s *server) consumeEmailLoginToken(w http.ResponseWriter, req *http.Request, token string) (string, bool)
```

`emailLoginTokenAddress` calls `RestoreSturdyRef` and validates the
`SystemObjectId` union without mutating. The GET handler uses it; the POST
handler uses `consumeEmailLoginToken`. Keep the error messages currently
asserted by tests where practical (the existing invalid-token response body is
`"No such token (maybe expired?)"`).

The intent cookie seals the token under the session key with the existing
sturdy-ref AD; do not add a new crypto primitive. Because the cookie is
host-only on the root host and the POST requires both the path token and the
cookie, an attacker cannot make the victim's browser complete a login with
the attacker's token by a simple link (the victim sees and must submit the
confirmation form), and a cross-origin form POST is rejected by the origin
gate (M13-01). The Lax cookie is sent on the same-site POST from the
confirmation page.

The shell's login form still navigates to the GET route; the user submits the
confirmation page. If the manual-token flow should skip the page later, that
is a separate product decision; do not add a bypass query parameter in this
step.

## Steps

1. Add `templates/login-email.html` and the `en.json` keys; run the intl
   generator.
2. Refactor `server.go:653-715` into GET (peek + render + set intent cookie)
   and POST (intent check + existing consume/login). Put shared helpers in
   `auth.go` or a new `email_login.go` in package `servermain`.
3. Clear the intent cookie explicitly on success/failure (use attributes
   matching `Path=/login/email`, `SameSite=Lax`; a helper in the same file is
   fine because `session.ClearCookie` uses `Path=/` and Strict).
4. Update `TestEmailLinkStillWorks` for GET -> 200 confirmation, no session
   cookie, token still present; extract the intent cookie from the GET
   response and POST it to complete login; assert the token is gone on second
   POST.
5. Add invalid/missing-intent tests and a cross-origin POST test.
6. Check `doc/users.md`/`doc/configure.md` for magic-link wording and update
   if they describe immediate login.

## Tests

- `TestEmailLinkStillWorks` (updated): seed a sturdy ref as the current test
  does; GET returns 200 `text/html`, sets the intent cookie, sets no session
  cookie, and a second GET still returns 200 (token not consumed). POST with
  the intent cookie returns 303, sets the user-session cookie and creates the
  account; a reuse POST returns 400.
- `TestEmailLinkPostWithoutIntentRejected`: POST with no cookie, a foreign
  cookie, and a cookie sealed for a different token all return 400/403 and do
  not delete the sturdy ref (a subsequent valid GET+POST still logs in).
- `TestEmailLinkInvalidTokenConfirmedPage`: unknown token GET returns the
  existing 400 and sets no intent cookie.
- `TestEmailLinkPostSetsNoSessionOnFailure`: assert no `sandbox-user-session`
  `Set-Cookie` on the rejection path.
- Catalog/template tests: `go generate ./internal/browser/intl/...` is clean
  and `./scripts/doc-check.sh` / `scripts/ci-lint.sh` pass.

## Legacy import parity

No database schema or column change (sturdy refs already exist); importer and
`M7-05a` parity table untouched.

## Definition of done

- `gofmt -l` clean on touched Go files.
- `go test ./internal/server/main/ -run 'TestEmailLink|TestEmailLogin' -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` passes.
- `go generate ./internal/browser/intl/...` produces no diff (commit order:
  generate and commit the catalog with the step).
- `make check` passes.

## Pitfalls

- `RestoreSturdyRef` may itself mutate/delete, depending on the database
  helper's semantics; read `internal/server/database/queries_keyring.go` (or
  the SQL implementation) before using it for the peek path. If it deletes
  or updates, use the read-only lookup method or add one; do not assume from
  the name. The transaction in the current handler calls `DeleteSturdyRef`
  explicitly, so the peek must call neither.
- `renderHTML` clones the template and sets status before executing; the
  template's `T` helper escapes arguments, so `.Action` is attribute-escaped.
  Still URL-escape the token with `url.PathEscape` before putting it in the
  action.
- A GET confirmation page must not set a session cookie or create an account.
  `loginWithCredential` does both; call it only on POST.
- The `en.json` key gate fails the whole `ci-lint` if the template uses a key
  missing from the catalog, or the catalog has an unused server key. Run the
  generator after editing, not before.
- Keep the cookie `SameSite=Lax`; the email link may be opened from a webmail
  domain, and a Strict cookie would not be sent on the POST from that
  navigation. Do not use `Path=/` on the intent cookie; scope it to
  `/login/email`.
- Do not leak whether a token exists through a different status/body for
  missing vs expired unless the existing behavior already does; keep the
  generic 400 message.
- `M13-04` changes the send path, not the consume path; if both steps are
  developed together, keep the rate limiter only in `sendEmailAuthToken`.

## Implementation notes

Implemented in `internal/server/main/email_login.go` (new) with
`templates/login-email.html` and four `login_email.*` catalog keys in
`internal/browser/intl/locales/en.json`:

- `server.go` now registers `GET` and `POST /login/email/{token}`; the
  handlers are `handleEmailLoginGet` and `handleEmailLoginPost`.
- `emailLoginTokenAddress(tx, token)` restores the sturdy ref and validates
  the `emailLoginToken` object type without deleting the ref (the read-only
  GET transaction rolls back). `consumeEmailLoginToken` uses the same helper,
  then deletes the ref and commits. Errors map to the same 400 bodies as
  before (`No such token (maybe expired?)`, `token has the wrong type`).
- GET sets `tempest-email-login-intent` (`Path=/login/email`, `MaxAge=600`,
  `HttpOnly`, `SameSite=Lax`, `Secure` from `isHTTPS`) holding
  base64url(`sessionStore.SealToken([]byte(token))`), renders the page with
  `s.renderHTML` (`Cache-Control: no-store`, `Vary: Accept-Language, Cookie`)
  and does not create an account or session. Action is `/login/email/` +
  `url.PathEscape(token)`, escaped by `html/template` in the attribute.
- POST clears the intent cookie, unseals and compares the cookie with the path
  token using `subtle.ConstantTimeCompare`, and on mismatch renders
  `login_email.invalid` as 400 without touching the sturdy ref or writing any
  session cookie. Debug logs never include the token or address.
- Deviation 1: the POST validates the token type before deleting the ref
  (inside the same transaction), so a wrong-type token is left intact instead
  of deleted as the old handler did after its commit. No test relied on the
  old deletion; the response is unchanged.
- Tests: `TestEmailLinkStillWorks` rewritten for GET 200 page / intent cookie /
  no session / token intact, POST 303 + session + consumed, reuse POST 400;
  new `TestEmailLinkPostWithoutIntentRejected` (no cookie, foreign cookie,
  cookie for another token, then a valid GET+POST succeeds),
  `TestEmailLinkCrossOriginPostRejected` (M13-01 gate 403),
  `TestEmailLinkInvalidTokenConfirmedPage`,
  `TestEmailLinkPostSetsNoSessionOnFailure`. RED proven by mutating the
  intent check to `if false && ...` (the rejection test failed).
  `doc/users.md` now describes the confirmation page; no schema change, so
  the legacy importer and `M7-05a` parity table are untouched.
  `make check` (Go suite, JS suite, e2e, doc-check, check-fixmes) passes;
  `M13-07`, `M13-08` and `M13-09` are implemented (see their Implementation
  notes); all M13 steps are done.
