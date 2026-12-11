# M5-02 - systemd unit and the tempest CLI

Milestone: M5 - Deployment and operations
Plan item: M5.2
Depends on: M5-01
Blocks: M5-05a, M5-08
Size: 3-4 days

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
