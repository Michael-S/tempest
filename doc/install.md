# Install

This page installs Tempest on a Debian or Ubuntu host from a source checkout,
using the systemd service, and creates the first administrator. Commands assume
a checkout at the current directory and the default prefix `/usr/local`.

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
unpacking it.

`spk` (from a Sandstorm install or source tree) is only needed for
`make test-app`, not for building or installing the server.

The server's systemd unit runs as the unprivileged user `sandstorm` in group
`sandstorm` by default. Create them before `make install`:

```sh
sudo groupadd --system sandstorm
sudo useradd --system --gid sandstorm --home-dir /usr/local/var/lib/sandstorm --no-create-home --shell /usr/sbin/nologin sandstorm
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
  `tempest-grain-agent`) into `<prefix>/lib/tempest/<version>/`, with a
  `current` symlink and a stable `<prefix>/bin/tempest` symlink;
- the systemd unit `<prefix>/lib/systemd/system/tempest.service`;
- an example environment file `/etc/tempest/env.example`;
- an empty `<localstatedir>/sandstorm/mnt` mount point;
- `<localstatedir>/tmp` (mode 0755, so the service user can traverse it) and
  `<localstatedir>/tmp/tempest` (mode 0700, owned by the service user);
- `/sys/fs/cgroup/tempest` (mode 0755, owned by the service user) with the
  `cpu`, `memory`, and `pids` controllers delegated in `cgroup.subtree_control`,
  so the sandbox launcher can create per-grain cgroups and the shell can show
  live resource usage. On a host without cgroup v2 (or when `DESTDIR` stages the
  install elsewhere) this step is skipped; without cgroup v2 grains run without
  resource limits and install logs a warning.

It does **not** create the `sandstorm` user, create `/etc/tempest/env`, or chown
your sandstorm data directory. Do the latter two now (substitute your
`--prefix` and `--localstatedir` if you changed them; defaults are `/usr/local`
and `/usr/local/var/lib`):

```sh
sudo install -d -m 0755 /usr/local/var/lib/tmp
sudo install -d -m 0755 -o sandstorm -g sandstorm /usr/local/var/lib/sandstorm
sudo install -d -m 0700 -o sandstorm -g sandstorm /usr/local/var/lib/tmp/tempest
sudo chown -R sandstorm:sandstorm /usr/local/var/lib/sandstorm
sudo install -m 0640 -o root -g sandstorm /etc/tempest/env.example /etc/tempest/env
```

Creating `<localstatedir>/tmp` explicitly with mode 0755 matters if it already
exists with restrictive permissions: the server cannot start if any parent of
its temp directory denies the service user traversal. Re-running
`sudo env PATH="$PATH" HOME="$HOME" make install` repairs both directories and
the `/sys/fs/cgroup/tempest` delegation too.

App installs unpack the package under `<localstatedir>/tmp/tempest` and then
move the extracted tree into `<localstatedir>/sandstorm/apps/<pkgID>`. If those
two paths are on different filesystems (for example, `/usr/local/var/lib/tmp`
on a tmpfs mount), the cross-device rename fails and Tempest falls back to
copying the tree into the apps directory and deleting the unpacked copy. No
extra configuration is needed; keep enough free space under the apps directory
for the copy.

The launcher carries the file capabilities
`cap_sys_admin,cap_net_admin,cap_mknod+ep`; the `tempest` binary carries
`cap_net_bind_service+ep` so it can bind ports 80 and 443 without root. Run the
server as the unprivileged `sandstorm` user, never as root.

## Configure the essentials

Edit `/etc/tempest/env`. systemd's environment file format is one `KEY=VALUE`
per line: no `export`, and no shell variable expansion. At minimum set:

```sh
BASE_URL=https://tempest.example.com
```

The defaults listen on all interfaces on ports 80 and 443; set `BIND_ADDRESS`,
`HTTP_PORT`, or `HTTPS_PORT` if needed. See [Configure](configure.md) for every
setting and [TLS](tls.md) for ACME and reverse-proxy details.

Command-line tools such as `tempest cert` and `tempest-make-invite` read
`BASE_URL` from the process environment or the stored database setting, not
from `/etc/tempest/env`. Passing it inline with `env` is the simplest way to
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
sudo -u sandstorm env BASE_URL=https://tempest.example.com /usr/local/bin/tempest cert self-signed
```

For a trusted wildcard certificate using ACME DNS-01, follow [TLS](tls.md). You
can also supply `HTTPS_CERT_FILE` and `HTTPS_KEY_FILE` in `/etc/tempest/env`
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
`<localstatedir>/tmp/tempest`:

```sh
sudo env PATH="$PATH" HOME="$HOME" make uninstall ARGS=--purge
```
