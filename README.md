# Tempest

Tempest is an experimental self-hosted web application platform and
replacement for [Sandstorm](https://sandstorm.org). It runs sandboxed apps
("grains") behind a web shell with accounts, sharing, organizations, TLS,
backup/restore, and signed in-place updates.

This is a fork of zenhack's Tempest. My main goal is reaching feature
parity with the original Sandstorm. Additional goals, in any order:

- ARM64 support
- A lighter weight front end, if possible
- Builtin profiling of hosted applications for performance tuning
- Support for additional init systems and operating systems besides
  systemd and Linux
- WASM build that might be able to run on WASIX/wasmer.io or
  WASI/wasmtime hosting.

## Quick start

```sh
./configure
make
sudo make install
sudo systemctl enable --now tempest
sudo -u sandstorm env BASE_URL=https://tempest.example.com /usr/local/bin/tempest cert self-signed
```

See [Install](doc/install.md) for prerequisites, the `sandstorm` user, DNS, and
creating the first administrator, and [Configure](doc/configure.md) for every
setting.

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
