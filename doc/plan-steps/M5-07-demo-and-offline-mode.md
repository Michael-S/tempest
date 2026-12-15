# M5-07 - Demo mode and offline operation

Status: implemented (see Implementation notes)

Milestone: M5 - Deployment and operations
Plan item: M5.7
Depends on: M5-02, M4-06a
Blocks: M5-08
Size: 2 days

## Context

Sandstorm has a documented demo mode (`docs/administering/demo.md`): a public
instance that resets periodically so anyone can try apps without accumulating
data. Tempest has neither the flag nor the reset job.

There is also no documented offline story: `M6-01` (app market) will want to
fetch an index; an air-gapped deployment must be able to disable all outbound
fetching.

`M5-06` now wires ACME in `internal/server/main/certs.go`
(`setupCertificates`/`configureTLS`), reading `ACME_DNS_PROVIDER`,
`ACME_EMAIL` and `ACME_DIRECTORY_URL` from the layered settings source and
starting `tls.Manager.Run` only when ACME is enabled. R6's offline rule
must disable ACME there (and the "unless a local directory URL is set"
check belongs in `setupCertificates`), before any ACME provider is
constructed.

## Goal

`DEMO_MODE=true` makes the server reset user data on a schedule and display a
banner. `OFFLINE_MODE=true` disables every outbound fetch (app index, ACME,
update checks) and documents how to install apps from local files.

## Requirements

R1. Settings: `DEMO_MODE` (bool), `DEMO_RESET_INTERVAL` (duration string,
   default `24h`), `DEMO_BANNER_TEXT`, `DEMO_KEEP_ACCOUNTS` (comma-separated
   account ids/handles/emails), `DEMO_RESET_APPS` (bool, default false),
   `OFFLINE_MODE` (bool).
R2. Demo reset job:
   - deletes all accounts except those with role `admin` created before the
     server's first boot (or a configured `DEMO_KEEP_ACCOUNTS` list)
   - deletes all grains (use `M1-02b`'s permanent delete, which stops containers)
   - deletes all `activity`, `sessions`, `invites` rows
   - keeps packages (so apps remain installed) unless `DEMO_RESET_APPS=true`
   - runs in one transaction for the DB part; filesystem deletion after commit
   - logs a summary
R3. The reset must not run while a backup is running (`M5-04`): `tempest backup`
   stops grains one at a time through the server's control socket and copies their
   data, so a reset that deletes grains concurrently can abort or truncate the
   archive. `M5-04` provides **no** shared lock; this step must add one (or make
   the reset refuse while a backup holds the control socket). A restore cannot
   overlap a reset at all, because `tempest restore` refuses while the service runs.
R4. Demo banner: rendered by the shell and the login page from
   `DEMO_BANNER_TEXT`, plus a visible "this instance resets every N hours"
   notice.
R5. Demo mode also disables email sending (no SMTP abuse) and caps anonymous
   account creation per IP (`M2-05` already does this).
R6. `OFFLINE_MODE=true`:
   - `M5-05`'s update check refuses with "offline mode"
   - `M6-01`'s index fetch refuses (enforced in `M6-01a`; deferred from
     `M5-07` because no market package existed yet)
   - ACME is disabled unless a local directory URL is set (the check goes in
     `internal/server/main/certs.go`'s `setupCertificates`)
   - the app install UI only accepts uploads (enforced in `M6-01b`; deferred
     from `M5-07` because no URL install existed yet)
R7. Document in `M5-08`: how to mirror an app index, how to preinstall packages
   (`tempest install-package file.spk`), and that DNS/wildcard still must be
   configured locally.

## Design

```go
func (s *server) demoReset(ctx context.Context) error {
    tx, _ := s.db.Begin()
    // collect grain ids first
    // delete rows in FK-safe order (M1-02 pitfalls)
    tx.Commit()
    for _, id := range grainIDs { s.purgeGrain(id) }
}
```

## Steps

1. `capnp/settings.capnp`: four settings.
2. `internal/server/main/demo.go`: reset job + lock.
3. `main.go`: start the job when enabled.
4. Shell/login page: banner.
5. Gate the outbound paths on `OFFLINE_MODE`.
6. `make build`.

## Tests

- `TestDemoResetDeletesGrainsAndUsersKeepsAdmins`.
- `TestDemoResetKeepsPackagesByDefault`.
- `TestDemoResetSkipsDuringBackup`.
- `TestDemoBannerRendered`.
- `TestOfflineModeBlocksUpdateCheck`.
- `TestOfflineModeBlocksIndexFetch`.
- `TestDemoModeDisablesEmail`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `DEMO_MODE=true DEMO_RESET_INTERVAL=1m make dev`; create a grain and a
  user, wait, both are gone and the admin remains.

## Pitfalls

- A reset that deletes accounts while their sessions are live leaves sealed
  cookies that still authenticate (the cookie is stateless). Revoke sessions
  first (`M3-01`), then delete accounts, and rely on the `sessions` table check
  to reject the rest.
- Filesystem deletion of many grains is slow; do it in a goroutine with a
  progress log, and make sure a second reset cannot start concurrently.
- Demo mode is a security-sensitive feature: it must be impossible to enable it
  accidentally in production. Require the explicit boolean (no default true
  anywhere) and log a warning at startup.
- Offline mode must not break DNS resolution for grains (the sandbox has none
  anyway) - it only gates *server-initiated* outbound calls.

## Implementation notes

Implemented on branch `step/M5-07-demo-and-offline-mode` (commits `M5-07:
demo mode, offline mode, and offline package install` and the following docs
sync). No database schema (table/column) changed: the new settings live in
`capnp/settings.capnp` (generated defaults, not SQLite), so the legacy importer
needs no mapping and the `M7-05a` parity table is unchanged.

Deviations and decisions:

1. **Extra settings (user decision).** R1 named four settings; R2 also needs
   `DEMO_KEEP_ACCOUNTS` and `DEMO_RESET_APPS`, so both were appended to
   `adminSettings` (and listed in R1 above). `DEMO_MODE` and
   `DEMO_RESET_INTERVAL` are restart-required (`settings.RestartRequired`);
   `DEMO_BANNER_TEXT`, `DEMO_KEEP_ACCOUNTS`, `DEMO_RESET_APPS` and
   `OFFLINE_MODE` are read live (ACME also reads `OFFLINE_MODE` at startup, so
   changing it applies there on the next restart).
2. **Keep-admins snapshot (user decision).** `accounts` has no `createdAt`
   column, so "admins created before the server's first boot" is implemented
   as a snapshot of admin account ids taken when the server starts
   (`server.captureDemoAdmins`, called from `startDemoReset`). A snapshotted
   admin that has since been demoted is not kept; `DEMO_KEEP_ACCOUNTS` keeps
   matching accounts by id, handle or email (case-insensitive) regardless of
   role.
3. **Backup/reset lock (user decision).** Implemented as an `flock` on
   `<sandstormDir>/backup.lock` (`internal/server/backup/lock.go`:
   `LockPath`/`AcquireLock`/`TryAcquireLock`). `tempest backup` holds it for
   the whole backup; the demo reset takes it non-blocking and logs a skip
   (returning nil) when a backup holds it. The lock is released by the kernel
   if a process dies; no control-socket command was added.
4. **Packages kept are made global.** R2 says packages stay installed when
   `DEMO_RESET_APPS` is off; because `packages.ownerAccountId` is a foreign
   key, `database.Tx.MakeAllPackagesGlobal` clears ownership so deleting the
   owning accounts does not violate it. With `DEMO_RESET_APPS=true`, package
   rows are deleted in the transaction and `apps/<id>` directories after the
   commit.
5. **Shell banner transport (user decision).** `capnp/external.capnp`
   `Sessions` gained `demoBannerText @5 :Text` and
   `demoResetInterval @6 :Text` (human form, e.g. "24 hours"); `Sessions`
   ordinals 0-6 are now taken and the next free field is `@7`. `getSessions`
   fills them before opening its DB transaction (the layered settings source
   queries the DB on its own connection); `/login/dev` and `/signup/{token}`
   pass the same strings into their templates, and the shell renders
   `.demo-banner` in `internal/browser/main/view.go`. The banner/notice is
   empty when `DEMO_MODE` is off.
6. **Offline gates (user decision: defer M6 pieces).** `OFFLINE_MODE` is read
   live by `server.offlineModeEnabled()`. `tempest check-update` and `tempest
   update` refuse before URL resolution with "offline mode" via
   `fetchVerifiedRelease`/`offlineModeActive` (`env > env file > stored
   setting`; `check-update` gained `--sandstorm-dir`/`--env-file` matching
   `update`). In `setupCertificates`, ACME is disabled before
   `acme.ConfigFromSettings` unless `ACME_DIRECTORY_URL` points at a local
   directory (`isLocalACMEDirectory`: `localhost`, `.local`, loopback or
   RFC 1918 IP). The app-index fetch gate and `TestOfflineModeBlocksIndexFetch`
   are deferred to `M6-01a`; the install-by-URL UI/route gate is deferred to
   `M6-01b` (recorded in both step files). `M6-01a` has since implemented the
   app-index gate and `M6-01b` the install-by-URL gates.
7. **Demo mode disables email everywhere.** App `EmailSendPort.send`,
   `emailInvite`, the notifier digest loop, the admin SMTP test and
   `Authenticator.sendEmailAuthToken` all refuse/drop when `DEMO_MODE` is on
   (no SMTP traffic). `sender` paths still return a clear message so an admin
   can copy links manually.
8. **`tempest install-package` (user decision).** Added
   `cmd/tempest/install_package.go` over exported
   `servermain.InstallPackageFile` (same `spk.Unpack` + `checkApiVersion` +
   `AddPackage`/`ReadyPackage` flow as the upload path; the upload stream in
   `install-app.go` was left as-is rather than refactored). With no flags it
   installs globally, matching R7's bare `tempest install-package file.spk`;
   `--account ID` installs privately and conflicts with `--global`. Supports
   `--sandstorm-dir`, `--db`, `--packages-dir`, `--temp-dir`.
9. **`database.DeleteAccount` now clears `auditLog.actorId` and
   `settings.updatedBy`** for the deleted account (both are foreign keys; the
   rows stay, only attribution is NULLed). This keeps demo resets working on a
   database with foreign keys enforced.
10. **The reset's DB transaction** deletes grains (`PermanentlyDeleteGrain`),
    all sessions (collecting ids to mark revoked in the session validator),
    all activity and invites, optionally package rows, then non-kept accounts;
    container stops, grain directory removal (`purgeGrain`) and package
    directory removal run after the commit. A second concurrent reset is a
    no-op (logs a skip).

Tests added: `TestDemoResetDeletesGrainsAndUsersKeepsAdmins`,
`TestDemoResetKeepsPackagesByDefault`, `TestDemoResetSkipsDuringBackup`,
`TestDemoBannerRendered`, `TestDemoModeDisablesEmail`,
`TestDemoResetKeepsConfiguredAccounts` (`internal/server/main/demo_test.go`);
`TestOfflineModeDisablesACME` and `TestIsLocalACMEDirectory`
(`certs_test.go`); `TestOfflineModeBlocksUpdateCheck` and
`TestOfflineModeReadsStoredSetting` (`cmd/tempest/offline_test.go`);
`TestInstallPackageCommand` (`cmd/tempest/install_package_test.go`);
`TestBackupLockExcludesSecondHolder`
(`internal/server/backup/lock_test.go`). `TestOfflineModeBlocksIndexFetch` is
deferred to `M6-01a` as noted above; `M6-01a` has since implemented the
app-index offline gate and that test (`internal/server/market/market_test.go`),
and `M6-01b` has since implemented the install-by-URL route/UI gate and
`TestOfflineModeHidesInstallByURL` (`internal/server/main/market_test.go`).
RED was proven by mutating the lock skip
(`TestDemoResetSkipsDuringBackup` fails), the email demo guard
(`TestDemoModeDisablesEmail` fails), the offline check
(`TestOfflineModeBlocksUpdateCheck` fails) and `demoBannerInfo`
(`TestDemoBannerRendered` fails).

Verification: `./scripts/run-tests.sh -count=1` and `make build` pass. The
manual DoD (`DEMO_MODE=true DEMO_RESET_INTERVAL=1m make dev`, create a grain
and a user, wait) was not run: it needs the privileged dev server/installed
layout; its database/filesystem/keep behaviour is covered by the demo tests.

Post-step symbols: reset/banner helpers live in
`internal/server/main/demo.go` (`startDemoReset`, `demoResetLoop`,
`demoReset`, `captureDemoAdmins`, `demoBannerInfo`, `demoPageBanner`);
`internal/server/main/install_package.go` (`InstallPackageFile`);
`internal/server/backup/lock.go`; `internal/server/database/demo.go`; the
`Sessions` additions are at `capnp/external.capnp` after `admin @4`.
