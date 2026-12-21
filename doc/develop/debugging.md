# Debugging grains

This page covers the per-grain debug log, the headers an app receives, Cap'n
Proto tracing, and the failures that are usually packaging problems rather than
platform bugs. For how the sandbox itself is built and how to reproduce a
sandbox failure locally, see [Sandbox model](sandbox.md).

## Server logs and the per-grain debug log

The server logs structured text to stdout (the systemd journal). View or follow
it with:

```sh
tempest logs
tempest logs -f
```

Grain stdout/stderr — including the sandbox launcher's own startup errors — is
captured into a bounded in-memory ring per grain
(`internal/server/logging/ring.go`):

- limits: 1000 lines **and** 256 KiB of text per grain; a single line is
  truncated at 8 KiB;
- stdout and stderr are tagged and line-assembled per stream, so interleaving
  the two streams cannot corrupt a line; `\r\n` is normalized to a line ending
  without the `\r`;
- lines are numbered with a monotonic `Seq`; `getDebugLog(sinceSeq)` returns
  only lines newer than the caller's sequence number;
- the ring survives a grain restart (`tempest` restarting the app), so you can
  read the crash that preceded a restart;
- it is dropped when the grain is trashed or purged, and it is **in memory
  only** — a server restart loses it;
- `getDebugLog` on `UiView.Controller` is owner or admin only and has no side
  effect.

The shell exposes this as the collapsible **Debug log** panel in the grain menu;
it polls every 2 seconds while open, keeps up to 2000 lines in the page, and
offers a Copy button. By default grain output is not copied to the server's
stdout; set `TEMPEST_LOG_STDIO=1` in the environment to tee it there as well
(useful under `make dev` or when collecting everything in the journal). The
launcher's own lines begin with `tempest-sandbox-launcher:` or `FATAL:`; a
grain whose app never answers usually explains itself there.

## Browser-local shell state

The shell keeps two pieces of state in browser storage under the root origin;
neither is sent to the server or included in a backup:

- `sessionStorage["tempest-tab-id"]`: the per-tab id passed to grain iframes
  as `sandstorm-tab` (and from there `X-Sandstorm-Tab-Id`).
- `localStorage["tempest-open-grains"]`: the open grain tabs (ids and in-grain
  paths) plus the focused tab. It is written whenever the open-tab set, focus
  or path changes and flushed on `pagehide` (skipped when the event is a
  bfcache freeze). Only **more than one** open grain is saved; with zero or one
  the key is removed. On reload the shell restores the saved tabs that are
  still visible in the keyring, never starting a container for the others, and
  an explicit `#/grain/<id>` deep link wins the focus. A malformed or
  unreadable value is ignored. Clearing site data removes it.

## Debugging the JavaScript shell

The shell is plain ES modules under `internal/server/embed/shell/`, embedded
into the server binary (`go:embed`) and loaded by `internal/server/embed/index.html`.
There is no WASM module or separate shell build step: `make build` compiles the
Go server binaries and the embedded JavaScript is served as source. Edit the
modules, rebuild/restart the server, and reload the page.

Use the browser devtools:

- **Console/Sources:** `.js` modules are served directly at `/shell/*.js`, so
  breakpoints and stack traces name the real file and line; there is no
  minification or source-map step.
- **Network:** the shell talks to the server over session-authenticated JSON
  under `/shell/api/` and SSE at `/shell/api/events`; inspect those requests
  and responses, plus the existing JSON routes (`/account/...`) the shell
  calls with the same session cookie.
- **Server logs:** RPC/HTTP errors from the root host are logged by the
  `tempest` process (`tempest logs -f`).

One Go-side failure mode worth knowing when debugging the shell bridge or an
app capability: a capnp client call returns a result view into the response
message plus a `capnp.ReleaseFunc`. Read everything needed from the result
before calling the release function; calling it first leaves the view dangling
and surfaces as `panic: runtime error: slice out of range` in capnp `Segment`
reads.

## `X-Sandstorm-*` headers

Real app bundles run under `sandstorm-http-bridge`, which derives request
headers from the `UserInfo` Tempest passes to `newSession`. Tempest does not
inject these headers in the HTTP layer; the bridge does, and the browser-facing
request filter refuses a client-supplied `X-Sandstorm-*` identity header (only
app-defined `x-sandstorm-app-*` headers are whitelisted).

Headers the bridge sends (from its `addCommonHeaders`, matching upstream
Sandstorm):

| Header | Value |
|---|---|
| `X-Sandstorm-Tab-Id` | the browser tab's id |
| `X-Sandstorm-Username` | the account's display name (not the handle) |
| `X-Sandstorm-User-Id` | the first 16 bytes of `sha256(accountID)`, hex-encoded (32 hex characters); present only for a logged-in user |
| `X-Sandstorm-Preferred-Handle` | the profile's handle, when set |
| `X-Sandstorm-User-Picture` | the avatar URL (`https://<root>/avatar/<id>/64`), when set |
| `X-Sandstorm-User-Pronouns` | the profile's pronoun value (`male`, `female`, `robot`), when set |
| `X-Sandstorm-Session-Type` | `normal`, `request` or `offer` (a normal grain view, a powerbox request session, or an offer session) |
| `X-Sandstorm-Permissions` | comma-separated permission **names** (from the app's `viewInfo.permissions`, by index) that the session holds |
| `X-Sandstorm-Base-Path` | the grain's base URL, when the request has a base path; the bridge also sets `Host` and `X-Forwarded-Proto` from it |
| `X-Sandstorm-Session-Id` | the session id for the grain session |
| `X-Real-IP` | the remote address, when the platform provides one |
| `X-Sandstorm-Api` | the API name, on requests routed through an app's API (`apiPath`) |

Tempest's `identityId` is the full 32-byte `sha256(accountID)` digest; the
bridge truncates it to 16 bytes for `X-Sandstorm-User-Id`. The same digest is
returned by `SandstormApi.getIdentityId`, so apps comparing the two agree. It is
stable for the life of the account. A client cannot spoof any of these:
`Context_headerWhitelist` in `capnp/web-session.capnp` excludes `x-sandstorm-*`
identity headers.

The test app (`cmd/test-app`) exposes `GET /whoami`, which returns every
`X-Sandstorm-*` header it received as a JSON object. Open a test-app grain and
request `/whoami` on its grain URL to see exactly what the bridge passed. The
in-process e2e double derives the same headers from the real `UserInfo` for the
journeys (`internal/e2e/app.go`). If no `X-Sandstorm-*` headers appear, the
bundle is not running under the bridge (an app packaging problem), not a
platform header failure.

`sandstorm-http-bridge` also sets proxy variables for the app it launches:
`http_proxy` and `HTTP_PROXY` (pointing at the bridge's proxy port) and
`no_proxy=localhost,127.0.0.1`. `cmd/test-app` has `/sandbox-probe` and
`/sandbox-fs` endpoints for inspecting the sandbox from inside the app
(capabilities are not visible there: the sandbox has no procfs, so the
privileged test reads `/proc/<pid>/status` from the host side instead).

## capnp logging

The pinned `capnproto.org/go/capnp/v3` RPC implementation has no
`CAPNP_TRACE` environment switch. Its tracing hook is `rpc.Options.Logger`,
which accepts any `*slog.Logger`; the server's logger runs at `slog.LevelDebug`.
The shell's websocket connection passes a logger tagged
`capnp-client-addr=<remote>` (`internal/server/main/server.go`), so RPC errors
from the browser connection are in the journal. The grain container's RPC
connection (`internal/server/container/container.go`) currently leaves `Logger`
unset; when debugging app-side RPC, pass `cmd.Log` as `Logger` in the
`rpc.Options` there and rebuild. Because the server logger is debug-level,
those messages appear in the journal without changing a level.

For an app-side issue, first check the grain debug log (bridge/app stdout and
stderr and launcher startup errors), then enable the RPC logger, then check the
`X-Sandstorm-*` headers at `/whoami`.

## Common app failures

- **Missing `sandstorm-http-bridge`:** the bundle must include the bridge and
  set `bridgeConfig`/manifest command appropriately; otherwise the app sees no
  `X-Sandstorm-*` headers and the platform's session capability calls are not
  what the app expects. The launcher fails to exec if the manifest's `argv[0]`
  is missing from the package image.
- **Hardcoded `127.0.0.1`:** the sandbox has IPv4 loopback and `::1`; apps and
  the bridge commonly bind `127.0.0.1`. A hardcoded hostname other than
  loopback will not resolve because the network namespace has no DNS/external
  network unless a network capability was granted.
- **Expecting MongoDB or another external service:** there is no external
  network route in a default grain and no host services visible. Apps needing
  outbound connections must use the network capability flow (approved hosts
  only, TCP only, loopback/private targets refused by default) and must not
  assume a local database server.
- **Writing outside `/var`:** `/` is a read-only package image, `/tmp` is a
  16 MiB tmpfs, and only `/var` persists. An app that writes to `/home`,
  `/etc`, or `/usr` will fail or lose data; configure its data directory to
  `/var` (the grain's sandbox directory on the host).
- **Missing `PATH` or host binaries:** the sandbox environment starts with only
  the manifest's `environ` plus bridge proxy variables; include all binaries and
  libraries in the `.spk` or set `PATH` explicitly in the manifest.
- **App exits immediately or never listens:** read the grain debug log; it
  includes the launcher's stderr (for example `unshare` or mount failures) as
  well as the app's output. The launcher's exit status is documented in
  [Sandbox model](sandbox.md): `1` is a setup failure (stderr explains), `2` is
  the grain agent exiting (the app crashed or returned).
- **An app that needs `/proc/self/status` or other host state:** there is no
  procfs; only the host's `/proc/cpuinfo` is bind-mounted. The app cannot inspect
  its own capabilities or namespace ids that way.

## Privileged sandbox diagnostics

The sandbox tests need an installed layout and privileges; they are skipped
unless `TEMPEST_PRIVILEGED_TESTS=1` and the launcher is installed with its file
capabilities (`make install`). Run them as the server user from the installed
tree:

```sh
sudo -u sandstorm -g sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox -v
```

They start a real grain with the test app and assert privilege drop
(`TestSandboxDropsPrivileges`), filesystem layout
(`TestSandboxFilesystemLayout`), PID namespace (`TestSandboxPidNamespace`),
cgroup limits (`TestCgroupCreatedWithLimits`, `TestMemoryLimitKillsGrain`,
`TestPidLimit`, `TestCgroupCleanedUpOnExit`), and the bridge identity headers
(`TestWhoAmIShowsBridgeHeaders`). A grain that fails to start leaves the
launcher's reason in the per-grain debug log and in the server log.
