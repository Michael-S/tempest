# M0-07 - Origin and Host validation (CSRF / DNS rebinding)

Milestone: M0 - Correctness and security foundation
Plan item: M0.7
Depends on: M0-02
Blocks: M2-03, M6-03a
Size: 1-2 days
Status: implemented (2026-12-12); see Implementation notes. Context line
numbers below describe the tree before this step.

## Context

`BLOCKERS` (repo root) has an open item:

```
- [ ] Audit session implementation
  - [ ] Sanity check cookies have proper attributes/aren't visible from js etc.
  - [ ] Make sure we're checking Origin headers and such everywhere we can to mitigate CSRF.
```

Cookie attributes are already good: `Payload.ToCookie`
(`internal/server/session/store.go:48-57`) sets `HttpOnly`, `SameSite=Strict`,
`Secure` when the request is TLS, `Path=/`.

What is missing:

- `/_capnp-api` (`server.go:276-310`) upgrades a websocket carrying the full
  `ExternalApi` bootstrap and never checks `Origin`. Any web page can open a
  websocket to the server; the browser attaches the session cookie only if
  `SameSite` permits it, but `SameSite` is a browser-side mitigation, not a
  server-side check, and non-browser clients are unaffected.
- Every handler is registered on `r.Host(...)` for the root domain, but nothing
  validates that an incoming `Host` is one we serve. A DNS-rebinding attack can
  point `evil.example` at the server IP and have the browser send
  `Host: evil.example`; `mux` will 404 that, which is accidental protection, not
  designed.
- Behind a reverse proxy (documented use case, plan 3.1), `req.Host` is the
  proxy's host header, and `X-Forwarded-Host`/`X-Forwarded-Proto` are ignored -
  so cookies and redirects use the wrong scheme/host.

## Goal

Requests with an unexpected `Origin` or `Host` are rejected with 403 before any
capability is exposed. Proxy deployments can opt in to trusting forwarded
headers, and only then.

## Requirements

R1. New setting `TRUST_PROXY` (boolean, default false) in
   `capnp/settings.capnp`; `Config.HTTP.TrustProxy`.
   Note: `settings.Source` currently has only `GetString` and `GetUint16`, and
   `getSettingInfo` only accepts `schema.Type_Which_text` / `_uint16`
   (`internal/server/settings/settings.go`). A boolean setting therefore needs
   real support, not just a schema entry: add `type = (bool = void)` to the
   `Setting` type union usage, a `GetBool` method on `Source` (and on
   `envSource`), and a `schema.Type_Which_bool` branch in `getSettingInfo`.
   `M3-07b` needs the same thing, so do it properly here. The alternative -
   encoding the flag as `uint16` 0/1 - avoids the change but makes the admin UI
   lie about the type.
R2. New helper `func (c HTTPConfig) externalRequest(req *http.Request) (scheme, host string)`
   that returns `req.TLS`/`req.Host` normally, and `X-Forwarded-Proto`/
   `X-Forwarded-Host` (first value) when `TrustProxy` is set. Use it in
   `webSessionParams.FromRequest` (`server.go:37-48`) and in cookie writing
   (`session.WriteCookie` currently compares `req.URL.Scheme == "https"`, which
   is almost always empty on server requests - pass an explicit `isHTTPS bool`
   or set `req.URL.Scheme` before calling).
R3. `/_capnp-api` rejects the upgrade with 403 when `Origin` is present and its
   host is not the root domain (compare against `cfg.HTTP.RootDomain`,
   case-insensitively, after `url.Parse`). Absent `Origin` (non-browser clients)
   is allowed - curl/CLI use is legitimate and carries no ambient cookie.
R4. A router-level middleware validates `Host`: accept exactly
   `cfg.HTTP.RootDomain` or a single label + `.` + root domain
   (i.e. `ui-<something>.<root>`); otherwise 403. Apply to all routes.
   With `TrustProxy`, validate `X-Forwarded-Host` instead.
R5. The `ui-` host handler additionally requires that the subdomain label match
   `^ui-[A-Za-z0-9_-]{1,64}$` (see `M0-09`, which widens the current
   `[a-zA-Z0-9]+` pattern to include `-` and `_`).
R6. The `/_sandstorm-init` redirect target (`query.Get("path")`) must be a
   local absolute path (starts with `/`, no scheme, no `//`). Reject otherwise
   with 400. This is an open-redirect fix in the same family.
R7. No behaviour change for legitimate browser requests.

## Design

Middleware:

```go
func (s *server) validHost(r *http.Request) bool {
    _, host := s.cfg.HTTP.externalRequest(r)
    host = strings.ToLower(host)
    root := strings.ToLower(s.cfg.HTTP.RootDomain)
    if host == root { return true }
    return strings.HasSuffix(host, "."+root) &&
        !strings.Contains(strings.TrimSuffix(host, "."+root), ".")
}
```

Wrap: `r.Use(func(next http.Handler) http.Handler { ... })` on the mux returned
by `Handler()`. Do this before the `Host(...)` matchers so nothing is reached
with a bad host.

Origin check:

```go
if o := req.Header.Get("Origin"); o != "" {
    u, err := url.Parse(o)
    if err != nil || !strings.EqualFold(u.Host, s.cfg.HTTP.RootDomain) {
        w.WriteHeader(http.StatusForbidden); return
    }
}
```

Note: the shell's own page origin is the root domain, so `Origin` will be
`https://<root>` - including the port if non-default. `u.Host` includes the
port, and `RootDomain` is `baseURL.Host` (also includes the port), so the
comparison is consistent.

## Steps

1. `capnp/settings.capnp`: add `TRUST_PROXY` with a boolean type and default
   false; regenerate.
2. `internal/server/settings`: `GetBool` on `Source` + `envSource`, and the
   `schema.Type_Which_bool` branch in `getSettingInfo`.
3. `internal/server/main/config.go`: `TrustProxy` field + `externalRequest`.
4. `internal/server/main/server.go`: middleware, origin check, init-path check,
   use `externalRequest` in `webSessionParams`.
5. `internal/server/session/store.go`: change `WriteCookie` to take an explicit
   `isHTTPS bool` (or add `WriteCookieFor(req, w, val, isHTTPS)`), update all
   callers in `server.go`.
6. `make build`.

## Tests

`internal/server/main/server_test.go`:

- `TestHostValidationAcceptsRootAndGrain`
- `TestHostValidationRejectsForeignHost` (`evil.example` -> 403)
- `TestHostValidationRejectsNestedSubdomain` (`a.b.<root>` -> 403)
- `TestCapnpApiRejectsForeignOrigin` -> 403, no upgrade
- `TestCapnpApiAllowsMissingOrigin`
- `TestCapnpApiAllowsRootOrigin`
- `TestInitRejectsExternalRedirect` (`path=https://evil` -> 400)
- `TestTrustProxyUsesForwardedHost` (setting on -> `X-Forwarded-Host: <root>`
  accepted; off -> 403)
- `TestCookieSecureFlagFollowsForwardedProto`

## Definition of done

- `./scripts/run-tests.sh` passes.
- `make build` passes.
- Manual: `curl -H 'Host: evil.example' http://127.0.0.1:8080/` -> 403;
  `curl http://<root>/` -> 200.
- `BLOCKERS`: tick the "Origin headers" sub-item, leaving a note that
  `subscribe`-style callbacks and the app-host routes are covered.

## Pitfalls

- `req.URL.Scheme` is empty for server-side requests; the current cookie code
  is effectively always writing `Secure=false`. Fixing this changes behaviour
  for HTTPS deployments (cookies become `Secure`), which is correct but will
  invalidate existing non-secure cookies - acceptable, but mention it in the
  commit message.
- `mux` matches `Host` including port. `cfg.HTTP.RootDomain` is
  `baseURL.Host`, also including port. Keep both consistent; do not strip ports
  on one side only.
- IPv6 literals in `BASE_URL` produce a `Host` like `[::1]:8080`; the
  single-label suffix logic must not treat `::1` as a subdomain. If
  `RootDomain` parses as an IP, skip subdomain validation entirely (the config
  already warns that per-grain subdomains cannot work).
- Do not reject missing `Origin` on the websocket: the CLI and tests rely on it.

## Implementation notes

Post-step (2026-12-12):

- R1: `TRUST_PROXY` (`type = (bool = void)`, `default = (bool = false)`) is
  appended to `capnp/settings.capnp`. `settings.Source` now has
  `GetBool` (`internal/server/settings/settings.go:36-41`, impl at `:72-84`)
  and `getSettingInfo` accepts `schema.Type_Which_bool` via the shared
  `expectedType` argument; `Config.HTTP.TrustProxy`
  (`internal/server/main/config.go:28-32`) is filled from the setting at
  `config.go:157`.
- R2: `HTTPConfig.externalRequest` / `isHTTPS` (`config.go:57-89`) return
  `req.TLS`/`req.Host`, and with `TrustProxy` the first value of
  `X-Forwarded-Proto`/`X-Forwarded-Host` (only `http`/`https` accepted for the
  proto). `webSessionParams.FromRequest` (`server.go:39-50`) uses it, and all
  four cookie writers pass `isHTTPS` (`server.go:199`, `:228`, `:285`, `:352`).
- R3: `allowedCapnpOrigin` (`host.go:75-88`) rejects `/_capnp-api` with 403
  when `Origin` is present and its host differs from `RootDomain`
  (case-insensitive; port included on both sides). Missing `Origin` is
  allowed.
- R4: `checkExternalHost` (`host.go:20-49`) accepts `RootDomain` or a single
  label below it, rejecting everything else with 403. It is applied by
  wrapping the mux in `Handler` (`server.go:406`), **not** via `Router.Use`:
  gorilla/mux v1.8.1 only builds the middleware chain after a route matches
  (`mux.go` `Router.Match`), so a foreign `Host` would otherwise get the
  router's 404 instead of the 403 this step requires. With `TrustProxy` the
  middleware rewrites `req.Host` from `X-Forwarded-Host`, which the `Host(...)`
  matchers and redirect need. It does *not* set `req.URL.Scheme`: mux treats
  an absolute URL as authoritative and would then match `Host` against
  `req.URL.Host` instead.
- R5: the `ui-` handler checks its label against
  `uiSubdomainLabelRE` = `^ui-[A-Za-z0-9_-]{1,64}$` (`host.go:18`,
  `server.go:163`). The regexp already uses the widened alphabet so M0-09
  can reuse it when it widens the router pattern; with today's
  `[a-zA-Z0-9]+` router pattern the check is a no-op in practice.
- R6: `isLocalRedirectPath` (`host.go:90-104`) requires an absolute path that
  starts with a single `/`, has no scheme/host, and contains no backslash or
  line break. `/_sandstorm-init` answers 400 otherwise (`server.go:179-183`).
- R7: legitimate requests are unchanged, except that HTTPS deployments now
  actually set `Secure` on cookies (it was effectively always false because
  `req.URL.Scheme` is empty on server requests - see the step's Pitfalls).
  This invalidates pre-existing non-`Secure` cookies; users log in again.
- Extra (implied by the Context's "cookies and redirects use the wrong
  scheme/host"): the HTTP->HTTPS redirect no longer uses `r.Schemes("http")`
  (which cannot see `X-Forwarded-Proto`); it is a `MatcherFunc` route over
  `externalRequest` and redirects to the external host (`server.go:144-157`).
- Tests: `internal/server/main/server_test.go` adds
  `TestHostValidationAcceptsRootAndGrain`, `TestHostValidationRejectsForeignHost`,
  `TestHostValidationRejectsNestedSubdomain`,
  `TestCapnpApiRejectsForeignOrigin`, `TestCapnpApiAllowsMissingOrigin`,
  `TestCapnpApiAllowsRootOrigin`, `TestInitRejectsExternalRedirect`,
  `TestTrustProxyUsesForwardedHost`,
  `TestCookieSecureFlagFollowsForwardedProto`; plus a helper
  `newTestServerWithHTTP` so a test can vary the HTTP config. A
  `Recorder` cannot be hijacked, so the two "allows" capnp tests assert "not
  403" rather than a completed handshake.
  `internal/server/settings/settings_test.go` adds `TestGetBool` (default
  false, `1/true/TRUE/0/false`). `fakeSource` in `config_test.go` gained
  `GetBool`.
- Manual DoD: `sudo make dev` was not run (needs root). The same check was
  performed over a real TCP socket against `httptest.NewServer(srv.Handler())`
  with raw `Host` headers: `evil.example` and `127.0.0.1:9999` -> 403,
  `example.com` -> 200.
- `BLOCKERS`: the "Origin headers" sub-item is ticked, with a note on what is
  covered. The cookie-attributes sub-item is left for its own step.
- Legacy import parity: no database schema or column changed (the capnp
  settings schema is not imported), so the parity rule does not apply.
