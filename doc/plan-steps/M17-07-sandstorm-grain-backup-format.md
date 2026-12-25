# M17-07 - Sandstorm-compatible grain backup format

Milestone: M17 - Sandstorm parity completion
Plan item: M17.7
Depends on: M1-03a, M1-03b
Blocks: M17-08
Size: 2-3 days
Status: planned

## Context

Tempest grain backups are a zip with `metadata` (canonical unframed
`grain.GrainInfo`) and `var/...` (`internal/server/main/backup.go`,
`restore.go`). Sandstorm uses a zip with `data/...` and framed capnp metadata,
so the formats are explicitly incompatible (`doc/backup.md`). Sandstorm's
backup code also encodes owner/transfer bookkeeping in metadata. The importer
cannot restore a Sandstorm grain zip, and Tempest cannot hand a usable backup
to a Sandstorm server. Line numbers are as of commit `9e1fb85`.

## Goal

Tempest can export a grain in the Sandstorm-compatible zip layout and import
one (including metadata validation), while retaining the existing Tempest
format for older backups and choosing the format explicitly.

## Requirements

R1. Add a format detector for uploaded zip: exact root `data/` plus framed
   capnp metadata (`metadata` with stream framing) is Sandstorm format; old
   `var/` plus unframed metadata is Tempest legacy format. Reject ambiguous
   archives (both/none) with a clear error.
R2. Implement a Sandstorm-format writer that produces `data/...` (preserving
   symlinks, rejecting device/FIFO/socket entries, stripping group/other write
   bits as the existing writer does) and a framed `grain.GrainInfo` metadata
   entry with the same fields Tempest records (appId, appVersion, title,
   owner, keyring as supported). Match Sandstorm's path separators and
   compression; verify against a fixture or source reader.
R3. Implement a Sandstorm-format reader that validates zip paths
   (no traversal/absolute paths), decodes framed metadata, requires a
   non-empty appId and supported appVersion, checks entry size limits, and
   restores into the existing sandbox directory. Preserve the owner-is-the-
   restorer rule and do not recreate sharing (documented limitation).
R4. Expose format choice on both backup download (query/body `format=tempest|
   sandstorm`, default retain current until UI decision) and restore route,
   or auto-detect on restore while keeping download selectable. Use CSRF
   protection as in M1-03a; no new GET side effect.
R5. Add deterministic fixture/download tests and a round-trip test. Include
   an explicit rejection test for a Sandstorm archive with missing/unsigned
   metadata and for traversal entries.
R6. Update `doc/backup.md` and migration/transfer docs to state which format
   is interoperable and what metadata is lost (sharing, owner identity if not
   present).

## Design

Keep one internal `grainBackup` abstraction with `WriteSandstorm`/
`ReadSandstorm` adapters; do not fork the sandbox walker. The capnp metadata
framing helper belongs beside the existing metadata encoder and must be
tested against a byte fixture generated from the documented stream framing.
If Sandstorm's exact metadata has fields Tempest cannot satisfy, write the
minimal valid message and record the omission.

## Steps

1. Add format detection and reader/writer adapters.
2. Wire backup/restore routes and shell download form.
3. Add fixtures and tests.
4. Update docs and compatibility notes.

## Tests

- `TestDetectGrainBackupFormat` (legacy/sandstorm/ambiguous).
- `TestSandstormBackupRoundTrip` (write then read, byte/structure checks).
- `TestSandstormBackupRejectsTraversalAndUnsupportedEntries`.
- `TestSandstormBackupPreservesSymlinkAndPermissions`.
- `TestRestoreSandstormZipRequiresAppInstalled`.

## Legacy import parity

No SQL schema change. Add a row to the migration parity table documenting that
grain data directories from an imported Sandstorm install are already on disk
and a Sandstorm backup zip can now be restored without DB import; state that
sharing is not restored.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.
Fixtures are small, generated in the test, and contain no secrets.

## Pitfalls

- Do not assume `unzip`/file order; validate every entry before extraction.
- A malformed capnp metadata must be rejected before changing the DB or
  stopping a grain.
- Sandstorm's metadata framing is not the same as unframed canonical bytes;
  a byte test is required rather than a comment.
