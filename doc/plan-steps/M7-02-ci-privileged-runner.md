# M7-02 - CI with a privileged runner

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.2
Depends on: M7-01a, M7-01b, M0-08
Blocks: nothing
Size: 1-2 weeks
Status: implemented (2026-12-15); see Implementation notes.

## Context

Sandbox tests need namespaces, mounts, and cgroups: they cannot run in a normal
container without `--privileged` and a matching kernel. There is no CI
configuration in the repo (`.github/` exists in `sandstorm_code`, not here).

The sandbox suite itself now exists (`internal/server/main/sandbox_privileged_test.go`,
`M0-08`). Beyond namespaces it needs the installed layout: the launcher must be
in `Libexecdir` with its `cap_sys_admin,cap_net_admin,cap_mknod` file
capabilities (what `make install` sets), `sandstorm/mnt` must exist, and the
tests install packages and create grains in the real `config.PackagesDir` /
`config.GrainsDir`. When any of that is missing they skip with a message rather
than fail, so CI must assert that they actually ran.

## Goal

CI runs the unit suite on every push and the privileged + e2e suites on a
runner that can actually execute the sandbox, with results visible on PRs.

## Requirements

R1. `.github/workflows/ci.yml`:
   - job `unit`: ubuntu-latest, install Go/capnp/tinygo/bpf_asm, `make build`,
     `make test-app`, `./scripts/run-tests.sh -race`
   - job `privileged`: self-hosted runner label `tempest-privileged` (a VM, not
     a container); `make install` (puts the launcher in place with its file
     capabilities and creates `sandstorm/mnt`), then run the suite as the
     server user: `sudo -u sandstorm env TEMPEST_PRIVILEGED_TESTS=1
     ./scripts/run-tests.sh`, and `./scripts/run-e2e.sh`. The job fails if a
     `TestSandbox*` test skips.
   - job `lint`: `gofmt -l`, `go vet ./...`, `shellcheck scripts/*.sh`,
     `./scripts/check-fixmes.sh` (the bare-FIXME allowlist gate added by
     `M6-06`; `make check` also runs it)
R2. Cache: Go modules and the built toolchain (`~/.local/go`, `~/.local/bin`).
   `bpf_asm` must be built from the kernel source once and cached - it is slow.
R3. The privileged runner must be documented (`doc/develop/ci.md`): kernel
   requirements (cgroup v2, unprivileged userns not needed, `bpf_asm`), and how
   to set it up as a GitHub self-hosted runner in a VM with a snapshot for
   rollback.
R4. Tests must be hermetic: no network except a local fake SMTP and the test
   index server; `OFFLINE_MODE`-style guards for anything that would fetch.
R5. Failures must upload artifacts: server logs, `journalctl` excerpts, the
   test app's debug log, and the SQLite DB (scrubbed of the session key).
R6. Nightly job: real-app tests (`TEMPEST_APPS_DIR` from a cached artifact) and
   a full privileged run. Not on every PR (slow, licensed artifacts).

## Design

```yaml
privileged:
  runs-on: [self-hosted, linux, tempest-privileged]
  steps:
    - uses: actions/checkout@v4
    - run: make build && make test-app
    - run: sudo make install   # launcher + file capabilities, sandstorm/mnt
    - run: sudo -u sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -race -v
    - run: ./scripts/run-e2e.sh
```

## Steps

1. Workflows + caching.
2. `doc/develop/ci.md`.
3. Artifact upload on failure.
4. Nightly schedule.

## Definition of done

- A PR runs `unit` + `lint` in under 10 minutes.
- The privileged job passes on the VM runner and fails when
  `TEMPEST_PRIVILEGED_TESTS` is unset (i.e. it is actually running the tests,
  not skipping), and it fails if any `TestSandbox*` test reports SKIP.
- A deliberately broken sandbox (e.g. remove `PR_SET_NO_NEW_PRIVS`) turns the
  job red.

## Pitfalls

- GitHub-hosted runners cannot run the sandbox; do not try to fake it with
  `--privileged` docker-in-docker - the kernel is shared and cgroup delegation
  is not available.
- `bpf_asm` from the kernel tree is not packaged on Ubuntu; building it takes
  minutes. Cache the binary keyed by kernel version, not by commit.
- Self-hosted runners accumulate state (leftover grains, cgroups). The job must
  start with a cleanup step (`rm -rf /var/lib/sandstorm`, `systemd-run --scope`
  cleanup) or tests will flake.
- The sandbox suite (`M0-08`) is skipped, not failed, when the launcher is not
  installed with its file capabilities or `sandstorm/mnt` is missing, and it
  writes into the real package and grain directories. Run `make install` before
  it and fail the job on skips, or the sandbox coverage quietly disappears.
- A grain killed mid-run can leave a mount behind; a cleanup step that
  `umount`s `sandstorm/mnt` (or reboots the VM snapshot) avoids the next run
  failing at `mount(...)`.
- Do not upload the session key with artifacts.

## Implementation notes

- **Workflows.** `.github/workflows/ci.yml` has jobs `unit` (ubuntu-latest),
  `lint` (ubuntu-latest) and `privileged` (`[self-hosted, linux,
  tempest-privileged]`); `.github/workflows/nightly.yml` has `real-apps`
  (nightly schedule at 03:17 UTC plus manual dispatch). `.github/actionlint.yaml`
  declares the custom `tempest-privileged` label so actionlint 1.7.7 accepts
  the self-hosted selector. All three jobs upload failure artifacts with
  `actions/upload-artifact@v4` (14-day retention).
- **Toolchain script (R1/R2).** `scripts/ci-install-tools.sh` installs into
  `$TEMPEST_CI_PREFIX` (default `~/.local`; `/usr/local` when provisioning the
  VM): Go 1.27.5, `capnpc-go` matching `go.mod`, TinyGo 0.45.0 with the
  wrapper/lib layout `internal/make`'s `findWasmExecJs` expects, `spk` and
  `sandstorm-http-bridge` (both real files in `<prefix>/bin`, because `spk`
  looks for the bridge beside its own path) plus the Sandstorm package schemas
  unpacked from bundle build 308 (`dl.sandstorm.io/sandstorm-308.tar.xz`), and
  `bpf_asm` built from the Linux 6.3.1 `tools/bpf` source tree into
  `<prefix>/ci-bpf/bpf_asm`. `--minimal` skips TinyGo and spk for the lint job,
  which builds the wasm shell with `./configure --use-tinygo=false`.
  The unit and lint jobs cache `~/.local/go`, `~/.local/bin`,
  `~/.local/tinygo`, `~/.local/lib/tinygo`, `~/.local/share/tempest-ci`,
  `~/go/pkg/mod` and `~/.cache/go-build` under a key hashed from the script and
  `go.mod`; `bpf_asm` has its own `actions/cache` entry keyed by the runner's
  `uname -r`, per R2, so it is rebuilt only when the kernel changes.
- **Design choices (clarify call timed out; recommended options taken):**
  (1) the hosted `unit` job gets `spk` and the schemas from a pinned Sandstorm
  bundle partial extraction (build 308), cached, instead of building Sandstorm's
  C++ tool or requiring a preinstalled Sandstorm; (2) the nightly real-app
  packages live in a runner-local `/var/lib/tempest-ci/apps` directory managed
  by `actions/cache` (key `tempest-apps-v1`), seeded once by hand as documented
  in `doc/develop/ci.md`, and the job fails visibly if they are missing;
  (3) the privileged job runs the documented install steps and chowns the state
  directories to `sandstorm` rather than changing `make install` (whose
  no-chown behaviour is documented in `doc/install.md`).
- **Fail on skips (DoD).** `scripts/run-privileged-tests.sh` exits 2 before
  running anything when `TEMPEST_PRIVILEGED_TESTS` is not 1, runs
  `./scripts/run-tests.sh -count=1 -v "$@"` through `tee` to `$CI_TEST_LOG`
  (default `${TMPDIR:-/tmp}/tempest-ci-test-output.log`), and then calls
  `scripts/check-test-skips.sh`. That script fails on any `--- SKIP` of
  `TestSandbox*`, `TestCgroup*`, `TestMemoryLimit*`, `TestPidLimit*` or
  `TestWhoAmIShowsBridgeHeaders`; on any skip whose `t.Logf` reason names a
  missing prerequisite (`TEMPEST_PRIVILEGED_TESTS`, `sandbox launcher`,
  `cap_sys_admin`, `sandbox mount point`, `cannot use state directory`,
  `cgroup v2 is not available`); and when no `TestSandbox*` test passed at all.
  `TestProjectQuotaAssigned` may still skip for a filesystem without project
  quotas (the runner is not required to use `prjquota`/`pquota`).
- **Privileged job layout.** The job cleans previous state (`umount -l` on
  `sandstorm/mnt`, removes `/usr/local/var/lib/sandstorm` and
  `/usr/local/var/lib/tmp/tempest`, rmdirs empty `/sys/fs/cgroup/tempest/*`),
  runs `make build && make test-app`, `sudo env "PATH=$PATH" make install`
  (`PATH` is explicit because sudo's `secure_path` lacks `/usr/local/go/bin`
  while `make install` runs `go run ./internal/make`), creates the state
  directories plus `/sys/fs/cgroup/tempest` owned by `sandstorm`, enables
  `+cpu +memory +pids` in the root and `tempest` `cgroup.subtree_control`
  files, `chmod -R a+rX` on the checkout, and runs the strict suite and
  `./scripts/run-e2e.sh` as `sudo -u sandstorm env PATH="$PATH"
  TEMPEST_PRIVILEGED_TESTS=1 ...` with `GOCACHE`/`GOMODCACHE`/`GOPATH` under
  `/var/cache/tempest-ci` so the Go caches persist across runs.
- **Deviations.** (1) `go vet ./...` cannot run on a host GOOS: `cmd/webui`
  imports `internal/browser`, which is `GOOS=js` only. `scripts/ci-lint.sh`
  vets the host-buildable packages explicitly and runs
  `GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/` separately.
  (2) `gofmt -l .` over the full tree initially flagged generated
  `internal/config/config.go`; `internal/make`'s `buildConfig` now pipes the
  generated Go source through `go/format` so the tree is gofmt-clean.
  (3) R1 showed the privileged job invoking `./scripts/run-tests.sh` directly;
  it goes through `scripts/run-privileged-tests.sh` so a skip cannot pass.
  (4) The two pre-existing shellcheck warnings in `scripts/run-tests.sh`
  (missing shebang, unquoted `$@`, `cd`) and `scripts/run-e2e.sh` (`cd`), and
  two pre-existing `go vet` findings (unkeyed `types.Credential` literal in
  `internal/server/database/query_test.go`; the unreleased context cancel on
  `pkgCommand.Start`'s error paths in `internal/server/container/container.go`,
  fixed with a named `err` and a deferred `cancel`) were fixed so the lint job
  can be green.
- **Hermetic tests (R4).** No code change was needed: the unit/e2e suites use
  local `httptest` servers, a loopback fake SMTP server, and the test index
  server; the one real-download test (`TestUnpackMarketPackages`) is gated on
  `NETWORK_TEST_OK=1`, and the unit job sets `NETWORK_TEST_OK: "0"`. Documented
  in `doc/develop/ci.md`.
- **Failure artifacts (R5).** `scripts/collect-ci-artifacts.sh OUTDIR` writes
  `journalctl.log`, copies `$CI_TEST_LOG` and `$CI_E2E_LOG` (the grain debug
  log is an in-memory ring, so app output appears in these logs), collects any
  `*.log` under `<localstatedir>/sandstorm/grains`, and makes a consistent
  SQLite copy with Python's `sqlite3` backup API. It scrubs the copy with
  `PRAGMA secure_delete=ON`, replaces settings whose names match the
  `settings.IsSecret` suffix rule (`_SECRET`/`_PASSWORD`/`_KEY`, except
  `_PUBLIC_KEY`) with `[REDACTED]`, deletes `sessions` rows, and `VACUUM`s so
  replaced bytes do not remain in free pages. The session-key file is never
  read; a `README.txt` records what was collected or skipped. When run through
  sudo the output is chowned to `SUDO_UID`/`SUDO_GID` for upload. The unit job
  uploads its test log; privileged and nightly also collect the server DB and
  journal.
- **Nightly (R6).** `nightly.yml` runs the strict privileged suite and
  `scripts/run-e2e.sh -apps` with `TEMPEST_APPS_DIR=/var/lib/tempest-ci/apps`
  from the cached app directory; `doc/develop/ci.md` documents seeding that
  directory from the Sandstorm App Market and refreshing the cache key.
- **Docs.** `doc/develop/ci.md` covers the jobs, hermeticity, artifacts, VM
  kernel requirements (cgroup v2, unprivileged user namespaces not needed,
  `bpf_asm` as a build tool), provisioning with `scripts/ci-install-tools.sh`,
  registering the self-hosted runner, and snapshot/rollback. It is a required
  page in `scripts/doc-check.sh` and is linked from `mkdocs.yml`,
  `doc/index.md`, `doc/develop/testing.md` and `README.md`.
- **Tests.** `internal/make/ci_scripts_test.go` adds
  `TestCheckTestSkipsGate` (five log cases: allowed quota skip, skipped sandbox
  test with env unset, privileged test skipped for an unwritable state dir,
  cgroup skip, and no TestSandbox pass), `TestRunPrivilegedTestsRequiresEnv`
  (wrapper refuses with the env unset) and
  `TestCollectCIArtifactsScrubsSessionKey` (session-key file absent, log copied,
  secret redacted, public key kept, sessions gone, secret/session bytes absent
  from the file). RED was proven by three mutations: making
  `check-test-skips.sh` never flag a skip failed `TestCheckTestSkipsGate`;
  disabling redaction in the collector failed
  `TestCollectCIArtifactsScrubsSessionKey`; turning the wrapper's env refusal
  into `exit 0` failed `TestRunPrivilegedTestsRequiresEnv`.
- **Verification.** `scripts/ci-install-tools.sh` was run in a fresh scratch
  prefix (`--minimal`, then full): it installed Go, capnpc-go, TinyGo, spk
  (bundle 308) and schemas, and `make build && make test-app` passed using
  only that toolchain. `bpf_asm`'s build was exercised through extracting
  `tools/bpf` and compiling `bpf_asm.o`; this unprivileged host has no
  `bison`/`flex`, so the link step was not run here (CI installs them).
  `shellcheck 0.10.0`, `actionlint 1.7.7`, `make build`,
  `./scripts/run-tests.sh -count=1`, `./scripts/run-e2e.sh` (80 s),
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass. The wrapper's unset-env failure and the skip gate were also run
  locally against the real test output. **Manual DoD not run:** no GitHub
  Actions run to time the PR gate under 10 minutes, and no self-hosted VM to
  run the privileged job, observe it fail on unset `TEMPEST_PRIVILEGED_TESTS`
  or a skipped `TestSandbox*`, or watch a deliberately broken sandbox turn it
  red (the skip gate and env refusal are covered by the tests above; the
  broken-sandbox assertion remains `TestSandboxDropsPrivileges`). No database
  schema change, so no importer mapping and no `M7-05a` parity row.
