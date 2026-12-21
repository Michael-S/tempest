# M7-04 - Developer documentation

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.4
Depends on: M1-10, M4-01, M4-04c
Blocks: nothing
Size: 2-3 weeks
Status: implemented (2026-12-16); see Implementation notes.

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

## Implementation notes

- **Status/summary.** Implemented. `doc/develop/packaging.md` was rewritten
  around the real Sandstorm `spk` tool (Tempest ships no `spk` CLI; it uses the
  `pkg/exp/spk` library for verification on the server side): layout and key
  custody, app id = 52-character base32 Ed25519 public key, manifest fields,
  the `cmd/test-app` template, `make test-app` outputs
  (`_build/test-app.spk`, `_build/test-app-v2.spk`) and a from-scratch
  walkthrough. New `doc/develop/sandbox.md` documents what
  `c/sandbox-launcher.c` provides (namespaces, mounts, loopback-only network,
  cleared ambient caps, `NoNewPrivs`, `capset` before seccomp, empty agent
  environment, rlimits, cgroup v2 limits, the `--assign-project` disk-quota
  helper, capnp message limits), what it does not (no user namespace, no
  procfs beyond host `/proc/cpuinfo`, no external network except the network
  capability, no persistence outside `/var`, no IO limits, no fallback), and
  how to reproduce a failure locally with `TEMPEST_PRIVILEGED_TESTS=1`.
  `doc/develop/debugging.md` gained the full `X-Sandstorm-*` header table from
  the reference bridge's `addCommonHeaders`, its proxy variables, the debug
  ring's exact bounds, and the common-failure list.
  `doc/develop/api-compat.md` is dated 2026-12-16 at commit `6d2775f`, keeps
  the five-app matrix, and has a known-gaps table; it was corrected to the
  current tree (cgroup limits `M6-05a`, disk quotas `M6-05b`, capnp limits
  `M6-06`, `subscribe` since `M4-02b`, market and API tokens implemented,
  inbound email `M6-04` absent). `CONTRIBUTING.md` (new) covers build/test,
  the step-file workflow (branch/commit/merge, Implementation notes, separate
  plan-doc commit when requested) and the legacy import-parity rule.
  `doc/index.md`, `mkdocs.yml` and `README.md` link the new pages.
- **Doc-check extensions.** `scripts/doc-check.sh` adds `sandbox.md` and
  `CONTRIBUTING.md` to the required pages; validates every `spk <subcommand>`
  against `spk --help` when `spk` is on `PATH` and a built-in list otherwise;
  validates `make <target>` against `Makefile` (allowlisting `bpf_asm`, built
  from the Linux kernel tree in `doc/install.md`); and checks every
  repository-relative path in inline code spans and shell blocks under
  `cmd/`, `doc/`, `internal/`, `pkg/`, `scripts/`, `c/`, `capnp/` or `.github/`.
  The new spk check flagged a fabricated `spk query` reference in
  `doc/powerbox.md`; it was reworded to the canonical encoding without naming a
  nonexistent command.
- **Doc test.** `internal/e2e/packaging_docs_test.go` adds
  `TestDocsPackagingWalkthrough`. It extracts the walkthrough's Go program and
  shell block from `doc/develop/packaging.md`, writes `hello/main.go` in a temp
  dir with `HOME` pointed at a scratch keyring, runs the block verbatim with
  real `spk` (`init`, `go build`, `pack`, `verify`), checks the printed app id
  equals the generated pkgdef `id`, installs the `.spk` through the shell API,
  reads the package row back (`appId`, `appVersion 0`) and opens a grain. It
  skips with remediation if `spk` or `go` is missing. Documented in
  `doc/develop/testing.md`; it runs in `scripts/run-e2e.sh` / `make check`.
- **Deviations.** (1) R1 names `spk sign`, which the Sandstorm `spk` tool does
  not have (its subcommands are `dev`, `getkey`, `init`, `keygen`, `listkeys`,
  `pack`, `publish`, `unpack`, `verify`, and `pack` signs); the page documents
  that signing happens in `spk pack` instead of inventing a command. (2) The
  doc test substitutes the existing in-process app double for the sandboxed
  binary (as all core e2e journeys do); packaging, signature verification,
  install, grain creation and HTTP routing are real. (3) `api-compat.md` is
  measured at the parent commit `6d2775f`; the four real-app smoke tests remain
  unrun here (no installed launcher or app packages). (4) The
  `TestConnectProxiesBytes` TempDir-cleanup failure seen in the full unit run
  was the documented intermittent flake (since fixed); it passed on three
  standalone reruns. (5) No database schema change: `legacy/import.go` and the
  `M7-05a`
  parity table are unchanged.
- **Verification.** `make build`, `./scripts/run-tests.sh -count=1` (only the
  since-fixed `TestConnectProxiesBytes` flake, passed standalone),
  `./scripts/run-e2e.sh -count=1` (102 s, includes the new 27 s doc test),
  `scripts/doc-check.sh` (48 tempest commands, 181 spk/make/path references),
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass. RED proved by
  temporary mutations: `spk verify` -> `spk verifyy` (doc-check), `c/filter.s`
  -> `c/filterx.s` (path check), `make test-app` -> `make test-appx` (make
  target check), and the walkthrough's `spk verify hello.spk` ->
  `spk verify nonexistent.spk` (`TestDocsPackagingWalkthrough` fails). Next
  free migration version is **20**; `M7-05b` followed and closed the plan.
