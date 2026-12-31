# Continuous integration

> **Postponed.** The GitHub Actions workflows described on this page were
> removed from the repository and hosted CI is postponed for now. The checks
> themselves remain available locally: run `make check` for the required gate,
> `./scripts/ci-lint.sh` for the lint suite, and the privileged/e2e scripts
> directly on a suitable host. This page records the planned workflow design
> for when CI is restored.

The planned setup uses two GitHub Actions workflows (currently removed):

| Workflow | Jobs | Planned trigger |
|---|---|---|
| `ci.yml` | `unit`, `lint` | every push to `main`, every pull request, manual dispatch |
| `ci.yml` | `privileged` | push to `main` and manual dispatch only — **not** on pull requests |
| `nightly.yml` | `real-apps` | nightly schedule (03:17 UTC) and manual dispatch |

Results appear on pull requests as ordinary check runs. `unit` and `lint` run
on GitHub-hosted `ubuntu-latest` runners; `privileged` and `real-apps` run on
a self-hosted VM runner labelled `tempest-privileged`.

The `privileged` job is guarded by
`if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'`,
so untrusted pull-request code never executes with `sudo` on the self-hosted
runner. Because the job is skipped (not failed) on pull requests, branch
protection must require only `unit` and `lint` on pull requests: do not make
`privileged` a required status check. Contributors who need sandbox proof run
`make check` and the privileged commands locally; a maintainer can dispatch
the workflow on a branch when a PR needs the self-hosted suite. The nightly
workflow deliberately has no `pull_request` trigger.

## Jobs

### `unit`

Installs the build toolchain with `scripts/ci-install-tools.sh` (Go 1.27.5,
`capnpc-go` matching `go.mod`, the Sandstorm bridge/schema bundle, and
`bpf_asm` built from the Linux 6.3.1 source tree), then runs:

```sh
make build
make test-app
./scripts/check-arm64-build.sh
./scripts/run-tests.sh -race -coverprofile=_build/coverage.out -covermode=atomic
./scripts/coverage.sh --check-file _build/coverage.out
./scripts/run-js-tests.sh
```

The unit step wraps the test command in `set -o pipefail` before `tee` so a
failing `go test` cannot be masked by the log tee. The coverage gate compares
the profile total with `scripts/coverage-baseline.txt` and fails when it drops
more than 1.0 percentage point; the profile is uploaded as the `coverage`
artifact (on success and failure, 14-day retention). `run-js-tests.sh` runs the
JavaScript shell's `node --test` suite with the Node preinstalled on
`ubuntu-latest` (no npm install or bundler), and exits 1 under CI when `node`
is missing, so the suite cannot silently skip. The Go unit suite also runs the
JS hardcoded-string gate (`TestJSNoHardcodedStrings`).

The toolchain is cached: Go modules and the user-local toolchain
(`~/.local/go`, `~/.local/bin`,
`~/.local/share/tempest-ci`) under a key hashed from
`scripts/ci-install-tools.sh` and `go.mod`. `bpf_asm` is cached in its own
entry keyed by the runner's kernel release (`uname -r`), not by commit, because
it is the slow part and only changes when the kernel changes. The Sandstorm
schema include directory and `sandstorm-http-bridge` come from Sandstorm bundle
build 308 (`https://dl.sandstorm.io/sandstorm-308.tar.xz`): the bundle's
`sandstorm` binary is installed as `spk` for compatibility, `bin/sandstorm-http-bridge`
is installed beside it, and `usr/include` holds the package schemas;
`SANDSTORM_INCLUDE` points at the unpacked schemas. Tempest's own `spk` built by
`make build` is what `make test-app` and the packaging docs test run.

### `lint`

Installs only the minimal toolchain (Go, `capnpc-go`, `bpf_asm`,
`golangci-lint` 2.16.0, `actionlint` 1.7.12 and `govulncheck` 1.11.0),
generates the schema code with `./configure` and
`make build`, then runs `scripts/ci-lint.sh`:

- `gofmt -l` on tracked Go files (generated files are gitignored and not
  formatted);
- `go vet` on the host-buildable packages;
- `golangci-lint run` over the same package group, configured by
  `.golangci.yml`. Enabled linters are `staticcheck`, `govet`, `gosec`,
  `misspell`, `revive`, `bodyclose`, `unconvert`, `errcheck`, `errorlint`,
  `unused` and `ineffassign`; generated files (`capnp/*.capnp.go`,
  `internal/config/config.go`) and `testdata/` are excluded. `errcheck` runs
  with `check-blank: false`, so an explicit `_ = f()` is the marker for a
  deliberately ignored result (best-effort cleanup, deferred `Close`); calls
  whose error is dropped without even that marker fail the gate. Only two
  function patterns are excluded, each with its reason inline in
  `.golangci.yml`: `database.Tx.Rollback`/`*sql.Tx.Rollback` (the commit is
  always checked; a rollback failure cannot change the caller's error) and
  `fmt.Fprint`/`Fprintf`/`Fprintln` (terminal/stdout output). Nothing that
  feeds an HTTP response body (`Write`, `Encode`, `Execute`, `WriteCookie`) or
  file/row cleanup (`Close`, `Remove`, `RemoveAll`) is excluded; those sites
  either handle and log the error or write an explicit `_ =` / wrapped
  `defer func() { _ = ... }()`.
  The gosec rules that are noisy for this codebase are disabled in
  `.golangci.yml` with their reasons inline (`G104` unchecked errors, covered
  by `errcheck`; `G115` bounded integer conversions; `G304`/`G703` data-driven
  paths; `G301`/`G302`/`G306` deliberate 0755/0644 modes; `G204`/`G702`
  configured subprocesses; `G201`/`G202` SQL built from constant column lists;
  and the taint-analysis rules `G703`-`G710`). Scattered false positives carry
  `//nolint:gosec // reason` at the line. Revive runs its correctness rules
  (`blank-imports`, `error-naming`, `indent-error-flow`,
  `redefines-builtin-id`, `receiver-naming`, `time-naming`, ...) and skips the
  style rules this codebase does not enforce (`exported`, `unused-parameter`,
  `package-comments`, `var-naming`);
- `shellcheck scripts/*.sh`;
- `actionlint` at the repository root (reads `.github/actionlint.yaml` for
  the `tempest-privileged` label);
- the `intl` gates: `go generate ./internal/browser/intl/...` must leave
  `internal/browser/intl/locales/en.json` unchanged, and
  `go run ./internal/browser/intl/cmd/intlgen -root . -check` fails on a
  missing, unused or unnormalized key across the JS shell scan, the server Go
  scan and the server templates;
- `scripts/check-fixmes.sh`;
- `scripts/check-workflows.sh` (workflow supply-chain gate, see below);
- `govulncheck` over the host package group. It queries the
  vulnerability database (`vuln.go.dev`) by default, so it needs network
  access; CI always runs it and fails on a reachable vulnerability. Locally,
  `GOVULNCHECK_OFFLINE=1 ./scripts/ci-lint.sh` skips it with a warning. If a
  finding has no fixed release, record the advisory id under accepted risks in
  [Hardening](../hardening.md) instead of ignoring it.

`golangci-lint`, `actionlint` and `govulncheck` are installed by
`scripts/ci-install-tools.sh` in both default and `--minimal` mode. In CI a
missing tool is a failure; locally `ci-lint.sh` warns and skips it so the
script remains usable on a partially provisioned machine. To run the exact CI
lint locally:

```sh
./scripts/ci-install-tools.sh --minimal
./configure
make build
./scripts/ci-lint.sh
```

### `privileged`

Runs only on push to `main` and manual dispatch (never on pull requests), on
the self-hosted VM runner, where the toolchain is installed under
`/usr/local` (see [Self-hosted runner VM](#self-hosted-runner-vm)). Steps:

1. Clean state from the previous run: lazily unmount
   `/opt/tempest/var/sandstorm/mnt`, remove
   `/opt/tempest/var/sandstorm`, `/opt/tempest/tmp`, any
   `/opt/tempest/tempest-*` releases and `/opt/tempest/latest`, and
   remove any leftover `/sys/fs/cgroup/tempest/*` directories.
2. `make build` and `make test-app`.
3. `sudo env PATH="$PATH" HOME="$HOME" make install` (installs the launcher with its
   `cap_sys_admin,cap_net_admin,cap_mknod` file capabilities, creates
   `sandstorm/mnt`, and creates/delegates `/sys/fs/cgroup/tempest` to
   `sandstorm` with `cpu`, `memory`, and `pids` enabled in
   `cgroup.subtree_control`; the privileged tests invoke the launcher directly
   outside systemd, so they use that legacy base, while the generated unit
   uses its own delegated cgroup via `Delegate=yes`/`DelegateSubgroup=supervisor`).
   `PATH` and `HOME` are passed explicitly because
   `make install` runs `go run ./internal/make`: sudo's `secure_path` does not
   include `/usr/local/go/bin`, and Go needs `HOME` to find the module cache.
4. Prepare state for the `sandstorm` user: create
   `/opt/tempest/var/sandstorm` and the Go cache directories owned by
   `sandstorm`, chown `/opt/tempest/var/sandstorm` recursively, and make the
   checkout world-readable so `sudo -u sandstorm` can read it.
5. `sudo -u sandstorm env TEMPEST_PRIVILEGED_TESTS=1
   ./scripts/run-privileged-tests.sh -race`. The wrapper requires
   `TEMPEST_PRIVILEGED_TESTS=1`, runs the verbose suite to a log, and fails if
   any sandbox-required test skipped (see [Fail on skips](#fail-on-skips)).
6. `sudo -u sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-e2e.sh`:
   the end-to-end journey suite from [Testing](testing.md).

`make install` deliberately does not create or chown the main
`<localstatedir>/sandstorm` data directory (see [Install](../install.md)), so
step 4 performs that setup. It does create the temp directories and
`/sys/fs/cgroup/tempest` delegation.

### `real-apps` (nightly)

The nightly workflow runs the same cleanup, build, install, and strict
privileged suite, then the opt-in real-app smoke tests:

```sh
TEMPEST_APPS_DIR=/var/lib/tempest-ci/apps TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-e2e.sh -apps
```

The four licensed packages (`ethercalc.spk`, `davros.spk`, `wekan.spk`,
`ttrss.spk`) are not in the repository. They live in the runner-local
directory `/var/lib/tempest-ci/apps`, managed by `actions/cache` under the key
`tempest-apps-v1`. On a fresh runner, download them once from the Sandstorm
App Market as described in [Testing](testing.md#real-app-smoke-tests-opt-in)
and place them in that directory, readable by the `sandstorm` user. The
workflow fails visibly when the packages are missing (`run-e2e.sh -apps`
refuses to run an all-skipped suite). After replacing the packages, delete the
old cache entry (`gh cache delete tempest-apps-v1`) or bump the key in
`nightly.yml` so the new files are saved.

## Fail on skips

The sandbox suite (`internal/server/main/sandbox_privileged_test.go`) skips
instead of failing when `TEMPEST_PRIVILEGED_TESTS` is unset, the launcher is
not installed with its file capabilities, the state directories are
unwritable, the mount point is missing, or cgroup v2 is unavailable. A skip
exits 0, so a misconfigured runner would otherwise report a green run with no
sandbox coverage.

`scripts/run-privileged-tests.sh` closes that hole: it refuses to run without
`TEMPEST_PRIVILEGED_TESTS=1` and pipes the verbose output through
`scripts/check-test-skips.sh`, which fails on:

- any `--- SKIP` of a `TestSandbox*`, `TestCgroup*`, `TestMemoryLimit*`,
  `TestPidLimit*` or `TestWhoAmIShowsBridgeHeaders` test;
- any skip whose reason names a missing sandbox prerequisite
  (`TEMPEST_PRIVILEGED_TESTS`, `sandbox launcher`, `cap_sys_admin`,
  `sandbox mount point`, `cannot use state directory`, `cgroup v2` is not
  available);
- a run in which no `TestSandbox*` test passed at all, so a filtered or empty
  run cannot look green.

A `TestProjectQuotaAssigned` skip for a filesystem mounted without project
quotas is allowed; the runner is not required to use `prjquota`/`pquota`.

## Supply-chain hardening

Untrusted pull-request code must not run on the self-hosted runner, and
third-party actions must not change underneath the workflows:

- Every `uses:` line in `.github/workflows/*.yml` is pinned to a full 40-hex
  commit SHA with a trailing `# vX.Y.Z` comment (for example
  `actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0`). A
  floating tag such as `@v4` can be retagged upstream, so it is rejected. Local
  `./` actions are accepted only when the referenced path exists in the tree.
  To resolve a new pin, use
  `git ls-remote --tags https://github.com/actions/<repo> refs/tags/vX.Y.Z`
  (annotated tag objects must be dereferenced to their commit SHA) or
  `gh api repos/actions/<repo>/git/ref/tags/vX.Y.Z`.
- `.github/dependabot.yml` enables weekly Dependabot updates for `gomod` and
  `github-actions`. Dependabot updates pinned SHAs and their version comments
  together; review those PRs like any other dependency bump.
- `scripts/check-workflows.sh` enforces these rules offline (no network, no
  `actionlint` dependency) and is called from `scripts/ci-lint.sh`. It fails
  when any `uses:` is not SHA-pinned, when Dependabot is missing or lacks a
  `gomod`/`github-actions` entry, or when the `privileged` job in `ci.yml`
  loses its `pull_request` guard. Run it directly with
  `./scripts/check-workflows.sh`.

## Hermetic tests

The unit and e2e suites do not use the external network. HTTP dependencies
are local test servers (`httptest`) and the test index mirror; SMTP tests use
a loopback fake server; OAuth tests fake the token endpoint. The one test that
can download real packages from the app market
(`TestUnpackMarketPackages` in `pkg/exp/spk`) is gated on `NETWORK_TEST_OK=1`;
CI sets `NETWORK_TEST_OK: "0"` and leaves `testdata/` absent, so it skips.
`OFFLINE_MODE` tests cover the fetch refusals. The real-app workflow uses the
cached packages described above and the real sandbox on the self-hosted VM.

## Failure artifacts

Unit failures upload `unit-failure-artifacts`; privileged and nightly failures
upload the matching `*-failure-artifacts`. `scripts/collect-ci-artifacts.sh`
runs on failure and writes:

- `journalctl.log` — the last 5000 lines of `journalctl -u tempest`;
- `test-output.log` / `e2e-output.log` — the captured verbose test and e2e
  runs (the grain debug log is an in-memory ring, so the app's output appears
  in these logs when a test or the launcher printed it);
- `app-logs/` — any `*.log` files under `/opt/tempest/var/sandstorm/grains`;
- `sandstorm.sqlite3` — a consistent copy of the database made with SQLite's
  backup API, then scrubbed: secret settings are replaced with `[REDACTED]`
  (the same `_SECRET`/`_PASSWORD`/`_KEY` rule as `settings.IsSecret`,
  except `_PUBLIC_KEY`), all `sessions` rows are deleted, and the file is
  vacuumed so replaced values do not survive in free pages;
- `README.txt` — what was collected and what was skipped.

The session key (`/opt/tempest/var/sandstorm/session-key`) is never copied:
without it the database cannot mint or decrypt session cookies. Artifacts are
kept for 14 days.

## Self-hosted runner VM

The privileged job needs namespaces, mounts, and cgroups, so it cannot run in
an ordinary container; use a VM, not a container, and do not try to fake it
with `--privileged` Docker-in-Docker (the kernel is shared and cgroup
delegation is not available).

### Kernel and OS requirements

- x86_64 or arm64/aarch64 Linux. The sandbox seccomp filter has equivalent
  allowlists for both (`c/filter-x86_64.s`, `c/filter-arm64.s`), and
  `c/Makefile` refuses other architectures. Run the privileged suite on the
  matching host architecture; an x86_64 runner can additionally run
  `make cross-check` to assemble/test both filters and cross-compile the
  launcher when `gcc-aarch64-linux-gnu` is installed. A cross-compile pass does
  not replace privileged execution on ARM64.
- Ubuntu 24.04 (or a similar distribution with systemd, namespaces,
  pivot_root, seccomp, and cgroup v2 enabled).
- cgroup v2 unified hierarchy mounted at `/sys/fs/cgroup`. Check with:

  ```sh
  test -f /sys/fs/cgroup/cgroup.controllers && cat /sys/fs/cgroup/cgroup.controllers
  ```

  `make install` creates the legacy `/sys/fs/cgroup/tempest` owned by
  `sandstorm` and enables the `cpu`, `memory`, and `pids` controllers there;
  the privileged tests invoke the launcher directly outside systemd and use
  that base (the systemd unit instead uses its own delegated unit cgroup via
  `Delegate=yes`/`DelegateSubgroup=supervisor`). Without cgroup v2 the cgroup
  tests fail (the skip gate turns the missing prerequisite into a failure).
- Unprivileged user namespaces are **not** needed. The launcher uses its file
  capabilities (`cap_sys_admin,cap_net_admin,cap_mknod+ep`) for namespaces,
  mounts, and cgroups, so Ubuntu's AppArmor restriction on unprivileged user
  namespaces does not have to be disabled.
- `bpf_asm` is a build-time tool (it turns the architecture's filter source
  `c/filter-x86_64.s` or `c/filter-arm64.s` into the seccomp filter include);
  it is built from the Linux 6.3.1 source tree by
  `scripts/ci-install-tools.sh` and installed as `/usr/local/ci-bpf/bpf_asm`.
  `bison`, `flex`, and `make` are needed for that build on a fresh VM.

### Provisioning the VM

Start from a fresh Ubuntu 24.04 VM with sudo and outbound network access.

```sh
sudo apt-get update
sudo apt-get install -y --no-install-recommends \
  build-essential bison flex ca-certificates curl xz-utils git \
  capnproto libcap2-bin sqlite3 python3
```

On an x86_64 runner that also runs the ARM64 cross-compile gate, add
`gcc-aarch64-linux-gnu` to that install line. An ARM64 runner needs no cross
toolchain.

Create the server user and group (same as [Install](../install.md)):

```sh
sudo groupadd --system sandstorm
sudo useradd --system --gid sandstorm --home-dir /opt/tempest/var/sandstorm \
  --no-create-home --shell /usr/sbin/nologin sandstorm
```

Clone the repository, then install the toolchain system-wide with the same
script the hosted jobs use:

```sh
git clone https://github.com/Michael-S/tempest.git /opt/tempest-src
cd /opt/tempest-src
sudo TEMPEST_CI_PREFIX=/usr/local ./scripts/ci-install-tools.sh
```

This installs Go into `/usr/local/go`, `capnpc-go`, the Sandstorm bundle's
`spk` and `sandstorm-http-bridge` into `/usr/local/bin`,
`bpf_asm` into `/usr/local/ci-bpf/bpf_asm`, and the Sandstorm schemas into
`/usr/local/share/tempest-ci/sandstorm-308/usr/include` (the workflow sets
`SANDSTORM_INCLUDE` to that path).

Create the runner account with passwordless sudo for the job's root steps
(`make install`, state directory ownership, cleanup), and create the app
package directory owned by that account:

```sh
sudo useradd --create-home --shell /bin/bash runner
echo 'runner ALL=(ALL) NOPASSWD:ALL' | sudo tee /etc/sudoers.d/tempest-runner
sudo install -d -o runner -g runner -m 0755 /var/lib/tempest-ci /var/lib/tempest-ci/apps
```

The runner's work directory and its parents must be readable and traversable
by the `sandstorm` user (the job also runs `chmod -R a+rX` on the checkout
before stepping down to `sandstorm`; install the runner under a world-readable
path such as `/opt/actions-runner`).

### Registering the GitHub self-hosted runner

On the repository's **Settings → Actions → Runners** page, create a new
self-hosted runner for Linux and copy the token and URL. On the VM, install the
runner as the `runner` account (update `RUNNER_VERSION` to the version the
GitHub page shows):

```sh
sudo -u runner bash -s <<'EOF'
set -e
RUNNER_VERSION=2.339.0
mkdir -p /opt/actions-runner
cd /opt/actions-runner
curl -fsSL -o runner.tar.gz \
  "https://github.com/actions/runner/releases/download/v${RUNNER_VERSION}/actions-runner-linux-x64-${RUNNER_VERSION}.tar.gz"
tar -xzf runner.tar.gz
./config.sh --url https://github.com/Michael-S/tempest \
  --token <RUNNER_TOKEN> \
  --labels self-hosted,linux,tempest-privileged \
  --unattended
EOF
```

Then install and start the service (as root):

```sh
cd /opt/actions-runner
sudo ./svc.sh install runner
sudo ./svc.sh start
```

Check that the runner shows as **Idle** with the labels `self-hosted`,
`linux`, and `tempest-privileged`. The workflow's `runs-on` line requires all
three.

### Snapshots and rollback

Take a hypervisor snapshot (or VM image snapshot) after provisioning and again
after seeding `/var/lib/tempest-ci/apps`. A run that dies mid-sandbox can
leave a mount or cgroup behind; the workflow's cleanup step handles the normal
case (`umount -l` on the mount point, removing the state directories and empty
`tempest/*` cgroups), but restoring the snapshot is the reliable reset if the
VM itself becomes wedged. Take a new snapshot after upgrading the kernel, Go or the Sandstorm bundle.

The runner is a persistent machine, so self-hosted job failures can be caused
by accumulated state rather than the commit. The cleanup step at the start of
each workflow is part of the test contract, not optional housekeeping: it
removes leftover grains, the installed database, and old grain cgroups so a
slow leak cannot flake a later run.