# Hardening and sandbox model

Tempest runs each grain's app process in a Linux sandbox created by
`tempest-sandbox-launcher`. This page states honestly what the sandbox enforces
today and what it does not.

## How a grain is sandboxed

The server runs as the unprivileged `sandstorm` user. The launcher binary
carries file capabilities `cap_sys_admin,cap_net_admin,cap_mknod+ep` and does
**not** call `setuid`/`setgid`: a grain inherits the server's uid/gid, so the
server itself must never run as root.

For each grain, the launcher creates a new set of namespaces:

- mount (`CLONE_NEWNS`), PID (`CLONE_NEWPID`), network (`CLONE_NEWNET`), IPC
  (`CLONE_NEWIPC`), UTS (`CLONE_NEWUTS`), cgroup (`CLONE_NEWCGROUP`), plus
  `CLONE_FILES`, `CLONE_FS`, and `CLONE_SYSVSEM`.

User namespaces (`CLONE_NEWUSER`) are deliberately **not** used (not universally
available on supported hosts).

Inside the namespaces:

- mounts are made private; the package image is bind-mounted **read-only** at
  the new root; the grain's own directory is bind-mounted at `/var` and is
  writable (persistent across restarts); `/tmp` is a fresh 16 MiB tmpfs; `/dev`
  is a tmpfs with null/zero/random/urandom remounted read-only;
- only the host's `/proc/cpuinfo` is bind-mounted into `/proc` — there is no
  procfs, so the app cannot see host processes or `/proc/self/status`;
- `/` is swapped in with `pivot_root` and the old root is unmounted, so the
  package image and the read-only root are the only filesystem visible;
- the new network namespace has only loopback (`127.0.0.1` and `::1`); there is
  no external network route unless the app is granted a network capability
  (`M4-09b`), which relays approved TCP connections and UDP datagrams through
  the server's policy-enforcing dialer/relay;
- the app process is `tempest-grain-agent` (or the manifest command under it)
  started with only the manifest's environment plus the proxy variables added by
  `sandstorm-http-bridge`. Nothing from the server's own environment is
  inherited;
- `PR_CAP_AMBIENT_CLEAR_ALL` and `PR_SET_NO_NEW_PRIVS` are set, the reaper drops
  all capability sets with `capset()` before installing the seccomp filter, and
  a seccomp-BPF filter (generated from `bpf_filter.h`) restricts syscalls;
- `RLIMIT_NOFILE` is 1024 soft / 4096 hard;
- the launcher creates a per-grain cgroup v2 directory under the service's
  delegated unit cgroup (systemd `Delegate=yes`/`DelegateSubgroup=supervisor`;
  the server runs in `/sys/fs/cgroup/system.slice/tempest.service/supervisor`
  and per-grain cgroups are siblings under
  `/sys/fs/cgroup/system.slice/tempest.service/<grain-id>`, with the legacy
  `/sys/fs/cgroup/tempest` base used when not running under the unit) and moves
  the grain into it before unsharing its cgroup namespace: `memory.max`,
  `cpu.max` and `pids.max` come from the `MEMORY_MAX`/`CPU_MAX`/`PIDS_MAX`
  settings (with optional per-grain memory/CPU overrides on `/admin/grains`),
  and `memory.oom.group=1` kills the whole grain on OOM. The directory is
  removed after the container exits and `memory.events` `oom_kill` counts are
  logged. On a host without cgroup v2 the launcher logs one warning and runs the
  grain without limits.
- the launcher reports its child's fate with documented exit statuses: `0`
  when the sandbox's init was terminated by a signal (the supervisor's `Kill`
  path), `1` on a launcher setup/wait failure (stderr explains), and `2` when
  the grain agent exited on its own (normal exit or crash). The server treats
  status 2 as a grain exit, not a launcher failure, and retries `waitpid` on
  `EINTR`.
- the seccomp filter is a syscall allowlist with equivalent policies for
  x86_64 (`c/filter-x86_64.s`) and arm64/aarch64 (`c/filter-arm64.s`) sharing
  `c/filter-common.h`; each filter checks its own `AUDIT_ARCH_*` token and
  uses the target architecture's syscall table (`<sys/syscall.h>` on x86_64,
  the `asm-generic` table arm64 uses). `c/Makefile` refuses other
  architectures with a clear error rather than shipping an unfiltered or
  non-matching sandbox, and the filter's little-endian layout assumption is a
  compile-time error on big-endian targets. `make cross-check` assembles and
  tests both filters on any host, and cross-compiles the launcher for arm64
  when an `aarch64-linux-gnu-gcc` toolchain is installed; a cross-compile pass
  does not prove kernel sandbox behavior, so the privileged sandbox suite must
  still be run on an ARM64 host.

The launcher validates package and grain ids and passes the app a capnp RPC
socket over the supervisor channel; the server mediates sessions, permissions,
HTTP/WebSocket, email, and other platform capabilities.

## What the sandbox protects against

- An app reading or writing files outside its package image and its own `/var`
  (the host filesystem is not mounted into the grain; `/` is a read-only image,
  `/tmp` and `/dev` are isolated tmpfs).
- An app seeing or signaling host processes (PID namespace, no procfs), host
  IPC objects, or host network services (network namespace with loopback only,
  no host route).
- Privilege escalation via setuid binaries or ambient capabilities
  (`NoNewPrivs`, capability sets cleared, restricted syscalls, server runs
  unprivileged).
- Request-header spoofing of identity: `X-Sandstorm-*` identity headers are
  injected by the app-side bridge from the platform's `UserInfo`, and incoming
  requests are filtered by a whitelist that does not include `x-sandstorm-*`
  (only app-defined `x-sandstorm-app-*` headers pass).
- Server-side request forgery via install-by-URL: the platform's download of a
  user-supplied package URL uses the same network policy as the app
  `IpNetwork` capability (loopback, link-local, multicast, private ranges and
  the server's own addresses refused; `ALLOW_PRIVATE_NETWORK` is not honoured
  for this platform-initiated fetch, which instead has its own default-off
  `INSTALL_URL_ALLOW_PRIVATE_NETWORK` opt-in for RFC 1918 / IPv6 unique-local
  hosts; loopback, link-local, multicast and the server's own addresses
  remain always refused), resolves and dials only checked address literals,
  and applies the hostname check to every redirect.
- Stalled request bodies and restore-upload flooding: every request that can
  carry a body gets a read deadline (60 s by default; `POST /grain/restore`
  gets 15 minutes for multi-gigabyte backups, and package uploads to
  `POST /shell/api/packages/install`, up to 200 MiB, also get 15 minutes via
  `packageUploadBodyReadTimeout`, like restores) that is cleared when the handler
  returns, so a client that sends headers and then trickles bytes cannot pin a
  handler goroutine (`bodyReadDeadline` in
  `internal/server/main/bodytimeout.go`). At most two
  `POST /grain/restore` uploads run concurrently globally, and at most one per
  account; further requests are refused with 429 before their body is read, so
  they create no temp file and no grain.
- Shell bridge and signup body limits: every `/shell/api/` route except
  bootstrap is registered through `shellHandler`, which enforces the session
  and `X-Tempest-CSRF` checks and applies a 64 KiB `MaxBytesReader` to
  ordinary JSON requests (1 MiB for the powerbox query endpoints; package
  upload keeps its own 200 MiB limit). `POST /signup/{token}` bounds its form
  body at 16 KiB and validates the invite token before parsing the form name,
  so an unauthenticated caller cannot make the server parse multi-megabyte
  forms. `TestShellBridgeRoutesGuarded` walks the registered bridge routes to
  keep the wrapper from being bypassed.

## HTTP response headers

`securityHeaders` in `internal/server/main/headers.go` wraps the whole HTTP
handler (outside the Host check) and sets a baseline on every response,
including 403 host rejections and 404s:

- `X-Content-Type-Options: nosniff`;
- `Referrer-Policy: strict-origin-when-cross-origin` (public sites override
  this with `no-referrer`, which still wins);
- `Strict-Transport-Security: max-age=31536000; includeSubDomains` on HTTPS
  responses only. `preload` is not sent, because preload is effectively
  irreversible and needs an explicit operator decision. All subdomains of the
  root domain are served by this instance (grain views, public sites, API
  token hosts) over the same HTTPS listeners, so `includeSubDomains` is safe.
  `isHTTPS` treats a request as HTTPS when it arrived over TLS or when
  `TRUST_PROXY=true` and the proxy sent `X-Forwarded-Proto: https`; a plain
  HTTP request never receives HSTS. If a proxy terminates TLS but
  `TRUST_PROXY` is unset, or the proxy sends the wrong `X-Forwarded-Proto`,
  HSTS is missing or (with a spoofable proxy header) may be sent to clients
  that did not use HTTPS — configure `TRUST_PROXY` only behind a trusted
  reverse proxy;
- `X-Frame-Options: DENY` on the root host only. Grain UIs live on
  `ui-<grainID>.<root>`, which the root shell frames, and public sites carry
  their own CSP; neither gets `X-Frame-Options`. The grain app CSP
  (`uiContentSecurityPolicy`) allows framing by the shell with
  `frame-ancestors 'self' <root origin>` (both the `http://` and `https://`
  root origins are listed, since the app proxy's scheme detection can fall
  back to `http`). The same-origin fetch directives (`script-src`,
  `style-src`, `child-src`, `font-src`, `frame-src`, `connect-src`) also list
  the app origin explicitly (both schemes), because Firefox treats nested
  `srcdoc` iframes as opaque origins where `'self'` does not match; apps such
  as Etherpad load their editor assets from inside such iframes.

Existing per-surface `Content-Security-Policy` headers (grain app proxy,
public sites) are unchanged and remain the source of truth; this middleware
sets no CSP.

## Known limitations (be honest)

- **Partial resource isolation.** Every grain gets cgroup v2 memory, CPU and
  PID limits with an OOM-kill-the-group policy (`M6-05a`) and a disk quota
  (`M6-05b`), but there is no IO or network bandwidth limiting. The disk quota
  is a hard filesystem project quota only when the grains filesystem is
  mounted with project quota support (`prjquota` on ext4, `pquota` on XFS);
  otherwise it is a 5-minute size check that refuses new sessions and
  non-read app requests once measured usage reaches the limit, so a running
  app can exceed its quota by up to one tick's worth of writes. See
  [Configure](configure.md#disk-quotas-and-the-filesystem) for the
  `mkfs`/`mount` options. On a host where cgroup v2 is unavailable or
  `/sys/fs/cgroup` is not writable by the launcher, grains run without
  memory/CPU/PID limits (one warning is logged). A malicious or runaway grain
  can still consume CPU/memory on a host without cgroup v2.
- **Cap'n Proto RPC messages are capped at 16 MiB, with a 64 MiB traversal
  limit and depth limit 64** on the browser websocket (`/_capnp-api`) and on
  the grain's RPC connection in both directions (`M6-06`). The browser codec
  checks the websocket frame length before allocating its buffer, so a hostile
  frame cannot force a large allocation. A single message over 16 MiB is
  refused and aborts its connection; streaming data (`Util.ByteStream`,
  grain backup download, `spk` installs) travels as many small calls and is
  not affected. The limits are per connection, not per-account quotas: a peer
  can still open many connections or keep streams busy.
- **No user namespace.** The security boundary relies on the server running as
  an unprivileged uid and on the launcher's file capabilities. Running the
  server as root gives grains root uid in their namespace; do not do it.
- **Host kernel is shared.** This is OS-level isolation, not a VM: kernel
  vulnerabilities, side channels, and shared CPU/cache effects are not
  defended against. Apply host kernel updates.
- **No procfs/devices beyond a minimal set.** Apps that need `/proc/self`,
  raw devices, or system binaries not in their package will not work; this is a
  compatibility limit as much as a hardening measure.
- **Seccomp is an allow/deny list, not a sandbox proof.** It blocks a curated
  set of syscalls; it is not a guarantee against all kernel attack surface.
  The filter matches mostly by syscall number and does not filter syscall
  arguments: `madvise`, `mmap`, `mprotect`, `recvfrom`/`recvmsg`/`sendmsg`/
  `sendto` and `setsockopt` are allowed with any flags/options. Filtering
  argument bits (for example rejecting `PROT_WRITE|PROT_EXEC` mappings or
  unusual socket options) is a documented accepted risk from the `M6-06`
  triage, not yet implemented.
- **Sandbox startup needs real namespaces.** Container runtimes or kernels that
  block `unshare`, `mount`, or `pivot_root` cannot run grains; there is no
  fallback mode.
- The systemd unit is deliberately permissive in two places the sandbox needs:
  `PrivateTmp=no` and `ProtectControlGroups=no`. Do not tighten those without
  changing the sandbox design.

## Accepted risks (M6-06 audit and FIXME triage)

`M6-06` triaged every `FIXME`, `TODO(security)` and `XXX` marker in Go and C
sources. Fixed in that step: the launcher's `waitpid` `EINTR` handling and pid
fd error paths, email-login address validation (no header injection), the
websession non-streaming body cap (an undeclared-length body is rejected, not
truncated), ETag value validation, and a test fixture that omitted its
manifest. The two remaining markers were wasm-shell workarounds (blocking on
capnp futures); the JavaScript shell replaced them with synchronous HTTP
requests and the Go/WASM shell was removed in M12-22, so no marker remains.
`scripts/fixme-allowlist.txt` is now empty; `scripts/check-fixmes.sh` still
runs in `make check` and fails on any new marker or stale allowlist entry.

Other accepted risks from the same audit (no marker in code):

- Seccomp does not filter syscall argument flags (`c/filter-common.h`), as
  described under *Seccomp is an allow/deny list* above.
- Session key rotation is manual: move the current key bytes to slot 1 of
  `<localstatedir>/sandstorm/session-key` and restart; a
  `--rotate-session-key` command was deferred in `M5-05b`.
- ACME DNS-01 provider credentials (`ACME_DNS_*` and provider-specific
  variables) are read by `lego` from the process environment only; they cannot
  be stored through `/admin/settings`. This is documented in
  [TLS](tls.md#automatic-certificates-with-acme-dns-01).
- The shipped systemd unit intentionally does **not** set `NoNewPrivileges`
  (`NoNewPrivileges=yes`). The kernel ignores the sandbox launcher's file
  capabilities on exec when that directive is enabled, so namespace, mount,
  cgroup and `--assign-project` disk-quota setup would fail. The trade-off is
  that a sandbox escape from the launcher would run with the launcher's
  capabilities; the launcher is kept small, drops its capabilities before
  exec'ing the grain, and applies a seccomp filter and `PR_SET_NO_NEW_PRIVS`
  inside the grain sandbox. Do not re-add the directive; see the operational
  checklist below for verification.

## Operational hardening checklist

- Run the service as the unprivileged `sandstorm` user; never as root.
- Keep `ProtectSystem=strict`, `ProtectHome=yes`,
  `ProtectKernelTunables=yes`, `ProtectKernelModules=yes`,
  `RestrictSUIDSGID=yes`, and the `ReadWritePaths` limited to the two data
  directories from the installed unit. Keep `PrivateTmp=no` and
  `ProtectControlGroups=no` because the sandbox needs them.
  `NoNewPrivileges` is intentionally **not** set: the launcher's file
  capabilities must take effect on exec (the launcher sets `PR_SET_NO_NEW_PRIVS`
  inside the grain sandbox). The trade-off is that a sandbox escape from the
  launcher would have `cap_sys_admin`-like capabilities; that is why the
  launcher is small, drops its capabilities before exec'ing the grain and is
  seccomp-filtered. Do not re-add `NoNewPrivileges=yes`; a unit installed before
  this change keeps the old line until reinstalled with
  `sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force`.
- Ensure the unified cgroup v2 hierarchy is mounted read-write at
  `/sys/fs/cgroup`, and use the generated systemd unit with `Delegate=yes` and
  `DelegateSubgroup=supervisor` (systemd 254 or newer): systemd hands the
  service's unit cgroup to the service user, the server runs in its
  `supervisor` subgroup, and at startup enables `+cpu +memory +pids` in the
  unit cgroup's `cgroup.subtree_control` so the launcher can create sibling
  `<grain-id>` cgroups. `make install` also creates the legacy
  `/sys/fs/cgroup/tempest` subtree for direct launcher invocations outside
  systemd. Without these grains start without resource limits and a warning is
  logged, and the shell shows no live usage.
- Put the grains directory (`<localstatedir>/sandstorm/grains`) on a
  filesystem mounted with project quota support (`prjquota` on ext4 or
  `pquota` on XFS) so each grain gets a hard disk quota
  ([Configure](configure.md#disk-quotas-and-the-filesystem)); without it the
  server falls back to a 5-minute size check and refuses new sessions and
  non-read app requests when a grain is over quota, but a running app can
  overshoot by one tick.
- The launcher's sandbox setup and its project-quota helper
  (`--assign-project`) rely on its file capabilities
  (`cap_sys_admin,...+ep`). The shipped systemd unit does not set
  `NoNewPrivileges` so those capabilities apply on exec. Verify on an installed
  layout that `getcap` shows the launcher's capabilities, that grains start,
  and that project quotas are assigned (a grain that fails to start, or a
  cgroup/disk-quota warning in the log, points here). If the log or unit shows
  `NoNewPrivileges=yes` (for example an old unit preserved across an upgrade or
  an operator re-adding it), reinstall the unit with
  `sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force` or remove the
  line; with it the capabilities
  are ignored and sandbox setup fails.
- Protect the data directory (`<localstatedir>/sandstorm`): it contains the
  session-signing key, the database, all grain data, TLS keys, and ACME
  credentials. Backups contain the same secrets; keep them mode 0600 and
  offline.
- Use HTTPS with a trusted wildcard certificate, set `TRUST_PROXY=true` only
  when a proxy is the sole route, and keep the host validated.
- Keep SMTP, OAuth, ACME provider credentials, and other secrets in the
  mode-0640 `/opt/tempest/tempest.conf` (owned root:sandstorm) rather than world-readable
  files or the database UI.
- Apply OS and kernel updates; run only signed `spk` packages you trust; apps
  in a grain can still serve arbitrary HTTP content to their own viewers.
- Restrict access to the local control socket and database: `control.sock` is
  mode 0600 and accepts only the server's uid or root.