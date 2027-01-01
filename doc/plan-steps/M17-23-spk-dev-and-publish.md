# M17-23 - spk dev, publish, and app-index workflow

Milestone: M17 - Sandstorm parity completion
Plan item: M17.23
Depends on: M17-22, M6-01a
Blocks: nothing
Size: 2-3 days
Status: implemented

## Context

M17-22 is implemented and provides the local `spk` workflow: `cmd/spk` with
`init`, `keygen`, `listkeys`, `getkey`, `pack`, `verify` and `unpack`
(reference help text and exit codes), backed by `pkg/exp/spk`
(`BuildPackage`/`Pack`, `Verify`/`Unpack`, `InitOptions`/`RenderPkgDef`,
keyring helpers, and `FindHTTPBridge`). `make test-app` and the packaging docs
test use `_build/spk`. Sandstorm's development workflow includes `spk dev`
(run an app behind the HTTP bridge for fast iteration) and `spk publish`
(upload to the configured app index); Tempest has app-index installation and a
signed index, but no authoring CLI for those two commands yet. The M17-22
packer resolves `sandstorm-http-bridge` from `SANDSTORM_HTTP_BRIDGE`, adjacent
paths, `PATH`, or `/opt/sandstorm/latest/bin`; reuse `pkg/exp/spk` rather than
duplicating packing. Line numbers are as of commit `9e1fb85`.

## Goal

An app author can run `spk dev` to proxy a local app into a Sandstorm-style
manifest/bridge environment and publish a signed `.spk` to a configured
Tempest/Sandstorm-compatible app index, with safe credential handling.

## Requirements

R1. Add `dev` subcommand that starts the local app with the manifest's
   `env`, action/continue command, and a `sandstorm-http-bridge` proxy port
   (reusing the repo's bridge protocol), prints the local URL, and shuts down
   cleanly on signal. Support a mock identity/context mode and explicit
   `--port`; do not require root or a sandbox. Refuse paths outside the app
   manifest working directory.
R2. Add `publish` subcommand: pack (via M17-22 core), target a configured
   app-index URL or flag, send signed `.spk` over HTTPS with a token/client
   credential from a file/env (never argv), handle redirects safely and show
   server response errors. Default to dry-run/print unless `--yes`/explicit
   token; support Sandstorm-compatible index endpoint if documented.
R3. Add `query`/`list` read-only command for index metadata if the index API
   supports it; do not invent endpoints. Document the index JSON format and
   auth. Add request timeout, download size cap, and SSRF-safe policy for URL
   options.
R4. Add tests using an `httptest` index and a fake app process; no real
   network or secrets. Update `doc/develop/packaging.md` with commands and
   compatibility limits: no `spk sign`, no publish to an unconfigured host,
   and an explicit note that Tempest cannot sign apps for the legacy Sandstorm
   market (local keyring packages only).

## Design

Keep `cmd/spk` dispatch thin; put dev process/proxy lifecycle in a small
package with explicit start/stop and test hooks. Publish reuses the existing
`pkg/exp/spk` packer and an injectable HTTP client; token files use 0600 and
are never logged or included in `.spk`. Dev uses the existing
`sandstorm-http-bridge` binary path resolution and exits nonzero if missing.

## Steps

1. Add dev subcommand and bridge process manager.
2. Add publish/query HTTP client and config resolution.
3. Add fixtures/tests and docs.

## Tests

- `TestSpkDevStartsProxyAndStopsOnContextCancel`.
- `TestSpkDevMissingManifestFailsClearly`.
- `TestSpkPublishPacksAndSendsSignedPackage`.
- `TestSpkPublishRequiresExplicitAuthAndRedactsToken`.
- `TestSpkPublishRejectsOversizeResponse`.
- `TestSpkHelpNoInventedCommands`.

## Legacy import parity

No database schema change; no import mapping. Update developer docs only.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Pitfalls

- Do not pass credentials on argv or put them in the published binary.
- A dev proxy must not bind 0.0.0.0 by default or expose host files.
- Publishing must not follow an untrusted redirect with credentials.

## Implementation notes

Implemented on `step/M17-23-spk-dev-and-publish`.

What landed:

- `pkg/exp/spk/dev.go` is the `spk dev` core: `DecodeManifestCommand`,
  `DevOptions`, `DevSession`, `StartDev`, `Wait` and `Stop`. It resolves the
  manifest's sandstorm-http-bridge wrapper (the bridge port is the app port),
  maps sandbox-absolute command paths into the package definition's directory,
  refuses `..` and symlink escapes from that directory, starts the inner app
  command with the manifest's exact `environ` in that directory, and serves a
  loopback-only (`127.0.0.1`) HTTP reverse proxy. The proxy injects a mock
  identity/context (`X-Sandstorm-Username`, a stable 32-hex-character
  `X-Sandstorm-User-Id`, `X-Sandstorm-Permissions` from the manifest's
  `bridgeConfig.viewInfo` permission names, session type/id, tab id,
  `X-Sandstorm-Base-Path`, `X-Real-IP`), drops client-supplied `X-Sandstorm-*`
  headers outside the `web-session.capnp` context whitelist, and drops app
  response `X-Sandstorm-*` headers outside the response whitelist using the
  existing `pkg/exp/websession` filters. `Stop` sends SIGTERM to the app's
  process group, waits five seconds, then SIGKILLs, and shuts the proxy down;
  context cancellation returns nil from `Wait`.
- `pkg/exp/spk/index.go` is the `publish`/`query` core. `Publish` packs through
  `BuildPackage`, optionally writes the `.spk` to an output path, prints a
  dry-run summary, or (with `--yes` or an explicit token, unless `--dry-run`)
  POSTs the raw `.spk` to `<index-url>/upload` with
  `Authorization: Bearer <token>` (the Sandstorm app-index submission upload
  protocol from `app-index-submit.capnp`). `QueryIndex` reads Tempest's signed
  index JSON (`signed`, verified with an Ed25519 public key) or the legacy
  unsigned `sandstorm-market` index, from an HTTPS URL or a local
  `<mirror-dir>/index.json` file, and filters one exact app id. Both require HTTPS, use the policy
  dialer (resolves and checks every answer, dials only the checked IP, no
  proxy), a 30 s query / two-minute publish timeout, a 10 MiB index / 64 KiB
  publish-response cap, at most three HTTPS redirects (publish refuses
  cross-host redirects), and reject loopback/RFC 1918/ULA/other non-routable
  targets unless `--allow-private-network` is passed; link-local (metadata),
  multicast, unspecified and broadcast addresses stay refused even with that
  flag. Tokens are validated for newlines/NUL and redacted from every error;
  `--token-file` must be a regular 0600 file.
- `internal/server/market/market.go` exports `ParseSignedIndex` and
  `ParseSandstormMarketIndex` (wrapping the existing verifier/parsers) so
  `spk query` and the server share one index parser instead of duplicating it.
- `cmd/spk` adds `runContext` (used by `main` with `signal.NotifyContext` for
  SIGINT/SIGTERM), thin `dev`, `publish` and `query` commands, their help text,
  a root help Commands list containing exactly `dev getkey init keygen listkeys
  pack publish query unpack verify` (no `sign`), and the token/public-key file
  readers. `dev` supports `--port`, `--identity`, `--action`, `-p`/`-I`/`-k`;
  `publish` supports pack options plus `--index-url`/`SPK_APP_INDEX_URL`,
  `--token-file`/`SPK_APP_INDEX_TOKEN`, `--yes`, `--dry-run`,
  `--allow-private-network`; `query` supports `--index-url`, `--mirror-dir`,
  `--format`, `--public-key`/`--public-key-file`/`SPK_APP_INDEX_PUBLIC_KEY`,
  `--allow-private-network`, `--json` and an optional app id.
- `scripts/doc-check.sh` now prefers Tempest's own `_build/spk` (or the spk
  beside the selected `tempest` binary) over a Sandstorm `spk` on `PATH`, and
  its fallback subcommand list includes `query`. `doc/develop/packaging.md`
  documents `spk dev`, `spk publish`, `spk query`, the signed/legacy index JSON
  formats, publish token auth, the compatibility limits (no **spk sign**, no
  unconfigured publish host, no signing for the legacy Sandstorm market) and
  the dev-mode limitations.

Deviations and decisions:

1. **Dev mode emulates the bridge instead of running the real
   `sandstorm-http-bridge`.** The real bridge expects FD 3 to be a two-party
   Cap'n Proto supervisor (the server's `UiView`/`SandstormApi` side) and opens
   absolute `/sandstorm-http-bridge-config` and `/sandstorm-manifest` paths,
   which would require a sandbox or root. With "do not require root or a
   sandbox" and a mock identity/context mode, `spk dev` instead runs the app
   command directly and serves an in-process proxy that reproduces the
   bridge's `X-Sandstorm-*` headers and header whitelists. It does not provide
   SandstormApi, Powerbox, cookies, grain sessions or the sandbox filesystem,
   and (unlike Sandstorm's dev mode) does not generate `sandstorm-files.list`.
2. **Dev executable resolution uses only the package definition's directory.**
   A sandbox-absolute `/foo` maps to `<pkgdef-dir>/foo`; bare/relative paths
   resolve there; `..` and symlink escapes are refused. Source-map entries
   outside that directory (such as `cmd/test-app`'s `../../_build`) are
   intentionally not followed, per R1's "refuse paths outside the app manifest
   working directory".
3. **Publish uses the documented Sandstorm upload endpoint, with no default
   host and no new server surface.** It sends `POST <base>/upload` with the
   raw signed `.spk` and a Bearer token from env or a 0600 file; only the
   upload step is implemented (the capnp `/status` review protocol is not).
   R2's "`--yes`/explicit token" is implemented as an OR: `--yes` or an
   explicitly configured token enables the upload, but a token is always
   required and `--dry-run` always forces the dry run.
4. **Query reads index JSON, not the submission service.** It supports
   Tempest's signed index and the legacy Sandstorm App Market index, via HTTPS
   or a local mirror directory; index reads are unauthenticated. No read
   endpoint for the Sandstorm submission service was invented.
5. **The CLI has a local SSRF guard rather than exporting servermain's
   `networkPolicy`.** The server policy is tied to the settings source and
   server helpers; `pkg/exp/spk/index.go` carries the equivalent check-and-pin
   dialer with its own `--allow-private-network` opt-in, which permits
   loopback and private ranges for a local index but always refuses link-local
   and other non-routable targets. Query and publish URLs require HTTPS (local
   query mirrors use `--mirror-dir`).
6. **The command is named `query`.** R3 allowed `query`/`list`; `list` is not
   added (the help test asserts it is unknown).
7. **Help test rename.** M17-22's `TestSpkHelpListsOnlySupportedCommands` was
   renamed to this step's `TestSpkHelpNoInventedCommands` and now expects the
   ten supported commands (including `dev`, `publish`, `query`) and rejects
   `sign`, `submit` and `list`.

Tests:

- `pkg/exp/spk/dev_test.go`: `TestSpkDevStartsProxyAndStopsOnContextCancel`
  (fake app process re-executed from the test binary; checks injected headers,
  spoofed identity stripping, whitelisted app header forwarding, response
  header filtering, loopback URL, clean stop and closed proxy) and
  `TestResolveDevCommandRefusesPathsOutsideWorkDir`.
- `cmd/spk/index_test.go`: `TestSpkDevMissingManifestFailsClearly`,
  `TestSpkPublishPacksAndSendsSignedPackage`,
  `TestSpkPublishRequiresExplicitAuthAndRedactsToken`,
  `TestSpkPublishRejectsOversizeResponse`,
  `TestSpkQueryReadsSignedAndLegacyIndexes`,
  `TestSpkQueryRefusesPrivateHostsByDefault`,
  `TestSpkPublishRefusesCrossHostRedirect`.
- `cmd/spk/dev_cli_test.go`: `TestSpkDevCLIStartsManifestApp` starts a real
  generated pkgdef's continue command through the CLI (skips when `capnp`/the
  Sandstorm include dir are missing, like the pack tests).
- `cmd/spk/main_test.go`: `TestSpkHelpNoInventedCommands`.
- RED proven by seven compiling mutations: disabling the dev response header
  whitelist, disabling the dev symlink containment check, changing `/upload`
  to `/uploads`, disabling token redaction, disabling the response size cap,
  disabling the private-host policy, and removing `query` from root help.
- No database schema change, so `import.go` and the `M7-05a` parity table were
  not touched.

Definition of done: `make build`, `./scripts/run-tests.sh -count=1 -timeout
30m` and `./scripts/doc-check.sh` pass. `M17-24` followed it (implemented in
its own step file), `M17-25`, `M17-26` and `M17-27` (implemented). `M17-29`
closed M17; `M18-01`, `M18-02`, `M18-03`, `M18-04` and `M18-05` are implemented and the next step in plan
order is `M18-06` (`Depends on: M18-01, M18-05`), and it is implemented,
closing the plan.
