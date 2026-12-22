# M13-01 - Reject cross-site and sibling-subdomain mutations on the root host

Milestone: M13 - Security audit hardening
Plan item: M13.1 (audit finding 1)
Depends on: nothing
Blocks: M13-02 (its CSRF tests assume this gate)
Size: half a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). The user-session cookie is
host-only and `SameSite=Strict` (`internal/server/session/store.go:100-110`,
`177-186`), but SameSite is **site**-scoped, not origin-scoped. Grain apps run
at `ui-<grainID>.<root>` and published sites at `<publicId>.<root>`, both
same-site with the root host, so a browser attaches the root session cookie to
requests initiated by an untrusted app or published script.

The only Origin checks today are:

- `HTTPConfig.allowedCapnpOrigin` in `internal/server/main/host.go:79-92`,
  used by `/_capnp-api` (`internal/server/main/server.go:721-731`) and
  `handleShellBootstrap` (`internal/server/main/shell_bridge.go:67-76`);
- the `X-Tempest-CSRF` header check in `requireShellCSRF`
  (`internal/server/main/shell_bridge.go:154-177`) and `checkCSRF`
  (`internal/server/main/sessions.go:409-425`), which cover `/shell/api/*`
  and the server-rendered admin forms only.

The cookie-authenticated root-host routes in `server.go:805-884` are
therefore reachable from a sibling subdomain with a simple request: JSON
endpoints read the body regardless of `Content-Type` (e.g. `profile.go:205`,
`apitoken.go:488`, `market.go:277`, `restore.go:81`), form endpoints accept a
plain form post (`sessions.go:200,288,331`, `avatar.go:103`), and
`/grain/{id}/backup` is a GET with a side effect (fixed in `M13-02`). The
request that finally reaches the handler looks like an ordinary logged-in
request.

`server.go:986` wires the handler as:

```go
return s.securityHeaders(s.observeInterfaces(s.checkExternalHost(s.languageOverride(s.dispatchBearerToken(r)))))
```

Line numbers are as of commit `1efc46f`.

## Goal

A mutating request on the root host whose `Origin` (or, when `Origin` is
absent, `Referer`) names any host other than `HTTPConfig.RootDomain` is
rejected with 403 before any route handler runs. Requests with neither header
(CLI, curl, existing tests) and read-only requests keep working unchanged.
The existing `/_capnp-api` and shell-bridge protections stay in place.

## Requirements

R1. Add a middleware that runs for root-host requests only and for unsafe
   methods only (`POST`, `PUT`, `PATCH`, `DELETE`; all other methods pass
   through). It must reject when an `Origin` header is present and its host
   does not match `HTTPConfig.RootDomain` (case-insensitive). Reject an
   `Origin: null` value and multiple `Origin` headers unless every value is
   allowed. Accept `http` and `https` schemes; compare the host (including
   port when present in `RootDomain`) only.

R2. When `Origin` is absent, use `Referer` if present: parse it as an absolute
   URL and apply the same host check. If both headers are absent, allow the
   request (non-browser clients and the repo's many `httptest` requests send
   neither). Do not invent a cookie or token check that would break curl.

R3. The check must run before the router and before `languageOverride`'s
   redirect for unsafe requests. Proposed chain in `server.go:986`:

   ```go
   return s.securityHeaders(s.observeInterfaces(s.checkExternalHost(
       s.rootOriginGate(s.languageOverride(s.dispatchBearerToken(r))))))
   ```

   Skip the gate for non-root hosts (`externalRequest(req)` host not equal to
   `RootDomain`): grain-host routes have their own session model, and public
   hosts already reject non-GET/HEAD (`publish.go`).

R4. Response: `http.StatusForbidden` with a short plain-text body (matching
   `checkExternalHost`'s style, e.g. `"cross-site request rejected"`). Log at
   debug with the method, path and rejected origin. Do not reflect the origin
   into a redirect or HTML page.

R5. Do not weaken or duplicate the existing `allowedCapnpOrigin`,
   `requireShellCSRF` or `checkCSRF` checks. They continue to provide
   header/token protection after this gate.

R6. Keep the `HTTPConfig` helper near `allowedCapnpOrigin` and `validHost` in
   `host.go`. A method `HTTPConfig.originMatchesRoot(req *http.Request) bool`
   is the preferred shape so `M13-02`/`M13-06` tests can reuse it.

## Design

```go
func (s *server) rootOriginGate(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
        switch req.Method {
        case http.MethodGet, http.MethodHead, http.MethodOptions:
            next.ServeHTTP(w, req)
            return
        }
        _, host := s.cfg.HTTP.externalRequest(req)
        if !strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
            next.ServeHTTP(w, req)
            return
        }
        if !s.cfg.HTTP.originMatchesRoot(req) {
            s.log.Debug("rejecting cross-site request", "method", req.Method,
                "path", req.URL.Path, "origin", req.Header.Get("Origin"))
            http.Error(w, "cross-site request rejected", http.StatusForbidden)
            return
        }
        next.ServeHTTP(w, req)
    })
}
```

`originMatchesRoot` should:

1. If any `Origin` header value is present:
   - fail on a value equal to `"null"` or unparseable;
   - parse with `url.Parse`; require scheme `http`/`https` and non-empty Host;
   - require `strings.EqualFold(u.Host, c.RootDomain)` for every value.
2. Otherwise, if `Referer` is present, apply the same URL/host rules to it.
3. Otherwise return true.

Do not use `req.URL`/`req.Host` for the origin comparison: behind
`TrustProxy`, `externalRequest` has already resolved the effective host, and
the Origin must name the same public host (`allowCapnpOrigin` uses the same
comparison). Note that `httptest.NewRequest` sets no `Origin`/`Referer`, so
existing tests stay green; tests that deliberately set a foreign `Origin` on
`/_capnp-api` already expect 403.

## Steps

1. Add `originMatchesRoot` to `HTTPConfig` in `internal/server/main/host.go`
   next to `allowedCapnpOrigin`.
2. Add `rootOriginGate` in the same file (or a new
   `internal/server/main/origin.go` in package `servermain`).
3. Wire the middleware into `Handler()` at `server.go:986` inside
   `checkExternalHost`, before `languageOverride`.
4. Add focused tests (below).

## Tests

- `TestRootOriginGateRejectsForeignOrigin`: `POST /account/profile` with a live
  session cookie and `Origin: http://evil.example` returns 403 and does not
  change `GET /account/profile`.
- `TestRootOriginGateRejectsSiblingSubdomain`: same request with
  `Origin: http://ui-abc.example.com` returns 403.
- `TestRootOriginGateAllowsRootOrigin`: `Origin: http://example.com` reaches
  the handler (200 for a valid profile update); `https://example.com` also
  passes.
- `TestRootOriginGateAllowsMissingOriginAndReferer`: no headers reaches the
  handler (the CLI/test compatibility contract).
- `TestRootOriginGateUsesRefererWhenOriginAbsent`: foreign `Referer` is
  rejected; root `Referer` passes.
- `TestRootOriginGateIgnoresReadMethods`: `GET /` with a foreign `Origin`
  still serves the shell.
- `TestRootOriginGateRejectsNullOrigin`: `Origin: null` returns 403.

Use `newTestServer`, `serveHTTP`, `addLiveSession`, `csrfFor` and the
`profile_test.go` request shape; see `server_test.go:285-300` and
`436-441`.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/host.go internal/server/main/origin.go`
  reports nothing (omit `origin.go` if the code went into `host.go`).
- `go test ./internal/server/main/ -run 'TestRootOriginGate|TestLanguageOverride|TestSecurityHeaders' -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` passes.
- `make check` passes (it runs `doc-check.sh`, `run-tests.sh` and
  `run-js-tests.sh`; use the login-shell PATH from `00-index.md`).
- No change to the `M13` index table until the step is actually implemented.

## Pitfalls

- `checkExternalHost` wraps outside `languageOverride`; placing the gate
  outside `checkExternalHost` would run on foreign Hosts and mask a 403 for the
  wrong reason. Keep it immediately inside `checkExternalHost`.
- `httptest` requests have no `Origin`; do not reject a missing Origin, or
  dozens of existing handler tests fail for the wrong reason.
- `Origin` is an absolute origin with no path; `Referer` is a full URL. Use
  the parsed `u.Host`; comparing raw strings rejects valid `https` vs `http`
  spelling differences.
- `RootDomain` may include a port in tests/deployments; compare the full
  `u.Host` case-insensitively rather than stripping ports ad hoc.
- Do not apply the gate to grain hosts (`ui-*`): those applications may post
  forms from their own subdomain origin, and their sessions are separate.
- `http.Error` writes `text/plain; charset=utf-8` and sets no-stop; do not
  use `renderHTML` here, which would add template/font paths that fail before
  the router.

## Implementation notes

Implemented. `HTTPConfig.originMatchesRoot` / `originValueMatchesRoot` live in
`internal/server/main/host.go:103-145`, directly below `allowedCapnpOrigin`
(the pre-step range `host.go:79-92` is unchanged). `server.rootOriginGate` is
in `internal/server/main/origin.go:18`, and the chain in `server.go:986` is
`s.checkExternalHost(s.rootOriginGate(s.languageOverride(s.dispatchBearerToken(r))))`.

Behaviour:

- Methods other than POST/PUT/PATCH/DELETE pass through.
- Non-root hosts (grain `ui-*` hosts and published-site hosts) pass through.
- On the root host, when any `Origin` header is present every value must
  parse as an `http`/`https` URL whose `Host` equals `RootDomain`
  case-insensitively (port included). `Origin: null`, an empty/unparseable
  value and any foreign host are rejected with 403 and the plain-text body
  `cross-site request rejected`.
- When `Origin` is absent, `Referer` values get the same check. When both are
  absent the request is allowed (curl/CLI and `httptest` fixtures).
- The existing `allowedCapnpOrigin`, `requireShellCSRF` and `checkCSRF` checks
  are untouched.

Tests in `internal/server/main/origin_test.go`: the seven named tests plus
`TestRootOriginGateRejectsAnyForeignOfMultipleOrigins` (R1's "every Origin
value must be allowed"). No deviations from the step. The manual DoD was not
run (no installed launcher); the gate is covered through the full
`Handler()` chain by the tests. No schema change; no importer mapping.
