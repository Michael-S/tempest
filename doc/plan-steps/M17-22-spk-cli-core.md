# M17-22 - Full spk CLI core commands

Milestone: M17 - Sandstorm parity completion
Plan item: M17.22
Depends on: M3-04, M1-06
Blocks: M17-23
Size: 2-3 days
Status: implemented

## Context

The signing/packing library exists in `pkg/exp/spk` and `make test-app` invokes
Sandstorm's external `spk`. Tempest has no installed `spk` binary, so app
authoring relies on an external Sandstorm bundle. Sandstorm's documented
commands include `spk init`, `keygen`, `listkeys`, `getkey`, `pack`, `verify`,
`unpack`; `spk pack` signs as it packs (there is no separate `sign`). Line
numbers are as of Tempest commit `9e1fb85`.

## Goal

Tempest ships a self-contained `tempest-spk`/`spk` CLI covering the local
keyring and package-authoring workflow, with byte-compatible `.spk` packing and
verification and documentation that does not reference invented commands.

## Requirements

R1. Add a command package (`cmd/spk` or `cmd/tempest-spk`) and wire it into
   `internal/make/make.go` so `make build`/install build it, plus a test-suite
   entry. It must use `pkg/exp/spk` implementations, not duplicate packing.
R2. Implement commands and exact `--help`: `init` (writes app id/key and
   `sandstorm-pkgdef.capnp` as documented), `keygen`, `listkeys`, `getkey`,
   `pack` (signs with matching key, honors include dirs and manifest version),
   `verify`, `unpack`. Keyring defaults to `~/.sandstorm-keyring` with `-k`
   override; never print private key material.
R3. Match Sandstorm's exit codes and diagnostics for invalid args/missing
   manifest/bad signature; package output naming and `spk pack` behavior stay
   compatible. Add a temp keyring seam so tests do not touch the user's home.
R4. Publish/query/dev subcommands are deferred to M17-23; document that
   `spk sign` does not exist and never add one.
R5. Update `doc/develop/packaging.md`, README references, and remove external
   `spk` assumptions where possible. Preserve existing test-app compatibility.
   State explicitly in `doc/develop/packaging.md` that Tempest's `spk` signs
   apps with a local keyring and cannot sign apps for the legacy Sandstorm
   market (that market requires Sandstorm's own signing process/key).

## Design

Put reusable keyring/manifest logic in `pkg/exp/spk` or a small shared
package and keep `cmd/spk` a thin flag/IO wrapper; this lets tests invoke the
same core without a POSIX home. Build the binary beside `tempest` and source
the include dir from `SANDSTORM_INCLUDE`/`-I` as the existing `make test-app`
does. Use `go test` with an in-memory/temp keyring.

## Steps

1. Add CLI command tree and dispatch/help.
2. Implement keyring/init/keygen/listkeys/getkey.
3. Implement pack/verify/unpack on the library.
4. Add tests, build wiring, and docs.

## Tests

- `TestSpkKeyGeneratorAndListGetKey`.
- `TestSpkInitWritesPkgdefAndKeyring`.
- `TestSpkPackSignsAndVerifyAccepts`.
- `TestSpkVerifyRejectsTamperedArchive`.
- `TestSpkUnpackRoundTrip`.
- `TestSpkHelpListsOnlySupportedCommands`.

## Legacy import parity

No database schema change. Update docs only; imported packages remain valid
signed `.spk` files consumed by the same verifier.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Build `spk` and run the `doc/develop/packaging.md` walkthrough in a temp dir.

## Pitfalls

- Do not hand-edit a packed `.spk`; rebuild the manifest and repack.
- A random byte flip in a `.spk` may fail xz decoding instead of signature
  verification; tests must mutate the archive segment correctly.
- Do not add commands the reference tool does not have.

## Implementation notes

Implemented on `step/M17-22-spk-cli-core`.

What landed:

- `cmd/spk` is the thin CLI/dispatch layer. `main.go` only calls
  `run(args, stdout, stderr) int`; `cli.go` parses the reference option forms
  (`-Xvalue`, `-X value`, `--long=value`, `--long value`), resolves
  `~/.sandstorm-keyring`/`-k`, prints the reference keyring warning (suppressed
  by `-q`), and maps exit codes: 0 for success/help and the reference's
  missing-`fileList` info exit, 1 for usage/invalid-arg/missing-manifest/bad
  signature/runtime errors. `help.go` carries the exact reference help text for
  the seven supported commands and a root help whose Commands block lists only
  `getkey init keygen listkeys pack unpack verify` (no `dev`, `publish`,
  `query` or `sign`). `verifyjson.go` renders the `verify` report.
- `pkg/exp/spk/init.go` and `init-pkgdef.template` implement `spk init`: app
  id/key generation into the keyring (`-i` reuses an id without adding a key),
  `-o`/`-o -`, `-p` (1024-65535, bridge wrapper argv), `-r`, repeatable `-I`
  source paths, and `-A` (`alwaysInclude = [ "." ]`). The generated file is
  byte-identical to the reference tool's default `spk init` output apart from
  the random schema id (`@0x...`) and app id (compared with `diff`).
- `pkg/exp/spk/packer.go` implements the reference packing algorithm:
  `capnp eval --binary` parses the pkgdef (`ReadPackageDefinitionWithStderr`,
  with `DefaultImportPaths` choosing `SANDSTORM_INCLUDE`,
  `/opt/sandstorm/latest/usr/include`, `/usr/local/include`, `/usr/include`),
  the manifest is validated like the reference (`appTitle`,
  `appMarketingVersion`, API version range against 0, 8 MiB metadata limit),
  the archive tree includes `dev`/`tmp`/`var` and `proc/cpuinfo`, synthesizes
  `sandstorm-manifest`/`sandstorm-http-bridge-config`, resolves the file list
  (comments/blank lines/trim) and `alwaysInclude` recursive directory merges
  through the source map's `searchPath`/`hidePaths`, preserves modes/symlinks/
  mtimes, signs with the keyring key matching `pkgdef.id` through the existing
  `PackInto`, and outputs a standard `.spk` that Sandstorm's `spk verify`/
  `unpack` accept.
- `pkg/exp/spk/keyring.go` adds `Keyring.AppIDs` and `Key.WriteMessage`;
  `unpack.go` factors `Verify` and `Unpack` through one `readAndVerify` path so
  `spk verify` checks the signature and reads the manifest without extracting
  files.
- `internal/make/make.go` builds `_build/spk`, installs it in the version
  directory and links `<bindir>/spk` like `<bindir>/tempest`; `scripts/run-tests.sh`
  runs `./cmd/spk/...`. `make test-app` now invokes `_build/spk` instead of an
  external `spk` on `PATH`. `internal/e2e/packaging_docs_test.go` prefers the
  built `_build/spk` (falling back to a `spk` on `PATH`) so the documented
  walkthrough exercises Tempest's CLI.
- Docs: `doc/develop/packaging.md` now describes the shipped CLI, the
  `capnp`/schema-include/`sandstorm-http-bridge` requirements, the JSON
  `verify` output, the local-keyring signing limitation for the legacy
  Sandstorm market, and states that there is no `spk sign` command;
  `doc/install.md`, `doc/develop/testing.md`, `doc/develop/ci.md` and
  `doc/roadmap.md` were updated to match.

Deviations and decisions:

1. `spk verify` prints the current Sandstorm JSON report by default
   (`appId`, `packageId` = first 128 bits of the file SHA-256, `title`,
   `version`, `marketingVersion`, `metadata`) instead of an app-id-only line;
   `-d`/`--details` is accepted as the reference's default-on compatibility
   flag. The reference's JSON is matched field-by-field for the common
   manifest fields; pretty-print layout differs. `spk unpack` still prints only
   the app id.
2. Packing still shells out to the external `capnp` compiler for
   `sandstorm-pkgdef.capnp` evaluation (the existing `ReadPackageDefinition`
   mechanism), so the CLI is self-contained for keyring/packing/signing but
   `pack` needs `capnp` plus a Sandstorm schema include directory; this is
   documented in `doc/develop/packaging.md`.
3. Sandstorm's `spk` finds `sandstorm-http-bridge` relative to its own install
   home; Tempest's binary has no such home. `FindHTTPBridge` resolves it from
   `SANDSTORM_HTTP_BRIDGE`, the executable's directory/`../bin`, the directory
   above an include path ending in `/usr/include`, `PATH`, then the standard
   `/opt/sandstorm/latest/bin`. The environment variable is documented.
4. `-k PATH` must name an existing keyring file, matching the reference's
   option validation; the default `~/.sandstorm-keyring` is created (0600) on
   `keygen`/`init`. Tests isolate `HOME` and set `SANDSTORM_HTTP_BRIDGE` to a
   fake bridge, so they never touch a real home or Sandstorm install.
5. `make test-app` no longer requires an external `spk` on `PATH` (it uses
   `_build/spk`); the Sandstorm bundle is still needed for `capnp` schemas and
   the bridge binary. The packaging doc test falls back to a `spk` on `PATH`
   when `_build/spk` is absent.

Tests: the six named tests are in `cmd/spk/main_test.go`
(`TestSpkKeyGeneratorAndListGetKey`, `TestSpkInitWritesPkgdefAndKeyring`,
`TestSpkPackSignsAndVerifyAccepts`, `TestSpkVerifyRejectsTamperedArchive`,
`TestSpkUnpackRoundTrip`, `TestSpkHelpListsOnlySupportedCommands`) with
additional assertions for `-k`, missing args/files, `-i`/`-A`, the bridge/
manifest synthesis, tampered xz archive segment (mutated through `capnp`
decode/encode so xz still decodes), bad magic, default unpack directory and
existing output directory. RED proven by two mutations: disabling the archive
hash/signature comparison fails `TestSpkVerifyRejectsTamperedArchive`;
disabling the `-p` bridge wrapper fails `TestSpkInitWritesPkgdefAndKeyring`.
`make build`, `./scripts/run-tests.sh -count=1 -timeout 30m`,
`./scripts/doc-check.sh`, and the packaging documentation walkthrough
(`TestDocsPackagingWalkthrough` with `_build/spk`) pass.

No database schema change, so `import.go` and the `M7-05a` parity table were
not touched. `M17-23` followed it (implemented in its own step file), then
`M17-24` and `M17-25`; `M17-26` and `M17-27` followed (both implemented in
their own step files). `M17-29` closed M17; `M18-01`, `M18-02`, `M18-03`, `M18-04` and `M18-05`
are implemented and the next step in plan order is `M18-06` (`Depends on:
M18-01, M18-05`; implemented).
