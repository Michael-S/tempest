# M11-02c - Optional signed-index package metadata for pre-download detection

Milestone: M11 - Sandstorm app market compatibility
Plan item: M11.2c (follow-up to M11-02a/02b; added 2026-12-18)
Depends on: M11-02a, M11-02b
Blocks: nothing
Size: 1 day
Status: implemented

## Context

Read this section before touching code; it describes the tree after
`M11-02a` and `M11-02b` (as of commit `70426c1` for the pre-follow-up tree).
The repository is `/home/mswierczek/Documents/projects/tempest`.

The Market's default signed index format (`internal/server/market/market.go`,
`parseIndex` / `verifyIndex`) is documented in `M6-01a` and the `M11-01`
Context:

```json
{"apps":[{"appId":"app1","name":"App One","tagline":"...","description":"...",
  "categories":["Tools"],"version":"1.0.0",
  "packageUrl":"https://example.test/app1.spk",
  "iconUrl":"https://example.test/icon.png"}],
 "signature":"..."}
```

`verifyIndex` verifies an Ed25519 signature over the exact document bytes
without the trailing `"signature"` member (`update.SplitInlineSignature`), then
`parseIndex` unmarshals into `indexDoc`.

`M11-02a` added to `market.IndexApp`:

```go
PackageID  string  `json:"packageId,omitempty"`
AppVersion *uint32 `json:"appVersion,omitempty"`
```

and copied them into `market.Listing` (`PackageID`, `LatestAppVersion *uint32`,
`UpToDate`). The legacy `sandstorm-market` parser fills them from
`packageId`/`versionNumber`. `M11-02b` makes the server's pre-download guard
use `market.Index` entries with:
- package ID matching the caller's visible installed package IDs, or
- numeric `appVersion` at least the highest visible installed `appVersion`,
and falls back to the post-unpack exact-package-ID guard when metadata is
absent.

Today the signed format has no documented/validated way to carry that
metadata. Because `parseIndex` unmarshals into `IndexApp`, a signed document
that includes those fields already populates the shared fields after
`M11-02a` (with only Go's generic JSON decoding, no explicit range/ID
validation or documentation); this step makes optional
`packageId`/`appVersion` a supported, validated part of the signed document
so signed indexes also get the pre-download skip. Existing signed indexes
without these fields must stay valid and keep the current behaviour
(download, then post-unpack guard).

Relevant helpers/tests:
- `internal/server/market/market_test.go`: `testIndexDoc`, `signedIndex`,
  `testSettings`, `serveBytes`, `TestIndexSignatureVerified`,
  `TestIndexBadSignatureKeepsCache`, `TestSandstormMarketIndexNormalized`,
  `TestBuildListingCarriesMarketMetadata`.
- `internal/server/main/market_test.go`: `signedAppIndexEntry`,
  `signedAppIndex`, `TestAppIndexHandlerServesNormalisedListAndIcon`,
  `TestMarketMarksInstalledVersion`, plus the `M11-02b` guard tests.
- `doc/configure.md` `APP_INDEX_URL` row; `doc/develop/api-compat.md` Market
  bullet.
- `pkg/exp/spk/unpack.go`: `PackageHash.ID()` returns the first 128 bits of
  the SPK hash as hex; its comment says this ID is used as the package's URL
  ID in the app market. It is the value the market calls `packageId`.

## Goal

A signed index may optionally include `packageId` and/or numeric `appVersion`
per app entry. Valid values are parsed, signature-protected like every other
entry field, and drive the existing listing `UpToDate` marker and
`M11-02b` pre-download guard. Malformed values reject the document; signed
indexes that omit the fields continue to work exactly as before and rely on
the post-unpack guard for same-package reinstall detection.

## Requirements

R1. Extend the signed index entry format (JSON; no capnp or database schema
   change) with two optional per-app fields:

   - `"packageId": "<package hash id>"` — the same identifier Tempest computes
     as `spk.PackageHash.ID()` (first 128 bits of the SPK hash, hex) and the
     legacy market's `packageId`; validate with the existing safe-ID helper
     used for legacy `packageId` (`legacyID(..., false)` or a renamed shared
     helper, without weakening its `[A-Za-z0-9_-]+` single-path-component
     rules). Empty/absent means unknown.
   - `"appVersion": <non-negative integer <= uint32 max>` — numeric
     `manifest.appVersion` (0 is valid; absent means unknown, so keep the
     pointer `*uint32`). Reject negative, non-integer, and overflowing values
     as a malformed index.

   Both are optional. Existing signed documents with neither field remain
   valid. They are covered by the existing inline Ed25519 signature because
   `verifyIndex` signs/verifies the exact bytes; do not change
   `verifyIndex`, `SplitInlineSignature`, or canonicalization.

R2. Validate the optional fields in `parseIndex`
   (`internal/server/market/market.go`):
   - when `PackageID != ""`, validate it with the shared package-ID validator
     and reject the document with a clear `app index: ... packageId ...`
     error if unsafe/malformed;
   - reject malformed `appVersion` with a clear parse error naming the app
     and field (wrap/validate rather than silently coercing);
   - keep `parseIndex`'s existing required-field/duplicate-appId/https
     `packageUrl` checks and error style unchanged.

R3. No new listing/guard logic should be needed beyond `M11-02a`/`M11-02b`:
   `BuildListing` already copies `PackageID`/`AppVersion` to
   `PackageID`/`LatestAppVersion`, `serveAppIndex` computes `UpToDate` via the
   shared rule, and `installFromURL` uses `s.market.Index` metadata for the
   pre-download skip. Verify those paths end-to-end with the new signed
   metadata (including the exact `PackageURL` match check in `M11-02b`).

R4. Signed indexes without the optional metadata must behave exactly as
   before:
   - listing: `PackageID`/`LatestAppVersion` omitted/nil, `UpToDate` false,
     installed entries still show Update;
   - install: pre-download skip is unavailable, so the request downloads and
     verifies the SPK and the `M11-02b` post-unpack exact-package-ID guard
     handles a same-package reinstall (returning `unchanged:true` unless
     `force:true`).

R5. Update operator/developer docs:
   - `doc/configure.md`'s `APP_INDEX_URL` row: describe the optional signed
     entry fields `packageId` and numeric `appVersion` and that they enable
     up-to-date marking / skipping same-version installs; note legacy
     `sandstorm-market` derives equivalent metadata from
     `packageId`/`versionNumber`.
   - `doc/develop/api-compat.md` Market bullet: mention signed entries may
     optionally include `packageId` and `appVersion`.
   - Do not add a setting or change `capnp/settings.capnp`/database schema.

## Design

- Keep the signed index format backward compatible: both fields are optional
  and existing signature verification automatically covers them because the
  signed byte sequence includes the whole `apps` array (minus the final
  signature member). A publisher opts in by adding the fields before signing;
  a tampered `packageId`/`appVersion` makes `verifyIndex` reject the document
  before `parseIndex` runs.
- Use the same package-ID validation helper for legacy and signed modes. The
  legacy path already validates `packageId` with `legacyID` using
  `[A-Za-z0-9_-]+`; rename/share it rather than introducing a divergent
  regex. The signed `appVersion` is the numeric `manifest.appVersion`, not a
  parse of the human `version` string.
- Keep `*uint32` for `AppVersion` so zero is emitted when present and absent
  stays nil. Catch malformed JSON numbers at parse/validation time; do not
  default them to zero.
- `M11-02b`'s pre-download guard is the only consumer that needs an index
  lookup; when a signed index omits these fields, it falls through to the
  normal download and post-unpack hash guard, so there is no server-side
  metadata requirement for existing indexes.

## Steps

1. `internal/server/market/market.go`:
   - Ensure `IndexApp` includes the `PackageID` / `AppVersion *uint32` fields
     and JSON tags from `M11-02a` (`packageId`, `appVersion`).
   - In `parseIndex`, add validation for non-empty `PackageID` using the
     shared package-ID validator and clear rejection of malformed
     `appVersion` (validate via a raw/`json.Number` or custom unmarshal path
     if needed to produce a precise error; keep the existing error prefixes
     where tests depend on them).
   - Keep `parseSandstormIndex` using the same helper and mapping
     `versionNumber` into `AppVersion`.
2. Add tests in `internal/server/market/market_test.go` and
   `internal/server/main/market_test.go` covering signed with/without metadata,
   invalid values, signature tampering, listing `UpToDate`, and the
   pre-download skip.
3. Update `internal/server/market/market_test.go`'s `testIndexDoc`/signed index
   helpers to make optional metadata easy to include without changing existing
   fixture expectations.
4. Update `doc/configure.md` and `doc/develop/api-compat.md`.
5. Run the Definition of done commands.

## Tests

- `internal/server/market`:
  - `TestSignedIndexOptionalMetadataParsed`: signed document with
    `"packageId":"pkg1"` and `"appVersion":1359` (and a second case with
    `appVersion:0`) refreshes successfully and populates `IndexApp.PackageID`
    and non-nil `AppVersion` with the exact value.
  - `TestSignedIndexOptionalMetadataAbsent`: existing signed fixture without
    fields still refreshes, with empty `PackageID` and nil `AppVersion`.
  - `TestSignedIndexRejectsBadOptionalMetadata`: unsafe `packageId`
    (`../x`, slash, empty? empty is absent and allowed), negative, fractional,
    string, and overflowing `appVersion` all reject the document with a clear
    error and do not replace a previously cached good index.
  - `TestSignedIndexSignatureCoversOptionalMetadata`: sign a document, mutate
    `packageId` or `appVersion` bytes without re-signing, and assert refresh
    fails with the signature error (keeping the cache on failure).
  - Extend `TestBuildListingCarriesMarketMetadata` to cover signed metadata if
    it is not already covered by the legacy case.
- `internal/server/main`:
  - `TestAppIndexSignedMetadataMarksUpToDate`: signed index with `packageId`
    or `appVersion` matching a seeded installed package yields
    `UpToDate:true`; a higher installed version also yields true; missing
    metadata yields false.
  - `TestInstallByURLSkipsUpToDateSignedPackage`: signed index with metadata
    for the installed package; POST `/account/apps/install-url` with
    `appId`/URL and `force:false` returns `unchanged:true` with zero package
    transport requests; `force:true` or an index without metadata proceeds to
    download and (for the same package) the post-unpack guard returns
    `unchanged:true` unless force is set. Reuse the `M11-02b` helpers and
    `useTestTLSInstallTransport`/counting transport.
  - Keep `TestIndexSignatureVerified`, `TestMarketMarksInstalledVersion`, and
    the `M11-02b` guard tests green.
- `internal/browser/main` tests need no new signed-specific test beyond the
  shared listing fields; re-run `./scripts/run-wasm-tests.sh` after the change.

## Legacy import parity

No database schema or column change and no importer mapping change: the new
fields live only in the signed JSON index document and existing listing/HTTP
wire structs. `internal/server/database/legacy/import.go` and the `M7-05a`
parity table are unchanged.

## Definition of done

- `make build` passes (including wasm type-check).
- `./scripts/run-tests.sh -count=1` passes.
- `./scripts/run-wasm-tests.sh -count=1` passes (Node with `??=` support).
- `./scripts/doc-check.sh` passes.
- `git diff --check` is clean.
- Prove RED for the new validation/signature tests by a compiling mutation
  (e.g. removing the packageId/appVersion validation or bypassing
  `verifyIndex`) and restore in the same command; confirm the cache is not
  replaced on rejected refreshes.

## Pitfalls

- **Fields must be optional.** Existing signed indexes in the wild have no
  `packageId`/`appVersion`; rejecting absence would break the default format.
  `0` is a valid `appVersion`, so use `*uint32`/presence semantics, not zero as
  absent.
- **Signature covers exact bytes.** Do not add a separate canonicalization or
  mutate the document before `verifyIndex`; `update.SplitInlineSignature`
  checks the inline signature over the exact signed bytes. A tampered optional
  field must fail verification and leave the cached index serving.
- **Validate with the shared ID helper.** `packageId` is used to compare
  against `spk.PackageHash.ID()` and is a path-ish market identifier; allow
  only the same safe shape as legacy (`[A-Za-z0-9_-]+`, single path
  component) and reject slashes/dot segments/whitespace.
- **Do not derive `appVersion` from `version`.** The display string
  (`13.59~2026-12-15`) is human-facing; the numeric field is the package's
  `manifest.appVersion`. Legacy uses `versionNumber` (not `version`) for the
  same reason.
- **Pre-download skip requires exact `PackageURL` match** (implemented in
  `M11-02b`): adding metadata to signed entries must not create a shortcut
  that skips a different URL; tests should cover mismatch/no-op fallback.
- **Keep `TestAppIndexHandlerServesNormalisedListAndIcon` and
  `TestMarketMarksInstalledVersion` unchanged in expectation** for unsigned
  metadata absent; only add assertions for the new optional fields.
- `doc-check.sh` validates the documented `APP_INDEX_URL` settings row and
  the API compatibility references; update prose in place rather than
  appending contradictory notes.

## Implementation notes

Implemented on branch `step/M11-02c-signed-index-optional-package-metadata`.

- `internal/server/market/market.go`: `IndexApp` already had `PackageID` and
  `AppVersion *uint32` from `M11-02a`. `parseIndex` (`:603-658`) now decodes
  into `signedIndexEntry`, which embeds `IndexApp` with a raw `appVersion`
  member, so malformed values can be rejected with an error naming the app
  and field. Non-empty `packageId` is validated with the shared `indexID`
  helper (`:765-791`, renamed from `legacyID`; the legacy parser now calls it
  too), and `parseOptionalAppVersion` (`:659-697`) accepts absent/`null`,
  rejects negative, fractional, non-integer, string and overflowing
  (uint32/int64) values, and preserves `0` as a real version. `indexDoc` was
  replaced by `signedIndexDoc`/`signedIndexEntry`. `verifyIndex` and
  `SplitInlineSignature` are untouched, so both fields remain
  signature-protected. No listing, guard, database, capnp or setting change.
- Tests added: `TestSignedIndexOptionalMetadataParsed`,
  `TestSignedIndexOptionalMetadataAbsent`,
  `TestSignedIndexRejectsBadOptionalMetadata`,
  `TestSignedIndexSignatureCoversOptionalMetadata` in
  `internal/server/market/market_test.go` (with a `testIndexDocWithMeta`
  helper), and `TestAppIndexSignedMetadataMarksUpToDate`,
  `TestInstallByURLSkipsUpToDateSignedPackage` in
  `internal/server/main/market_test.go` (signed metadata through
  `signedAppIndexEntryWithMeta` and mirror mode with a counting install
  transport; covers the pre-download skip, URL-mismatch fallback, `force`
  and the metadata-absent post-unpack guard). RED proven by five compiling
  mutations on `market.go`: skipping the `packageId` validation, skipping the
  `appVersion` range check, coercing `appVersion` type errors to 0, bypassing
  `ed25519.Verify`, and not assigning the parsed `appVersion` each failed the
  corresponding test; the cache-preservation assertions also failed under the
  validation mutations.
- Deviations: `appVersion: null` is treated as absent, matching the optional
  field intent; `legacyID` was renamed `indexID` (allowed by R1) so the signed
  and legacy paths share one validator; an empty `packageId` is absent, while
  a whitespace-only value is rejected as invalid.
- Documentation: `doc/configure.md`'s `APP_INDEX_URL` row and
  `doc/develop/api-compat.md`'s Market bullet describe the optional signed
  fields. No schema change, so the legacy importer and `M7-05a` parity table
  are unchanged.
- Verification: `make build`, `./scripts/run-wasm-tests.sh -count=1`,
  `./scripts/doc-check.sh` and `git diff --check` pass. On this host
  `./scripts/run-tests.sh -count=1` passes except the pre-existing
  `cmd/tempest` `TestBackupAndRestoreCommands`/`TestBackupRestoreUsage`
  failures (the `tempest` systemd unit is active) and the pre-existing
  intermittent `TestConnectProxiesBytes` TempDir-cleanup flake (passed
  standalone); the wasm suite needed a newer `node` ahead of the sandstorm
  checkout's Node 14 on PATH. The manual browser check was not run; the
  listing and install paths are covered by the tests above. This was the
  last planned step in the M11 series.
