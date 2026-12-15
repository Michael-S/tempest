# M5-07 - Demo mode and offline operation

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
   default `24h`), `DEMO_BANNER_TEXT`, `OFFLINE_MODE` (bool).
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
   - `M6-01`'s index fetch refuses
   - ACME is disabled unless a local directory URL is set (the check goes in
     `internal/server/main/certs.go`'s `setupCertificates`)
   - the app install UI only accepts uploads (no URL install)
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
