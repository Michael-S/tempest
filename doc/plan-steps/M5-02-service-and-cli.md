# M5-02 - systemd unit and the tempest CLI

Milestone: M5 - Deployment and operations
Plan item: M5.2
Depends on: M5-01
Blocks: M5-05a, M5-08
Size: 3-4 days
Status: implemented (2026-12-14, commit `b3af500`)

## Context

`internal/make/make.go`'s `install` case (around line 458) only copies binaries:

```go
installExe(c, "tempest", c.Bindir, "cap_net_bind_service+ep")
installExe(c, "tempest-sandbox-launcher", c.Libexecdir+"/tempest", ...)
installExe(c, "tempest-grain-agent", c.Libexecdir+"/tempest", "")
```

No service file, no uninstall, no start/stop. The README tells users to run
`sudo --preserve-env -u sandstorm -g sandstorm ./_build/tempest`, which is not a
deployment story.

`configure` records `--user`/`--group` (default `sandstorm`) into
`config.json`, which `make.go` reads.

## Goal

`make install` produces a working systemd service (and, on request, a sysvinit
script), and a `tempest` CLI wraps lifecycle operations so operators never
memorise `systemctl` incantations or `--preserve-env`.

## Requirements

R1. `internal/make` generates at install time, into
   `<prefix>/lib/systemd/system/tempest.service` (or `/etc/systemd/system` with
   `--systemd-dir`):

```ini
[Unit]
Description=Tempest
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=sandstorm
Group=sandstorm
EnvironmentFile=-/etc/tempest/env
ExecStart=/usr/local/bin/tempest
Restart=on-failure
RestartSec=2
LimitNOFILE=65536
# hardening
NoNewPrivileges=yes
PrivateTmp=no          # grains need /var/lib/sandstorm/mnt; see note
ProtectSystem=strict
ReadWritePaths=/usr/local/var/lib/sandstorm
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=no   # sandbox needs cgroup namespace
RestrictSUIDSGID=yes
[Install]
WantedBy=multi-user.target
```

   The exact hardening set must be tested: `ProtectControlGroups=yes` and
   `PrivateTmp=yes` break the sandbox (`unshare(CLONE_NEWCGROUP)`, pivot_root
   mounts). Start permissive, then tighten with a privileged test run.
R2. `make install` writes `/etc/tempest/env.example` (from `env.sh.example`) and
   does **not** overwrite an existing `/etc/tempest/env`.
R3. `make uninstall` removes the unit, the binaries, and (with
   `--purge`) `<localstatedir>/sandstorm`; without `--purge` it leaves data and
   prints where it is.
R4. `tempest` CLI (the existing binary, new subcommands - do not add a second
   binary):
   - `tempest serve` (default, current behaviour)
   - `tempest start|stop|restart|status` -> `systemctl` passthrough with a
     clear error if systemd is absent
   - `tempest logs [-f]` -> `journalctl -u tempest`
   - `tempest version`
   - `tempest migrate` -> `M5-03`
   - `tempest backup|restore` -> `M5-04`
   - `tempest check-update|update` -> `M5-05`
   Unknown subcommand -> usage on stderr, exit 2. `tempest` with no args must
   still run the server (backwards compatible with the current unit).
R5. sysvinit: generate only with `--with-sysvinit`; a simple LSB script using
   `start-stop-daemon`. Do not test it in CI beyond shellcheck.
R6. `install.sh`-style bundle is **out of scope** (plan section 8); this is
   source-install only.

## Design

`make.go` already has a small template mechanism (`config.go` generation). Reuse
it: add `writeFileIfAbsent`, `installUnit(c, systemdDir, user, group)`.

CLI dispatch in `cmd/tempest/main.go` before `servermain.Main()`.

## Steps

1. `internal/make/make.go`: unit generation, `uninstall` target, env example.
2. `cmd/tempest/main.go`: subcommand dispatch.
3. `internal/server/main/main.go`: `Main()` stays the `serve` path.
4. `Makefile`: `uninstall` target.
5. `make build && make install` in a container to verify.

## Tests

- `TestUnitFileContainsUserAndExecStart` (generate into a temp dir, parse
  `[Service]`).
- `TestUnitNotOverwritten`: existing unit with local edits is preserved unless
  `--force`.
- `TestUninstallKeepsDataByDefault`.
- `TestCLIUnknownSubcommandExits2`.
- `TestCLINoArgsServes`: hard to test; instead assert dispatch calls
  `servermain.Main` (inject a function var).

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- In a clean container: `./configure && make && sudo make install`, then
  `systemctl start tempest` serves the login page; `tempest status` works;
  `sudo make uninstall` removes the unit and binaries and leaves
  `/usr/local/var/lib/sandstorm`.

## Pitfalls

- `ExecStart` must be the absolute installed path, not `./_build/tempest`.
- `EnvironmentFile` parsing is systemd's, not shell's: no `export`, no
  interpolation. Document that in `env.example`.
- `cap_net_bind_service+ep` on the binary lets it bind 80/443 without root; the
  unit must run as the unprivileged user or the capability is pointless.
- Do not run the server as root "because the sandbox needs it": the sandbox
  explicitly assumes an unprivileged uid (`M0-08`).
- `ProtectHome=yes` may break `--localstatedir` under `/home`; validate the
  configured path and emit a warning at install time.

## Implementation notes

Implemented 2026-12-14 (commit `b3af500`). The install logic lives in
`internal/make/service.go`; `internal/make/make.go` gained the Config fields
and flag parsing, `Normalize` for defaults/old `config.json`, and the
`install`/`uninstall` cases (`make.go:510` and `:569`). Because `make.go` is
now one file of the package, `Makefile` and `configure` invoke
`go run ./internal/make` rather than `make.go`; `Makefile` also grew the
`uninstall` target and forwards `ARGS` (`make install ARGS=--force`).

What exists now:

- `Config` (`make.go:21`) has `SystemdDir`, `SysvinitDir`, `EnvDir` and
  `WithSysvinit`; `Normalize` (`make.go:106`) defaults them to
  `${PREFIX}/lib/systemd/system`, `/etc/init.d`, `/etc/tempest` and false.
  Configure accepts `--systemd-dir`, `--sysvinit-dir`, `--env-dir` and
  `--with-sysvinit`; `install` accepts `--force` and the same path switches
  as one-off overrides.
- `systemdUnit` (`service.go:23`) renders the unit with the configured
  user/group, `ExecStart=<bindir>/tempest`,
  `EnvironmentFile=-<envdir>/env`, and the R1 hardening set (permissive on
  `PrivateTmp=no`, `ProtectControlGroups=no`). `ReadWritePaths` lists both
  `<localstatedir>/sandstorm` and `<localstatedir>/tmp/tempest` so the
  package-unpack temp dir is writable under `ProtectSystem=strict`.
- `installUnit`/`installSysvinit` (`service.go:182`, `:193`) use
  `writeFileIfAbsent`, so existing files are preserved unless `--force`;
  `installEnvExample` (`service.go:204`) converts `env.sh.example` to
  systemd `KEY=VALUE` syntax (strips `export`, documents that systemd does
  not interpolate) and writes only `env.example` — it never creates or
  touches `env`. `protectHomeWarning` (`service.go:212`) warns at install
  time when the data dir is under `/home` or `/root`.
- `uninstall` (`service.go:226`) removes the binary, the two libexec
  helpers, the unit, the sysvinit script and `env.example`; without
  `--purge` it leaves `<localstatedir>/sandstorm` and
  `<localstatedir>/tmp/tempest` and prints where the data is; with `--purge`
  it removes both. Writes and removals honour `DESTDIR` through
  `stagedPath`.
- `cmd/tempest/main.go` dispatches in `runCLI` (`:70`) with injectable
  `cliDeps` (`:17`): empty args and `serve` run `servermain.Main`;
  `start|stop|restart|status` call `systemctl <verb> tempest` and report a
  clear error when `systemctl` is missing or `/run/systemd/system` does not
  exist; `logs [-f]` calls `journalctl -u tempest [-f]`; `version` prints
  `tempest <module version> (<vcs.revision>)`; `help` prints usage;
  `migrate` (M5-03), `backup` and `restore` (M5-04) are implemented;
  `check-update` (M5-05a) was a stub at this commit and is since implemented;
  `update` (M5-05b) exited 1 with "not implemented yet" at this commit and is
  since implemented (and M5-05b moved the three binaries into versioned
  `<prefix>/lib/tempest/<version>/` directories behind a `current` symlink);
  unknown commands print usage
  on stderr and exit 2. Child exit codes (e.g. `systemctl status` 3/some
  distributions 4) are preserved.
- The unit passed `systemd-analyze verify` for syntax (only the expected
  missing `/usr/local/bin/tempest` error on a dev tree).

Deviations:

1. `ReadWritePaths` includes `<localstatedir>/tmp/tempest` in addition to R1's
   `<localstatedir>/sandstorm`: the server creates `config.TempDir` there,
   and `ProtectSystem=strict` would otherwise make it read-only.
2. No `env` file is created (R2 only requires not overwriting an existing
   one); the unit's `EnvironmentFile=-` makes it optional.
3. `sysvinitScript` uses `/run/tempest.pid`, sources `<envdir>/env` directly
   (KEY=VALUE assignments work in sh), and is generated only when
   `--with-sysvinit` is set (configure or install).
4. `cmd/tempest` was added to `scripts/run-tests.sh` so the CLI tests run.
5. `internal/server/main/server_test.go`'s `newTestServerWithHTTP` now
   registers `t.Cleanup(srv.Release)`. This is a pre-existing test leak
   (notifier tickers outliving a test's DB) that panicked once the package
   suite crossed 60 s; it is outside M5-02's requirements and is called out
   in the commit message.

Tests added:

- `internal/make/service_test.go`: `TestUnitFileContainsUserAndExecStart`,
  `TestUnitNotOverwritten`, `TestUninstallKeepsDataByDefault`,
  `TestEnvExampleIsSystemdSyntaxAndEnvIsPreserved`,
  `TestProtectHomeWarning`, `TestSysvinitScript`.
- `cmd/tempest/main_test.go`: `TestCLINoArgsServes`,
  `TestCLIServeSubcommandServes`, `TestCLIUnknownSubcommandExits2`,
  `TestCLIStatusInvokesSystemctl`, `TestCLIStartFailsWithoutSystemd`,
  `TestCLIStartFailsWhenSystemdNotRunning`, `TestCLILogsFollowUsesJournalctl`,
  `TestCLIVersionPrintsVersion`,
  `TestCLIReservedSubcommandsReportNotImplemented`,
  `TestCLIPropagatesSystemctlExitCode`.

`./scripts/run-tests.sh` and `make build` pass. The clean-container DoD
(`./configure && make && sudo make install`, `systemctl start tempest`,
`sudo make uninstall`) was not run here: sudo needs a password and a
container has no systemd PID 1. The pure install/uninstall seams, the unit
syntax, and the CLI (`version`, `help`, unknown exit 2, `status` passthrough)
were exercised locally.
