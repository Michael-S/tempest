# M3-07c - Admin apps, settings UI, and SMTP test

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part c of three; parts a/b are `M3-07a`/`M3-07b`)
Depends on: M3-07a, M3-07b, M1-09
Blocks: M5-08, M7-03a
Size: 2 days
Status: implemented

## Context

`M3-07a` provides the layered settings store; `M3-07b` provides the admin shell,
auth guard, audit log, and user pages. `SMTPConfigFromSettings` reads `SMTP_*`
at startup, with no way to test SMTP from the UI. There is no app/package
listing for admins.

## Goal

From `/admin`, an admin can list installed apps/packages with their grains,
uninstall (including global packages), view and edit settings (with env still
winning and secrets redacted), and send a test email. Every mutation is audited.

## Requirements

R1. `GET /admin/apps` lists packages with appId/version/owner/install time and
   grain counts, with uninstall (reuses `M1-09`, admin can delete global).
R2. `GET /admin/settings` returns name, type, default, current source
   (`env`/`db`/`default`), and restart-required flag; `POST /admin/settings`
   sets a value in the DB through `settings.MutableSource`.
R3. Reject live edit of restart-required settings in the POST handler with a
   clear message; the store only reports the flag (`M3-07a`).
R4. Secrets are write-only on this page: reads render `"<set>"`/`""`, and a
   blank submitted value means "leave unchanged", not "set empty".
R5. `POST /admin/smtp-test` with a recipient sends a plain message and returns
   the SMTP error verbatim (admin-only, rate-limited to 1/minute). It must read
   the current settings, not the startup snapshot, so an admin can fix SMTP
   without a restart.
R6. All three surfaces reuse `M3-07b`'s admin guard, CSRF token, and
   `writeAudit` helper.

## Design

Live SMTP:

```go
func (s *server) smtpTest(w http.ResponseWriter, req *http.Request) {
    cfg := SMTPConfigFromSettings(s.settings) // per-request, not startup
    // dial, auth, MAIL FROM, RCPT TO, DATA, QUIT; return the provider error text
}
```

The settings page is server-rendered; render one row per `Names()` entry with
its source and flags. A POST writes only the fields present in the form, inside
one transaction, with one audit row per changed name.

## Steps

1. `internal/server/main/admin.go`: `/admin/apps`, `/admin/settings`,
   `/admin/smtp-test`, templates.
2. `queries.go`: package list with grain counts (if not already available),
   settings list/update.
3. Tests.
4. `make build`.

## Tests

- `TestAdminAppsListsGrainCounts`.
- `TestAdminUninstallGlobalPackage` (admin) / non-admin 403.
- `TestSettingsPageShowsSource` (`env`/`db`/`default`).
- `TestRestartRequiredSettingRejected`.
- `TestSecretReadRedacted` (page render).
- `TestSmtpTestReturnsProviderError`.
- `TestSmtpTestUsesLiveSettings`.
- `TestAuditLogWrittenForEveryMutation` (extend the table-driven test from
  `M3-07b`).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: as admin, change `SMTP_HOST` in the UI, send a test email, see it in
  the audit log; try to change a restart-required setting and see the
  rejection.

## Pitfalls

- Do not cache settings in the admin handler; read from `s.settings` per
  request or the SMTP test will use stale values.
- Uninstalling a package with grains must be refused (that is `M1-09`'s rule);
  the admin page only exposes the action. `M1-09` implements the rule inside
  the `UserSession.uninstallPackage` capnp method
  (`external-api.go:389-477`), which server-rendered HTML cannot call; factor
  the role/visibility/usage decision out of that method (or compose
  `packageAccessibleTo` + `CountGrainsForPackage` + `DeletePackage` the same
  way) rather than duplicating it. `DeletePackage` still returns
  `ErrPackageInUse` if the check is skipped.
- `settings` POST must be transactional across multiple fields and must audit
  names, not values (they may be secrets).
- The admin UI must be server-rendered HTML with CSRF tokens on every form.

## Implementation notes

Implemented in plan order after `M2-05`. Routes are registered in
`internal/server/main/server.go:584-593`. The handlers and templates live in a
new `internal/server/main/admin_apps.go` (not `admin.go`, as the Steps section
proposed) so the M3-07b user/audit code stays readable; they share its
`requireAdmin`, `checkCSRF`, `writeAudit` and `renderHTML` helpers unchanged.

Post-step map:

- `internal/server/main/admin_apps.go:50` `handleAdminApps` (GET
  `/admin/apps`), `:144` `handleAdminUninstallApp` (POST
  `/admin/apps/{id}/uninstall`), `:222` `handleAdminSettings` (GET
  `/admin/settings`), `:302` `handleAdminSettingsSave` (POST), `:407`
  `handleAdminSMTPTest` (POST `/admin/smtp-test`); templates at `:497`,
  `:541`, `:599`.
- `internal/server/main/uninstall.go:29` `server.uninstallPackage`: the M1-09
  decision (role, `packageAccessibleTo`, global-package admin rule,
  `CountGrainsForPackage`, `DeletePackage`) extracted from
  `UserSession.uninstallPackage`, which now calls it. `:78`
  `removePackageDir` holds the directory cleanup both callers use.
- `internal/server/database/queries.go:299` `Tx.AllPackages` returns every
  package plus its grain count (unfiltered by owner; counts include trashed
  grains, so the number the page shows is exactly what blocks uninstall).
- `internal/server/settings/store.go:225` `Layered.Origin`, `:246` `Default`,
  `:253` `Known`, `:260` `TypeName`, `:288` `Validate`.
- `internal/common/appinfo/appinfo.go:220` `Title`.
- `server.smtpLimiter` (one message per admin per minute, in memory) and the
  `server.smtpSend` test seam are fields on `server` (`server.go:96`).
- Audit actions appended to the M3-07b const block: `app.uninstall`,
  `setting.update`, `smtp.test`.

Tests (all in `internal/server/main`): `TestAdminAppsListsGrainCounts`,
`TestAdminUninstallGlobalPackage`,
`TestAdminUninstallRefusedWhileGrainsRemain`,
`TestAdminAppsAndSettingsRequireAdmin`, `TestSettingsPageShowsSource`,
`TestRestartRequiredSettingRejected`, `TestSecretReadRedacted`,
`TestSmtpTestReturnsProviderError`, `TestSmtpTestUsesLiveSettings`,
`TestSmtpTestWithoutConfiguration`; the M3-07b
`TestAuditLogWrittenForEveryMutation` table gained `app.uninstall`,
`setting.update` and `smtp.test` rows.

Deviations:

- **The settings save writes through `Tx.SetSetting`, not
  `MutableSource.SetAs`.** R2 asked for `MutableSource`, but `SetAs` opens its
  own transaction per name, and the Pitfalls section requires the whole form
  to commit or roll back together (one audit row per changed name in the same
  transaction). The handler validates every field with the store's new
  `settings.Validate` (the same check `SetAs` applies) and stores
  `UpdatedBy: actor`, so `settings.updatedBy` is still filled as `M3-07a`
  intended.
- Edits are compared against the *effective* value
  (`DisplayString`/`GetString`): a field submitted unchanged is skipped, which
  is also what lets a form containing restart-required settings submit without
  being rejected. A restart-required field that actually differs rejects the
  whole POST with 400.
- A secret's field renders blank (with `<set>` shown beside it) and a blank or
  literal `<set>` submission means "leave unchanged". There is deliberately no
  way to clear a secret from this page.
- Stored overrides whose name left the schema are listed read-only (source
  `stale`), not editable.
- `smtp.test` is audited even though it changes no application state: R6 says
  all three surfaces use `writeAudit`, and repeated failures are useful in the
  log. The audit detail is `ok` or the relay error, never a credential.
- The SMTP test's rate limit is keyed by account id, not remote IP: the
  privilege being protected is the relay, and admins normally share an IP with
  nobody.
- `emailInvite` (M3-02) now reads SMTP through `SMTPConfigFromSettings(s.settings)`
  instead of the startup `Config.SMTP`, so a relay fixed on `/admin/settings`
  also applies to invites without a restart. SMTP settings remain live-editable
  (not restart-required), so nothing else was needed.

Next step in plan order was `M3-08`, which is now implemented.
