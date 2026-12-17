# M10-10 - Resolve the `NoNewPrivileges=yes` vs launcher file-capability contradiction

Milestone: M10 - Best-practices review
Plan item: M10.10 (review finding 10)
Depends on: nothing
Blocks: nothing
Size: half a day
Status: implemented

## Context

The generated systemd unit (`internal/make/service.go:28-58`, template lines
42-55 at commit `a39ffae`) contains:

```ini
NoNewPrivileges=yes
PrivateTmp=no
ProtectSystem=strict
ReadWritePaths=%s/sandstorm %s/tmp/tempest
ProtectHome=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=no
RestrictSUIDSGID=yes
```

The launcher is installed with file capabilities
(`cap_sys_admin,cap_net_admin,cap_mknod+ep`) by `internal/make/make.go:202,669`
(`setcap`), and the sandbox setup + disk-quota `--assign-project` helper depend
on `cap_sys_admin` (see `doc/hardening.md:185-192` and `BLOCKERS`).

`doc/hardening.md` says both things:

- Accepted risks (lines 162-167): "The shipped systemd unit sets
  `NoNewPrivileges=yes`. With it, the kernel ignores the launcher's file
  capabilities on exec, so namespace/mount/cgroup setup and the
  `--assign-project` disk-quota helper cannot use `cap_sys_admin` unless the
  service is run with it another way (for example as root, which is **not**
  recommended). This conflict pre-dates `M6-06` and was left documented rather
  than changed in that step; see the operational checklist above."
- Operational checklist (lines 171-173): "Keep `NoNewPrivileges=yes`,
  `ProtectSystem=strict`, `ProtectHome=yes`, and the `ReadWritePaths` limited
  to the two data directories from the installed unit."
- Checklist lines 185-192 repeat the conflict and say a privileged helper or
  user namespace is required before relying on it in production.

Kernel semantics: with `NoNewPrivileges=yes`, exec of a file with file
capabilities does not grant those capabilities. Therefore the shipped unit
disables the very capabilities the launcher needs, so grains cannot set up
namespaces/cgroups and disk quotas fail unless the operator edits the unit
(undocumented as the supported path). The two docs sections contradict each
other.

Existing test coverage: `internal/make/service_test.go` has
`TestUnitFileContainsUserAndExecStart` (parses `[Service]` keys and asserts
`User`, `Group`, `Type`, `ExecStart`, `EnvironmentFile`, `ProtectHome`,
`ProtectSystem`, `PrivateTmp=no`, `ProtectControlGroups=no`, `ReadWritePaths`);
there is no assertion about `NoNewPrivileges`.

## Goal

The generated unit, tests, and `doc/hardening.md` agree on one supported
deployment that actually lets grains start and quotas work, without telling
operators to both keep and remove the same directive.

## Requirements

R1. **Decide and document the supported posture (recommended: remove
   `NoNewPrivileges=yes` from the generated unit).** Rationale to record in
   `service.go`'s comment and `doc/hardening.md`: the launcher relies on file
   capabilities, which the kernel ignores under `NoNewPrivileges=yes`; the
   service already runs as the unprivileged `sandstorm` user with
   `ProtectSystem=strict`, `ProtectHome=yes`, `ProtectKernelTunables=yes`,
   `ProtectKernelModules=yes`, `RestrictSUIDSGID=yes`, and the launcher's
   capabilities are scoped to `tempest-sandbox-launcher` (not the whole `tempest`
   process). Remove the `NoNewPrivileges=yes` line (systemd's directive name in
   the unit is `NoNewPrivileges=`, not `NoNewPrivs`). Keep every other
   hardening directive unchanged.
   Add a comment in the unit template explaining why `NoNewPrivileges` is not
   set (the launcher's file capabilities must take effect).

   If the maintainer instead requires keeping `NoNewPrivileges=yes`, the
   alternative is a larger design change: install no file capabilities and run
   the launcher through a privileged helper or user namespaces. Do not attempt
   that here without maintainer sign-off; in that case stop and ask, and leave
   the docs claiming the unresolved conflict truthfully.

R2. **Update `doc/hardening.md`:**
   - Remove the accepted-risk paragraph that says the conflict was left
     unresolved (lines 162-167), or rewrite it as a resolved note: "The unit
     does not set `NoNewPrivileges=yes` because the sandbox launcher uses file
     capabilities; see ..." .
   - Fix the operational checklist line 172 ("Keep `NoNewPrivileges=yes` ..."):
     list the directives that are actually in the unit and say
     `NoNewPrivileges` is intentionally not set for the file-capability design
     (explain the trade-off: a sandbox escape from the launcher would have
     `cap_sys_admin`-ish capabilities; that is why the launcher is small and
     seccomp-filtered).
   - Rewrite lines 185-192 so they do not say "the shipped unit sets
     `NoNewPrivileges=yes`"; instead give the verification steps for the
     supported unit (grains start, project quotas assigned; if a grain fails,
     check file caps and the unit).
   - Check `grep -rn 'NoNewPrivs' doc/ internal/ cmd/` and update any other
     prose that assumes the unit sets it (the sandbox tests check the *grain*
     process's `NoNewPrivs=1`, which is set by the launcher inside the
     sandbox — do not change `sandbox_privileged_test.go` or the launcher's
     prctl; that is a different mechanism and must stay).
   - Optionally add a one-line note in `doc/troubleshoot.md` if grains fail to
     start after an operator re-adds the directive.

R3. **Tests in `internal/make/service_test.go`:**
   - In `TestUnitFileContainsUserAndExecStart`, assert `service["NoNewPrivileges"]`
     is absent/empty (map key not present) and that the other hardening keys
     remain. Add a comment tying it to the file-capability design.
   - Add a new `TestSystemdUnitDoesNotDisableCapabilities` (name may vary)
     that parses `systemdUnit(c)` and asserts:
     - the unit does **not** contain a `NoNewPrivileges=` line;
     - it does contain `ProtectSystem=strict`, `ProtectHome=yes`,
       `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`,
       `PrivateTmp=no`, `ProtectControlGroups=no`, `RestrictSUIDSGID=yes`;
     - the comment in the unit explains the capability reason (optional;
       assert a stable phrase only if you keep one).
   - Verify the existing test parses key/value pairs and ignores comments; a
     `NoNewPrivileges` key absent from the map is the check.
   - Do not change `internal/make/make.go`'s `setcap`/capability installation
     in this step unless the maintainer chose the alternative design.

R4. If `doc/hardening.md` has an "accepted risks" list referenced by
   `scripts/fixme-allowlist.txt` or tests, keep the structure valid (the
   allowlist check only greps for paths in hardening.md; removing a paragraph
   is fine as long as listed paths still appear — currently the allowlist has
   two browser paths, unaffected).

## Design

This is a documentation/unit-template correctness fix, not a sandbox change.
The launcher still calls `prctl(PR_SET_NO_NEW_PRIVS, ...)` inside the grain
sandbox (tested by `TestSandboxDropsPrivileges` / `NoNewPrivs=1` assertion in
`sandbox_privileged_test.go`); the only thing removed is the *service-level*
systemd setting that prevents the launcher exec from gaining its file
capabilities. Make the unit comment explicit so an operator who copies a
"hardened" unit from elsewhere knows not to re-add it.

## Steps

1. Edit `internal/make/service.go`: remove `NoNewPrivileges=yes`, add the
   explanatory comment, keep other directives.
2. Update `internal/make/service_test.go` assertions.
3. Update `doc/hardening.md` (both sections and any grep hits).
4. Run checks; commit on `step/M10-10-nonewprivs-doc` as
   `M10-10: align systemd unit and hardening docs on launcher capabilities`.

## Tests

- `TestUnitFileContainsUserAndExecStart` updated assertion (no
  `NoNewPrivileges` in parsed `[Service]`).
- `TestSystemdUnitDoesNotDisableCapabilities` (new).
- Existing `TestProtectHomeWarning`, `TestUnitNotOverwritten`, and the
  privileged sandbox tests (not run without `TEMPEST_PRIVILEGED_TESTS=1`) keep
  their expectations; `sandbox_privileged_test.go` checks the grain's
  `NoNewPrivs=1`, not the unit.
- `grep -rn 'NoNewPrivileges\|NoNewPrivs' doc/ internal/make` shows only the
  intended mentions (launcher/sandbox mechanism and the explanatory comment).

## Legacy import parity

No database schema or column change; importer untouched.

## Definition of done

- `go test ./internal/make/... -count=1` passes with the new/updated
  assertions.
- `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh`, `scripts/ci-lint.sh` pass.
- `grep -rn 'Keep .NoNewPrivileges=yes' doc/` returns nothing; the unit
  template has no `NoNewPrivileges=` line.
- Branch `step/M10-10-nonewprivs-doc` merged to `main`; update `Status:` and
  the `M10-10` row in `00-index.md`.

## Pitfalls

- Systemd's unit key is `NoNewPrivileges=`, while `/proc/<pid>/status` and the
  test code use `NoNewPrivs`; do not conflate the two when grepping or
  asserting.
- Do **not** remove the launcher's `prctl(PR_SET_NO_NEW_PRIVS, 1)` inside the
  sandbox; `TestSandboxDropsPrivileges` requires the grain process to have
  `NoNewPrivs=1`. Only the service unit directive changes.
- The launcher's file capabilities are set on install with `setcap`; an
  already-installed unit is preserved by `installUnit` unless `--force`, so an
  operator upgrading must reinstall/`--force` to get the updated unit — mention
  this in `doc/hardening.md` or `doc/upgrade.md` if relevant.
- `service_test.go` parses `[Service]` excluding comments; ensure the new
  comment does not accidentally parse as a key/value pair.
- If the maintainer chooses the alternate design (keep `NoNewPrivileges`, use
  user namespaces/privileged helper), this step's docs must state that design
  instead; do not half-remove directives.
- `doc/check` (`scripts/doc-check.sh`) validates paths and commands in docs,
  not prose consistency; there is no automatic check for this contradiction,
  so be thorough with the grep.

## Implementation notes

Status: implemented on `main` (code commit `136376f`, docs commit follows).

- **Posture chosen (with the user):** remove `NoNewPrivileges=yes` from the
  generated unit and keep the file-capability design. The alternative (keeping
  the directive and replacing file capabilities with user namespaces or a
  privileged helper) was offered and rejected as a larger design change.
- `internal/make/service.go`: the `NoNewPrivileges=yes` line is gone from
  `systemdUnit`; the function doc comment and an inline unit comment explain
  that the kernel ignores the launcher's file capabilities on exec under that
  directive and that the launcher sets `PR_SET_NO_NEW_PRIVS` inside the grain
  sandbox. All other directives are unchanged.
- `internal/make/service_test.go`: `TestUnitFileContainsUserAndExecStart`
  asserts `service["NoNewPrivileges"]` is absent from the parsed `[Service]`
  map; the new `TestSystemdUnitDoesNotDisableCapabilities` checks there is no
  `NoNewPrivileges=` line and that `ProtectSystem=strict`, `ProtectHome=yes`,
  `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`, `PrivateTmp=no`,
  `ProtectControlGroups=no`, `RestrictSUIDSGID=yes` remain. RED proven by
  temporarily re-adding `NoNewPrivileges=yes` (both tests failed) and restoring
  the file.
- Docs updated to match: `doc/hardening.md` (accepted-risk note replaced with
  the resolved rationale and trade-off; operational checklist lists the real
  directives and verification steps; reinstall note added),
  `doc/develop/sandbox.md` (both conflict/verification passages),
  `doc/troubleshoot.md` (unit guidance), and `doc/upgrade.md` (`--force` when
  the unit template changes).
- Tests run: `go test ./internal/make/... -count=1`, `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh`, `scripts/ci-lint.sh` all pass. The manual
  installed-layout verification was not run (no installed launcher on this
  host). No schema change, so no importer mapping.
