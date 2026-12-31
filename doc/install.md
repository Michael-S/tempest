# Install

This page installs Tempest on a Debian or Ubuntu host from a source checkout,
using the systemd service, and creates the first administrator. Commands assume
a checkout at the current directory and the default prefix `/opt/tempest`.

Tempest supports x86_64 and arm64/aarch64 Linux hosts. The sandbox launcher
and its seccomp filter are built for the host architecture
(`c/filter-x86_64.s` or `c/filter-arm64.s`); the same commands below work with
a native compiler on an arm64 host. On an x86_64 host, `make cross-check`
assembles and tests both filters and cross-compiles the launcher for arm64 when
an `aarch64-linux-gnu-gcc` toolchain is installed (on Ubuntu/Debian, the
`gcc-aarch64-linux-gnu` package). A cross-compile pass does not prove kernel
sandbox behavior; the privileged sandbox tests must still run on an ARM64 host.

Existing Sandstorm `.spk` packages bundle x86_64 binaries (the app runtime and
`sandstorm-http-bridge`) and will not execute inside an arm64 sandbox unless the
app is rebuilt for arm64. Tempest's own binaries and locally built packages
(such as the test app) are native to the host architecture.

## Prerequisites

Build tools and libraries:

```sh
sudo apt-get update
sudo apt-get install -y build-essential git ca-certificates curl bison flex xz-utils capnproto libcap2-bin
```

`libcap2-bin` provides `setcap`, which `make install` uses for the file
capabilities below.

Also required on `PATH`:

- Go 1.27.5 or newer.
- `capnp` (Cap'n Proto) version 1.0.1 or newer (the `capnproto` package on
  current Debian and Ubuntu).
- `capnpc-go`, matching the exact version of `capnproto.org/go/capnp/v3` in
  `go.mod`, for example
  `go install capnproto.org/go/capnp/v3/capnpc-go@v3.1.0-alpha.2`. Do not use
  `@latest`: it can install a different version than `go.mod` pins.
- `bpf_asm`, from the Linux kernel source tree. Many distributions do not
  package it; build it with:

```sh
curl -fL https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.3.1.tar.xz -o linux.tar.xz
echo '78620fb4a7d5e0db1d4eb8d5b1c6e207ba5d19564efa63967a59b6daf89b3f2a  linux.tar.xz' | sha256sum -c -
tar -xf linux.tar.xz
cd linux-*/tools/bpf
make bpf_asm
sudo install -Dm755 -o root -g root bpf_asm /usr/local/bin/bpf_asm
cd -
```

The download is about 130 MiB. Any recent kernel source tree works; 6.3.1 is
the version CI pins. The `sha256sum -c` step checks the tarball before
unpacking it. `bpf_asm` assembles the seccomp filter for either supported
architecture (`x86_64` or `arm64`); one build of `bpf_asm` is enough on either
host.

Tempest builds its own `spk` CLI as part of `make build` and installs it beside
`tempest`. `make test-app` uses it; packing the test app also needs a Sandstorm
schema include directory (`SANDSTORM_INCLUDE`, or a Sandstorm install at
`/opt/sandstorm`) and a `sandstorm-http-bridge` binary (from a Sandstorm
install or source tree; point `SANDSTORM_HTTP_BRIDGE` at it when it is not
found automatically). None of these are needed to build or install the server
itself, only to build the test packages. See
[Packaging apps](develop/packaging.md).

The generated systemd unit uses `Delegate=yes` and `DelegateSubgroup=supervisor`
so systemd can delegate the service's own cgroup to the `sandstorm` user; that
requires systemd 254 or newer (Ubuntu 24.04 and newer). On older systemd the
unit still runs, but grains fall back to running without cgroup resource limits
and the server logs a warning at startup.

The server's systemd unit runs as the unprivileged user `sandstorm` in group
`sandstorm` by default. Create them before `make install`:

```sh
sudo groupadd --system sandstorm
sudo useradd --system --gid sandstorm --home-dir /opt/tempest/var/sandstorm --no-create-home --shell /usr/sbin/nologin sandstorm
```

If you choose different names, pass `--user NAME --group GROUP` to
`./configure`.

## Build and install

```sh
./configure
make
sudo env PATH="$PATH" HOME="$HOME" make install
```

`sudo` resets `PATH` and `HOME`. `make install` runs `go run ./internal/make`
as root, so pass both through: without `PATH` it cannot find `go`, and without
`HOME` Go cannot find your module cache and fails with
`capnp compile: -I /std: no such directory`.

`make install` builds and installs:

- the three server binaries (`tempest`, `tempest-sandbox-launcher`,
  `tempest-grain-agent`) into `<prefix>/tempest-<version>/`, with a
  `<prefix>/latest` symlink to the active release and a stable
  `<prefix>/bin/tempest` symlink pointing through it;
- the systemd unit `/etc/systemd/system/tempest.service`;
- an example configuration file `<prefix>/tempest.conf.example`;
- an empty `<localstatedir>/sandstorm/mnt` mount point;
- `<tempdir>` (mode 0700, owned by the service user);
- the generated systemd unit runs the service with `Delegate=yes` and
  `DelegateSubgroup=supervisor`. systemd makes the unit's own cgroup
  (`/sys/fs/cgroup/system.slice/tempest.service`) writable by the service user
  and puts the server in its `supervisor` subgroup; on startup the server
  enables the `cpu`, `memory`, and `pids` controllers on the unit cgroup and
  creates per-grain cgroups below it, so the sandbox launcher can apply limits
  and the shell can show live resource usage;
- `/sys/fs/cgroup/tempest` (mode 0755, owned by the service user) with the
  `cpu`, `memory`, and `pids` controllers delegated in `cgroup.subtree_control`,
  kept for running the sandbox launcher outside systemd (sysvinit, tests). On a
  host without cgroup v2 (or when `DESTDIR` stages the install elsewhere) this
  step is skipped; without cgroup v2 grains run without resource limits and
  install logs a warning.

It does **not** create the `sandstorm` user, create `<prefix>/tempest.conf`, or chown
your sandstorm data directory. Do the latter two now (substitute your
`--prefix` and `--localstatedir` if you changed them; defaults are
`/opt/tempest` and `/opt/tempest/var`):

```sh
sudo install -d -m 0755 -o sandstorm -g sandstorm /opt/tempest/var/sandstorm
sudo chown -R sandstorm:sandstorm /opt/tempest/var/sandstorm
sudo install -m 0640 -o root -g sandstorm /opt/tempest/tempest.conf.example /opt/tempest/tempest.conf
```

`make install` creates `<tempdir>` with mode 0700 owned by the service user;
its parent must be traversable. Re-running
`sudo env PATH="$PATH" HOME="$HOME" make install` repairs the directory modes
and the `/sys/fs/cgroup/tempest` delegation too. An existing unit file is
preserved unless `--force` is passed; after upgrading from a release whose unit
lacks `Delegate=yes`/`DelegateSubgroup=supervisor`, reinstall it with
`sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force` and restart the
service so grains get cgroup limits and live usage again.

App installs unpack the package under `<tempdir>` and then
move the extracted tree into `<localstatedir>/sandstorm/apps/<pkgID>`. If those
two paths are on different filesystems (for example, `/opt/tempest/tmp` on a
tmpfs mount), the cross-device rename fails and Tempest falls back to copying
the tree into the apps directory and deleting the unpacked copy. No extra
configuration is needed; keep enough free space under the apps directory for
the copy.

The launcher carries the file capabilities
`cap_sys_admin,cap_net_admin,cap_mknod+ep`; the `tempest` binary carries
`cap_net_bind_service+ep` so it can bind ports 80 and 443 without root. Run the
server as the unprivileged `sandstorm` user, never as root.

## Install from a release bundle

A release bundle is a self-contained, signed `.tar.zst` plus its sibling
manifest (`tempest-<version>-bundle.json`) and detached signature
(`.json.sig`). Build one from a checkout with:

```sh
make bundle
```

This writes `_build/tempest-<version>-bundle.tar.zst` and its manifest; set
`TEMPEST_BUILD_RELEASE_KEY` (or `TEMPEST_RELEASE_KEY`) to sign it, or pass
`make bundle ARGS=--sign` to require a key (the build fails without one).
Install it with:
```sh
sudo tempest install --bundle _build/tempest-<version>-bundle.tar.zst
```

`tempest install` verifies the manifest signature, the archive `sha256` and
each file's `sha256` before extracting, and rejects path traversal, symlinks,
hardlinks and unlisted entries. It lays the binaries into
`<prefix>/tempest-<version>`, creates the stable `latest` and
`bin/{tempest,spk}` symlinks, creates the state directories, renders the
systemd unit (an existing unit is preserved unless `--force` is passed),
writes `<prefix>/tempest.conf.example`, installs the docs under
`<prefix>/doc`, and records every installed path in
`<prefix>/bundle-install.json`. Flags: `--bundle PATH`, `--manifest FILE`,
`--prefix DIR` (default `/opt/tempest`), `--systemd-dir DIR`, `--user USER`,
`--group GROUP`, `--force`, `--upgrade`, `--yes`.

A fresh install lays files down and prints `systemctl daemon-reload &&
systemctl enable --now tempest`; it does not start the service. The bundle
installer writes the systemd unit by default; on a sysvinit or OpenRC host use
`tempest install-service` (below) to write the service definition for your
init system. To upgrade an existing installation, pass `--upgrade`; using
`tempest install --bundle` without `--upgrade` over an existing install is a
usage error. An upgrade takes the pre-update database backup, stops the
service, swaps `latest`, starts it, polls `/health` for up to 60 seconds and
rolls back to the old version directory on start or health failure.

## Alternative init systems (sysvinit and OpenRC)

`tempest start`, `tempest stop`, `tempest restart` and `tempest status` work
with systemd, sysvinit and OpenRC.
It selects systemd when `/run/systemd/system` exists, otherwise a configured
`/etc/init.d/tempest` script (OpenRC when `/run/openrc` exists, otherwise
sysvinit), and fails with an actionable message when no supported init system
is present. Write a service definition for the chosen init system with:

```sh
sudo tempest install-service --type systemd
sudo tempest install-service --type sysvinit
sudo tempest install-service --type openrc
```

`install-service` accepts `--prefix DIR` (default `/opt/tempest`),
`--systemd-dir DIR`, `--init-dir DIR` (default `/etc/init.d`), `--user USER`,
`--group GROUP`, `--log-file PATH` (sysvinit/OpenRC, default
`<prefix>/var/sandstorm/tempest.log`), and `--force` to overwrite an existing
file that Tempest does not own. It records the written path in
`<prefix>/service-install.json`; `tempest uninstall` removes only service files
recorded there and leaves a pre-existing unowned file untouched. The sysvinit
script is LSB-compatible, and both non-systemd templates run the server as the
unprivileged `sandstorm` user through the `<prefix>/bin/tempest` symlink.

| | systemd | sysvinit / OpenRC |
|---|---|---|
| Service unit | `tempest.service` (`Delegate=yes`, `DelegateSubgroup=supervisor`) | `/etc/init.d/tempest` (LSB sysvinit or OpenRC script) |
| Start/stop | `systemctl start tempest` | `service tempest start` / `rc-service tempest start` |
| Logs | journald (`tempest logs` runs `journalctl -u tempest`) | bounded file `<prefix>/var/sandstorm/tempest.log`, `tempest logs` prints its last 64 KiB |
| Per-grain cgroup limits | delegated unit cgroup gives cpu/memory/pids limits and live usage | systemd cgroup delegation is unavailable; grains fall back to running **without** resource limits and the shell shows no live usage (a warning is logged at startup) |
| Sandbox file capabilities | launcher keeps `cap_sys_admin,cap_net_admin,cap_mknod+ep` | same; do not add `NoNewPrivileges` or strip the capabilities |
| In-place `tempest update` / bundle `--upgrade` | supported | not supported; the updater refuses rather than killing a process it does not manage. Upgrade by installing the new release files and restarting with `tempest restart` |

On sysvinit and OpenRC hosts, the launcher still requires its file
capabilities (`setcap` them if you copied binaries yourself) and the sandbox
setup still needs the namespace/mount privileges those capabilities grant.
Without systemd delegation, per-grain CPU/memory/process limits and the shell's
live resource panel are unavailable; configure `RESOURCE_*` limits knowing they
are not enforced as cgroups, and see [Hardening](hardening.md) for the sandbox
guarantees that remain.

## Configure the essentials

Edit `/opt/tempest/tempest.conf`. systemd's environment file format is one `KEY=VALUE`
per line: no `export`, and no shell variable expansion. At minimum set:

```sh
BASE_URL=https://tempest.example.com
```

The defaults listen on all interfaces on ports 80 and 443; set `BIND_ADDRESS`,
`HTTP_PORT`, or `HTTPS_PORT` if needed. See [Configure](configure.md) for every
setting and [TLS](tls.md) for ACME and reverse-proxy details.

Command-line tools such as `tempest cert` and `tempest-make-invite` read
`BASE_URL` from the process environment or the stored database setting, not
from `/opt/tempest/tempest.conf`. Passing it inline with `env` is the simplest way to
target the right host before the server has stored settings.

## DNS

Grain UIs are served from `ui-<grainID>.<BASE_URL host>`. Create both the root
record and a wildcard record pointing at this host:

```dns
tempest.example.com.    A    203.0.113.10
*.tempest.example.com.  A    203.0.113.10
```

Use `AAAA` records instead if you serve IPv6. An IP literal in `BASE_URL` is
accepted for root-only testing, but per-grain subdomains cannot work with it.

The same wildcard covers web-published sites (`<publicId>.<BASE_URL host>`,
configured from the shell's **Published sites** page); no extra DNS record is
needed.

## TLS

For a quick test, generate a local CA and self-signed server certificate (add
the generated `ca.pem` to client trust stores to avoid browser warnings; see
[TLS](tls.md)):

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com /opt/tempest/bin/tempest cert self-signed
```

For a trusted wildcard certificate using ACME DNS-01, follow [TLS](tls.md). You
can also supply `HTTPS_CERT_FILE` and `HTTPS_KEY_FILE` in `/opt/tempest/tempest.conf`
(the key must be owned by the server user and have mode 0600).

## Start the service

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now tempest
sudo tempest status
```

The `tempest` CLI wraps the service: `start`, `stop`, `restart`, `status`, and
`logs [-f]`. Health is exposed at the root host:

```sh
curl -fsS https://tempest.example.com/health
```

It answers `{"status":"ok"}` (200) while the database answers, and
`{"status":"unavailable"}` (503) otherwise.

## Create the first administrator

Invites are single-use signup links. Create one with the admin role:

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com ./_build/tempest-make-invite --role admin
```

Open the printed `/signup/<token>` URL in a browser, choose a name, and sign
in. The URL is the only copy of the token. Subsequent invites can be created
and revoked in the web admin panel at `/admin/invites`.

For scripted/dev account creation, `tempest-make-user` can add an account
directly (see [Users](users.md)):

```sh
./_build/tempest-make-user --type dev --id 'Alice Dev Admin' --role admin
```

## Upgrading and uninstalling

A source upgrade is the same build and install, followed by a restart; see
[Upgrade](upgrade.md) for the signed in-place updater. To remove the service
and binaries while keeping data:

```sh
sudo env PATH="$PATH" HOME="$HOME" make uninstall
```

Pass `ARGS=--purge` to also delete `<localstatedir>/sandstorm` and
`<tempdir>`:

```sh
sudo env PATH="$PATH" HOME="$HOME" make uninstall ARGS=--purge
```

For a bundle installation, use `tempest uninstall` instead:

```sh
sudo tempest uninstall
sudo tempest uninstall --yes
sudo tempest uninstall --purge
```

`tempest uninstall` reads `<prefix>/bundle-install.json` and removes only the
paths that bundle installed (never a newer `<prefix>/tempest-<version>`
directory). A tree with no ownership manifest that looks like a source install
(`latest`, `tempest-<version>` or `config.json` present) is refused with a
message pointing at `make uninstall`. When `<localstatedir>/sandstorm` contains
data (or backups/temp exist), uninstall refuses unless `--yes` (proceed and
keep the data, reporting its path) or `--purge` (proceed and delete
`<localstatedir>/sandstorm` and `<tempdir>`) is given; `--purge` implies
confirmation. `--prefix DIR` selects a non-default prefix.