# M17-14 - Implement SandstormApi.shareCap

Milestone: M17 - Sandstorm parity completion
Plan item: M17.14
Depends on: M17-12
Blocks: nothing
Size: 1-2 days
Status: implemented

## Context

`internal/server/main/sharing.go` had `sandstormApiImpl.ShareCap` returning
`Unimplemented`. The shared view model and named grants exist from M2/M4, and
powerbox request/offer infrastructure exists. Sandstorm apps call `shareCap`
to share a capability with another user or mint a shareable reference. Line
numbers in the original plan text are as of commit `9e1fb85`.

The schema signature (`capnp/grain.capnp:49-50`) is:

```
shareCap @2 (cap :Capability, displayInfo :Powerbox.PowerboxDisplayInfo)
         -> (sharedCap :Capability, link :SharingLink)
```

Its doc comment describes `sharedCap` as a revocable wrapper (membrane) around
`cap`, revocable via `link`, auto-revoked when `link` is discarded, intended for
apps that implement their own communications link. There is no target account,
email, permission mask or token parameter, and the result is a capability, not
a share-link token. `SharingLink` has only `getPetname`; `ViewSharingLink`
(role assignment) belongs to `shareView`. Upstream Sandstorm never implemented
`shareCap` either (`src/sandstorm/supervisor.c++` has it commented out).

## Resolved design choices

Formerly in `design_choices.md`; all three questions use the recorded
recommendations and the handoff was applied and deleted. Do not recreate it.

1. **Schema-faithful in-memory membrane (Q1 option A).** `ShareCap` accepts a
   valid capability and `displayInfo`, returns a generic forwarding membrane
   as `sharedCap` and a `SharingLink` whose `getPetname` carries the display
   title (fallback grain title); dropping the link revokes the membrane. It
   creates no named grant, sharing token, API token or sturdy reference. It is
   not persistent, because a generic forwarding membrane cannot persist the
   wrapper; the schema's "if cap is persistable, then both sharedCap and link
   also are" is not met and is documented.
2. **Grain-owner-scoped authorization (Q2 option A).** `SandstormApi` is
   per-grain with no caller session, matching `shareView`'s attribution to the
   grain owner. Require the grain to exist and be live, apply
   `canCreateSharingLink` (outside-collaboration policy, since the recipient is
   an unknown channel recipient), write a `capability.share` audit row with the
   grain owner as actor, and re-check grain liveness/ownership on every wrapped
   call. No per-user live-grant check is possible; API-token caps remain on the
   outer session membranes and `shareCap` neither mints nor widens capabilities.
3. **In-memory only (Q3 option A).** No database row is created, so shell
   sharing pages cannot list or revoke these shares and a server restart drops
   them; this is documented in `doc/powerbox.md` and
   `doc/develop/api-compat.md`.

| Question | Choice |
| --- | --- |
| shareCap shape | A: schema-faithful in-memory membrane + SharingLink |
| Caller/policy/token cap | A: grain-owner-scoped, org link policy, outer session caps |
| Persistence/revocation | A: in-memory only; revoke on link drop/connection/trash/owner change |

## Goal

An app can share a capability through `SandstormApi.shareCap` and receive a
revocable membrane plus a petname-bearing `SharingLink`, with tight revocation
on link drop, connection loss and grain lifecycle changes, matching the schema
and the shell's existing link policy/audit conventions.

## Requirements

R1. Implement `ShareCap` with the schema's `cap` and `displayInfo` parameters:
   - refuse a missing/invalid capability and a trashed or missing grain;
   - accept only a grain the caller's `SandstormApi` represents, with the
     grain owner as actor (there is no caller session on this per-grain API);
   - return a generic capability membrane that forwards every interface
     unchanged and refuses calls once revoked;
   - return a `SharingLink` whose `getPetname` Assignable carries the folded
     display title, falling back to the folded grain title.

R2. Persist no named grant or share token: `shareCap` writes no `grants`,
   `apiTokens`, sharing-token or `sturdyRefs` row and stores no plaintext
   token. The returned `link` is an in-memory `SharingLink`; the membrane is
   not persistent and a restart revokes it.

R3. Revocation and policy match shell-created shares:
   - revoke when `link`'s last reference is dropped, when the app connection
     or container ends, and when the grain is trashed, purged or changes owner
     (re-checked on every wrapped call);
   - apply the grain owner's outside-collaboration organization policy
     through `canCreateSharingLink`;
   - write one `capability.share` audit row: actor = grain owner, target =
     grain id, detail = folded title (never the capability or a token).

R4. No capability widening: `shareCap` creates no grant or token and returns
   only a forwarding membrane. A restricted API-token session's permission cap
   remains enforced by the outer session-level membranes around capabilities
   handed to a user session.

R5. Update `doc/develop/api-compat.md`, `doc/powerbox.md` and the roadmap
   unimplemented note; remove the old `Unimplemented` test.

## Design

`internal/server/main/sharecap.go` implements `ShareCap` with a generic
`shareCapHook` (`capnp.ClientHook`) wrapping an owned `capnp.ClientSnapshot`.
`Send`/`Recv` call `checkAlive`, which refuses when revoked and re-reads
`GrainInfo`/`GrainTrashed` on every call (missing, trashed or changed owner
revokes; transient DB errors fail closed without permanent revocation).
`Shutdown` releases the inner snapshot. `shareCapLinkImpl` implements
`SharingLink.getPetname` with the existing `textAssignable` and revokes the
hook in `Shutdown`. No shared transaction-scoped grant/link helper was needed
because the method creates no database rows; the audit row is written in the
same transaction that reads the grain owner and checks the org policy.

## Steps

1. Implement `ShareCap` and the generic membrane in `sharecap.go`; remove the
   `Unimplemented` stub from `sharing.go`.
2. Add the `capability.share` audit action and its row.
3. Replace the old `TestShareCapReturnsUnimplementedWithMessage` with the
   schema-faithful tests in `sharecap_test.go`.
4. Update `doc/powerbox.md`, `doc/develop/api-compat.md`, `doc/roadmap.md`,
   the M4-05 notes and the index.

## Tests

- `TestShareCapReturnsRevocableMembrane`.
- `TestShareCapRevokedWhenLinkDropped`.
- `TestShareCapRefusesNilCap`.
- `TestShareCapPetnameFallsBackToGrainTitle`.
- `TestShareCapWritesAuditAndNoGrantOrToken`.
- `TestShareCapRespectsOutsideCollaboration`.
- `TestShareCapRevokedWhenGrainTrashed`.
- `TestShareCapRestrictedApiTokenCannotWiden`.

RED was proven by mutation for revoke-on-link-drop, org-policy refusal,
trash-triggered revocation and the audit row (each named test failed with the
deciding site disabled and the tree restored afterwards).

## Legacy import parity

No schema change, so `import.go` and the `M7-05a` parity table are unchanged.
`shareCap` creates no `grants`, `apiTokens`, sharing-token or `sturdyRefs`
rows; there is nothing new for the importer to map.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/doc-check.sh`.

## Implementation notes

- Code: `internal/server/main/sharecap.go` (new), `sharecap_test.go` (new),
  `sharing.go` (removed stub), `admin.go` (new `capability.share` constant),
  `sharing_schedule_test.go` (removed the old unimplemented-message test).
- `ShareCap` reads the display title, folds it with `foldCapabilityLabel`,
  falls back to the folded grain title, and writes one audit row inside the
  transaction that verifies owner, trashed state and org policy. The membrane
  re-checks grain existence, trash state and owner on every call; `Shutdown`
  releases the inner snapshot once. `link.Shutdown` only revokes the hook, so
  an outstanding `sharedCap` reference keeps the inner capability alive until
  it is itself released.
- Deviations from the originally authored step prose (all are the resolved
  recommendations above):
  1. **No named-account/email or permission-mask variant.** The schema
     `shareCap @2` has no target account, email, permission mask or token
     parameter and returns a capability, not a token; adding a new RPC was
     option B and was not taken. `addNamedGrant`/`makeSharingToken` stay the
     shell and `shareView` mutation paths and are not duplicated here.
  2. **No persisted grant or link token.** Option A in-memory membrane; no
     `grants`, `apiTokens`, `sturdyRefs` or token row is written, so the shell
     sharing pages cannot list these shares and the share is lost on restart.
     The schema's persistability sentence is not met because the membrane is
     not persistable.
  3. **No per-user caller check (R1/R4).** `SandstormApi` is per-grain/per-
     container with no user session, so the actor is the grain owner and the
     visitor/grantee/admin test cases from the original test list do not apply;
     `TestShareCapRestrictedApiTokenCannotWiden` instead shows the outer
     API-token session membrane still clamps permissions passed through the
     shareCap membrane and that no grant is added.
  4. **Test list replaced.** The six originally named tests described named
     grants, hashed link tokens and shell-style grantee checks; the implemented
     suite is the eight tests listed above.
  5. **Link policy applies.** `canCreateSharingLink` refuses under an
     outside-collaboration organization policy, like `shareView` and shell link
     sharing, because the recipient is unknown.
- Docs: `doc/powerbox.md`, `doc/develop/api-compat.md`, `doc/roadmap.md` were
  updated in the code commit; the plan files in a separate docs commit.
- Verification: `make build`, `./scripts/run-tests.sh -count=1` (all packages
  pass, including `internal/server/main`) and `./scripts/doc-check.sh` pass.
  The manual app/browser DoD was not run (no installed launcher/browser); the
  capability seam is test-covered in-process.

## Pitfalls

- The membrane owns one inner capability reference; release it on every error
  path before the results message takes ownership.
- Never store a plaintext token: this implementation creates no token at all.
- Keep the authorization grain-scoped to match `shareView`; `SandstormApi` has
  no caller session to check per-user live grants against.
