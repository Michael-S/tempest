# M3-07 - Admin panel and a settings store

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7
Depends on: M3-01, M3-02, M3-03
Blocks: M2-04 (account lookup), M3-08, M3-09, M5-08
Size: 5-6 days

## Context

There is no `/admin`. Everything is configured by environment variables read
through `settings.Environ` (`internal/server/settings`), and the `admin` role has
no privileges in code beyond passing `role.Encompasses(types.RoleUser)`.

`capnp/settings.capnp` documents admin settings but says
`TODO: we will want to support storing settings in the database`. There is no
`settings` table.

`SMTPConfigFromSettings` reads `SMTP_*` at startup; there is no way to test SMTP
from the UI.

## Goal

An admin can, from `/admin`: see and change users (role, disable, delete), see
apps and packages, edit settings that are persisted in the database (with env
still taking precedence), send a test email, and review an audit log of admin
actions.

## Requirements

### Settings store

R1. New table `settings(name TEXT PRIMARY KEY, value TEXT NOT NULL, updatedAt INTEGER NOT NULL, updatedBy TEXT)`.
R2. `internal/server/settings` gains a layered `Source`:
   `env > database > capnp default`. Env wins so operators can override the DB
   (documented; the reverse is arguably nicer but env is the existing contract).
   `settings.Source` currently has `GetString`; add `GetBool`, `GetInt`,
   `Names()`, and `Set(name, value)` for the DB layer.
R3. Changing a setting takes effect without a restart **for settings that are
   read per-request**. Settings read once at startup (`BASE_URL`, ports,
   cert files, `BIND_ADDRESS`) must be marked "restart required" in the UI and
   rejected for live edit. Maintain an explicit list.
R4. Secrets (`*_PASSWORD`, `*_SECRET`, `*_KEY`) are write-only in the API:
   `GET` returns `"<set>"` or `""`, never the value.

### Admin API and UI

R5. `GET /admin` serves an admin-only page. Guard with a real check:
   `role.Encompasses(types.RoleAdmin)`, resolved from the session credential on
   every request (not from a cached client-side flag).
R6. Users: `GET /admin/users` (paginated, searchable), `POST /admin/users/{id}/role`
   (`visitor|user|admin`), `POST /admin/users/{id}/disable` (adds
   `accounts.disabledAt`), `DELETE /admin/users/{id}`.
   Rules: an admin cannot demote or delete themselves; deleting a user with
   grains requires confirmation and transfers or deletes their grains (offer
   "delete grains" vs "transfer to me"); disabled users' sessions are revoked.
R7. Apps: `GET /admin/apps` lists packages with appId/version/owner/install time
   and grain counts, with uninstall (reuses `M1-09`, admin can delete global).
R8. Settings: `GET /admin/settings` returns name, type, default, current source
   (`env`/`db`/`default`), restart-required flag; `POST /admin/settings` sets a
   value in the DB.
R9. SMTP test: `POST /admin/smtp-test` with a recipient; sends a plain message
   and returns the SMTP error verbatim (admin-only, rate-limited to 1/minute).
R10. Audit log: table
   `auditLog(id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER, actorId TEXT, action TEXT, target TEXT, detail TEXT)`;
   every mutating admin endpoint writes one row. `GET /admin/audit?limit=100`.
R11. Account lookup for `M2-04`: `UserSession.findAccounts @4` backed by
   `database.FindAccounts` (prefix on handle/displayName, exact on email), with
   the privacy rules from `M2-04` R6. Implement it here because the admin panel
   needs the same query.

## Design

Layer:

```go
type layered struct{ env, db Source; defaults map[string]string }
func (l layered) GetString(name string) string {
    if v := l.env.GetString(name); v != "" { return v }
    if v, ok := l.db.Lookup(name); ok { return v }
    return l.defaults[name]
}
```

`ConfigFromSettings` is called once at startup; for live-editable settings,
handlers must read from the store at request time. Add `s.settings settings.Source`
to `server` and use it in the SMTP/ACME paths that become live-editable.

## Steps

1. `schema.go`: `settings`, `auditLog`, `accounts.disabledAt`.
2. `internal/server/settings/store.go`: DB-backed source, layering, defaults from
   `capnp/settings.capnp` (generate a map from the schema's `adminSettings`).
3. `queries.go`: settings CRUD, user admin queries, audit log, `FindAccounts`.
4. `internal/server/main/admin.go` (new): all routes + handlers.
5. Shell or server-rendered HTML: prefer server-rendered HTML for `/admin` (it
   is admin-only, does not need the wasm bundle, and is much less work).
6. `make build`.

## Tests

- `TestEnvOverridesDB`.
- `TestDBOverridesDefault`.
- `TestSecretReadRedacted`.
- `TestRestartRequiredSettingRejected`.
- `TestAdminRoutesRequireAdmin` (visitor/user -> 403).
- `TestAdminCannotDemoteSelf`.
- `TestDisableUserRevokesSessions`.
- `TestDeleteUserWithGrainsRequiresChoice`.
- `TestAuditLogWrittenForEveryMutation` (table-driven over endpoints).
- `TestSmtpTestReturnsProviderError`.
- `TestFindAccountsPrivacy` (duplicated from `M2-04`, keep one).

## Legacy import parity

`settings` are deployment configuration, not user data; do not import Sandstorm's
`settings` collection wholesale (it contains Mongo/port/secret values that do not
apply). Import only `signupKey`-independent, portable values if any are needed -
recommend none. Add a `M7-05` row: "settings are not imported; `M5-08` documents
the mapping table".

`accounts.disabledAt` is nullable; the importer leaves it NULL. Sandstorm's
"deleted" users (if any) should be imported as disabled - check the export.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: as admin, change `SMTP_HOST` in the UI, send a test email, see it in
  the audit log; as a normal user, `/admin` is 403.

## Pitfalls

- The admin UI must be server-rendered HTML with CSRF tokens on every form
  (double-submit cookie or a per-session token stored in `sessions`). Do not
  rely on `SameSite` alone for state-changing POSTs.
- `settings.Source` is an interface with one implementation; adding `Set` to it
  forces every implementation (including test fakes) to change. Add a separate
  `MutableSource` interface instead.
- Deleting a user must handle `grains.ownerId`, `keyringEntries.accountId`,
  `grants.grantorId/granteeId`, `credentials`, `sessions`, `invites.createdBy`.
  Write the delete as an explicit ordered transaction; do not rely on cascades.
- `auditLog.detail` must not contain secrets or full request bodies. Log ids and
  field names only.
