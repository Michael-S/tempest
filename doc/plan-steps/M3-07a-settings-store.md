# M3-07a - Settings store

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part a of three; parts b/c are `M3-07b`/`M3-07c`)
Depends on: M0-04 (migration helper)
Blocks: M3-07b, M3-07c, M4-07, M5-06, M5-08
Size: 2 days
Status: implemented (2026-12-12); see Implementation notes.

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
imported; `doc/migrate-from-sandstorm.md` (`M5-08`) documents the mapping
table".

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

## Implementation notes

Status: implemented on 2026-12-12; merged to `main` (`d01051a`). Follow-up
`2f78985` made the settings store follow the schema's spelling of the ACME
provider setting; the schema itself was still misspelled there. The schema was
renamed to `ACME_DNS_PROVIDER` afterwards, so the store, the schema and
`internal/server/acme` now agree.

Post-step line map:

- `internal/server/database/schema.go:263-294` - the `settings` table.
  It stores overrides only; type and default stay in `capnp/settings.capnp`'s
  `adminSettings`. `value` is `NOT NULL`, so a stored empty string is a real
  value; a missing row is "not overridden". `updatedBy` is nullable and
  references `accounts(id)`.
- `internal/server/database/queries.go:1725` - `Setting`; `scanSetting`
  (`:1740`), `Tx.Setting` (`:1758`), `Tx.Settings` (`:1769`), `Tx.SetSetting`
  (`:1790`, upsert), `Tx.DeleteSetting` (`:1811`). The `DB` wrappers used by
  the read path are `SettingValue` (`:1820`), `SettingNames` (`:1830`) and
  `SetSettingValue` (`:1847`); each opens its own transaction because the
  database layer had no DB-level query methods.
- `internal/server/settings/settings.go` - `settingDefaults` built from
  `adminSettings` in `init` (`:20-35`), the `Source` interface (`:39`) with
  `GetString`, `GetUint16`, `GetBool`, `GetInt`, `Names`, and the env
  implementations (`envSource.GetInt` `:102`, `envSource.Names` `:115`).
- `internal/server/settings/store.go` (new) - `Storage` (`:18`, implemented
  structurally by `database.DB`), `Layered` (`:39`), `NewLayered` (`:45`),
  `newLayered` test seam (`:51`), `raw` resolution (`:56`), the typed getters
  (`:75-104`), `Names` (`:107`), `MutableSource` (`:132`), `Set` (`:139`),
  `SetAs` (`:146`), `DisplayString` (`:162`), `IsSecret` (`:176`),
  `restartRequiredSettings` (`:186`), `RestartRequired` (`:206`),
  `validateValue` (`:213`), `defaultString` (`:253`).
- `internal/server/main/main.go:19-26` - `Main` now opens the DB first, builds
  `settings.NewLayered(db)`, and passes it to `ConfigFromSettings`.
- `internal/server/main/server.go:71` - `server.settings settings.Source`;
  `newServer` fills it at `:126`.

Tests added:

- `internal/server/settings/store_test.go`: `TestEnvOverridesDB`,
  `TestDBOverridesDefault`, `TestEmptyDBValueIsNotUnset`,
  `TestSecretReadRedacted`, `TestRestartRequiredSetting`,
  `TestNamesIncludesDefaultsAndDB`, `TestSetRejectsUnknownAndBadType`,
  `TestGetIntParsesTextSetting`.
- `internal/server/database/settings_test.go`: `TestSettingRoundTrip`,
  `TestEmptySettingValueIsStored`, `TestSettingNamesAndDelete`,
  `TestSettingStorageWrappers` (on-disk DB, because the `DB` wrappers open
  their own connections).

Deviations and decisions:

1. **Redaction is on `DisplayString`, not `GetString`.** `Main` now feeds the
   layered source to `ConfigFromSettings`, which reads `SMTP_PASSWORD` to send
   mail. Redacting `GetString` would break delivery. R5 is enforced at the
   display boundary: the admin page and any JSON it returns must call
   `DisplayString` (secrets -> `<set>` / `""`), never `GetString`. `M3-07c`
   should do exactly that; it is the only intended reader of the redacted
   view.
2. **Startup config changed.** Step 4 said "leave startup config
   unchanged"; that cannot be reconciled with R6's restart semantics, because
   a stored `BASE_URL`/port/cert value would never be read. `Main` now builds
   the layered source after `database.Open()` and passes it to
   `ConfigFromSettings`. `ConfigFromSettings` itself is unchanged, startup-only
   settings are still read once, and env still wins.
3. `Source` gained `GetInt` and `Names` (R2; `GetBool` already existed).
   `GetUint16` is kept (no production callers) to avoid touching the interface
   for no reason. `GetInt` accepts decimal text settings too, so
   `GetInt("HTTP_PORT")` works even though ports are text in the schema.
   `envSource` and `main/config_test.go`'s `fakeSource` implement the new
   methods.
4. There is no cache: each read queries SQLite. That is fine for the handful
   of live-editable settings; if `M3-07c` polls the admin page, add a cache
   there rather than making `Source` stateful.
5. Restart-required settings include the ACME trio because certificates are
   acquired at startup. The schema originally spelled the provider variable
   `ACME_DNS_PROIVDER` while `internal/server/acme` looked up
   `ACME_DNS_PROVIDER`; `2f78985` made this list follow the schema (typo
   included) and left the mismatch for `M5-06`. The schema has since been
   renamed to `ACME_DNS_PROVIDER`, so the list and the acme lookup agree and
   `M5-06` no longer needs an alias.
6. Secret detection is suffix-based: `_PASSWORD`, `_SECRET`, `_KEY`. Note that
   `HTTPS_KEY_FILE` ends in `_FILE`, not `_KEY`, so the path is shown while the
   key material is never in this table.
7. `updatedBy` is nullable; `Set` writes a headless row and `SetAs` records an
   account id. `M3-07c` must use `SetAs` with the acting admin so the column is
   meaningful.

Verification: `./scripts/run-tests.sh` and `make build` pass on 2026-12-12.

Legacy import parity: no mapping is needed. Settings are deployment
configuration, not user data, and the `settings` row in `M7-05a` already records
"not imported, accepted (M3-07a)". No `import_test.go` case is required.
