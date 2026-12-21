# M12-09 - Add the grain panels and capabilities bridge

Milestone: M12 - JavaScript web client migration
Plan item: M12.9
Depends on: M12-04
Blocks: M12-10
Size: one day
Status: implemented

## Context

The grain detail panels use capnp controller methods in
`internal/server/main/viewcontroller.go`:

- `GetDebugLog` -> available lines since a sequence number, `nextSeq`, from the
  server's in-memory log ring (`s.logRing(grainID)`); authorization owner or
  admin; `time` is Unix milliseconds (0 if missing); line text can be up to
  8 KiB, split server-side.
- `GetUsage` -> `GrainUsage`: cgroup v2 memory/CPU/PID counters and limits,
  disk usage/quota flags, memory details and `sampledAtMillis`; owner/admin;
  returns `available=false` without errors when cgroup data is unavailable.
- `ListCapabilities` -> offered powerbox descriptors (`powerbox.OfferedFromDescriptors`,
  omitting unacceptable, decoding known tag payloads) and saved sturdyRefs
  (`server.savedCapability...`/`database` listing, `tokenHashPrefix` 8 bytes,
  label, kind, created Unix seconds, provider grain id/role). Owner/admin.
- `RevokeCapability` -> takes `tokenHashPrefix` bytes, resolves the unique or
  ambiguous row, deletes the grain's own sturdyRef, drops the object via
  `MainView.drop` when no references remain, writes a `capability.revoke`
  audit row, returns `{ok, message}` (ok false for ambiguous prefixes; missing
  prefix returns ok true with a message; trashed grain refused). Owner/admin.

The JS views that consume these are in `internal/browser/main/view_grains.go`
(`viewGrainUsagePanel`, `viewDebugLogPanel`) and
`view_grains.go`'s `viewGrainSettings`, `viewOfferedCapabilities`,
`viewSavedCapabilities`, plus `view_dialogs.go`'s revoke confirmation dialog
and `messages_grains.go`'s `LoadCapabilities`/`ConfirmRevokeCapability`/
`ToggleDebugLog`/`PollDebugLog`/`PollGrainUsage`.

## Goal

The bridge exposes JSON endpoints returning the same debug log, usage snapshot,
offered/saved capability data and revoke result as the capnp controller
methods, with identical authorization and side effects; the DTOs carry no
capnp structs and no bearer tokens (only the hash prefix).

## Requirements

R1. Add `internal/server/main/shell_bridge_grain_panels.go` with:

   - `GET /shell/api/grains/{id}/debug-log?sinceSeq=N` (session-gated; owner
     or admin): returns
     `{"lines":[{"seq":0,"stream":"stdout","time":0,"text":"..."}],"nextSeq":0}`
     using the same ring read as `GetDebugLog` (extract a helper from the
     capnp method so both use one implementation; default `sinceSeq=0`,
     reject a non-integer/negative value with 400). `time` is Unix
     milliseconds as the capnp field. Missing/unknown grain -> 404, no access
     -> 403.

   - `GET /shell/api/grains/{id}/usage` (session-gated; owner or admin):
     returns one object mirroring `GrainUsage` with camelCase fields:
     `{"available":bool,"memoryCurrent":0,"memoryMax":0,"cpuUsageUsec":0,
     "cpuMaxQuota":0,"cpuMaxPeriod":0,"pidsCurrent":0,"pidsMax":0,
     "diskUsedBytes":0,"diskQuotaBytes":0,"diskOverQuota":bool,
     "diskQuotaEnforced":bool,"memoryPeak":0,"memoryAnon":0,"memoryFile":0,
     "memoryKernel":0,"memorySlab":0,"memorySock":0,"memoryShmem":0,
     "memoryEventsHigh":0,"memoryEventsMax":0,"memoryEventsOom":0,
     "memoryEventsOomKill":0,"sampledAt":""}`
     (`sampledAt` RFC3339 or empty when unavailable). Use the same compute
     path as `GetUsage`; do not start a container just to read usage.

   - `GET /shell/api/grains/{id}/capabilities` (session-gated; owner or
     admin): returns
     ```json
     {"offered":[{"quality":"preferred","tags":[{"id":"0x0000000000000000",
       "interfaceName":"ApiSession","canonicalUrl":"...",
       "authentication":"...","oauthRequired":false,"oauthScopes":["..."],
       "unreadable":false}]}],
      "saved":[{"tokenHashPrefix":"<unpadded base64url>","label":"...",
       "kind":"grainObject|grainView|unknown","created":0,
       "providerGrainId":"...","providerRole":""}]}
     ```
     Copy `powerbox.OfferedCapability`/`OfferedTag` and
     `database`/`external.SavedCapabilityInfo` fields. `tag.id` is the 64-bit
     tag id as a lowercase `0x...` hex string (JSON numbers lose precision);
     `created` is Unix seconds (0 unknown); `tokenHashPrefix` is unpadded
     base64url. Reuse the existing helpers (`offeredCapabilities`,
     `savedCapabilityKind`, `foldCapabilityLabel`, the database saved listing)
     rather than reconstructing the logic in the handler.

   - `POST /shell/api/grains/{id}/capabilities/revoke` (session-gated, CSRF):
     body `{"tokenHashPrefix":"<unpadded base64url>"}`. Decode base64url
     strictly (reject empty/invalid with 400; reject decoded length other than
     8 bytes with 400 if the existing implementation does), run the same code
     as `RevokeCapability` (extract a helper from the capnp method), return
     200 `{"ok":true,"message":"..."}` / `{"ok":false,"message":"..."}` for
     the intentional refusals (ambiguous/missing/trashed as the capnp method
     classifies them). Authorization/IO errors map to 403/404/500.

R2. Extract the shared logic from `uiViewControllerImpl`'s methods into
   unexported helpers and keep the capnp methods as thin wrappers. The bridge
   must not duplicate `authorizeGrainWrite`-style checks or the capability
   revoke audit/drop sequence.

R3. Tests in `internal/server/main/shell_bridge_panels_test.go`:
   - `TestShellDebugLog`: line ordering/cursor/sinceSeq, 403 for non-owner,
     404 for unknown, bad query 400.
   - `TestShellUsage`: available/unavailable shape, limits and memory detail
     fields, authorization.
   - `TestShellCapabilities`: offered descriptors/tags fields, saved rows with
     base64url prefix and kind, owner/admin only.
   - `TestShellRevokeCapability`: unique prefix revokes and audits, ambiguous
     prefix returns `ok:false`, unknown returns `ok:true`, trashed grain
     refused, invalid base64/length 400.

R4. Add endpoint/DTO documentation to `doc/develop/shell-bridge.md`.

## Design

All four endpoints take the grain id in the path and re-run the same
owner/admin authorization as the controller. The capability revoke endpoint
returns `{ok,message}` rather than mapping intentional refusals to HTTP errors
because the old shell renders them as inline text (see
`CapabilityRevokeResult` in `messages_grains.go`). The server's existing
helpers that decode/classify powerbox tags and saved capability rows are the
source of truth; the bridge only adapts them to JSON.

## Steps

1. Extract the shared debug-log/usage/capabilities/revoke helpers from
   `viewcontroller.go` (keep capnp signatures unchanged).
2. Add `shell_bridge_grain_panels.go` handlers and routes.
3. Add the Go tests and doc section.
4. Run the Definition of done, commit on
   `step/M12-09-bridge-grain-panels`, flip the index row, merge to `main`.

## Tests

Named in R3: `TestShellDebugLog`, `TestShellUsage`, `TestShellCapabilities`,
`TestShellRevokeCapability`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(DebugLog|Usage|Capabilities|RevokeCapability)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-09: add shell bridge grain debug log, usage and capabilities` on
  branch `step/M12-09-bridge-grain-panels`, flip the index row, merge to
  `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- `GetUsage`/`GetDebugLog` require owner or admin; a plain collaborator with a
  grant must get 403. Use the same `authorizeGrainWrite`/owner check as the
  capnp method, not the keyring visibility list.
- Capability tag ids are 64-bit values; never serialize them as JSON numbers.
  Use `fmt.Sprintf("0x%016x", id)` (lowercase, leading zeros) and test a high
  value.
- `tokenHashPrefix` is binary; use unpadded base64url both ways. Do not decode
  with standard base64 (it rejects `-`/`_`).
- Revoke must keep the existing audit action `capability.revoke` and the
  "drop only when no references remain" rule; extracting the helper is
  mandatory rather than writing a second delete path.
- Reading usage may start no container; check `GetUsage`'s implementation for
  how it reads the cgroup state and mirror it exactly.

## Implementation notes

- Added `internal/server/main/shell_bridge_grain_panels.go`:
  `GET /shell/api/grains/{id}/debug-log?sinceSeq=N`,
  `GET /shell/api/grains/{id}/usage`,
  `GET /shell/api/grains/{id}/capabilities` and
  `POST /shell/api/grains/{id}/capabilities/revoke` (session + CSRF), with DTOs
  matching R1's field lists and routes registered in `shell_bridge.go`.
- Extracted the shared controller helpers in
  `internal/server/main/viewcontroller.go`; the capnp methods are now thin
  wrappers: `debugLogSince` (GetDebugLog), `usageSnapshot` (GetUsage),
  `listCapabilities` (ListCapabilities) and `revokeCapability` with
  `capabilityRevokeResult` (RevokeCapability). No authorization, audit, drop or
  validation logic is duplicated in the bridge; the revoke handler calls the
  same helper, so its error classification, `capability.revoke` audit row and
  last-reference `MainView.drop` are shared.
- Tests: `internal/server/main/shell_bridge_panels_test.go`
  (`TestShellDebugLog`, `TestShellUsage`, `TestShellCapabilities`,
  `TestShellRevokeCapability`) cover ordering/cursor/sinceSeq/bad query, 403
  non-owner, admin, 404 unknown, 401 no session, the unavailable and live
  cgroup usage shapes with memory details and RFC3339 `sampledAt`, offered
  descriptors/tags (including a high 64-bit `0xfedcba9876543210` tag id as
  lowercase hex) and saved rows (unpadded base64url prefix, folded label,
  kind, no token in the body), revoke success with audit, idempotent
  unknown/repeat, ambiguous `ok:false` deleting nothing, trashed-grain 409 and
  invalid/empty/padded/overlong base64url 400s. RED proven by nine compiling
  mutations (debug/usage/capabilities/revoke authorization disabled, usage
  `sampledAt` suppressed, saved prefix encoded padded, decoded length check
  disabled, trashed check disabled, ambiguous branch disabled); all failed the
  expected test and were restored.
- Deviations: (1) The existing capnp revoke accepts any prefix length from 1
  to 32 bytes (it only refuses empty or >32) and reports those refusals as
  `ok:false`; the bridge keeps that model, so it returns 400 only for empty,
  padded, non-base64url or >32-byte decoded prefixes and still allows short
  prefixes so ambiguity handling works per R1's "if the existing implementation
  does" clause (it does not require exactly 8 bytes). (2) `tag.id` is already
  formatted by `powerbox.OfferedTag.ID` (`0x%016x`), so the handler passes it
  through. (3) `sampledAt` is RFC3339 UTC; `time` is Unix milliseconds matching
  the capnp field, and `nextSeq` is the ring's next assigned sequence (equal to
  the last returned line's seq after a non-empty read, so passing it back as
  `sinceSeq` returns only newer lines).
- Doc: endpoint/DTO documentation added to `doc/develop/shell-bridge.md`
  (committed with the code). No database schema change, so no legacy-import
  parity mapping. DoD: named tests pass; `./scripts/run-tests.sh -count=1
  -timeout 30m` passes (all packages, `internal/server/main` 724s),
  `make build` passes, `./scripts/doc-check.sh` passes (67 commands, 298
  references). No JS/browser surface is added by this bridge-only step, so the
  manual browser check does not apply. `M12-10`, `M12-11` and `M12-12` have
  since been implemented, and `M12-13` has since been implemented, and
  `M12-14` followed; `M12-15` has since been implemented, `M12-16` has since
  been implemented; `M12-17` has since been implemented, `M12-18` has since
  been implemented, `M12-19a` has since been implemented, and `M12-19b` has
  since been implemented; `M12-21` and `M12-22` followed and closed the M12
  plan.
