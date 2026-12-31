# Tempest

Tempest is an experimental self-hosted web application platform and
replacement for [Sandstorm](https://sandstorm.org). It runs sandboxed apps
("grains") behind a web shell with accounts, sharing, organizations, TLS,
backup/restore, and signed in-place updates. Tempest builds and runs on
x86_64 and arm64/aarch64 Linux hosts.

This is a fork of zenhack's Tempest. My main goal is reaching feature
parity with the original Sandstorm. Additional goals, in any order:

- A lighter weight front end, if possible
- Support for additional init systems and operating systems besides
  systemd and Linux

## Quick start

```sh
./configure
make
sudo env PATH="$PATH" HOME="$HOME" make install
sudo systemctl daemon-reload
sudo -u sandstorm env BASE_URL=https://tempest.example.com /opt/tempest/bin/tempest cert self-signed
sudo systemctl enable --now tempest
```

See [Install](doc/install.md) for prerequisites, the `sandstorm` user and data
directories, DNS, and creating the first administrator. Release bundles can be
built with `make bundle` and installed with `tempest install --bundle PATH`
(and removed with `tempest uninstall`); see [Install](doc/install.md) and
[Configure](doc/configure.md) for every setting, including the update channel
(`UPDATE_CHANNEL`, `UPDATE_MANIFEST_URL`).

## Documentation

- [Operator guide](doc/index.md): install, configure, TLS, users, sharing,
  backup, upgrade, migrating from Sandstorm, demo/offline mode, troubleshooting,
  hardening.
- [Developer guide](doc/develop/packaging.md): packaging apps, debugging grains,
  the sandbox model, API compatibility, testing, continuous integration,
  internationalization, accessibility.
- [Contributing](CONTRIBUTING.md): build, test, the step-file workflow, the
  legacy import-parity rule, and the release checklist.
- [Security policy](SECURITY.md): how to report a vulnerability privately and
  what is in scope.
- [Roadmap and implementation plan](doc/roadmap.md): `doc/plan-steps/` records
  known gaps and completed work.

## License

See `license.txt`.