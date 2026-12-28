# M17-23 - spk dev, publish, and app-index workflow

Milestone: M17 - Sandstorm parity completion
Plan item: M17.23
Depends on: M17-22, M6-01a
Blocks: nothing
Size: 2-3 days
Status: planned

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
