# M3-07c - Admin apps, settings UI, and SMTP test

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.7 (part c of three; parts a/b are `M3-07a`/`M3-07b`)
Depends on: M3-07a, M3-07b, M1-09
Blocks: M5-08, M7-03a
Size: 2 days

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
