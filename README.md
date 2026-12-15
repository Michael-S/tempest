This repository contains an experimental replacement for [Sandstorm][1].
See the [blog post][2].

Tempest implements the Sandstorm sandbox, HTTP proxying, app and grain
management, sharing, users, admin settings, backup/restore, and in-place
updates. Some Sandstorm features and APIs are still incomplete; see
`BLOCKERS` and `doc/` for known gaps.

## Note

This is a fork of zenhack's Tempest.

# Building

To build tempest, you will need:

- Go 1.27.5 or later
- [tinygo](https://tinygo.org/) 0.45.0 or later (requires Go 1.26+); pass
  `--use-tinygo=false` to `./configure` to build the web UI with the standard
  Go toolchain instead
  - If the build complains about missing `wasm-opt`, you may also need
    to install the `binaryen` package.
- Standard C development tools (make, a C compiler, etc).
- The `bpf_asm` command, included in the linux kernel source tree.
- capnp (command line tool) version 1.0.1 or later.
- capnpc-go code generator plugin (matching the capnproto.org/go/capnp/v3
  version in go.mod; `go install capnproto.org/go/capnp/v3/capnpc-go@latest`)

`bpf_asm` is not packaged in all distributions; if your distro does
not have a package for it, you can install it from source. You will
additionally need `bison` and `flex` installed, and then you can
run:

```
curl https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.3.1.tar.xz > linux.tar.xz
tar -xvf linux.tar.xz
cd linux-*/tools/bpf
make bpf_asm
install -Dm755 -t /usr/local/bin/ bpf_asm
```

Then, run the configure script and then `make`. The configure script
accepts most of the same options as typical gnu packages.

The go-capnp schemas needed by the code generator are taken from the
`capnproto.org/go/capnp/v3` module in the build's module graph, so no
separate checkout is required. If you need to use a different checkout,
pass its path via `--with-go-capnp`.

Finally, it is possible to share grain & app storage with an existing
Sandstorm installation. If you want to do this, you will need to specify
the correct value for `--localstatedir`, and then see the next section
on importing data from Sandstorm:

```
./configure \
    --localstatedir=/opt/sandstorm/var
make
```

Then run `make install` to install tempest system wide. This installs the
server and helper binaries in a versioned directory under `${PREFIX}/lib/tempest/`
(with `${PREFIX}/bin/tempest` as a stable symlink), a systemd unit at
`${PREFIX}/lib/systemd/system/tempest.service`, and an example environment file
at `/etc/tempest/env.example`. Start the service with:

```
systemctl daemon-reload
systemctl enable --now tempest
```

If you do not want to share storage with Sandstorm, you can omit the
`--localstatedir` flag.

In addition to the files used by sandstorm, `tempest` will create a
couple extra things underneath that path, namely:

- an extra directory at `sandstorm/mnt`
- a sqlite3 database at `sandstorm/sandstorm.sqlite3`
- a temporary package-unpacking directory at `tmp/tempest`

# Testing

Run the test suite with `./scripts/run-tests.sh` (run `make test-app` first; a
few tests consume `_build/test-app.spk`).

Tests that need to start a real sandbox, such as
`internal/server/main/sandbox_privileged_test.go`, are skipped unless
`TEMPEST_PRIVILEGED_TESTS=1` is set. They also need `make install` to have
installed `tempest-sandbox-launcher` (which carries the
`cap_sys_admin,cap_net_admin,cap_mknod` file capabilities) and writable package
and grain directories:

```
sudo -u sandstorm -g sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox
```

Run them as the server's user. The launcher does not setuid, so a sandbox
started by a root server runs as root; the suite still checks that
capabilities, `NoNewPrivs`, seccomp, the environment, and the mount layout are
all dropped.

# Importing data from sandstorm

Tempest comes with a tool to import some data from a sandstorm
installation's database; after running `make`, there will be
an executable at `_build/sandstorm-import-tool`. On a typical sandstorm
server you can export the contents of the database via:

```
mkdir ../sandstormexport
./_build/sandstorm-import-tool --snapshot-dir ../sandstormexport export
```

If your sandstorm installation is in a non-standard path or mongoDB is
listening on a different host or port, you may have to supply additional
options; see `sandstorm-import-tool --help` to see the full list (for example
`--mongo-host ::1`).

The source server must already be on MongoDB 7, which current Sandstorm
requires (run `sandstorm migrate-mongo` first if it is still on 2.6). The
import tool cannot read a pre-migration MongoDB 2.6 data directory directly.

You can then import the snapshot into tempest via:

```
./_build/sandstorm-import-tool --snapshot-dir ../sandstormexport import
```

For some development, it can be useful to export & import from sandstorm
frequently. Therefore, we have a Makefile target for this:

```
sudo make export-import
```

...which will automate the above, using the default values to
sandstorm-import-tool's flags. It will also destroy the old database
and fix permissions on the new one.

# Running

After `make install`, start the systemd service as described above. The unit
runs tempest as the user and group chosen by the `--user` and `--group` flags
to `./configure` (by default both `sandstorm`). The `tempest` command can also
manage the service (`start`, `stop`, `restart`, `status`, `logs`).

To run the server in the foreground instead, run the installed binary (by
default `/usr/local/bin/tempest`) as that user:

```
sudo -u sandstorm -g sandstorm /usr/local/bin/tempest
```

Note that for environment variables to be picked up by tempest when run
with sudo, you will have to pass the `--preserve-env`/`-E` flag:

```
sudo --preserve-env -u sandstorm -g sandstorm /usr/local/bin/tempest
```

Tempest can be configured via environment variables or from the admin settings
page (stored in the database; environment variables take precedence). Under
systemd, variables can be placed in `/etc/tempest/env` (see the installed
`env.example`; systemd uses `KEY=VALUE` lines, not `export`). See
`./capnp/settings.capnp` for full documentation of every setting and
`./env.sh.example` for a shell-compatible example.

For development purposes, the Makefile includes a `dev` target that will
rebuild, reinstall, and then run the installed tempest in the foreground;
simply run:

```
sudo --preserve-env make dev
```

## IPv6-only deployments

Set `BIND_ADDRESS` to the address to listen on, for example
`BIND_ADDRESS='::'` or `BIND_ADDRESS='[::]'`. An empty value (the default)
listens on all interfaces. A comma-separated list binds several addresses, one
listener each (`BIND_ADDRESS='127.0.0.1,::1'`). A lone IPv6 wildcard `::` is
bound dual-stack, so IPv4 clients reach it too; listing `0.0.0.0,::` instead
keeps one socket per family.

`BASE_URL` should be a DNS name with a wildcard `AAAA` record, because grain
UIs are served from `ui-<id>.<BASE_URL host>`. An IPv6 literal is accepted for
testing the root routes (Tempest logs a warning), but per-grain subdomains
cannot work with one.

Tempest's sandbox assigns both `127.0.0.1` and `::1` to its loopback interface.
Existing Sandstorm app bundles still require an IPv4 loopback because
`sandstorm-http-bridge` hardcodes `127.0.0.1`, so "IPv6-only" here means no
external IPv4 connectivity, not a kernel built without IPv4 support. The DNS
resolver, SMTP server and any ACME/DNS providers must also be reachable over
IPv6.

# Creating users

Out of the box, it is possible to log in via email (if the `SMTP_*`
environment variables are set), via Google/GitHub OAuth (if the
corresponding client credentials are configured), and via "developer
accounts," which are useful for testing. However, by default none of
these accounts will have any rights on the server. To create a user with
the authority to do interesting things, you can either:

- Import data from Sandstorm, per above. Users will have the same
  permissions they had in Sandstorm.
- Create an invite with `./_build/tempest-make-invite` and follow the
  printed signup URL.
- Use the `tempest-make-user` command directly.

For direct account creation with `tempest-make-user`, run:

```
# for email users:
./_build/tempest-make-user --type email --id alice@example.com --role user
# for dev accounts:
./_build/tempest-make-user --type dev --id 'Alice Dev Admin' --role admin
```

Where `role` can be any of `visitor`, `user`, or `admin`, with the same
meanings as in Sandstorm:

- `visitor`s have the ability to list and interact with grains that have
  been shared with them, but otherwise have no authority on the server.
- `user`s can additionally install apps and create grains.
- `admin`s have full access to the server.

# Using

Visit the web interface (as defined by `BASE_URL`), and log in via email,
a configured OAuth provider, or a developer account.

Once you have logged in, the Grains link will display grains the user
has access to. Click the links to open the grains.

This will display the grain's UI within an iframe. Some Sandstorm-specific
APIs remain unimplemented; see `BLOCKERS` and `doc/plan-steps/` for current
gaps.

If your account has at least the `user` role, the Apps link will
allow you upload spk files to install apps, or create grains from
apps which are already installed.

[1]: https://sandstorm.io
[2]: https://web.archive.org/web/20230728221332/https://zenhack.net/2023/01/06/introducing-tempest.html
