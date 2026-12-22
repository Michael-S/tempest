# M13-05 - Fix the ?lang protocol-relative open redirect

Milestone: M13 - Security audit hardening
Plan item: M13.5 (audit finding 4)
Depends on: nothing
Blocks: nothing
Size: quarter of a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). `languageOverride`
(`internal/server/main/i18n.go:83-112`) handles `?lang=xx` on the root host:
it validates the locale, sets the `lang` cookie when supported, strips the
`lang` parameter and redirects with:

```go
target := req.URL.Path
if enc := q.Encode(); enc != "" {
    target += "?" + enc
}
http.Redirect(w, req, target, http.StatusFound)
```

`req.URL.Path` can begin with two slashes: for a request line such as
`GET //evil.example?lang=en HTTP/1.1` with the root `Host`, Go parses
`URL.Path == "//evil.example"`, and `http.Redirect` writes
`Location: //evil.example`. A browser resolves that scheme-relative location
to `http(s)://evil.example`. `languageOverride` runs before gorilla/mux's
path-cleaning redirect (`server.go:986`), so the raw path reaches it. A Go
probe run during the audit confirmed `path="//evil.example"` produces
`302 Location="//evil.example"`.

The repo already has `isLocalRedirectPath` in
`internal/server/main/host.go:98-110` (rejects `//`, absolute URLs,
backslashes and CR/LF), used by the `/_sandstorm-init` redirect. The existing
regression test is `TestLanguageOverride` in
`internal/server/main/i18n_test.go:34-84`.

Line numbers are as of commit `1efc46f`.

## Goal

A `?lang=` request always redirects to a same-origin absolute path starting
with exactly one `/`; a protocol-relative or scheme-bearing path can never
become the `Location` value. Valid paths keep their path and remaining query
string (e.g. `/?lang=en&x=1` -> `/?x=1`; `/admin?lang=en` -> `/admin`).

## Requirements

R1. Normalize the redirect path before building `target`:

   - if `req.URL.Path` is empty, use `"/"`;
   - collapse any leading run of slashes to a single `"/"` (so `//evil`,
     `///evil` and `//` become `/evil`, `/evil`, `/`);
   - run `isLocalRedirectPath(path)`; if it is false (e.g. a backslash or
     control character survived), fall back to `"/"`;
   - preserve the existing query handling: `q.Del("lang")` and append
     `q.Encode()` when non-empty.

   Do not simply call `url.PathEscape` on the whole path: escaped slashes
   produce a different valid-looking route, and the existing redirect contract
   keeps ordinary paths untouched.

R2. Keep the cookie behaviour exactly as today: a supported locale sets
   `lang` with the negotiated value (`MaxAge` one year, `SameSite=Lax`,
   `Secure` from `isHTTPS`); an unsupported locale sets no cookie; a request
   without `?lang` calls `next` untouched; a non-root host is never handled by
   the override.

R3. Apply the same normalization to every redirect emitted here (there is
   only the one `http.Redirect` in `languageOverride`). Do not weaken
   `isLocalRedirectPath` or remove its existing uses.

R4. Add a regression test that would fail against the old code: the
   `//evil.example?lang=en` request must not produce a `Location` beginning
   with `//`. Under the normalization rule it becomes the same-origin path
   `"/evil.example"` (not a host), and with a remaining query parameter it is
   `"/evil.example?x=1"`.

## Design

```go
path := req.URL.Path
if path == "" {
    path = "/"
}
for strings.HasPrefix(path, "//") {
    path = "/" + strings.TrimLeft(path, "/")
}
if !isLocalRedirectPath(path) {
    path = "/"
}
target := path
if enc := q.Encode(); enc != "" {
    target += "?" + enc
}
http.Redirect(w, req, target, http.StatusFound)
```

`isLocalRedirectPath` parses with `url.Parse` and checks `Scheme == ""` and
`Host == ""`; a normalized single-leading-slash path passes. For `//` the
loop yields `/`; for `///evil` it yields `/evil`. `isLocalRedirectPath`
already rejects backslashes and CR/LF; the fallback prevents `Location`
injection even if the parser accepted a control character.

## Steps

1. Edit the target construction in `internal/server/main/i18n.go:107-111`.
2. Extend `TestLanguageOverride` in `i18n_test.go` with the protocol-relative
   cases and a check of the remaining query.
3. Check whether the host-level redirect in `server.go:421-443` needs
   changes: it uses the validated `externalRequest` host (outside this
   finding) and is out of scope unless a test reveals a similar path issue.
4. Run `go test ./internal/server/main/ -run TestLanguageOverride -count=1`
   and the package suite.

## Tests

- `TestLanguageOverride` extensions:
  - `GET //evil.example?lang=en` -> 302, `Location` equals `"/evil.example"`
    (a single-slash local path, never `//evil.example`); the supported `en`
    cookie is still set and can be asserted separately;
  - `GET ///evil.example?lang=en&x=1` -> `Location` is `"/evil.example?x=1"`;
  - `GET //?lang=en` -> `Location` is `"/"`;
  - `GET /admin?lang=en` -> `Location: /admin` (existing behavior);
  - a crafted path with a backslash (`/\\evil.example?lang=en`) must not
    produce a redirect whose Location starts with `//`.
- Existing assertions in `TestLanguageOverride` (`/?lang=en&x=1` ->
  `/?x=1`, unsupported locale -> `/`, no-lang passthrough, non-root host)
  continue to pass unchanged.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/i18n.go internal/server/main/i18n_test.go`
  reports nothing.
- `go test ./internal/server/main/ -run TestLanguageOverride -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` passes.
- `make check` passes.

## Pitfalls

- `req.URL.Path` is decoded; do not use `RawPath` alone for the target, or
  legitimately percent-encoded paths change. The `isLocalRedirectPath` check
  on the decoded path is the authority.
- `http.Redirect` does not sanitize a scheme-relative path for you (that is
  the bug); do not rely on the net/http version to fix it.
- Keep the existing query encoding order; the test expects `/?x=1` for a
  single remaining parameter. Do not reorder unrelated query parameters.
- A loop stripping all leading slashes would turn `//evil` into `evil`
  (relative) and produce `/evil` only if you prepend one; prepend exactly one
  slash and test `//` and `///` explicitly.
- The gate in `M13-01` does not cover GET redirects; this fix is independent
  and must not be implemented only inside `rootOriginGate`.

## Implementation notes

- `languageOverride` (`internal/server/main/i18n.go:107-120`) now normalizes
  the redirect path exactly as R1 specifies (empty -> `/`, collapse leading
  slashes, `isLocalRedirectPath` fallback to `/`); cookie and query handling
  unchanged.
- `TestLanguageOverride` (`internal/server/main/i18n_test.go`) gained
  protocol-relative (`//evil.example` -> `/evil.example`), triple-slash with
  remaining query, bare `//`, `/admin` and backslash cases, checking the
  `lang=en` cookie on the normalized redirects.
- RED proven by reverting the normalization to `target := req.URL.Path`: the
  test failed with `Location "//evil.example" is protocol-relative`.
- `gofmt -l` clean; focused test, `internal/server/main` package test and
  `make check` pass. No schema change, no importer/parity-table change.
