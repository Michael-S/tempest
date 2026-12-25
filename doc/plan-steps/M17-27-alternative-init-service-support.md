# M17-27 - Alternative init and service management support

Milestone: M17 - Sandstorm parity completion
Plan item: M17.27
Depends on: M5-02, M17-26
Blocks: nothing
Size: 2-3 days
Status: planned

## Context

The `tempest` CLI's start/stop/restart/status/logs path assumes systemd
(`cmd/tempest/main.go`, `systemctlCommand`, `logsCommand`) and the installer
writes only a systemd unit. The README lists additional init systems as a goal.
Sandstorm's installer supports its service abstraction. Line numbers are as of
Tempest commit `9e1fb85`.

## Goal

Tempest can be managed on hosts without systemd via a documented service
adapter (at least sysvinit/OpenRC service scripts), with the same start/stop/
status/logs semantics and safe fallback when no supported init is present.

## Requirements

R1. Introduce an init/service abstraction in `cmd/tempest` (interface with
   systemd, sysvinit, and no-service implementations); select systemd when
   `/run/systemd/system` exists, otherwise detect a configured service script
   (`/etc/init.d/tempest` or OpenRC), and fail with a clear message when none.
   Keep current systemd behavior and flags unchanged.
R2. Add installable service templates for sysvinit (LSB-compatible start/stop/
   status/restart) and OpenRC if selected; use a non-root service user
   (`sandstorm`) and the same versioned binary layout. Do not try to manage
   cgroups/quotas differently; document that the launcher still needs its file
   capabilities and systemd-only delegation is unavailable, with the existing
   fallback behavior.
R3. Add `tempest install-service --type systemd|sysvinit|openrc` (or bundle
   install flag) to write the selected template; `uninstall` removes it only
   when it owns it. `logs` uses journald when available otherwise a bounded
   log file path configured by the service.
R4. Tests use a temp root/prefix and fake service command paths to assert
   selection, command dispatch, missing-service error, and logs fallback.
   Never invoke the host's service manager in default tests.
R5. Update install/upgrade docs with a comparison and limitations (no systemd
   delegation for cgroup subtree on non-systemd; configure limits accordingly).

## Design

Implement `internal/server/service` or a `cmd/tempest` service package with
injected `LookPath`, filesystem paths, and command runner. Templates live in
the installer assets and are written to the configured prefix/root. The CLI
keeps a `--json`/plain output convention if existing commands do.

## Steps

1. Add service interface and detection.
2. Add templates/install-service/logs fallback.
3. Add tests with fake command paths and temp prefix.
4. Update docs.

## Tests

- `TestServiceSelectsSystemdThenSysvinit`.
- `TestServiceMissingInitGivesActionableError`.
- `TestInstallServiceWritesOwnedTemplateAndUninstallRemoves`.
- `TestServiceStartStopStatusDispatch`.
- `TestLogsFallbackBoundAndReadable`.

## Legacy import parity

No schema change; no import mapping. Operator docs only.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
No test calls the host's real service manager by default.

## Pitfalls

- Do not assume systemd cgroup delegation exists on sysvinit; the launcher
  already falls back but document the reduced resource-limit behavior.
- Preserve the service user and file capability requirements in every template.
- Avoid shell injection from env/service paths; use argument lists.
