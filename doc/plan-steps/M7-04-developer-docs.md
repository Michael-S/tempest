# M7-04 - Developer documentation

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.4
Depends on: M1-10, M4-01, M4-04c
Blocks: nothing
Size: 2-3 weeks

## Context

`M5-08` wrote the operator docs and baseline `doc/develop/` pages
(`packaging.md`, `debugging.md`, `api-compat.md`). This step deepens the
developer documentation (plan 3.8): an app-packaging walkthrough, the full API
compatibility matrix, grain debugging details, the sandbox model, and
`CONTRIBUTING.md`.

## Goal

A developer can package a new app for Tempest, port an existing Sandstorm app,
and debug a grain without reading the server source.

## Requirements

R1. `doc/develop/packaging.md`:
   - `spk` layout (`sandstorm-manifest`, `sandstorm-pkgdef.capnp`,
     `sandstorm-files.list`, `sandstorm-keyring`)
   - signing: `spk keygen`, `spk sign`, key custody, app id derivation
   - manifest fields that matter (`appVersion`, `minUpgradableAppVersion`,
     `minApiVersion`/`maxApiVersion`, `actions`, `viewInfo.permissions/roles`,
     `metadata.icons`)
   - a complete worked example using `cmd/test-app` as the template
   - `make test-app` and where the artifact lands
R2. `doc/develop/api-compat.md`: the matrix from the plan's decision 1
   (test-app, EtherCalc, Davros, Wekan, ttrss) with per-app status and the
   specific APIs each needs; update it as `M4` lands. Include a "known gaps"
   table (powerbox `request`, `shareCap`, app market/API tokens; note
   `subscribe` is implemented since `M4-02b`).
R3. `doc/develop/debugging.md`:
   - the per-grain debug log (`M1-05`) and where it comes from
   - `X-Sandstorm-*` headers and how to read them (test-app `/whoami`)
   - capnp tracing: the pinned go-capnp has no `CAPNP_TRACE` environment
     switch; document the `rpc.Options.Logger` (`*slog.Logger`) hook
     (`M5-08`'s baseline page already does)
   - common app failures: missing `sandstorm-http-bridge`, hardcoded
     `127.0.0.1`, expecting MongoDB, writing outside `/var`
R4. `doc/develop/sandbox.md`: what the sandbox provides (from
   `c/sandbox-launcher.c`), what it does not (no user namespace, no procfs -
   only the host's `/proc/cpuinfo` is bind-mounted, no cgroup limits until
   `M6-05`), which authority it drops (`PR_CAP_AMBIENT_CLEAR_ALL`,
   `PR_SET_NO_NEW_PRIVS`, `capset()` before the seccomp filter, the empty
   environment the agent is exec'd with), and how to reproduce a sandbox failure
   locally (including `TEMPEST_PRIVILEGED_TESTS=1` from `M0-08`).
R5. Every code block must be tested by `scripts/doc-check.sh` where feasible
   (commands exist, files referenced exist).
R6. `CONTRIBUTING.md`: build, test, the step-file workflow (this directory), and
   the import-parity rule.

## Steps

1. `doc/develop/packaging.md` + a worked example built from `cmd/test-app`.
2. `doc/develop/api-compat.md` with the matrix header (date + commit).
3. `doc/develop/debugging.md`, `doc/develop/sandbox.md`.
4. `CONTRIBUTING.md` rewrite.
5. `scripts/doc-check.sh` extensions.

## Definition of done

- A developer who has never seen the code packages a trivial app and runs it,
  following only `packaging.md` (recorded as a doc test in `doc/develop/`).
- `api-compat.md` lists every row of the matrix with a status and a date.
- `doc-check.sh` passes.

## Pitfalls

- Do not document `spk` commands that do not exist; `pkg/exp/spk` is a library
  plus a test-app pack, not a full CLI (plan 3.3 marks `spk` CLI parity as
  partial). Either write the CLI in this step or document the library calls -
  do not invent flags.
- App ids come from the signing key, not the manifest; a developer who rotates
  keys loses update paths. Say so loudly.
- The compatibility matrix is a living document; put the date and the Tempest
  commit it was measured at in the header.
