# M17-21 - Guest account conversion and merge

Milestone: M17 - Sandstorm parity completion
Plan item: M17.21
Depends on: M2-03, M3-01, M3-02
Blocks: nothing
Size: 2-3 days
Status: planned

## Context

Anonymous visitor accounts and keyring aggregation exist (`internal/server/
main/anonymous.go`, `database/queries_accounts.go`), and sharing links create
visitor sessions. Sandstorm lets a guest convert to a named account while
retaining grains/shares. Tempest has no `convertAnonymous`/`mergeAccounts`
equivalent. Line numbers are as of Tempest commit `9e1fb85`.

## Goal

A guest can sign up without losing grains they created, shares granted to
them, or stored keyring entries; when a matching named account already exists,
the user can explicitly merge the guest's resources into it with a clear
conflict policy.

## Requirements

R1. Add a server-side conversion transaction that upgrades an anonymous
   account to a named account (credential attached) or merges it into an
   existing account after the user proves ownership of that account through a
   normal login/provider/invite flow. Never trust a client-supplied account id
   without the session/credential proof.
R2. Move/retain: owned grains, keyring entries, grants (as owner and grantee),
   API tokens if any, activity/notifications, org memberships, and invited
   role where permitted. Do not duplicate grants or leave dangling foreign
   keys; define deterministic conflict handling for the same grain in both
   accounts (keep existing named account entry, merge permissions if schema
   allows, otherwise report conflict).
R3. Give the guest an explicit UI path from the guest banner/account page and
   login/signup flow: sign in/provider or create account; after authentication
   show a confirmation describing what will be moved. Offer cancel. For an
   existing account require an explicit merge confirmation and audit it.
R4. Role safety: merging cannot promote a guest above the target account's
   role or bypass invites/registration settings; an admin account is never
   merged implicitly. Reject converting a disabled/deleted account.
R5. Update the guest session cookie to the named account and revoke/rotate
   the anonymous session safely; old link grants remain valid only as allowed.
   Add audit event for conversion/merge and tests for ownership/cookie state.

## Design

Implement `database` transaction helpers `ConvertAnonymousAccount` and
`MergeAccountResources` with a single commit, updating all references that
carry account ids. The HTTP flow uses existing login/provider completion to
establish authority, then calls the helper. Preserve the guest account row as
a tombstone or delete after move only when no historical audit row needs it;
follow the existing account deletion conventions.

## Steps

1. Add DB conversion/merge helpers and conflict rules.
2. Wire a server route/flow after authentication and guest banner UI.
3. Add cookie/session switch and audit.
4. Add tests and docs.

## Tests

- `TestGuestConversionPreservesOwnedGrainAndShare`.
- `TestGuestMergeMovesGrantsWithoutDuplicates`.
- `TestGuestConversionRequiresAuthenticatedTarget`.
- `TestGuestMergeCannotEscalateRole`.
- `TestGuestConversionSwitchesSessionAndRejectsOldDesktopSession`.
- `TestGuestMergeConflictReportedWithoutPartialCommit`.

## Legacy import parity

No schema change expected; uses existing account/keyring/grant tables. No new
import mapping; state that imported accounts are already named and have no
guest-conversion history.

## Definition of done

`make build`; `./scripts/run-tests.sh`; `./scripts/run-js-tests.sh`;
`go generate ./internal/browser/intl/...`; `./scripts/doc-check.sh`.

## Pitfalls

- The conversion must be one transaction; partial moves strand grains.
- Do not merge two accounts based solely on matching email without proving
  ownership of the target via login.
- Check every FK carrying account ids (grants, keyring, sessions, activity)
  before deleting/merging an account.
