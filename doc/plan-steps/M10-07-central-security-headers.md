# M10-07 - Central response-header middleware (nosniff, HSTS, referrer, framing)

Milestone: M10 - Best-practices review
Plan item: M10.7 (review finding 7)
Depends on: nothing
Blocks: nothing
Size: half a day
Status: implemented

## Context

The final handler in `internal/server/main/server.go:413` (`Handler()`) is
wrapped as `s.observeInterfaces(s.checkExternalHost(s.languageOverride(s.dispatchBearerToken(r))))`
(see `interfacemetrics.go`). There is no central header middleware.

Headers set today (commit `a39ffae`):

- `X-Content-Type-Options: nosniff` only in individual handlers:
  `avatar.go:220`, `icons.go:32`, `backup.go:68`, `orgs.go:262`,
  `publish.go:198`. Not on the shell HTML pages, login/admin pages, `/health`,
  grain-proxy responses, or error responses.
- `Referrer-Policy: no-referrer` only in `publish.go:199` (public sites).
- `Content-Security-Policy`: the shell app-proxy path `ServeApp` in
  `internal/server/main/app.go:16-28` calls `uiContentSecurityPolicy(...)`
  (line 64-90) — `default-src 'none'`, `script-src 'self' unsafe-inline
  unsafe-eval data: blob:`, etc., no `frame-ancestors`; public sites use
  `publicSiteCSP` in `publish.go:200`; ordinary server HTML pages rendered by
  `renderHTML` (`invites.go:651-659`) and `authErrorPage` (`auth.go:345-352`)
  have no CSP.
- No `Strict-Transport-Security` anywhere in the tree (grep confirms).
- No `X-Frame-Options` anywhere.

Important framing constraint: `ServeApp` serves hosted apps on
`ui-<grainID>.<root>` and those pages are embedded in an iframe by the shell
on the root host. `X-Frame-Options: SAMEORIGIN` would break them (subdomains
are different origins); `DENY` definitely would. Any anti-framing header must
either allow the root host (CSP `frame-ancestors` including the root origin)
on app-proxy hosts, or be limited to root-host pages.

`HTTPConfig.isHTTPS(req)` (`config.go`/`listeners.go` area; used for cookie
`Secure`) knows the TLS/proxy scheme; `HTTPConfig.externalRequest(req)` returns
`(scheme, host)`. `s.cfg.HTTP` is available in the middleware.

## Goal

Every Tempest HTTP response carries a consistent baseline of low-risk security
headers; HSTS appears on HTTPS responses only; anti-framing protections do not
break the shell's grain iframes; existing specific CSPs are preserved.

## Requirements

R1. Add `internal/server/main/headers.go` with
   `func (s *server) securityHeaders(next http.Handler) http.Handler`. Wire it
   as the outermost-or-just-inside-observer wrapper in `Handler()`:
   `s.observeInterfaces(s.securityHeaders(s.checkExternalHost(...)))` or
   `s.securityHeaders(s.observeInterfaces(s.checkExternalHost(...)))` — pick
   one and document; headers must be present on 403 host-rejection and 404
   responses too, so wrap **outside** `checkExternalHost` (and inside or
   outside `observeInterfaces` is fine; outside observer avoids counting but
   headers must not depend on counting). Use `s.cfg.HTTP.externalRequest(req)`
   to classify the host (same as `checkExternalHost`/`classifyInterface`) and
   `s.cfg.HTTP.isHTTPS(req)` for scheme.

   For every response set (using `Header().Set` so a handler can override):
   - `X-Content-Type-Options: nosniff`
   - `Referrer-Policy: strict-origin-when-cross-origin` (publish.go's
     `no-referrer` still wins because the handler sets it later; do not change
     that behavior)
   - `Strict-Transport-Security: max-age=15552000` (180 days; or 31536000 —
     pick and document) **only** when `isHTTPS(req)` is true; do not add
     `includeSubDomains` or `preload` unless documented (subdomains are
     controlled by Tempest, so `includeSubDomains` is defensible; pick
     `max-age=31536000; includeSubDomains` or the safer plain max-age and
     record the choice in a comment + docs). Never emit HSTS on a plain HTTP
     request or for `/health` over HTTP.

   For root-host HTML responses only (host equals `s.cfg.HTTP.RootDomain`,
   same comparison as `validHost`/router), add
   `X-Frame-Options: DENY` (or `SAMEORIGIN` — root pages should not be framed
   by third parties; `DENY` is fine and does not affect grains because they
   live on `ui-*` hosts). Do **not** set `X-Frame-Options` on `ui-*` hosts or
   public-site/token hosts (public sites may be embedded or have their own
   CSP; if you want framing protection there, use CSP `frame-ancestors`
   separately, out of scope here).
   Do not set a CSP in this middleware; existing CSPs remain the source of
   truth, except for the grain CSP change in R2.

R2. In `internal/server/main/app.go`'s `uiContentSecurityPolicy(isSecure,
   rootHost)`, add a `frame-ancestors` directive that allows the shell root
   origin (compute both `http://<root>` and `https://<root>` or use the
   `isSecure` scheme consistent with `rootHttpHost` already built there):
   `frame-ancestors 'self' <rootHttpHost>;` appended to the policy. Verify the
   shell iframe still loads apps (at least assert the policy string contains
   the directive and existing CSP tests, if any, still pass; a browser check is
   manual).

R3. Make sure `renderHTML` and `authErrorPage` responses now get the baseline
   headers without changing their existing `Content-Type`/`Cache-Control`/`Vary`
   logic (middleware runs before the handler; handler's `Set` calls override
   the same names only when they set the same header — `Referrer-Policy` stays
   `strict-origin-when-cross-origin` on server pages).

R4. Tests in `internal/server/main/headers_test.go`:
   - `TestSecurityHeadersBaseline`: GET `/` (or `/login/dev`) as root host over
     plain `httptest` (HTTP) asserts `X-Content-Type-Options: nosniff`,
     `Referrer-Policy: strict-origin-when-cross-origin`,
     `X-Frame-Options: DENY`, and **no** `Strict-Transport-Security`.
   - `TestSecurityHeadersHSTSOnHTTPS`: build a server with
     `HTTPConfig{RootDomain: "example.com", TrustProxy: true}` and request with
     `X-Forwarded-Proto: https` (or a direct HTTPS request with
     `req.TLS != nil` if `isHTTPS` handles it); assert HSTS is present; assert
     absent for an HTTP request to the same server.
   - `TestSecurityHeadersOnErrorResponses`: foreign `Host` (403) and unknown
     root path (404) still get nosniff/Referrer-Policy (headers must be set
     before `checkExternalHost` rejects); a grain-host 403 likewise.
   - `TestGrainHostDoesNotSetXFrameOptions`: a `ui-<22char>` request (mock or
     no-access 403 path) has no `X-Frame-Options`; public-site host has no
     `X-Frame-Options` (CSP from publish remains).
   - `TestGrainCSPAllowsRootFrameAncestor`: `uiContentSecurityPolicy(true,
     "example.com")` contains `frame-ancestors 'self' https://example.com`
     (and the http variant for `false`); existing policy directives remain.
   - Do not break existing header tests or `TestTrustProxyUsesForwardedHost`,
     `/health`, CORS/token routes, and websocket upgrade tests (wrapping an
     `http.ResponseWriter` is not needed for headers; just set headers on `w`
     before `next.ServeHTTP`).

R5. Document the headers in `doc/hardening.md` (a short "HTTP response headers"
   subsection: nosniff, Referrer-Policy, HSTS-on-HTTPS and its max-age, root
   framing DENY, grain CSP frame-ancestors) and note the HSTS caveat when
   running plain HTTP behind a misconfigured proxy (`TRUST_PROXY` semantics).

## Design

Middleware shape:

```go
func (s *server) securityHeaders(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
        h := w.Header()
        h.Set("X-Content-Type-Options", "nosniff")
        h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
        if s.cfg.HTTP.isHTTPS(req) {
            h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
        }
        _, host := s.cfg.HTTP.externalRequest(req)
        if strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
            h.Set("X-Frame-Options", "DENY")
        }
        next.ServeHTTP(w, req)
    })
}
```

`isHTTPS` must be called with a server whose `cfg.HTTP` is populated; minimal
`&server{}` tests may have empty config → treat empty RootDomain as "not root"
and never set HSTS on empty config (avoid panics; check what
`isHTTPS`/`externalRequest` do on zero values). Wrap outside
`checkExternalHost` so rejected hosts still get headers.

## Steps

1. `internal/server/main/headers.go` + `headers_test.go`.
2. `internal/server/main/server.go`: change the final wrapper in `Handler()`.
3. `internal/server/main/app.go`: append `frame-ancestors` to the UI CSP.
4. `doc/hardening.md`: document headers.
5. Run checks; commit on `step/M10-07-security-headers` as
   `M10-07: central security headers and grain CSP frame-ancestors`.

## Tests

- `TestSecurityHeadersBaseline`
- `TestSecurityHeadersHSTSOnHTTPS`
- `TestSecurityHeadersOnErrorResponses`
- `TestGrainHostDoesNotSetXFrameOptions`
- `TestGrainCSPAllowsRootFrameAncestor`
- Existing host/origin/CSP/health/websocket tests must keep passing.

## Legacy import parity

No database schema or column change; importer untouched.

## Definition of done

- `go test ./internal/server/main -run 'TestSecurityHeaders|TestGrainCSP' -count=1`
  passes; existing main tests pass.
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh`, `scripts/ci-lint.sh` pass.
- Manual/browser check if a dev server is available: load the shell, open a
  grain (iframe still loads; DevTools shows CSP `frame-ancestors`), and verify
  the root pages send nosniff/Referrer-Policy/X-Frame-Options and HTTPS sends
  HSTS. If no browser/launcher, note it in Implementation notes.
- Branch `step/M10-07-security-headers` merged to `main`; update `Status:` and
  the `M10-07` row in `00-index.md`.

## Pitfalls

- **Do not set `X-Frame-Options` globally.** Grain UIs are on `ui-*.<root>` and
  are framed by the root shell; `SAMEORIGIN`/`DENY` on those responses breaks
  every app. Apply XFO only to the root host; use CSP `frame-ancestors` for the
  grain CSP.
- The shell's own CSP on `ServeApp` already exists; append `frame-ancestors`
  rather than replacing the policy. Public-site CSP (`publicSiteCSP`) may
  already set framing; don't overwrite it in middleware.
- HSTS must not be sent over plain HTTP (ignored by browsers, but misleading
  and a sign of proxy misconfiguration); gate strictly on `isHTTPS(req)`.
- `publish.go` sets `Referrer-Policy: no-referrer` in its handler; middleware
  sets a default before the handler and the handler's `Set` overrides it.
  Keep the public-site behavior.
- Wrap outside `checkExternalHost` so 403 responses get the headers; if you
  wrap inside, a rejected host may still get a bare response. Note that
  `observeInterfaces` is currently outermost; adding `securityHeaders` outside
  it means a minimal `&server{}` with zero config must not panic.
- Check `HTTPConfig.externalRequest` case-insensitivity/port handling: it
  returns host with port for requests carrying one; compare the same way the
  router/validHost does (lowercase, host may include port). Use the same helper
  if needed rather than a naive `==`.
- Do not add `preload` to HSTS unless the operator opts in; preload is
  effectively irreversible and requires submission to browsers.

## Implementation notes

Implemented on branch `step/M10-07-security-headers`, commit `418f217`
("M10-07: central security headers and grain CSP frame-ancestors"). Code
changes: new `internal/server/main/headers.go`; `Handler()` in
`server.go:965` now returns
`s.securityHeaders(s.observeInterfaces(s.checkExternalHost(s.languageOverride(s.dispatchBearerToken(r)))))`
(the middleware is outermost, outside both the observer and the Host check, so
403 host rejections and 404s get the headers and the observer never depends on
them); `uiContentSecurityPolicy` in `app.go` appends `frame-ancestors`;
`doc/hardening.md` has the new "HTTP response headers" section. No database
schema or column change, so the legacy importer and the `M7-05a` parity table
are untouched.

Choices and deviations:

1. **HSTS value**: `max-age=31536000; includeSubDomains` (one year), emitted
   only when `s.cfg.HTTP.isHTTPS(req)` is true; no `preload`. Every subdomain
   is served by the same instance over the same HTTPS listeners, and the
   choice is recorded in a comment in `headers.go` and in `doc/hardening.md`.
2. **`X-Frame-Options: DENY` guard**: set only when the effective external host
   (`externalRequest`, which honours `TrustProxy`/`X-Forwarded-Host`)
   case-insensitively equals the non-empty `RootDomain`. An empty `RootDomain`
   (minimal `&server{}` test fixtures) sets neither XFO nor HSTS, so a
   zero-config server cannot panic or match an empty host.
3. **R2 `frame-ancestors` lists both root schemes** (the `isSecure`-selected
   scheme first, then the other), rather than only the scheme `isSecure`
   passed. `ServeApp` (`server.go:572`) passes `req.URL.Scheme == "https"`, and
   `req.URL.Scheme` is empty on ordinary server requests, so in production
   `isSecure` is effectively always false; emitting only `http://<root>` would
   have blocked the HTTPS shell's iframe for every app. Listing both keeps
   framing working regardless, and the existing policy directives
   (`default-src`, `script-src`, `connect-src`, ...) are unchanged. The
   pre-existing `isSecure` detection itself was left as-is (out of scope).

Tests (all in `internal/server/main/headers_test.go`): the five named in the
step — `TestSecurityHeadersBaseline`, `TestSecurityHeadersHSTSOnHTTPS`,
`TestSecurityHeadersOnErrorResponses`, `TestGrainHostDoesNotSetXFrameOptions`,
`TestGrainCSPAllowsRootFrameAncestor`. RED was proven by six mutations:
removing the nosniff `Set` (baseline), forcing the `isHTTPS` branch true
(baseline's no-HSTS assertion), weakening the root-host comparison to a
substring match (grain/public no-XFO), moving `securityHeaders` inside
`checkExternalHost` (error-response headers), removing the `frame-ancestors`
directive (CSP test), and removing the `Referrer-Policy` `Set` (error-response
headers). One initial mutation (deleting the `strings.EqualFold` call without
replacing it) failed to compile on the then-unused `strings` import; it was
replaced with the compiling substring variant above.

Verification: `make build`, `./scripts/run-tests.sh -count=1`,
`scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` all
pass. The manual browser check was not run (no installed launcher/browser on
this host); the grain iframe framing behaviour is asserted through the CSP
string tests, and `TestCSPHeadersSet` still confirms public sites keep their
`no-referrer`/CSP headers over the middleware defaults.
