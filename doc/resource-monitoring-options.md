# Resource monitoring options

This document lays out options for monitoring memory (and secondarily CPU/PID)
usage at three levels:

1. the Tempest server process itself;
2. the hosted applications (grains) running under the server;
3. the client-side interface split between components Tempest itself serves
   (the shell) and components the hosted applications bring (the grain UI in
   its iframe).

It describes what the tree already measures, what is measurable from the
server, what is only measurable in the browser, and the realistic options for
each with trade-offs. The third level is the hard one: the browser does not
report per-origin or per-iframe memory to a web page, so "client interface
memory" needs an explicit decision about whether to self-instrument, co-operate
with apps, or use browser-control tooling on the client.

## What exists today

Relevant facts in the tree (useful as a baseline for any option below):

- **Single server process.** `tempest` is one Go process started by
  `tempest.service` (`internal/make/service.go`). It serves the shell static
  assets, the `/_capnp-api` websocket, the `ui-<grainID>.<root>` app proxy,
  admin pages, TLS, the SQLite database, and supervises grain containers. All
  of the server's memory is therefore in one process image.
- **Per-grain cgroups v2.** The sandbox launcher creates
  `/sys/fs/cgroup/tempest/<grain-id>` and moves the grain into it before
  unsharing the cgroup namespace (`c/sandbox-launcher.c`,
  `internal/server/cgroup/cgroup.go`). Limits are `memory.max`, `cpu.max`,
  `pids.max` (defaults `MEMORY_MAX=2147483648`, `CPU_MAX=50000 100000`,
  `PIDS_MAX=512`; per-grain overrides on `/admin/grains`), plus
  `memory.oom.group=1`. The cgroup contains the whole grain stack: sandbox
  init, `tempest-grain-agent`, `sandstorm-http-bridge`, and the app process.
- **What the shell reads today.** `cgroup.ReadUsage` reads `memory.current`,
  `memory.max`, `cpu.stat` (`usage_usec`), `cpu.max`, `pids.current`,
  `pids.max`, and (since M9-02) the optional `memory.peak`, the `memory.stat`
  breakdown (`anon`, `file`, `kernel`, `slab`, `sock`, `shmem`) and the
  running `memory.events` counters (`high`, `max`, `oom`, `oom_kill`).
  `UiView.Controller.getUsage @13` (`capnp/external.capnp`,
  `internal/server/main/viewcontroller.go`) returns those plus disk fields and
  a sample timestamp; it is owner-or-admin only. The shell polls it every 5 s
  while a grain is focused and renders a Resource usage panel
  (`internal/browser/main/view.go`), adding peak, breakdown and limit-hit
  rows when those values are non-zero. `ReadOOMEvents` reads `memory.events`
  on container exit only (`internal/server/container/container.go`).
- **Nothing measures the server process or the browser.** There is no
  `/metrics` endpoint, no pprof handler, no self-memory accounting, and no
  client telemetry. `/health` is the only operational endpoint.
- **Server-side memory that can grow per grain or per client:**
  - `ContainerSet.rings`: one debug-log ring per grain that has run, bounded
    per ring to 1000 lines / 256 KiB (`internal/server/logging/ring.go`), but
    the number of rings grows with the number of grains seen since start.
  - `serverState.grainSessions`: cached web sessions per (user session, grain,
    tab, permissions digest, base path, user agent, language). Entries are
    dropped on grain restart/trash/delete but there is no idle eviction, and
    there is no idle container shutdown yet (see the TODO in
    `internal/server/main/containerset.go`).
  - Open `/_capnp-api` websockets and `ui-*` HTTP proxy requests, each with
    capnp/HTTP buffers. Messages are capped at 16 MiB with a 64 MiB traversal
    limit (`M6-06`), but connection count is not bounded per account.
  - Per-grain in-memory `powerbox`, watch, email limiter and stay-awake state.
- **Client split.** The Tempest-managed shell is `index.html`,
  `wasm_exec.js`, `webui.wasm` (about 2.3 MB on disk), `style.css` and icons,
  all embedded in the Go binary (`internal/server/embed`, served by the root
  host's `http.FileServer`), running in the browser on the root origin. Hosted
  app UIs run in cross-origin iframes on `https://ui-<grainID>.<root>`
  (`viewGrainIframe` in `internal/browser/main/view.go`), served by the app
  through Tempest's reverse proxy (the `ui-` host route in
  `internal/server/main/server.go`). The shell and each grain iframe have
  different origins.

## Measurement boundaries and caveats

Before choosing options, be explicit about which kind of "memory usage" is
meant:

| Layer | Where memory lives | Who can read it |
|---|---|---|
| Server process | `tempest` Go process | Server (self), host/operator via `/proc`, systemd cgroup |
| Grain process group | Grain cgroup processes (init, agent, bridge, app) | Server via `memory.*` files; host via cgroup/proc |
| Server cost of serving the shell | `tempest` process | Server (counters, sampled Go profiles) |
| Server cost of proxying an app UI | `tempest` process | Server (per-host counters, sampled profiles) |
| Browser memory of the Tempest shell | Browser renderer, shell origin | Shell itself (Go/wasm memstats, JS APIs); browser tooling |
| Browser memory of an app iframe | Browser renderer, `ui-*` origin | Only browser tooling or the app itself; **not the shell** |

Practical caveats:

- **cgroup `memory.current` includes page cache.** It is the charge for anon
  pages, file cache, kernel/slab/socket memory, etc. Under pressure the kernel
  reclaims cache, so a high `memory.current` is not all unreclaimable. Use
  `memory.stat` (`anon`, `file`, `kernel`, `slab`, `sock`, `shmem`,
  `file_mapped`, `active_anon`, `inactive_anon`, ...) to separate them, and
  `memory.peak` (when the kernel exposes it) for the high-water mark.
  `memory.events` (`high`, `max`, `oom`, `oom_kill`, `oom_group_kill`) says
  whether limits were hit.
- **Summing grains != host usage.** Shared page cache and kernel memory are
  not additive across cgroups; add the server's own cgroup/service memory
  separately. For process-level numbers, PSS from `smaps_rollup` avoids
  double-counting shared pages; RSS does not.
- **Go heap != RSS.** `runtime.MemStats`/`runtime/metrics` describe the Go
  heap and runtime spans; RSS includes cgo, page cache, stacks, and memory
  returned or not returned to the OS. Report both and their trend; don't
  equate `HeapAlloc` with process memory.
- **The browser will not split shell vs iframe for you.** Cross-origin iframes
  are separate documents; the shell cannot touch their JS heap or DOM. Even at
  the OS level, Chromium's default site isolation keys processes by *site*
  (scheme + eTLD+1), so `example.com` and `ui-<id>.example.com` often share a
  renderer process unless origin-keyed agents are used. Firefox and Safari
  differ. Any "app iframe memory" number from the browser is therefore a
  tooling-level measurement, not something the platform can query from inside
  the page.
- **Go's WASM heap is not the browser's renderer memory.** The shell can
  measure its own Go runtime heap/linear memory and DOM counts, but the
  renderer also holds JS wrapper objects, styles, layout and the iframes'
  documents. `performance.memory` is Chromium-only, coarse, and measures the
  current realm's JS heap; it is not available in Firefox/Safari.

## 1. Monitoring the server itself

### S1. Host/operator-level, no code (baseline)

Read the service's cgroup and process directly.

```sh
# systemd service cgroup (unit name from internal/make/service.go)
cat /sys/fs/cgroup/system.slice/tempest.service/memory.current
cat /sys/fs/cgroup/system.slice/tempest.service/memory.stat
cat /sys/fs/cgroup/system.slice/tempest.service/memory.events
systemctl status tempest
systemd-cgtop

pid=$(systemctl show -p MainPID --value tempest)
grep -E 'VmRSS|VmHWM|Threads' /proc/$pid/status
grep -E '^(Rss|Pss|Private)' /proc/$pid/smaps_rollup
```

- **Pros:** zero code, works today, catches the server being killed/leaking or
  the service cgroup approaching a host limit; PSS is the honest process
  number.
- **Cons:** no Tempest-specific labels (grains, websockets, sessions, rings),
  no history, no in-process heap/GC view; requires shell access to the host.
  `systemd-cgtop` aggregates other services unless filtered.

### S2. In-process self-metrics endpoint or CLI (recommended core)

Add a small read-only collector in the server that reports, on demand and/or
on a timer:

- **Process:** RSS/VmHWM/PSS from `/proc/self/status` and
  `/proc/self/smaps_rollup`, plus the service cgroup's `memory.current` when
  available.
- **Go runtime:** `runtime.ReadMemStats` (`HeapAlloc`, `HeapInuse`,
  `HeapIdle`, `HeapReleased`, `StackInuse`, `Sys`, `NextGC`, `NumGC`) and
  selected `runtime/metrics` (`/memory/classes/heap/objects:bytes`,
  `/memory/classes/heap/unused:bytes`,
  `/memory/classes/heap/released:bytes`,
  `/memory/classes/heap/stacks:bytes`, `/memory/classes/total:bytes`,
  `/gc/heap/allocs:bytes`, `/gc/heap/goal:bytes`,
  `/sched/goroutines:goroutines`).
- **Tempest accounting:** open containers, cached `grainSessions` entries,
  total debug-ring bytes and ring count, open `/_capnp-api` websockets, active
  `ui-*` requests, per-grain cgroup total `memory.current`/`memory.peak`, and
  cumulative `oom_kill` counts from container exits.

Transport choices (pick one; all can reuse the same collector):

- **CLI + JSON:** a `tempest stats` command that talks over the existing local
  control socket (`config.ControlSocket`, `internal/server/main/control.go`)
  and prints JSON or a table. Keeps the network surface at zero and matches
  the existing `tempest logs`/`tempest backup` pattern. Good for scripts and
  tests; not directly scrapable by Prometheus.
- **Admin page:** a `/admin/resources` (or a section on `/admin/grains`)
  server-rendered page behind admin auth, with an in-memory ring of recent
  samples (e.g. one sample/10 s for the last hour) so operators see a trend
  without adding an external stack. Cheap and consistent with `/admin/apps`,
  `/admin/grains`, `/admin/audit`.
- **Prometheus text endpoint:** `GET /metrics` in text exposition format
  (hand-written is ~100 lines; `go.mod` has no Prometheus dependency yet), or
  JSON. If exposed over the network, bind it to a separate loopback/admin
  listener via a setting (e.g. `METRICS_LISTEN=127.0.0.1:9090`) or require
  admin session auth; never serve it unauthenticated on the public root host.
  Grain ids/titles are sensitive enough to keep it admin/operator-only.

- **Pros:** one collector answers "how much memory is the server using, how
  much is Go heap, how much is caches/sessions/rings, and is it growing?";
  zero external dependencies; can back both CLI and admin page.
- **Cons:** it still cannot attribute Go allocator memory to individual
  requests precisely; explicit accounting (ring bytes, session counts) plus
  sampled profiles (S3) covers that. Requires a code change and tests.

### S3. Go profiling (pprof / runtime/trace), debug-gated

Register `net/http/pprof` on a loopback-only listener or an authenticated
admin route (or the unix control socket), gated by an env setting. Use it for
leak hunts, not continuous monitoring. Heap profiles answer "what allocated
this"; `runtime/trace`/CPU profiles answer CPU attribution. Wrap request
handlers and container RPC loops with `pprof.Do` labels
(`component=shell|capnp-api|grain-proxy|container-rpc`, `grainID=...`) so heap
and CPU samples can be split by the same categories used in section 3.

- **Pros:** standard Go tooling; exact allocation sites; labels give
  coarse per-component attribution in one process.
- **Cons:** sampling overhead (enable on demand); heap profiles are sampled
  (default ~512 KiB), not exact; debug endpoints are sensitive (bind local or
  admin-gate; do not expose on the public root host). Does not measure the
  browser.

### S4. External monitoring stack

`node_exporter` + `systemd_exporter` (or `cadvisor`) + `process_exporter`, plus
a textfile-collector script that runs the S2 CLI or reads grain cgroups to
export per-grain series. Prometheus/Grafana handle history, alerting and
dashboards; Tempest adds the grain/component labels.

- **Pros:** mature alerting/dashboards, no new server UI; ideal if the host
  already runs Prometheus.
- **Cons:** another service to secure and operate; reading `/sys/fs/cgroup/tempest`
  needs permissions; without S2, labels are limited to the service and PIDs
  and grain cgroups are only visible as paths. The textfile collector cannot
  tell which grains are running unless it scans the cgroup directory or calls
  Tempest.

## 2. Monitoring hosted applications (grains)

### A1. Extend the existing per-grain usage path (low effort, high value)

The shell already polls `getUsage` and renders memory/CPU/PIDs/disk. Extend
`cgroup.ReadUsage` and `GrainUsage` with:

- `memory.peak` (high-water mark since cgroup creation, when present);
- `memory.stat` breakdown (`anon`, `file`, `kernel`, `slab`, `sock`, `shmem`);
- `memory.events` counters (`high`, `max`, `oom`, `oom_kill`) while running,
  not only on exit;
- a `sampledAt` timestamp and an `available` reason (no cgroup v2 vs container
  stopped);
- optional memory pressure (`memory.pressure` PSI `some avg10/avg60/avg300`)
  if present on the host.

Keep it owner-or-admin and keep the 5 s poll for the focused grain. The shell
panel can show "current / peak / max" and a "limit hit" note when
`memory.events.max` or `oom_kill` is non-zero.

- **Pros:** tiny change, reuses the existing capnp method and shell panel;
  gives immediate visibility into whether a grain is near its limit or
  thrashing.
- **Cons:** no history; only the focused grain is polled; only owner/admin can
  see it; still counts page cache in `memory.current` unless the breakdown is
  shown.

### A2. Server-side periodic sampler and history (recommended add-on)

Add a goroutine (alongside the existing disk-quota size check) that every
10-15 s iterates the *running* containers in `ContainerSet` and reads their
cgroup files (`memory.current`, `memory.peak`, `memory.stat` anon/file,
`memory.events`, CPU/PIDs), keeping a small bounded ring per grain (e.g. 120
samples = 30 min). On container exit, `container.reportCgroupExit` already
reads `memory.events` before `cgroup.Remove`; also record the last
`memory.current`/`memory.peak` there so the final sample survives the cgroup's
deletion. Expose the series through `AdminSession`/admin page/`tempest stats`,
and optionally a rolling "last 30 min" sparkline in the grain usage panel.

Implementation notes:

- Iterate tracked containers (`state.containers.containersByGrainID`) rather
  than globbing the directory, so you only touch live grain cgroups and know
  the grain IDs; `cgroup.ReadUsage` already validates IDs and degrades
  gracefully when the cgroup is absent.
- Skip missing directories without logging noise (container exiting race).
- Keep the history in memory attached to `ContainerSet`; cap total bytes
  (e.g. 1 KiB per grain) so history itself cannot become the leak. Drop the
  history on trash/purge like `deleteRing`.
- Optional totals: aggregate by app/package id and server total (sum of
  running grain `memory.current`, clearly labelled as charged memory, not
  host RSS).

- **Pros:** one sampler gives every grain's memory history, not just the one
  focused tab; catches spikes between shell polls; captures final peak/OOM
  state before cleanup; low overhead (a few small file reads per running
  grain every ~10 s).
- **Cons:** code change plus tests; ring history is lost on server restart;
  in-memory history is not a long-term time series (pair with S4/Prometheus
  for retention). Must be careful to read `memory.peak` only if present on the
  kernel (fall back to tracking the max of observed `memory.current`).

### A3. Admin overview and per-app grouping

Add a read-only "Resources" view for admins (either a tab on `/admin/grains`
or `/admin/resources`) listing running grains with current/peak/limit memory,
CPU, PIDs, disk, OOM count, sorted by current or peak, with totals and a
grouping by app/package. This complements A2: admins currently only see limits
on `/admin/grains` and per-grain usage only inside the user shell.

- **Pros:** one place to answer "which grain/app is using all the memory?";
  server-rendered, no new client work; consistent with the admin panel.
- **Cons:** no browser-side/client-side information; admin-only; needs the A2
  sampler (or on-request reads) to avoid N file reads per page view.

### A4. Process breakdown inside a grain (best-effort)

The grain cgroup contains sandbox init, the grain agent, `sandstorm-http-bridge`
and the app. If you need to distinguish the app from the bridge/agent, read
`cgroup.procs` for the grain cgroup (host PIDs), then
`/proc/<pid>/smaps_rollup` (PSS) and `/proc/<pid>/cmdline` per process. Sum PSS
(not RSS) for a non-double-counted breakdown. All processes run as the server
uid, so the server can read these files. Handle ESRCH races as processes exit.

- **Pros:** tells whether the app itself or the HTTP bridge/agent is the
  memory hog; works without app cooperation.
- **Cons:** per-process scan of `/proc` is heavier than cgroup reads; PSS is
  only meaningful when summed correctly; short-lived processes can be missed;
  kernel threads/namespace details are not interesting; still does not split
  the app's *server* memory from the *client* UI (the app process is the
  server side).

### A5. Limit/threshold alerts and soft limits

Log/alert when a grain's `memory.events` `max`/`high` increments or when
`memory.current` crosses a percentage of `memory.max`; rate-limit per grain.
Optionally set `memory.high` (soft throttle/reclaim) as a policy, not just
monitoring. This requires A1/A2 data; OOM kills are already logged via
`memory.events` in `container.reportCgroupExit`.

- **Pros:** turns monitoring into early warning before the OOM killer or the
  2 GiB default limit; operator can raise overrides on `/admin/grains`.
- **Cons:** thresholds need tuning per app; `memory.high` changes app behavior
  (throttling) and is a policy change, not just monitoring; noisy alerts if
  based on cache-inclusive `memory.current`.

## 3. Client interface components: Tempest shell vs hosted app UI

This is the split the question asks about, and it has two axes that should
not be conflated:

- **Browser memory:** the renderer memory used by the Tempest shell (root
  origin) vs by each app's iframe (`ui-<grainID>` origin).
- **Server memory cost of serving those interfaces:** the `tempest` process
  handling the shell's static assets/websocket vs proxying the app's HTTP
  requests. The app's own *server-side* work is its grain process and is
  already measured by the grain cgroup (section 2), not by client tooling.

What is currently measurable, and options:

### C1. Shell self-instrumentation (Tempest-managed side only) — recommended

The shell is Go/WASM (`internal/browser/main`, `cmd/webui`). It can measure
itself and report a small diagnostic record to the server:

- **Go runtime:** `runtime.ReadMemStats` (HeapAlloc, HeapInuse, HeapReleased,
  Sys, NumGC) sampled on a timer (e.g. every 30 s) or on demand, not every
  frame. In WASM, `Sys`/linear memory reflects the Go heap's wasm memory
  pages, which is a useful proxy for the shell's JS/wasm footprint.
- **Browser realm:** `performance.memory` when present (Chromium-only;
  `usedJSHeapSize`/`totalJSHeapSize`; coarse and subject to privacy
  precision reduction) — report `null` otherwise rather than guessing.
- **Shell state:** DOM node count (`document.querySelectorAll('*').length`),
  number of open grain entries and iframes rendered (the model already knows
  them), and optionally navigation/resource timing sizes for the shell's own
  same-origin assets.
- **Plumbing:** a new capnp method on `ExternalApi` (or a small method on the
  existing user session) called only when a diagnostics flag/setting is on,
  or piggybacked on an existing poll; the server keeps the latest record per
  connection/session with a bounded map and exposes it admin-side. Do not send
  page content, only counters and byte sizes. Gate it behind an admin setting
  (e.g. `SHELL_TELEMETRY=1`) or a shell query parameter so it is opt-in and
  cheap.

- **Pros:** the only way for the shell to report *its own* browser memory;
  cheap and private (counters only); works in every browser for the Go heap
  and DOM counts; zero app cooperation. Also lets the server relate "open
  grain tabs" to its own `grainSessions`/websocket memory.
- **Cons:** measures the Tempest shell origin only; cannot see into
  cross-origin app iframes; `performance.memory` is Chromium-only and
  approximate; Go's wasm memory does not include iframe DOM/layout. It is a
  diagnostic estimate, not an accounting boundary.

### C2. Cooperative app-side probe (hosted-app-managed side, opt-in)

Define an optional postMessage protocol/SDK snippet that an app's UI can
include: the shell posts `{type:"tempest:memory-probe", id}` to each grain
iframe's exact origin, and an instrumented app replies with its own
`performance.memory` (when present), DOM/worker counts, or app-defined memory
metrics. The shell validates the event origin against the grain's `ui-`
origin (the powerbox code in `internal/browser/main/powerbox.go` already
models this pattern) and forwards the reply to the server/admin diagnostics.

- **Pros:** gives per-iframe numbers on the app side for apps that opt in;
  explicit and same-origin-respecting; useful for app authors and for the
  test app/e2e.
- **Cons:** apps are untrusted and can lie or be slow — treat it as
  diagnostics only, never enforcement (enforcement remains the grain cgroup
  and any client-side limits you choose to impose in the shell); legacy apps
  report nothing; `performance.memory` availability is browser-dependent, so
  most apps can only count their own DOM/objects unless they add an SDK or
  `performance.measureUserAgentSpecificMemory` (see C5). This is a
  protocol/API addition, not a transparent measurement.

Do **not** rely on proxy-side HTML/JS injection to instrument apps: rewriting
app HTML breaks CSP nonces/SRI and integrity assumptions, and apps own their
markup. An experiment limited to `cmd/test-app` or an e2e double is fine for
testing the protocol.

### C3. Browser-control tooling (CDP / Playwright / WebDriver) — true split, diagnostic

For a browser you control (CI, e2e, or an operator-run diagnostic session),
use Chrome DevTools Protocol or Playwright to measure actual renderer memory
per frame/target:

- `Target.getTargets` / Playwright pages & frames: cross-origin iframes appear
  as separate targets when out-of-process iframes (OOPIF) are in use; attach
  and call `Performance.getMetrics` for `JSHeapUsedSize`, `JSHeapTotalSize`,
  `Nodes`, `Documents`, `LayoutCount`, and `Memory.getDOMCounters`; use
  `SystemInfo.getProcessInfo` for renderer PIDs.
- If the shell and a grain iframe share one renderer process (default
  site-keyed isolation for subdomains), separate per-target numbers may not
  exist; use execution-context/heap snapshots per frame, or note the limit.
- With `Origin-Agent-Cluster: ?origin` on Tempest's responses (an experiment
  to evaluate, not a default), supporting browsers may give each origin its
  own agent cluster/process, making task-manager/OS-level attribution
  meaningful — but it costs a process per grain UI and has browser-behavior
  side effects; test with real apps before considering it.
- Add a small documented harness/e2e test (Playwright or CDP script) that
  loads the shell, opens a test-app grain, and reports shell vs iframe JS heap
  and DOM counts. It can run in CI as a regression check for shell bloat
  (the WASM module is a single ~2.3 MB artifact, so a size/heap budget is
  natural).

- **Pros:** the only way to get genuine browser-side per-frame memory without
  app cooperation; excellent for development, CI, and diagnosing a specific
  browser session; can also sample OS `/proc/<renderer-pid>/smaps_rollup` on a
  controlled Linux client.
- **Cons:** requires control of/instrumentation in the browser; not passive
  production monitoring for arbitrary users; CDP is Chromium-specific
  (Firefox has its own remote protocol; Safari Web Inspector); per-context
  attribution is approximate when frames share a renderer; a diagnostic tool
  is not an end-user feature.

### C4. Browser extension / managed-client agent

In managed environments, a browser extension with `debugger` (and, where
available, process/task APIs) can run the same CDP measurements on every
Tempest tab and report per-origin renderer memory to the server. On a
controlled Linux client, an agent can read `/proc/<renderer>/smaps_rollup` and
map renderer processes to URLs via browser internals/DevTools.

- **Pros:** continuous per-client, per-origin measurements at fleet scale.
- **Cons:** high deployment/permission cost; browser-specific and fragile;
  privacy/consent issues; the server cannot require it; data is reported by
  the client and untrusted. Only worth it for a managed fleet with an existing
  extension/agent platform.

### C5. `performance.measureUserAgentSpecificMemory()` (experimental)

Chromium exposes `performance.measureUserAgentSpecificMemory()`, which returns
a breakdown by URL/scope (window, iframe, worker) — genuinely useful for the
split — but only in a cross-origin-isolated context (`Cross-Origin-Opener-Policy:
same-origin` and `Cross-Origin-Embedder-Policy: require-corp`), and cross-origin
iframes must opt in with CORP/CORS to remain loadable. Enabling COEP on the
shell would break or require changes to arbitrary hosted apps, so this is only
viable as an opt-in diagnostic mode or a future platform contract where apps
ship COEP/CORP-compatible responses. Firefox/Safari lack it.

- **Pros:** standard-ish API that reports per-iframe/worker breakdown without
  a browser extension.
- **Cons:** COOP/COEP compatibility burden on every hosted app; Chromium-only;
  experimental and coarse; not suitable as a default platform setting without
  an app compatibility story.

### C6. Server-side attribution of interface serving cost — recommended with C1

Even without browser memory, the server can attribute its *own* memory and
work to the two interface sides:

- Wrap the root-host static/shell routes, `/_capnp-api`, and the `ui-`
  reverse-proxy route with counters: active requests/websockets, request and
  response bytes, capnp frame counts/bytes, per-grain proxy request counts and
  in-flight streams (backups, uploads, `spk` installs).
- Label handlers and the container RPC loop with `pprof.Do` labels
  (`component=shell|capnp-api|grain-proxy`, `grainID`) so heap/CPU profiles
  (S3) can be split by interface side; keep explicit byte/count accounting for
  the known caches (`rings`, `grainSessions`, websocket read/write buffers).
- Combine with C1's reported open-tabs count to show server memory per open
  tab/session, and with A2's per-grain cgroup usage so an admin view can say:
  "shell assets + websocket: X MB server heap, Y connections; grain N app
  proxy: Z requests, app process cgroup: M MB; shell-reported heap: H MB
  (browser)".
- Note the honest limit: Go allocator attribution is sampled and buffers can
  be shared/pooled; a request's transient memory is usually tiny compared to
  the shell's static embed and app process cgroup, so the server-side split is
  mostly about connection/session/cache growth, not per-page rendering.

## Recommendation

A phased combination that keeps the platform honest and avoids invasive
browser requirements:

1. **Immediate, no code:** document/use S1 (service cgroup + `/proc` +
   `smaps_rollup`) in `doc/troubleshoot.md`; operators can already see the
   server and per-grain cgroup usage.
2. **Core server/grain monitoring:** implement S2 (one collector: Go memstats
   + `/proc` self + Tempest counters) exposed via `tempest stats` over the
   control socket and/or an admin-only `/admin/resources`; extend A1
   (`memory.peak`, `memory.stat`, running `memory.events`) and A2 (bounded
   per-grain sampler/history captured before `cgroup.Remove`), plus A3 admin
   overview. Add S4/Prometheus export (or a textfile script around the CLI) if
   the host already has a monitoring stack.
3. **Interface split, server side:** add C6 counters + pprof labels and C1
   shell self-report (Go wasm memstats/DOM/open-tab counts) behind an admin
   setting. Together these give a defensible "Tempest shell vs hosted app"
   split for everything Tempest can observe: server memory attribution and
   shell-origin browser heap reported by the shell itself.
4. **Interface split, app iframe side:** ship the C2 cooperative protocol for
   apps that want to report, and a C3 CDP/Playwright diagnostic/e2e harness
   for operators and CI. State plainly in the docs that the browser does not
   allow the server or shell to read a cross-origin app iframe's memory;
   per-iframe browser memory is only available through cooperation (C2),
   browser control (C3/C4), or an experimental COI mode (C5).

Sensible default metrics/limits: sample cgroups every 10-15 s (tiny read
cost), sample the shell's own memstats every 30 s (not per frame), keep
history bounded (e.g. 120 samples per grain, latest record per websocket),
redact/omit grain titles from metrics if the endpoint is not admin-only, and
keep all write endpoints CSRF-protected and admin-only as the existing admin
panel does.
