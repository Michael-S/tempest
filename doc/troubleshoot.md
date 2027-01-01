# Troubleshoot

## Logs

The server logs structured text to stdout, which systemd sends to the journal:

```sh
tempest logs
tempest logs -f
journalctl -u tempest --since "30 min ago"
```

The logger runs at debug level; secrets whose setting names end in `_SECRET`,
`_PASSWORD`, or `_KEY` are redacted as `[REDACTED]`.

On sysvinit and OpenRC hosts there is no journald: the service script writes
stdout/stderr to the bounded log file `<prefix>/var/sandstorm/tempest.log`
(configure it with `tempest install-service --log-file PATH`), and `tempest
logs` falls back to printing the last 64 KiB of that file. Use
`tempest logs --log-file PATH` or `TEMPEST_LOG_FILE` if the log lives elsewhere.
`tempest logs` still prefers `journalctl -u tempest` whenever systemd and
journalctl are available.

Administrators can also download a bounded copy of the server log in a browser
from `/admin/logs` (linked from `/admin`). The page warns that the log may
contain sensitive operational data. Clicking **Download system log** requests a
short-lived single-use link: the token is valid for five minutes, works once,
is bound to the admin account and session that requested it, and is never
written to the audit log or the server log. The download itself is a plain-text
attachment (`tempest.log`) capped at the last 1000 lines / 256 KiB; it reads
recent `journalctl -u tempest` output and falls back to the server's in-memory
stdout buffer when journald is unavailable (non-systemd deployments). Token
minting is rate-limited per admin and simultaneous downloads are capped. Both
the mint and the download are recorded in the audit log (`log.token`,
`log.download`) with the admin as actor and without the token value.

Each grain also has a bounded in-memory **debug log** of its stdout/stderr
(including sandbox-launcher startup failures), shown in the shell's **Debug
log** panel for the grain's owner or an admin. It keeps the last 1000 lines /
256 KiB, survives a grain restart, is dropped when the grain is trashed or
purged, and is lost on a server restart. Set `TEMPEST_LOG_STDIO=1` to also copy
grain output to the server's stdout. See [Debugging grains](develop/debugging.md).

## Server resource snapshot

`tempest stats` asks the running server over its local control socket for a
snapshot of the server process, the Go runtime, the service's own cgroup and
Tempest's in-memory state. Run it as the user that owns the server's data
directory (normally `sandstorm`):

```sh
tempest stats
tempest stats --format json
tempest stats --format prometheus
```

The default `table` format prints the server process's RSS, HWM, VmSize, PSS
and private memory, the Go heap/GC/goroutine figures, the service cgroup's
current and maximum memory, and Tempest's counters (running containers, cached
grain sessions, retained debug-log rings and their bytes). `--format json`
emits one compact JSON snapshot (the same document the control socket
returns). `--control-socket PATH` overrides the default socket path.

If no server is running on the socket, or the server replies with an error,
the command prints `tempest: stats: ...` on stderr and exits 1; usage and
unknown-format errors exit 2. A missing `/proc` entry, missing cgroup v2
files, or missing smaps fields degrades to `available=false` (or is omitted in
the Prometheus output) rather than failing the command. In the JSON snapshot
and Prometheus output, a `memory.max` of 0 means unlimited.

The `prometheus` format emits stable metric names (`tempest_process_*`,
`tempest_go_*`, `tempest_service_cgroup_*`, `tempest_*` counters, and the
`tempest_interface_*` interface-cost series) for a Prometheus node-exporter
textfile collector; this release does not add an HTTP `/metrics` endpoint to
the server. The process, Go, cgroup and Tempest-state series carry no grain
identifiers; the interface section adds bounded per-grain proxy series labeled
by the grain id (at most 1024 tracked grains, with overflow counted separately).

### Grain and server memory

Admins can see grain memory usage next to the server's own snapshot at
`/admin/resources` (linked from `/admin`). The top section is the same server
snapshot `tempest stats` prints: process RSS/PSS/VmHWM, the Go heap and GC
counters, the service cgroup's current and maximum memory, running containers,
cached grain sessions and retained debug-log rings. A "Grain standby" section
shows the standby policy, idle timeout, running and asleep grain counts, and
the last sweep time and suspended count; a sleeping grain's row is marked
"asleep". The grain table lists every
running, asleep or recently sampled grain with its title, owner, app, latest
`memory.current`, `memory.peak`, limit, anon/file split, `memory.events`
limit counters and how many 15-second samples are retained in memory (about 30
minutes of history; history is lost on restart). The page groups the same
numbers by app and summarises them.

The grain totals are charged cgroup memory (including page cache), not host
RSS; do not add them to the server's process RSS. Per-grain limits are edited
at `/admin/grains`. On a host without cgroup v2 the page still renders and
shows `unavailable` / `not yet sampled` instead of grain numbers.

Each grain link on that page opens `/admin/grains/<id>/resources`, which shows
the grain's latest memory sample and a live per-process breakdown of its cgroup
(launcher/init, grain agent, HTTP bridge and app) by PID, name, command line,
PSS, RSS and private bytes, with summed PSS and RSS totals. PSS is the
non-double-counted number; RSS is per-process only. Command lines are shown to
admins only, are escaped, and are truncated; on a host without cgroup v2 the
process table is shown as `cgroup unavailable`.

### Interface serving cost

`tempest stats` (table, JSON and Prometheus) and the "Interface serving cost
(server process)" section of `/admin/resources` report the server-side cost of
serving each client interface side: `shell` (root-host shell assets and
root-host JSON/admin routes), `capnp-api` (the browser capnp websocket at
`/_capnp-api`), `app-proxy` (grain UIs reverse-proxied under
`ui-<grainID>.<root>`), and `other` (public sites, API-token hosts and rejected
hosts). Each category counts HTTP requests, active requests, request-body bytes
and response-body bytes; the browser capnp websocket also reports open
connections and capnp messages/bytes, and app-proxy requests are tracked per
grain in a bounded map (1024 grains by default, with an overflow bucket for
requests beyond the cap).

These numbers measure the server process's own work for each interface side,
not browser-side memory. App-proxy websocket frame bytes and responses already
hijacked from the HTTP writer are not counted, and a capnp connection's frame
counters are added to the cumulative totals when that connection closes. The
Prometheus series are `tempest_interface_requests_total`,
`tempest_interface_active_requests`, `tempest_interface_request_bytes_total`,
`tempest_interface_response_bytes_total`,
`tempest_interface_capnp_connections_open`,
`tempest_interface_capnp_messages_total`, `tempest_interface_capnp_bytes_total`,
and the bounded `tempest_interface_grain_proxy_*` series.

### Database contention metrics

`tempest stats` (table, JSON and Prometheus) also reports SQLite pool and
transaction health in a `database` section. SQLite has a single writer, so
these numbers tell you whether latency comes from lock contention, pool waits
or WAL growth:

| Field (JSON / Prometheus) | Meaning |
| --- | --- |
| `poolOpenConnections` / `tempest_db_pool_open_connections` | Open connections across the reader pool (8 max) and the single writer handle |
| `poolIdleConnections`, `poolInUseConnections` | Breakdown of those connections |
| `poolWaitCount`, `poolWaitDurationSeconds` / `tempest_db_pool_wait_count_total`, `tempest_db_pool_wait_seconds_total` | How often and how long requests waited in the Go connection pool |
| `busyErrors` / `tempest_db_busy_errors_total` | SQLite `SQLITE_BUSY`/`SQLITE_LOCKED` errors seen while beginning, committing or rolling back a transaction or retrying a write |
| `writeTxCommitted`, `writeTxRolledBack` / `tempest_db_write_tx_total`, `tempest_db_write_tx_rollbacks_total` | Committed and rolled-back write transactions |
| `writeTxDurationSecondsSum`, `writeTxDurationSecondsMax` / `tempest_db_write_tx_duration_seconds_sum`, `tempest_db_write_tx_duration_seconds_max` | Cumulative and longest write-transaction duration (the table shows the average and max) |
| `readTxCount`, `readTxDurationSecondsSum` / `tempest_db_read_tx_total`, `tempest_db_read_tx_duration_seconds_sum` | Completed read transactions and their total duration |
| `walBytes` / `tempest_db_wal_bytes` | Current size of the `-wal` file; `walAvailable` is false and the table prints `unavailable` for in-memory databases or when the file cannot be read |

Interpretation:

- **Rising `busyErrors`** means a write transaction could not take the write
  lock even after the 5-second busy timeout (usually another process — the
  CLI, a backup or a migration — or a long-running writer holds it). Writes
  that hit a busy error through `RetryWrite` are retried with backoff; a
  sustained increase points at a long-held lock or disk I/O stalls.
- **Pool waits** (`poolWaitCount`, `poolWaitDurationSeconds`) mean every
  reader connection was busy; look for slow queries or long read transactions
  holding a connection. Because the writer has its own one-connection handle,
  waiting there is reported as a write-transaction duration rather than a pool
  wait.
- **Large or growing `walBytes`** is a symptom, not something to optimize by
  running a checkpoint from the stats path: WAL grows while a long-lived
  reader prevents checkpoints. Look for open read transactions or a stalled
  backup.

The values are point-in-time: counters reset when the server restarts, and
`tempest stats` never blocks request handling to collect them. A zero server
or closed database reports `available: false` and omits the Prometheus block
rather than failing.

## Top failures

### Grain URLs do not resolve (`ui-*` DNS)

The root shell loads but grains fail because grain UIs are served from
`ui-<grainID>.<BASE_URL host>`. Check that:

- `BASE_URL` is a DNS name, not an IP literal (an IP literal cannot have
  `ui-*` subdomains; the server logs a warning at startup);
- the root host and wildcard `*.<host>` A/AAAA records point at this server (or
  at your reverse proxy);
- the proxy forwards `*.<host>` and preserves the `Host` header;
- `BIND_ADDRESS` and firewall rules allow the listener port.

Test resolution from a client with `getent hosts ui-<id>.<host>` or `dig`.

### Wildcard certificate missing or grain TLS errors

A certificate for only the root host causes TLS errors on every grain. Grain
hostnames require a wildcard SAN `*.<root>`. Wildcards require **DNS-01**;
HTTP-01 cannot issue one. Check:

- `tempest cert show` to see the stored certificate's SANs and expiry;
- `ACME_DNS_PROVIDER` is set, the provider is valid, and its credentials are in
  the process environment (`/opt/tempest/tempest.conf`), never only in the database;
- `ACME_DIRECTORY_URL` is the intended directory (staging vs production) and is
  not disabled by `OFFLINE_MODE`;
- the journal for `ACME configuration is invalid` or renewal errors; the
  daily limit is 5 orders per 24 hours in `acme/attempts.json`;
- for a manual/self-signed certificate, it was generated for the right
  `BASE_URL` host (the store path is keyed by host) and includes `*.host`.

If the service was started before the certificate existed, ensure the
certificate is loaded at startup or let ACME complete its async first order.

For a self-signed certificate, clients must trust the local CA `ca.pem`, not
the served leaf `cert.pem`. If Firefox reports
`MOZILLA_PKIX_ERROR_CA_CERT_USED_AS_END_ENTITY` the server is presenting a
certificate with `CA:TRUE` as its leaf — re-run `tempest cert self-signed` and
restart the service so the leaf and CA are separate, then import `ca.pem`.

### HTTP/3 is enabled but clients still use HTTP/2 or HTTP/1.1

Check whether the UDP listener is running and reachable:

- The server logs one `Listening` line per listener; the HTTP/3 listener has a
  UDP network (`network=udp4`, `udp6`, or `udp`) and `tls=true` on
  `HTTPS_PORT`. If the log instead says
  `HTTP3_ENABLED requires HTTPS; not binding UDP listeners`, there is no HTTPS
  listener for HTTP/3 to share.
- `ss -lunp` shows whether a UDP socket is bound on `HTTPS_PORT` (use `sudo` to
  see the process name).
- Host and cloud firewalls must allow **UDP** on `HTTPS_PORT` (for example
  `sudo ufw allow 443/udp`, an nftables `udp dport 443 accept` rule, or a cloud
  security-group inbound rule); TCP-only forwarding/NAT drops QUIC.
- The client must support HTTP/3. `curl -sI https://<root>/` showing `alt-svc`
  only proves the server advertises HTTP/3, not that the client used it.
  `curl --http3 -sI https://<root>/` requires a curl built with HTTP/3; check
  `curl -V` first, because many distributions' default curl is not.
- Browsers cache `Alt-Svc`; a browser that has already used HTTP/2 may keep
  doing so until the cached entry expires. Try a fresh profile or the developer
  tools protocol column (`h3`).

A direct `/_capnp-api` request over HTTP/3 returns a 400 with
`the capnp API websocket requires HTTP/1.1 or HTTP/2 over TCP; do not use HTTP/3 for /_capnp-api`;
browsers open WebSocket connections over TCP automatically, and WebTransport is
not supported.

The 60 s request-body read deadline is enforced over HTTP/3 as well (the longer
restore and package-upload overrides apply), so a stalled upload is cut at the
same bound as over TCP.

### A visitor cannot install an app or create a grain

Visitors can only interact with grains shared with them. In a default dev
login or an invite created without `--role`, new accounts can be visitors.
Promote the account to `user` (or `admin`) at `/admin/users`, or create the
invite with `--role user` or `--role admin`:

```sh
./_build/tempest-make-invite --role user
```

Admins can install globally; users can install packages privately for
themselves. User uploads are private to the installer; a global install
requires the admin role.

### `unshare` denied / sandbox will not start

The sandbox launcher creates mount, PID, network, IPC, UTS, cgroup, and
sysvsem/fs/file namespaces and needs `CAP_SYS_ADMIN`, `CAP_NET_ADMIN`, and
`CAP_MKNOD` on the launcher binary. Common causes:

- `tempest-sandbox-launcher` lost its file capabilities (copied without them,
  or installed on a filesystem mounted `nosuid`). Check:

  ```sh
  getcap /opt/tempest/latest/tempest-sandbox-launcher
  ```

  It should report `cap_sys_admin,cap_net_admin,cap_mknod=ep`. Re-run
  `sudo env PATH="$PATH" HOME="$HOME" make install` or set the capabilities
  with `setcap`.
- The service is running in a container/VM whose seccomp or LSM policy blocks
  `unshare`/`pivot_root`/`mount`. The sandbox has no user-namespace fallback;
  nested/restricted environments must permit these calls.
- The systemd unit must keep `ProtectControlGroups=no` and `PrivateTmp=no` (the
  generated unit does); editing them back to `yes` breaks `CLONE_NEWCGROUP` or
  the pivot-root mount layout. It must also **not** set `NoNewPrivileges=yes`:
  that makes the kernel ignore the launcher's file capabilities on exec, so
  namespace/mount/cgroup setup and disk quotas fail. The generated unit omits
  it; an old unit kept across an upgrade (or re-added by hand) must be
  reinstalled with `sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force`.
- The server must run as the unprivileged `sandstorm` user; file capabilities
  apply to that user. Never run the server as root.
- Live resource usage shows "Live cgroup usage is unavailable ... showing
  configured limits" and the grain's debug log has a launcher warning about
  `cgroup v2 setup failed`. Under the systemd unit the server log also has
  `cgroup v2 systemd delegation not available` at startup when the systemd
  delegation is missing. The unit needs `Delegate=yes` and
  `DelegateSubgroup=supervisor` (systemd 254 or newer), so systemd should own
  `/sys/fs/cgroup/system.slice/tempest.service` for `sandstorm:sandstorm`, the
  service's `/proc/<MainPID>/cgroup` should end in
  `/system.slice/tempest.service/supervisor`, and the server enables `cpu`,
  `memory`, and `pids` there at startup. Check with
  `systemctl cat tempest.service`, `cat /proc/$(systemctl show -p MainPID
  --value tempest.service)/cgroup`, and
  `ls -ld /sys/fs/cgroup/system.slice/tempest.service`; an old unit preserved
  across an upgrade must be reinstalled with
  `sudo env PATH="$PATH" HOME="$HOME" make install ARGS=--force` and the
  service restarted. Outside systemd (sysvinit, direct launcher tests) the
  launcher uses `/sys/fs/cgroup/tempest`; check
  `ls -ld /sys/fs/cgroup/tempest` (owner `sandstorm:sandstorm`, mode 0755) and
  re-run `sudo env PATH="$PATH" HOME="$HOME" make install`, which creates the
  directory and delegates the `cpu`, `memory`, and `pids` controllers there.
  Existing running grains keep running without limits until restarted.

Diagnose with the privileged suite (installed layout required):

```sh
sudo -u sandstorm -g sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox
```

### MongoDB version mismatch during import

`_build/sandstorm-import-tool export` fails to connect or read data when the
source Sandstorm database is still on MongoDB 2.6. Current Sandstorm requires
MongoDB 7; run `sandstorm migrate-mongo` on the Sandstorm host first. The import
tool cannot read a pre-migration 2.6 data directory directly. Also verify
`--mongo-host`, `--mongo-port` (default 6081), and `--passwd-file` match the
source install.

## Other common failures

- **HTTPS does not start:** no certificate pair, stored cert, or valid ACME
  configuration (the server logs the reason). `HTTPS_KEY_FILE` must have no
  group/other permission bits or startup refuses. Certificate files require
  `BASE_URL` to be `https`.
- **403 on every request behind a proxy:** set `TRUST_PROXY=true` and make sure
  the proxy forwards the public `Host` or `X-Forwarded-Host`; without it host
  validation rejects the proxy's host. See [TLS](tls.md).
- **Forged/hostile `Origin` 403:** expected for a cross-origin `/_capnp-api`
  request; browsers must reach the root origin.
- **`tempest backup` warns "copying live data":** no server answered
  `control.sock`; the service is stopped or the CLI is run as a different user
  than the server. Run it as `sandstorm` while the service is running, or stop
  the server and accept a cold copy.
- **`tempest restore` refuses:** the systemd service is active (stop it first),
  or the target database exists and `--force` was not passed.
- **Email not delivered:** `SMTP_HOST`, `SMTP_PORT`, and `SMTP_USERNAME` must
  all be set; implicit TLS on port 465 is not supported; in demo mode all email
  is disabled. The admin SMTP test reports the relay's error verbatim.
- **Inbound SMTP connection refused or 550/451:** check `INBOUND_MAIL_DOMAIN`
  is set and `INBOUND_EMAIL_ENABLED` is not explicitly false; the listener binds
  `INBOUND_SMTP_LISTEN` (default `127.0.0.1:2525`) and only starts at server
  start, so restart after changing the domain, bind address, or TLS files. The
  admin **Inbound mail** page (`/admin/mail`) shows the configured and bound
  listener address, TLS mode, whether the listener is running, the last
  start/stop records and any TLS configuration error. Disabling inbound mail on
  that page stops the listener immediately; enabling it starts the listener
  with the current settings. A
  550 means the recipient domain is not served or the local part is unknown,
  revoked, or disabled (all indistinguishable); a 451 is temporary (rate limit
  or storage failure) and the upstream MTA should retry. 552 is the 25 MiB or
  100-recipient limit. Tempest does not validate SPF/DKIM/DMARC, so configure
  that on the upstream MTA.
- **Server exits with database newer error:** the binary is older than the
  database schema (`ErrDatabaseNewer`). Upgrade the binary; do not edit the
  schema version. Restore a pre-upgrade backup if you must go back.
- **Read-only file problems after `make install`:** the `sandstorm` user must
  own `<localstatedir>/sandstorm` and write to `<tempdir>`
  (and the service's `ProtectSystem=strict` `ReadWritePaths` must include both).
  Both directories must be owned by the service user (or traversable/writable
  as appropriate). Fix with
  `sudo install -d -m 0755 -o sandstorm -g sandstorm <localstatedir>/sandstorm` and
  `sudo install -d -m 0700 -o sandstorm -g sandstorm <tempdir>`,
  or re-run `make install` (which repairs `<tempdir>` and `/sys/fs/cgroup/tempest`
  but deliberately leaves the data directory alone).
- **Market says "could not read installed apps" (or `listPackages` /
  `AccountPackages: disk I/O error: permission denied`):** SQLite spilled a
  query to a temporary file. Under `ProtectSystem=strict` the root filesystem,
  including `/tmp` and `/var/tmp`, is read-only; only the unit's
  `ReadWritePaths` are writable. The server points `TMPDIR` and
  `SQLITE_TMPDIR` at `<tempdir>` for this reason, so make
  sure `<tempdir>` exists, is owned by the service user,
  and is listed in `ReadWritePaths` (the unit installed by `make install`
  already does this), then reinstall and restart the service.
- **Demo mode data disappearing:** that is the configured reset; check
  `DEMO_MODE`, `DEMO_RESET_INTERVAL`, and `DEMO_KEEP_ACCOUNTS`. A running
  `tempest backup` suppresses a reset while it holds `backup.lock`.
- **Imported users must log in again:** expected; sessions are not imported.

For a refusal with a specific error, check `GET /health` (database liveness),
the journal, and the per-grain debug log. The source tree's
`doc/plan-steps/` Implementation notes record known gaps and design decisions.