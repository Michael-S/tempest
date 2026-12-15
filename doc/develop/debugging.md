# Debugging grains

## Server logs and the per-grain debug log

The server logs structured text to stdout (the systemd journal). View or follow
it with:

```sh
tempest logs
tempest logs -f
```

Grain stdout/stderr — including the sandbox launcher's own startup errors — is
captured into a bounded in-memory ring per grain:

- default limits: 1000 lines and 256 KiB; a single line is truncated at 8 KiB;
- stdout and stderr are tagged and line-assembled per stream; `\r\n` is
  normalized;
- the ring survives a grain restart (`tempest` restarting the app), so you can
  read the crash that preceded a restart;
- it is dropped when the grain is trashed or purged, and it is **in memory
  only** — a server restart loses it;
- sequence numbers let a client poll with `sinceSeq` and receive only new lines
  (`getDebugLog` on `UiView.Controller`, owner or admin only; reading has no side
  effect).

The shell exposes this as the collapsible **Debug log** panel in the grain menu;
it polls every 2 seconds while open, keeps up to 2000 lines in the page, and
offers a Copy button. By default grain output is not copied to the server's
stdout; set `TEMPEST_LOG_STDIO=1` in the environment to tee it there as well
(useful under `make dev` or when collecting everything in the journal).

## `X-Sandstorm-*` headers

Real app bundles run under `sandstorm-http-bridge`, which derives request
headers from the `UserInfo` Tempest passes to `newSession`. Tempest does not
inject these headers in the HTTP layer; the bridge does, and the browser-facing
request filter refuses a client-supplied `X-Sandstorm-*` identity header (only
app-defined `x-sandstorm-app-*` headers are whitelisted).

Headers include:

- `X-Sandstorm-User-Id`: the first 16 bytes of `sha256(accountID)`, hex-encoded
  (32 hex characters). Tempest's `identityId` is the full 32-byte digest; the
  bridge truncates it for the header. The same digest is returned by
  `SandstormApi.getIdentityId`, so apps comparing the two agree. It is stable
  for the life of the account.
- `X-Sandstorm-Permissions`: comma-separated permission **names** (from the
  app's `viewInfo.permissions`, by index) that the session holds.
- `X-Sandstorm-Username`: the account's display name (not the handle).
- `X-Sandstorm-Tab-Id`: the browser tab's id.
- `X-Sandstorm-User-Picture`: the avatar URL (`https://<root>/avatar/<id>/64`),
  when set.
- `X-Sandstorm-User-Pronouns`: the profile's pronoun value, when set.

The test app (`cmd/test-app`) exposes `GET /whoami`, which returns every
`X-Sandstorm-*` header it received as a JSON object. Open a test-app grain and
request `/whoami` on its grain URL to see exactly what the bridge passed. If no
`X-Sandstorm-*` headers appear, the bundle is not running under the bridge (an
app packaging problem), not a platform header failure.

`sandstorm-http-bridge` also sets proxy variables (`http_proxy`, `HTTP_PROXY`,
`no_proxy`) for the app, and `cmd/test-app` has `/sandbox-probe` and
`/sandbox-fs` endpoints for inspecting the sandbox from inside the app.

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
  what the app expects.
- **Hardcoded `127.0.0.1`:** the sandbox has IPv4 loopback and `::1`; apps and
  the bridge commonly bind `127.0.0.1`. A hardcoded hostname other than
  loopback will not resolve because the network namespace has no DNS/external
  network unless a network capability was granted.
- **Expecting MongoDB or another external service:** there is no external
  network route in a default grain and no host services visible. Apps needing
  outbound connections must use the network capability flow (approved hosts
  only) and must not assume a local database server.
- **Writing outside `/var`:** `/` is a read-only package image, `/tmp` is a
  16 MiB tmpfs, and only `/var` persists. An app that writes to `/home`,
  `/etc`, or `/usr` will fail or lose data; configure its data directory to
  `/var`.
- **Missing `PATH` or host binaries:** the sandbox environment starts with only
  the manifest's `environ` plus bridge proxy variables; include all binaries and
  libraries in the `.spk` or set `PATH` explicitly in the manifest.
- **App exits immediately or never listens:** read the grain debug log; it
  includes the launcher's stderr (for example `unshare` or mount failures) as
  well as the app's output.

## Privileged sandbox diagnostics

The sandbox tests need an installed layout and privileges; they are skipped
unless `TEMPEST_PRIVILEGED_TESTS=1` and the launcher is installed with its file
capabilities. Run them as the server user:

```sh
sudo -u sandstorm -g sandstorm env TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh -run Sandbox
```

They start a real grain with the test app and assert privilege drop, filesystem
layout, PID namespace, and (when enabled) the bridge identity headers.
