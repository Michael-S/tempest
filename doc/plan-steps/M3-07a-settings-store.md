# M3-07a - Settings store

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part a of three; parts b/c are `M3-07b`/`M3-07c`)
Depends on: M0-04 (migration helper)
Blocks: M3-07b, M3-07c, M4-07, M5-06, M5-08
Size: 2 days

## Context

Everything is configured by environment variables read through
`settings.Environ` (`internal/server/settings`). `capnp/settings.capnp`
documents admin settings but says
`TODO: we will want to support storing settings in the database`. There is no
`settings` table, and no way to change a setting without editing the
environment and restarting.

## Goal

Settings can be persisted in the database and read through one layered source
(`env > database > capnp default`), with an explicit runtime-vs-restart split
and write-only secrets. The admin UI that edits them is `M3-07c`; this part
only provides the store.

## Requirements

R1. New table
   `settings(name TEXT PRIMARY KEY, value TEXT NOT NULL, updatedAt INTEGER NOT NULL, updatedBy TEXT)`.
R2. `internal/server/settings` gains a layered `Source`:
   `env > database > capnp default`. Env wins so operators can override the DB
   (documented; the reverse is arguably nicer but env is the existing contract).
   `settings.Source` currently has `GetString`; add `GetBool`, `GetInt`, and
   `Names()`.
R3. Do **not** add `Set` to `Source`: that forces every fake and read-only
   implementation to grow a mutator. Add a separate `MutableSource` interface
   with `Set(name, value string) error`, implemented by the database layer.
R4. Defaults come from `capnp/settings.capnp`'s `adminSettings`; generate the
   name/type/default map from the schema rather than hand-copying it.
R5. Secrets (`*_PASSWORD`, `*_SECRET`, `*_KEY`) are write-only: any read API
   returns `"<set>"` or `""`, never the value.
R6. Maintain an explicit restart-required list (`BASE_URL`, ports, cert files,
   `BIND_ADDRESS`). Changing those is allowed in the DB but reported to callers
   as requiring a restart; live-editable settings are read per request.
R7. `server` holds `s.settings settings.Source` for handlers that need
   per-request reads. `ConfigFromSettings` stays the startup path; do not turn
   startup-only settings into per-request reads.

## Design

```go
type Source interface {
    GetString(name string) string
    GetBool(name string) bool
    GetInt(name string) int
    Names() []string
}
type MutableSource interface {
    Source
    Set(name, value string) error
}

type layered struct{ env, db Source; defaults map[string]string }
func (l layered) GetString(name string) string {
    if v := l.env.GetString(name); v != "" { return v }
    if v, ok := l.db.Lookup(name); ok { return v }
    return l.defaults[name]
}
```

`Names()` is the union of env names, DB rows, and defaults, so the admin page
can show settings that are still at their default.

## Steps

1. `schema.go`: `settings` table (+ migration helper).
2. `queries.go`: `GetSetting`, `SetSetting`, `ListSettings`.
3. `internal/server/settings/store.go`: DB-backed source, layering, defaults
   generated from `capnp/settings.capnp`, secret redaction, restart-required
   list.
4. `internal/server/main`: construct the layered source and store it on
   `server`; leave startup config unchanged.
5. `make build`.

## Tests

- `TestEnvOverridesDB`.
- `TestDBOverridesDefault`.
- `TestSecretReadRedacted`.
- `TestRestartRequiredSettingRejected` (the store reports the flag; the
  rejection itself is `M3-07c`'s POST handler).
- `TestNamesIncludesDefaultsAndDB`.

## Legacy import parity

`settings` are deployment configuration, not user data; do not import
Sandstorm's `settings` collection wholesale (it contains Mongo/port/secret
values that do not apply). Import only `signupKey`-independent, portable values
if any are needed - recommend none. Add a `M7-05` row: "settings are not
imported; `M5-08` documents the mapping table".

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: set a value in the `settings` table with sqlite3, confirm
  `settings.Source.GetString` returns it when the env var is unset, and the env
  value wins when set.

## Pitfalls

- `settings.Source` is an interface with several fakes; adding methods to it
  touches all of them. Add read methods once here and put `Set` on a separate
  `MutableSource`.
- Empty string is a valid DB value; do not use `""` to mean "unset" in the DB
  layer (the env layer already does, by existing contract). Store an explicit
  deleted row or NULL, and document the choice.
- Generated defaults from capnp need a stable name mapping; a schema field
  rename must fail the build, not silently change a setting name.
