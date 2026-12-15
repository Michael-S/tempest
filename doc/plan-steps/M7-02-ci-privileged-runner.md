# M7-02 - CI with a privileged runner

Milestone: M7 - Quality, i18n, a11y
Plan item: M7.2
Depends on: M7-01a, M7-01b, M0-08
Blocks: nothing
Size: 1-2 weeks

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
