# Tempest

Tempest is an experimental self-hosted web application platform and
replacement for [Sandstorm](https://sandstorm.io). It runs sandboxed apps
("grains") behind a web shell with accounts, sharing, organizations, TLS,
backup/restore, and signed in-place updates.

This is a fork of zenhack's Tempest.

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
  API compatibility.
- [Roadmap and implementation plan](doc/roadmap.md): `doc/plan-steps/` records
  known gaps and completed work.

## License

See `license.txt`.
