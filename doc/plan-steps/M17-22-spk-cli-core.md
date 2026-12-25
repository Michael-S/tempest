# M17-22 - Full spk CLI core commands

Milestone: M17 - Sandstorm parity completion
Plan item: M17.22
Depends on: M3-04, M1-06
Blocks: M17-23
Size: 2-3 days
Status: planned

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
