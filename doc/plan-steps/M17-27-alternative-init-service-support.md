# M17-27 - Alternative init and service management support

Milestone: M17 - Sandstorm parity completion
Plan item: M17.27
Depends on: M5-02, M17-26
Blocks: nothing
Size: 2-3 days
Status: implemented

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

## Implementation notes

Implemented on branch `step/M17-27-alternative-init-service-support`.

What exists now:

- `cmd/tempest/service.go` holds the `initService` abstraction with
  `initSystemdService`, `initSysvinitService`, `initOpenRCService` and
  `initNoService`. `selectService` prefers systemd when `/run/systemd/system`
  exists, then a configured `/etc/init.d/tempest` script (OpenRC when
  `/run/openrc` exists, else sysvinit), then the no-service error naming
  `tempest install-service` (it still contains the historical "systemd is not
  running on this system" sentence).
- `tempest install-service --type systemd|sysvinit|openrc` renders the selected
  template into `<systemd-dir>/tempest.service` or `<init-dir>/tempest` (mode
  0644/0755), refuses to overwrite an existing file Tempest does not own unless
  `--force` is given, and records the path and type in
  `<prefix>/service-install.json` (`bundle.RecordServicePath`,
  `bundle.ReadServiceOwnership`). `tempest uninstall` removes only paths in that
  manifest (via `bundle.Uninstall`, which also handles a service-only manifest
  with no `bundle-install.json`) and leaves unowned files alone.
- Service templates live in `internal/server/bundle/unit.go`
  (`SysvinitScriptTemplate`, `OpenRCServiceTemplate`, `ServiceTemplate`,
  `RenderServiceTemplate`) and take the same `@USER@`/`@GROUP@`/`@BINDIR@`/
  `@ENVFILE@`/`@LOGFILE@` placeholders as the systemd unit; `ServiceConfig`
  gained `LogFile`. `internal/make`'s `--with-sysvinit` script now consumes the
  same template.
- `tempest logs [-f] [--log-file PATH]` uses journalctl when systemd is selected
  and `journalctl` is on PATH; otherwise it prints the last 64 KiB of the
  configured log file, aligned to a line boundary (`TEMPEST_LOG_FILE` or
  `--log-file` override the default `<prefix>/var/sandstorm/tempest.log`). The
  follow fallback polls appended data; tests cover the bounded non-follow read.
- `cliDeps` gained test seams `initScriptPath`, `openrcRunning`, `fileExists`,
  `logFilePath` and `installService`; no test touches the host's service
  manager.
- Doc updates: `doc/install.md` (new "Alternative init systems" section with the
  systemd vs sysvinit/OpenRC comparison and the missing systemd cgroup
  delegation / file-capability limits), `doc/upgrade.md`,
  `doc/troubleshoot.md`, `doc/index.md` and `doc/roadmap.md`; `README.md`
  untouched. `tempest
  update` and bundle `--upgrade` remain systemd-only and the docs say so.

Deviations / notes:

1. The templates live in `internal/server/bundle/unit.go` (installer assets
   already shipped in the release bundle) rather than a new
   `internal/server/service` package; the CLI owns the abstraction.
2. The pre-existing sysvinit template passed `-- $NAME serve` to
   `start-stop-daemon --exec "$DAEMON"`, so the server received the extra
   argument `tempest`; it now passes `-- serve`, and stdout/stderr go to the log
   file through `start-stop-daemon --output` with a `prepare_log` helper.
3. Service ownership uses a separate `<prefix>/service-install.json` instead of
   adding fields to `bundle-install.json`, so `install-service` works for both
   bundle and source installs and `tempest uninstall` can remove only recorded
   service paths even when no bundle ownership manifest is present.
4. OpenRC detection is `/run/openrc`; dispatch prefers `rc-service tempest
   <verb>` when `rc-service` is on PATH and falls back to the configured
   `/etc/init.d/tempest` script.
5. `tempest logs` fallback prints a bounded tail (64 KiB) rather than the whole
   file; this is the "bounded log file" behaviour R3 asks for.

Tests (all in `cmd/tempest/service_test.go`):

- `TestServiceSelectsSystemdThenSysvinit` — systemd preferred, then sysvinit,
  OpenRC and none.
- `TestServiceMissingInitGivesActionableError` — no-service error mentions
  systemd, the script path, `install-service` and sysvinit.
- `TestInstallServiceWritesOwnedTemplateAndUninstallRemoves` — templates,
  ownership manifest, unowned-overwrite refusal with `--force`, OpenRC render,
  uninstall removal.
- `TestServiceStartStopStatusDispatch` — sysvinit script dispatch, exit-code
  propagation, OpenRC `rc-service` and script fallback.
- `TestLogsFallbackBoundAndReadable` — bounded tail, line boundary, explicit
  `--log-file`, systemd-without-journalctl fallback, missing-file error.

RED proven by three mutations (selection branch disabled, unowned-overwrite
guard disabled, tail bound disabled), each failing its named test and restored
before the final run. No database schema change, so the legacy importer and
`M7-05a` parity table are untouched. Baseline and final `make build`,
`./scripts/run-tests.sh` and `./scripts/doc-check.sh` pass;
`make build` was run before edits and all three DoD commands after the final
edit. `M17-29` closed M17; `M18-01`, `M18-02`, `M18-03`, `M18-04` and `M18-05` are implemented and the next
step in plan order is `M18-06` (`Depends on: M18-01, M18-05`), and it is
implemented, closing the plan.
