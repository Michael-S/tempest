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
| [Sharing](sharing.md) | share links, named grants, API tokens, revocation, guest identities |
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
| [Packaging apps](develop/packaging.md) | `spk`, signing keys, manifest fields, API versions, worked example |
| [Debugging grains](develop/debugging.md) | grain debug log, `X-Sandstorm-*` headers, capnp logging, common failures |
| [Sandbox model](develop/sandbox.md) | namespaces, filesystem, authority dropped, resource limits, reproducing failures |
| [API compatibility](develop/api-compat.md) | compatibility matrix and known gaps |
| [Testing](develop/testing.md) | unit tests, the privileged sandbox suite, and the M7-01a end-to-end harness |
| [Continuous integration](develop/ci.md) | planned CI jobs, privileged runner VM, failure artifacts, nightly real-app tests (hosted CI postponed) |
| [Internationalization](develop/i18n.md) | translation catalog, key conventions, extraction gate, adding a locale |
| [Accessibility](develop/accessibility.md) | keyboard and screen-reader support, contrast gate, responsive layout, manual audit checklist |

## Not yet implemented

Do not expect these in this release; they are tracked in
`doc/plan-steps/`:

- SAML login (`M17-03` is planned; LDAP login is implemented, and email,
  Google, GitHub OAuth and generic OpenID Connect are implemented).
- Inbound email (`M6-04`). Web publishing (`M6-02`) is implemented: apps write
  static files to `/var/www` in their sandbox, the owner publishes the grain
  from the shell's **Published sites** page (`#/published`), and
  `<publicId>.<BASE_URL host>` serves them without a session. API tokens
  (`M6-03a`/`M6-03b`) are implemented: create one on the shell's **API tokens**
  page and use it as `<token>.<BASE_URL host>` or
  `Authorization: Bearer <token>` (see [Sharing](sharing.md#api-tokens)).
- Resource limits are implemented: cgroup v2 memory, CPU and PID limits with
  per-grain overrides at `/admin/grains` (`M6-05a`), per-grain disk quotas with
  a project-quota helper and a size-check fallback (`M6-05b`), and Cap'n Proto
  message limits (`M6-06`). See [Hardening](hardening.md).
- Payments, hosting an app market service, Oasis/Blackrock orchestration, and
  account conversion for guest identities. Consuming the hosted Sandstorm App
  Market index is supported as an explicit opt-in (`APP_INDEX_FORMAT=sandstorm-market`).
  See
  [API compatibility](develop/api-compat.md#known-gaps-and-unimplemented-surface)
  for app-facing gaps.
