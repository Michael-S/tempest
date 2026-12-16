# M7-03a - Translation catalog and string extraction

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.3 (part a of two; part b is `M7-03b`)
Depends on: M1-10, M2-01, M3-07c (admin pages)
Blocks: M7-03b
Size: 2 weeks

## Context

`internal/browser/intl` exists (two Go files) but strings are hard-coded in the
shell (`view.go`, `message.go`) and in the server-rendered pages
(`server.go:196-212` as of M0-02; `:181-197` before it, and the admin panel from
`M3-07c`). There is no locale workflow, no translation files, and no a11y audit.

Accessibility and responsive layout are `M7-03b`.

## Goal

All user-facing strings go through a translation catalog with an extraction
workflow, a CI gate, and a documented process for adding a locale.

## Requirements

R1. Catalog format: JSON per locale (`internal/browser/intl/locales/en.json`),
   flat keys (`grains.empty`, `share.create`, ...). `intl.L10N` loads the
   catalog for the request's `Accept-Language` (the server already parses it in
   `webSessionParams`, `server.go:43-46`). Embed catalogs with `go:embed`.
R2. Extraction: a `go generate` tool that scans for `intl.T("key")` and fails on
   literals in view code. Add the check to `scripts/ci-lint.sh` (the `M7-02`
   lint job) that fails when a key is used but missing from `en.json`, or
   present but unused.
R3. Server-rendered pages (login, signup, admin) use the same catalog through a
   small `html/template` func map.
R4. Pluralisation and interpolation: support `{count}` placeholders and simple
   `one`/`other` forms; do not build a full ICU stack.
R5. Locale negotiation: `Accept-Language` -> best match with fallback to `en`;
   `?lang=xx` override stored in a cookie for the shell.
R6. Document the translation workflow in `doc/develop/i18n.md`; a new locale is
   one JSON file. Include the key-naming conventions and the review rules for
   translated strings.

## Design

```go
//go:embed locales/*.json
var localeFS embed.FS

func (l *L10N) T(key string, args ...any) string {
    // lookup key in negotiated catalog, fallback en, fallback key
}
```

The extraction tool parses Go ASTs for `intl.T("...")` and template files for
`{{ T "..." }}`; its output is sorted so the CI diff is stable.

## Steps

1. `intl` catalog loader + `T()` + `go:embed`.
2. Replace literals in the shell.
3. Server template funcs; convert the login/signup/admin pages.
4. Extraction tool + CI gate.
5. `doc/develop/i18n.md`.
6. `make build`.

## Tests

- `TestCatalogLoadsAndFallsBack`.
- `TestMissingKeyFailsCI` (the extraction tool's own test).
- `TestUnusedKeyFailsCI`.
- `TestLocaleNegotiation`.
- `TestPluralForms`.
- `TestNoHardcodedStringsInShell` (AST/grep gate).

## Definition of done

- No hard-coded user-facing strings in `internal/browser/main` (grep gate).
- `go generate` produces no diff; a missing/unused key fails the check.
- A new locale can be added by dropping in one JSON file, with no code change.

## Pitfalls

- The shell is wasm; loading JSON at runtime means an HTTP fetch per locale.
  Embed the catalogs with `go:embed` at build time instead.
- Translating inside capnp error strings does not work (they cross the process
  boundary); map error codes to keys in the shell.
- Do not translate `PermissionDef.name` or `RoleDef` titles from apps - those
  come from the app's own localization.
- Server-rendered pages and the shell share keys; do not fork the catalog.
