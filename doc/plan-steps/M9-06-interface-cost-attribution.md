# M9-06 - Server-side per-interface cost attribution

Milestone: M9 - Resource monitoring
Plan item: M9.6 (option C6 from `doc/resource-monitoring-options.md`)
Depends on: M9-01 (snapshot/metrics transport), M9-04 (admin Resources page)
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

Tempest serves two client-interface sides from one process: the Tempest shell
(root host: static assets, `/_capnp-api` websocket, and root-host JSON/admin
routes) and hosted app UIs (`ui-<grainID>.<root>` reverse-proxied by
`ServeApp` in `internal/server/main/app.go` via `internal/server/main/server.go`).
The request router is built in `server.Handler()` and wrapped by
`checkExternalHost`, `languageOverride`, and `dispatchBearerToken`
(`host.go`, `i18n.go`, `server.go`). The shell's capnp websocket handler is
the `/_capnp-api` route in `server.go`; it upgrades with
`capnplimit.UpgradeWebsocketHTTP` and serves an `rpc.NewConn` until
`<-rpcConn.Done()`. `ServeApp`/`websession.Handler` handles normal HTTP,
streaming, and websocket upgrades (`pkg/exp/websession/handler.go`), so any
ResponseWriter wrapper must preserve `http.Hijacker`/`http.Flusher`/unwrapping.

`internal/common/capnplimit/websocket.go` implements the capped
`websocketCodec` (`Encode`/`Decode`/`Close`) used for the browser websocket
(and grain stream transports). It currently has no counters. M9-01 added
`resourcemon` and `s.Snapshot()` and `tempest stats`; M9-04 added
`/admin/resources`.

The caveat from `doc/resource-monitoring-options.md`: this measures the
server's own work/memory for serving each interface side, not browser-side
memory; Go allocator attribution via pprof labels is sampled and labels apply
to allocations made by the labeled goroutine.

## Goal

The server counts, per interface category (`shell`, `capnp-api`, `app-proxy`,
`other`), requests, active/in-flight requests, request bytes, response bytes,
and capnp websocket connections/frames/bytes; per-grain app-proxy counters
(bounded); and exposes them in `tempest stats`/Prometheus and on
`/admin/resources` as "server cost of serving interfaces". Request handlers
are wrapped with `runtime/pprof.Do` labels (`component`, `grainID`) so heap/CPU
profiles can later be attributed by interface side. Counters are bounded and
never keyed by unbounded client-controlled labels.

## Requirements

R1. Add interface instrumentation in a new
   `internal/server/main/interfacemetrics.go`:
   - `type interfaceCategory string` constants `shell`, `capnpAPI`,
     `appProxy`, `other`.
   - a bounded `interfaceMetrics` struct with its own mutex:
     - per-category counters `requests uint64`, `active int64` (or uint64
       gauge, decremented), `requestBytes uint64`, `responseBytes uint64`;
     - global capnp counters: `capnpOpen int64` (connections), `capnpInMessages`,
       `capnpOutMessages`, `capnpInBytes`, `capnpOutBytes uint64`;
     - per-grain app-proxy map `map[string]*grainInterfaceCounters` (requests,
       active, request/response bytes), capped (e.g. 1024 entries; requests for
       new grain ids over the cap go to an overflow/`other` bucket, existing
       entries still update; validate grain id shape before keying). Document
       the bound and make it easy to test with a small cap.
   - `classifyInterface(rootHost, host, path string) (interfaceCategory, types.GrainID)`:
     - root host (case-insensitive, `HTTPConfig.externalRequest`/host names
       may include port — compare the same way `validHost` does or use
       `externalRequest` result) + `path == "/_capnp-api"` -> `capnp-api`;
     - root host otherwise -> `shell` (covers shell assets and root JSON/admin
       routes; document that admin/API root routes share this bucket);
     - single-label subdomain `ui-<id>.<root>` with a valid 22-character
       base64url id after `ui-` -> `app-proxy` + grain id;
     - everything else (public sites, token hosts, bad host) -> `other` with
       empty grain id.
   - middleware `func (s *server) observeInterfaces(next http.Handler) http.Handler`:
     - classify each request, increment requests/active (defer decrement),
       wrap `req.Body` with a counting `io.ReadCloser` (if non-nil) to count
       request bytes as `websession`/handlers read it; wrap `w` with a
       counting `http.ResponseWriter` that adds `len(p)` on `Write` (and
       counts nothing extra for hijacked websocket frames; those are counted
       separately by the codec); preserve `http.Hijacker` and `http.Flusher`
       and implement `Unwrap() http.ResponseWriter` so `http.ResponseController`
       and `ws.HTTPUpgrader` work. Ensure `Close` still closes the original
       body.
     - apply pprof labels around `next.ServeHTTP` with `runtime/pprof.Do`:
       `pprof.Labels("component", string(cat), "grainID", string(grainID))`
       (omit/empty grainID for non-app-proxy). This must not change request
       context values visible to handlers in a breaking way (use
       `req.WithContext(ctx)`).
   - in `server.Handler()`, wrap the final returned handler:
     `return s.observeInterfaces(s.checkExternalHost(s.languageOverride(s.dispatchBearerToken(r))))`
     (keep the exact existing wrapping order inside; verify `/health` and
     bearer/token routes still work).

R2. Capnp websocket accounting:
   - add exported atomic counters + `type CodecStats struct { InMessages,
     OutMessages, InBytes, OutBytes uint64 }` and a method
     `func (c *websocketCodec) Stats() CodecStats` in
     `internal/common/capnplimit/websocket.go`. Increment in `Encode`
     (out message + total size written) and `Decode` (in message + frame
     payload bytes; count after size check succeeds, before/after decode —
     pick and document). Use `sync/atomic` or the existing `wlock`; `Decode`
     can run from one reader goroutine per connection, but atomic is simplest.
     Add unit tests in `capnplimit_test.go` (`TestWebsocketCodecStats`)
     using an in-memory RWC + actual `NewWebsocketCodec` encode/decode, plus
     that oversize rejected frames do not increment success counters.
   - in the `/_capnp-api` handler in `server.go`: increment
     `capnpOpen` after upgrade succeeds and decrement `defer` when the
     connection ends; record the codec baseline (0) and on connection end
     (or periodically on close) add its `CodecStats()` deltas to the global
     capnp counters. Expose `capnpOpen` while connected. Do not add per-conn
     unbounded tracking; just add deltas at close (and optionally leave live
     frame bytes as cumulative only).
   - Also count `ui-*` websocket upgrades as normal app-proxy requests
     (active includes the long-lived request while the app websocket is open);
     response bytes for hijacked app websockets are not counted from the
     writer after hijack — document that app websocket frame bytes are not
     instrumented in this step.

R3. Integrate with snapshots and admin page:
   - add `Interfaces InterfaceStats` to `resourcemon.Snapshot` (or a server
     `TempestStats.Interfaces`, choose one and keep JSON stable; define a
     plain JSON-friendly struct in `resourcemon` that `server.Snapshot()`
     fills from `s.interfaceMetrics`). Include per-category fields and
     per-grain app-proxy entries sorted by grain id on output.
   - `tempest stats --format json` includes the interface section;
     `resourcemon.Prometheus` emits:
     - `tempest_interface_requests_total{interface="shell|capnp-api|app-proxy|other"}`
     - `tempest_interface_active_requests{interface="..."}`
     - `tempest_interface_request_bytes_total{interface="..."}`
     - `tempest_interface_response_bytes_total{interface="..."}`
     - `tempest_interface_capnp_connections_open`
     - `tempest_interface_capnp_messages_total{direction="in|out"}`
     - `tempest_interface_capnp_bytes_total{direction="in|out"}`
     - `tempest_interface_grain_proxy_requests_total{grain="<id>"}`,
       `..._active_requests`, `..._response_bytes_total` for tracked grains
       (bounded; label values must be escaped/quoted safely — ids are
       base64url, but still use a helper that escapes `\`, `"`, newline if
       reused).
   - update the M9-04 `/admin/resources` template with an "Interface serving
     cost (server process)" section: counts/bytes/active for shell vs
     capnp-api vs app-proxy vs other, capnp open/messages/bytes, and top
     per-grain proxy counters. Text must note this is server-side cost, not
     browser memory. New `en.json` keys + `go generate`.

R4. Tests (`internal/server/main/interfacemetrics_test.go` and
   `capnplimit_test.go`):
   - `TestClassifyInterface` for root `/`, root `/_capnp-api`, ui-<22char>,
     ui-<bad>, public 22-char label, token-like host, host with port.
   - `TestObserveInterfacesCountsRequestsBytesAndActive`: use a fake `next`
     handler that writes N bytes on different hosts/paths; assert category
     totals, per-grain map, request body bytes (POST with a body), active
     returns to 0 after handler returns (including a handler that panics?
     at least normal + error), response writer wrapper keeps `Flusher`/
     `Hijacker` behavior if underlying supports them (use a test response
     writer implementing them or httptest + assert `Unwrap`).
   - `TestObserveInterfacesGrainMapBounded`: small cap, many distinct grain
     ids -> map stays capped and overflow counted.
   - `TestInterfaceMetricsSnapshotAndPrometheus`: engine counts appear in
     `s.Snapshot()` and Prometheus output with expected metric names/labels.
   - `TestInterfacePprofLabels`: call the middleware and inside next read
     labels from the request context (e.g. `runtime/pprof.ForLabels(ctx)` or
     equivalent available in Go 1.27) and assert `component`/`grainID`; if
     that API is unavailable/awkward, test the label-building helper instead
     and document.
   - `TestWebsocketCodecStats` in `capnplimit`.
   - `TestAdminResourcesShowsInterfaceCosts` in main: seed counters via
     middleware requests, GET `/admin/resources` as admin, assert the section
     labels and numbers; non-admin 403 still holds.

R5. Documentation: update `doc/troubleshoot.md` (or `doc/develop/debugging.md`)
   with a short note on the interface-cost section and the
   `tempest_interface_*` metrics; state the server-side-only boundary. No
   schema change; no new settings. `doc/resource-monitoring-options.md` is
   the design reference; update status wording only if desired.

## Design

Be careful with response wrapping: `websession.Handler` uses
`ws.HTTPUpgrader.Upgrade(req, w)`, which needs `http.Hijacker`; capnp's
`UpgradeWebsocketHTTP` also works on the ResponseWriter. Implement:

```go
type interfaceResponseWriter struct {
    http.ResponseWriter
    m        *interfaceMetrics
    cat      interfaceCategory
    grainID  types.GrainID
}
func (w *interfaceResponseWriter) WriteHeader(code int) { w.ResponseWriter.WriteHeader(code) }
func (w *interfaceResponseWriter) Write(p []byte) (int, error) {
    n, err := w.ResponseWriter.Write(p)
    w.m.addResponseBytes(w.cat, w.grainID, uint64(n))
    return n, err
}
func (w *interfaceResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *interfaceResponseWriter) Flush() { if f, ok := w.ResponseWriter.(http.Flusher); ok { f.Flush() } }
func (w *interfaceResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
    h, ok := w.ResponseWriter.(http.Hijacker)
    if !ok { return nil, nil, errors.New("hijacking not supported") }
    return h.Hijack()
}
```

If a handler uses `http.ResponseController`, `Unwrap()` lets it reach the
underlying writer. Do not implement `io.ReaderFrom` unless you count in it too
(otherwise `io.Copy` falls back to `Write` and is counted).

Request body counting: wrap non-nil `req.Body` in a struct delegating `Read`
and `Close`; read bytes may be consumed by handlers or the HTTP server; count
on each successful `Read`. Content-Length is not a substitute for streamed
bodies; count actual bytes. Do not buffer bodies.

Locking: update counters under a single mutex per request (cheap) or atomics
for hot paths; keep `snapshot()` copying under lock and returning sorted slices.
Never hold the interface mutex while doing I/O or pprof labels.

pprof labels: `runtime/pprof.Do(ctx, labels, fn)` runs `fn` with the labels on
the current goroutine and returns its context; call `next.ServeHTTP(w,
req.WithContext(ctx))`. Labels are recorded on profiles sampled from
allocations in that goroutine; spawned goroutines may need their own
`pprof.Do` (document the sampled/goroutine caveat in comments). Do not add a
pprof HTTP endpoint here (S3 was not selected).

## Steps

1. `internal/server/main/interfacemetrics.go` + tests: classifier, counters,
   middleware, snapshot wiring.
2. `internal/common/capnplimit/websocket.go`: stats + tests.
3. `server.go`: wrap `Handler()` result; add capnp open/close + codec stats
   accounting in `/_capnp-api`; wire `s.interfaceMetrics` initialization in
   `newServer` (safe for `&server{}` unit tests too—nil-safe or lazy init).
4. `resourcemon` snapshot/Prometheus updates; `resources.go` fills them.
5. `admin_resources.go` + template + `en.json` keys (run `go generate`).
6. Docs; run all checks; commit/merge; update `Status:` and `00-index.md`.

## Tests

- `TestClassifyInterface`
- `TestObserveInterfacesCountsRequestsBytesAndActive`
- `TestObserveInterfacesGrainMapBounded`
- `TestInterfaceMetricsSnapshotAndPrometheus`
- `TestInterfacePprofLabels` (or label-helper test)
- `TestWebsocketCodecStats` (capnplimit)
- `TestAdminResourcesShowsInterfaceCosts`
- Existing `/health`, host validation, origin validation, bearer-token, and
  `ServeApp` tests must still pass (the wrapper must not break hijacking,
  streaming, or host checks).

## Legacy import parity

No database schema or column change. The importer and `M7-05a` parity table
are untouched. Interface counters are in-memory runtime state.

## Definition of done

- `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, and
  `scripts/ci-lint.sh` pass (including intlgen for new template keys and
  wasm vet).
- Manual/smoke: `tempest stats --format prometheus` contains the
  `tempest_interface_*` series after loading the shell and an app; the admin
  page shows shell vs app-proxy counts/bytes/active; a normal shell load and
  app iframe request still works (no hijack/streaming regression).
- Commit/merge as `M9-06: ...`; update `Status:` and `00-index.md`.

## Pitfalls

- Wrapping `http.ResponseWriter` can break websocket upgrades (`http.Hijacker`
  lost), streaming flushes (`http.Flusher`), or `ResponseController`; implement
  `Unwrap`, `Hijack`, and `Flush`, and test with real upgrade paths or at
  minimum type-assertion tests.
- Counting via `Write` should not count hijacked bytes; capnp frames are only
  counted through `websocketCodec.Stats()`. App iframe websockets served by
  `websession.Handler` are hijacked and their frames are not counted; say so
  in the admin note/docs rather than inventing numbers.
- Never use the raw request `Host`/subdomain as an unbounded map key; validate
  the grain-id shape and cap the per-grain map. Otherwise a hostile host
  header family can grow the map or blow up Prometheus cardinality. The
  middleware runs after/before host validation? The wrapper is outermost, so
  invalid hosts reach `checkExternalHost` and are still classified `other`
  (not keyed by grain).
- `server` values in unit tests may be `&server{}` with nil maps; make
  `interfaceMetrics` methods nil-safe or initialize lazily so existing tests
  that call `Handler()` on a minimal server do not panic.
- Pprof labels are not a proxy for exact memory attribution; document that
  they are sampled and only label the handler goroutine. Do not add a pprof
  endpoint in this step.
- Prometheus label values must be quoted/escaped; grain ids are base64url but
  the formatter is general. Sort per-grain output by id for deterministic
  tests/output.
- Keep the existing final handler wrapping order (host check, language
  override, bearer token dispatch, router) intact; insert only the outermost
  observer.

## Implementation notes

Implemented as the last step of M9 and of the plan (only `M6-04`, conditional,
and the `M6-07` scope marker remain).

- `internal/server/main/interfacemetrics.go` holds `interfaceCategory`
  (`interfaceShell`, `interfaceCapnpAPI`, `interfaceAppProxy`,
  `interfaceOther`; string values exactly `shell`, `capnp-api`, `app-proxy`,
  `other`), the bounded `interfaceMetrics` struct, `classifyInterface`,
  `validInterfaceGrainID`, `interfacePprofLabels`, `countingReadCloser`,
  `interfaceResponseWriter` and `observeInterfaces`. `classifyInterface` is a
  pure function taking `(rootHost, host, path)`; the middleware reads the host
  through `HTTPConfig.externalRequest` before `checkExternalHost`, so a
  rejected host is still counted as `other` and never used as a map key. Grain
  ids are checked as exactly 22 base64url characters (explicit alphabet check,
  because Go's base64 decoder ignores CR/LF). `Handler()` now returns
  `s.observeInterfaces(s.checkExternalHost(s.languageOverride(
  s.dispatchBearerToken(r))))` with the inner wrapping order unchanged.
- `interfaceMetrics` is a **value field** on `server` (`s.interfaceMetrics`)
  whose maps initialize lazily under its mutex, so a minimal `&server{}` in a
  unit test is safe without `newServer` wiring. The per-grain cap is
  `defaultInterfaceGrainCap` (1024); tests set the unexported `grainCap` field
  to a small value before issuing requests. Requests for a new grain id beyond
  the cap use an overflow counter set; once an id is tracked it keeps updating.
- `resourcemon.InterfaceStats` (new `internal/server/resourcemon/interfaces.go`)
  is added to `resourcemon.Snapshot` as `Interfaces` (JSON key `interfaces`,
  R3's chosen option). It carries the four categories in fixed order, grains
  sorted by grain id, a `grainProxyOverflow` counter set, and capnp totals.
  `server.Snapshot()` fills it from `s.interfaceMetrics.snapshot()`. The
  Prometheus formatter emits the `tempest_interface_*` series listed in R3
  (counter/gauge types as appropriate) with a general label-escaping helper and
  per-grain series sorted by grain id.
- Capnp accounting: `capnplimit.websocketCodec` now has atomic `CodecStats`
  counters and `Stats()`. Encode counts a message on success and the payload
  bytes actually written; Decode counts a frame only after it decoded and
  passed the size/traversal checks (oversize and malformed frames do not
  increment success counters). The `/_capnp-api` handler increments the open
  gauge after a successful upgrade and, on teardown, decrements it and adds
  that connection's cumulative codec stats to the global totals (found with a
  `Stats() capnplimit.CodecStats` type assertion, since the upgrade returns
  `transport.Codec`). Live frame totals therefore appear when a connection
  closes; `capnpOpen` shows it while connected.
- `/admin/resources` gains the "Interface serving cost (server process)"
  section: category table (requests/active/request bytes/response bytes),
  capnp open/messages/bytes bullets, the busiest per-grain proxy rows and an
  overflow line. The per-grain table is capped at 20 rows sorted by requests
  descending (then grain id) while the snapshot keeps up to 1024. Fourteen new
  `admin.resources.*` catalog keys were added to `en.json` via `go generate`.
  The boundary note states these are server-side counts/bytes, not browser
  memory, and that app-proxy websocket frame bytes are not counted.
- `tempest stats` also prints an interface section in the `table` format (R3
  required JSON and Prometheus); its JSON snapshot includes `interfaces`, and
  the Prometheus output carries the `tempest_interface_*` series.
- `doc/troubleshoot.md` documents the section and the metric names (R5; chosen
  over `doc/develop/debugging.md`) and corrects the earlier "Prometheus output
  has no grain identifiers" sentence now that bounded per-grain proxy series
  exist.

Deviations (all small, no requirement dropped):

1. Constants are prefixed (`interfaceShell`, ... rather than bare `shell`); the
   category string values are exactly as specified.
2. `s.interfaceMetrics` is a lazily initialized value rather than a pointer
   initialized in `newServer` (R1's Pitfall allows lazy init/nil-safety).
3. The overflow bucket is exposed in the snapshot JSON and admin page but has
   no Prometheus series of its own (R3 listed only tracked-grain series).
4. `CodecStats` counts Decode after successful decode (the step allowed before
   or after, asking to pick and document).
5. The admin per-grain proxy table shows the top 20 rows by requests; the
   snapshot retains the full bounded set.
6. The request-body wrapper is installed only when `req.Body != nil`; `Close`
   delegates to the original body.

Tests: `TestClassifyInterface` (18 host/path cases),
`TestObserveInterfacesCountsRequestsBytesAndActive` (category/grain totals,
request and response bytes, active during handler, panic unwind, original body
Close), `TestObserveInterfacesResponseWriterPreservesCapabilities`
(Flusher/Hijacker/Unwrap delegation and unsupported-hijack error),
`TestObserveInterfacesGrainMapBounded` (cap, overflow, existing entries),
`TestInterfaceMetricsSnapshotAndPrometheus` (snapshot fields, metric names,
labels, sorting), `TestInterfacePprofLabels` (component/grainID labels),
`TestAdminResourcesShowsInterfaceCosts` (page section, boundary note, numbers,
grain row, non-admin 403, no audit rows), and `TestWebsocketCodecStats` in
`capnplimit` (encode/decode counters plus rejected oversize frame). The CLI
`stats` test now also asserts the interface section in table, JSON and
Prometheus formats. RED was proven by nine compiling mutations (capnp path
classifier, active defer, response-byte count, grain map cap, pprof label,
request-body wrap, Prometheus emission call, codec inbound message counter,
admin data wiring).

Checks: `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
`scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (shellcheck not
installed on this host; ci-lint run after the code commit). The first full
test run hit the pre-existing `TestConnectProxiesBytes` TempDir-cleanup flake,
which passed standalone (`-count=3`) and on the rerun. The manual DoD (load the
shell and an app, check `tempest stats --format prometheus` and the admin page)
was not run — no installed launcher or browser on this host; it is covered by
the middleware/formatting tests, the wrapper capability test, and the existing
`ServeApp`/websocket tests that must still pass. No database schema change, so
the legacy importer and `M7-05a` parity table are untouched.
