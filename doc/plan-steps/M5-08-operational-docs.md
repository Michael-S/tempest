# M5-08 - Operational documentation

Milestone: M5 - Deployment and operations
Plan item: M5.8
Depends on: M5-01..M5-07
Blocks: v1.0.0 release
Size: 2-3 days
Status: implemented (2026-12-14, commit `e839904`)

## Context

`README.md` is a build guide (208 lines). `doc/` contains `roadmap.md` and
little else. Sandstorm ships an extensive `docs/` tree (install, administer,
develop, use). Plan section 3.8 marks developer docs as missing and section 5
M5.8 asks for operational docs.

## Goal

An operator who has never seen Tempest can install, configure TLS and DNS,
create users, back up, upgrade, and troubleshoot using only `doc/`. A developer
can package an app and debug a grain.

## Requirements

R1. `doc/` structure (MkDocs-compatible, since Sandstorm uses `mkdocs.yml`; add
   a minimal `mkdocs.yml`):

```
doc/index.md
doc/install.md            prerequisites, configure, make install, systemd, first admin
doc/configure.md          every setting, env vs DB, restart-required markers
doc/demo.md               demo mode: reset schedule/effects/keep list, banner, backup lock
doc/offline.md            offline mode: update checks, ACME local exception, mirror app index,
                          tempest install-package, DNS/wildcard still configured locally
doc/tls.md                ACME DNS-01, wildcard DNS, reverse proxy, self-signed
                          (`tempest cert self-signed` / `cert show`), the
                          `certs/<root>/` store, env-only provider credentials
doc/users.md              invites, roles, disabling, deleting, orgs
doc/sharing.md            links vs named grants, revocation semantics, visitors
doc/backup.md             server backup/restore (`tempest backup PATH` / `restore PATH`),
                           the .tar.zst layout (manifest, database snapshot, session key,
                           apps/, grains/, acme/, certs/, env), what is *not* in it (mnt/,
                           sockets, the control socket), the env-file rule,
                           stop-vs-live-copy, grain backup and restore, the automatic
                           pre-update grain backups (`<localstatedir>/sandstorm/backups`)
doc/upgrade.md            update channels, minFromVersion, rollback, migration notes
doc/migrate-from-sandstorm.md   the import tool, MongoDB 7 requirement, what maps and what does not
doc/troubleshoot.md       logs, debug log per grain, common failures
doc/hardening.md          sandbox model, what it does and does not protect against
doc/develop/packaging.md  spk, signing keys, manifest fields, API versions
doc/develop/debugging.md  grain debug log, X-Sandstorm headers, capnp tracing
doc/develop/api-compat.md compatibility matrix and known gaps
```

R2. Every command in the docs must be copy-pasteable and tested by a script
   (`scripts/doc-check.sh`) that greps for `tempest ...` invocations and checks
   the subcommands exist (`tempest --help`).
R3. `doc/migrate-from-sandstorm.md` is the most important page for v1.0.0: it
   must state exactly what the importer covers, referencing the parity table in
   `M7-05`, including the known gaps (sessions - everyone re-logs in, because a
   pre-migration cookie has no `sessions` row and is rejected since `M3-01`;
   activity, saved caps, possibly app ids).
R4. `README.md` shrinks to: what Tempest is, a 5-line quick start, and links into
   `doc/`.
R5. Troubleshooting must include the top five real failures discovered while
   building: `ui-*` DNS not resolving, wildcard cert missing, visitor role
   cannot install, `unshare` denied (namespaces), and MongoDB version mismatch
   during import.
R6. Hardening doc must be honest: namespaces, seccomp, no user namespace,
   cgroup limits since `M6-05a` (disk quotas since `M6-05b`), capnp connection
   limits since `M6-06` (16 MiB message, 64 MiB traversal/depth 64).
R7. `doc/sharing.md` must document guest identities (`M2-05`): a visitor who
   opens a link without logging in gets a temporary account named
   "Anonymous <id>", persistent in that browser for 30 days (the cookie is
   the identity, and clearing it discards the identity); a guest can open
   shared grains but cannot create sharing links; and, because `M2-05` R5
   (account conversion) was not implemented, logging in later does **not**
   merge the guest's grains into the new account. Guests count against the
   per-IP guest-account creation limit and appear in the admin users list
   (role visitor, no login credential), where they can be disabled or
   deleted.
R8. Document demo and offline operation (carried over from `M5-07` R7):
   - `doc/demo.md`: `DEMO_MODE`, `DEMO_RESET_INTERVAL`, `DEMO_BANNER_TEXT`,
     `DEMO_KEEP_ACCOUNTS` (ids/handles/emails), `DEMO_RESET_APPS`; what a
     reset deletes (grains, sessions, activity, invites, non-kept accounts)
     and keeps (admins present at startup, kept accounts, packages unless
     `DEMO_RESET_APPS`), email disabled, the banner/login notice, the startup
     warning, and that a backup (`<sandstormDir>/backup.lock`) suppresses the
     reset.
   - `doc/offline.md`: `OFFLINE_MODE`, update checks refused with "offline
     mode", ACME disabled unless `ACME_DIRECTORY_URL` is a local
     (`localhost`/`.local`/loopback/RFC 1918) directory, how to mirror an app
     index (`rsync` of index + `.spk`, `APP_INDEX_MIRROR_DIR` once `M6-01a`
     lands), `tempest install-package [--account ID] file.spk` (default
     global; also `--sandstorm-dir`/`--db`/`--packages-dir`/`--temp-dir`),
     URL installs being refused/hidden once `M6-01b` lands, and that DNS and
     the wildcard record still have to be configured locally.

## Steps

1. Write the pages (this step is mostly writing; no code).
2. `scripts/doc-check.sh` + wire into `make check`.
3. `mkdocs.yml`.
4. Trim `README.md`.

## Definition of done

- `scripts/doc-check.sh` passes.
- A fresh reader can follow `doc/install.md` on a clean Debian/Ubuntu VM to a
  working instance with a TLS cert and one admin user, without reading source.
- Every setting in `capnp/settings.capnp` appears in `doc/configure.md`
  (script-checkable: extract names from the schema and grep the doc).

## Pitfalls

- Docs drift immediately. The schema-derived settings check and the subcommand
  check are the two that catch the most rot; keep them in `make check`.
- Do not document features that are behind a deferred step (`M3-06`, `M6-*`)
  as available. Use an explicit "not yet implemented" list.
- The reverse-proxy section must specify that `TRUST_PROXY` (`M0-07`) is
  required and what breaks without it (cookies, redirects, origins).

## Implementation notes

Implemented 2026-12-14 (commit `e839904`; plan-doc sync in the following
commit). No database schema or setting default changed, so no legacy importer
mapping is needed.

What shipped:

- `mkdocs.yml` with `docs_dir: doc` and navigation for all operator and
  developer pages (plus the existing `roadmap.md` and `powerbox.md`).
- R1 pages: `doc/index.md`, `install.md`, `configure.md`, `demo.md`,
  `offline.md`, `tls.md`, `users.md`, `sharing.md`, `backup.md`, `upgrade.md`,
  `migrate-from-sandstorm.md`, `troubleshoot.md`, `hardening.md`, and
  `doc/develop/{packaging,debugging,api-compat}.md`.
- `scripts/doc-check.sh` (+ executable bit) and the `check` target now runs it
  before `./scripts/run-tests.sh`:
  1. checks every required page and `mkdocs.yml` exists;
  2. extracts every `name = "..."` in `capnp/settings.capnp`'s
     `adminSettings` and requires the name to appear in `doc/configure.md`
     (all 26 settings are present);
  3. verifies every `tempest <subcommand>` invocation found in fenced
     `sh`/`bash`/`shell`/`console` blocks and inline code spans (README plus
     `doc/` excluding `doc/plan-steps/`) against `tempest --help`, and checks
     `tempest cert` arguments are `self-signed`/`show`. It skips comments,
     `echo` lines, fences without a shell language tag (layout diagrams, DNS
     examples), and `journalctl -u tempest`/service-name occurrences.
  The script accepts `--tempest PATH` or `TEMPEST_BIN` and falls back to
  `_build/tempest` then an installed `tempest`; `make check` depends on `all`,
  so the binary exists there.
- `README.md` trimmed to what Tempest is, a five-line quick start, and links
  into `doc/` (295 lines down to 33).
- Documentation covers the post-M5 feature set: demo/offline mode, TLS store
  and ACME DNS-01, backup/restore archive layout and pre-update backups,
  upgrade/rollback and migrations, guests (no account conversion), named grants
  and link revocation semantics, organizations, the five top troubleshooting
  failures, honest hardening limits, and the import parity table in
  `migrate-from-sandstorm.md`.

Deviations and decisions:

1. **No clean-VM manual install run.** The DoD's "fresh reader follows
   `doc/install.md` on a clean Debian/Ubuntu VM" was not executed here (no VM
   or sudo/systemd PID 1 available). The steps were written from the actual
   install/CLI/service code, and `scripts/doc-check.sh` verifies the settings
   and command inventory mechanically; the service/start commands themselves
   were not smoke-tested on a fresh VM.
2. **Developer pages are a baseline, not the full M7-04 depth.** R1 lists
   `doc/develop/*`; the pages document packaging, debugging, and the
   compatibility matrix as they exist today. `M7-04` (still unimplemented)
   expands them (sandbox-specific developer guide, `CONTRIBUTING.md`, deeper
   packaging/API walkthroughs); its Context now states this.
3. **`doc/offline.md` documents app-index mirroring as planned, not available.**
   `APP_INDEX_MIRROR_DIR` and install-by-URL did not exist at this step; per
   the Pitfalls it was explicitly marked not yet implemented and
   `tempest install-package` documented as the working offline install path.
   `M6-01a` has since implemented the mirror and index backend and updated
   `doc/offline.md`; `M6-01b` has since implemented the Market UI and
   install-by-URL and updated `doc/index.md`, `doc/offline.md` and
   `doc/develop/api-compat.md` (offline refuses/hides URL installs, `.spk`
   upload and `tempest install-package` remain the offline paths).
4. **SMTP TLS caveat documented honestly.** The current `SMTPConfig` client
   dials plain SMTP and does not speak implicit TLS on port 465; `configure.md`
   and `troubleshoot.md` state that limitation rather than promising SMTPS.
5. **capnp tracing.** The pinned `capnproto.org/go/capnp/v3` has no
   `CAPNP_TRACE` switch; `debugging.md` documents the real
   `rpc.Options.Logger` hook and notes the grain container currently leaves it
   unset (can be set to `cmd.Log` when debugging).

Verification: `./scripts/doc-check.sh` passes (47 `tempest` commands, 16
required pages, 26/26 settings), `make build` passes, and
`./scripts/run-tests.sh -count=1` passes. `git diff --check` is clean.
