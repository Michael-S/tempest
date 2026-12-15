# Tempest

Tempest is a self-hosted web application platform and an experimental
replacement for [Sandstorm](https://sandstorm.io). It runs sandboxed apps
("grains") behind a web shell, with accounts, sharing, organizations, TLS,
backup/restore, and in-place updates.

This directory is the operator and developer documentation. Start with
[Install](install.md), then [Configure](configure.md).

## Operator guide

| Page | What it covers |
|---|---|
| [Install](install.md) | prerequisites, build, `make install`, systemd, DNS, first admin |
| [Configure](configure.md) | every setting, environment vs database, restart markers |
| [TLS](tls.md) | ACME DNS-01, wildcard DNS, reverse proxy, self-signed certificates |
| [Users](users.md) | invites, login providers, roles, disabling/deleting, organizations |
| [Sharing](sharing.md) | share links, named grants, revocation, guest identities |
| [Backup](backup.md) | server backup/restore, archive layout, grain backup/restore |
| [Upgrade](upgrade.md) | release channels, update checks, atomic updates, rollback |
| [Migrate from Sandstorm](migrate-from-sandstorm.md) | the import tool, MongoDB 7, what maps and what does not |
| [Demo](demo.md) | periodic-reset demo instances |
| [Offline](offline.md) | air-gapped operation and local package installs |
| [Troubleshoot](troubleshoot.md) | logs, per-grain debug log, common failures |
| [Hardening](hardening.md) | what the sandbox protects against, and what it does not |

## Developer guide

| Page | What it covers |
|---|---|
| [Packaging apps](develop/packaging.md) | `spk`, signing keys, manifest fields, API versions |
| [Debugging grains](develop/debugging.md) | grain debug log, `X-Sandstorm-*` headers, capnp logging |
| [API compatibility](develop/api-compat.md) | compatibility matrix and known gaps |

## Not yet implemented

Do not expect these in this release; they are tracked in
`doc/plan-steps/`:

- LDAP/SAML login (`M3-06` is deferred; email, Google, and GitHub OAuth are
  implemented).
- The app market UI and install-by-URL (`M6-01b`). The signed app-index backend
  (`APP_INDEX_URL`, `APP_INDEX_PUBLIC_KEY`, `APP_INDEX_MIRROR_DIR`, and
  `/account/apps/index`) is implemented; local `.spk` upload and
  `tempest install-package` work.
- Web publishing (`M6-02`), API tokens (`M6-03`), and inbound email (`M6-04`).
- cgroup resource limits and disk quotas (`M6-05`), and the further sandbox
  hardening in `M6-06`.
- Payments, hosted app market services, Oasis/Blackrock orchestration, and
  account conversion for guest identities.
