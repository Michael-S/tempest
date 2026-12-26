# M3-03 - Profile editing and wiring Identity into sessions
Status: implemented (2026-12-13)

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.3
Depends on: M0-02, M1-01
Blocks: M4-01, M4-04c
Size: 2-3 days

## Context

`identity.Profile` (`capnp/identity.capnp:60-90`) has `displayName`,
`preferredHandle`, `picture` (`Util.StaticAsset`) and `pronouns`. Profiles are
stored in `accounts.profile` and imported (`legacy/import.go:205-216`) but there
is no UI to edit them.

`internal/server/main/identity.go` implements `Identity.getProfile` - 21 lines,
never constructed anywhere. So `getProfile()` is dead code and apps cannot see
who is using them beyond `UserInfo` (which `M0-02` now fills).

`SandstormApi.getIdentityId` is a stub (`sandstorm-api.go:45-47`) that apps call
to map an `Identity` capability back to an id.

## Goal

Users can edit display name, handle, pronouns and avatar. The server can build
an `Identity` capability for any account and hand it to apps, and
`getIdentityId` works. `UserInfo` stays consistent with the profile.

## Requirements

R1. Profile editing UI: display name (1-64 chars), handle (lowercase letters,
   digits, underscore; not starting with a digit; 3-32 chars; uniqueness is NOT
   required - see the schema comment), pronouns enum, avatar upload
   (PNG/JPEG/WebP, max 1 MiB, square-cropped client-side to 64x64 and 256x256).
R2. Server routes on the root host:
   - `GET /account/profile` (JSON)
   - `POST /account/profile` (JSON: displayName, handle, pronouns)
   - `POST /account/avatar` (multipart, `image` field)
   - `GET /avatar/{accountId}/{size}` where size is `64` or `256`
   All authenticated; `/avatar/*` is public (apps embed it) but only serves the
   stored image for the account id.
R3. Avatars stored at
   `<localstatedir>/sandstorm/avatars/<accountId>/<size>.png`; served with
   `Cache-Control: public, max-age=3600`, `Content-Type: image/png`, and
   `X-Content-Type-Options: nosniff`.
R4. `Profile.picture` is a `Util.StaticAsset`. Set its URL to
   `https://<root>/avatar/<accountId>/64`. Implement a minimal
   `StaticAsset`-returning helper (the schema's `StaticAsset` may be an interface
   or a struct with `path`/`mimeType` - read `capnp/util.capnp` and follow it).
R5. New `func identityForAccount(tx database.Tx, accountID types.AccountID) (identity.Identity, error)`
   in `internal/server/main/identity.go`, returning
   `identity.Identity_ServerToClient(identityImpl{profile})`.
R6. `SandstormApi.getIdentityId(identity) -> id`: implement by snapshotting the
   capability and type-asserting `identityImpl` (same pattern as
   `viewsPuller.Attach`, `external-api.go:266-278` as of M0-02; `:262-274`
   before it). Return the account id.
   For foreign identities (another server), return `Unimplemented` with a clear
   message.
R7. `UserInfo` (built in `getWebSession`) is populated from the same profile:
   `displayName`, `preferredHandle`, `pronouns`, `pictureUrl`. One helper, two
   call sites.
R8. Handle validation errors surface as 400 with a specific message; the UI
   shows it inline.

## Design

```go
func profileFromAccount(tx database.Tx, id types.AccountID) (identity.Profile, error) {
    p, err := tx.AccountProfile(id)
    if err != nil { return identity.Profile{}, err }
    return p, nil
}
```

`AccountProfile` already exists (`queries.go:161-171`). Add `SetAccountProfile`.

## Steps

1. `queries.go`: `SetAccountProfile`, `AccountExists`.
2. `internal/server/main/avatar.go` (new): storage, routes, validation.
3. `identity.go`: `identityForAccount`, picture URL injection.
4. `server.go`: profile routes; `getWebSession` uses the shared `UserInfo` builder.
5. `sandstorm-api.go`: `GetIdentityId`.
6. Shell: profile page.
7. `make build`.

## Tests

- `TestSetProfileRoundTrip`.
- `TestHandleValidation` (empty, uppercase, leading digit, too long).
- `TestAvatarUploadAndServe`: upload a 1x1 PNG, GET both sizes, correct
  content type and bytes.
- `TestAvatarRejectsOversizeAndWrongType`.
- `TestAvatarPathTraversal` (`/avatar/../../etc/passwd`).
- `TestIdentityGetProfile`.
- `TestGetIdentityIdRoundTrip`.
- `TestUserInfoMatchesProfile`.

## Legacy import parity

Profiles are already imported (`importUsers`). Extend it to also import
`pronouns` and the profile picture if the snapshot contains one (Sandstorm
stores avatars as a `profilePicture` blob or in a separate collection depending
on version - inspect the snapshot). If the picture cannot be imported, leave
`picture` empty and add a `M7-05` parity row. Add an import test asserting
`displayName`/`handle`/`pronouns` round-trip.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: change display name and avatar, open a grain, confirm the app sees the
  new name (test-app logs headers; `M4-01` adds the header).

## Pitfalls

- `Profile.displayName` is `Util.LocalizedText` (a struct with `defaultText` and
  a list), not `Text`. Build it with `NewDisplayName()` and
  `SetDefaultText(...)`, as `import.go:208-210` does.
- `Profile.picture` being a capability means every profile decode allocates a
  client. Release it when done, or use a struct-shaped `StaticAsset` if the
  schema allows - check first.
- Do not allow SVG avatars: they are an XSS vector when served from the same
  origin as the shell.
- Avatar files must be written atomically (temp file + rename) so a concurrent
  GET never serves a truncated image.

## Implementation notes

Implemented as `404f58b` on `step/M3-03-profile-editing` (merged to `main`).

Post-step map:

- `internal/server/database/queries.go:838` `AccountProfile` (now maps a
  missing row to `ErrNoSuchAccount`), `:856` `SetAccountProfile`, `:882`
  `AccountExists`.
- `internal/server/main/profile.go`: `validateDisplayName`, `validateHandle`,
  `buildProfile`, `profileJSON`, `:146` `handleGetProfile`, `:188`
  `handleUpdateProfile`, `:292` `applyProfileToUserInfo`.
- `internal/server/main/avatar.go`: `:78` `avatarExists`, `:90` `avatarURL`,
  `:99` `handleAvatarUpload`, `:177` `handleAvatarGet`, `resizeSquare`,
  `writeAvatar`.
- `internal/server/main/identity.go:83` `avatarAsset` (a `Util.StaticAsset`
  server), `:97` `identityForAccount`.
- `internal/server/main/sandstorm-api.go:47` `GetIdentityId`.
- `internal/server/main/server.go:473-486` routes, `:554-562` profile read in
  `getWebSession`, `:645-647` `UserInfo` fill, `:696` `accountProfile`.
- `internal/config/derived.go:17` `AvatarsDir`;
  `internal/server/main/init-storage.go` creates it.
- Shell: `internal/browser/main/profile.go` (messages, fetch helpers and
  `viewAccountProfile`), `#/account/profile` in the `Navigate` route, nav and
  focus in `view.go`, form state in `model.go`.

Tests added:

- `TestSetProfileRoundTrip`, `TestHandleValidation`, `TestProfileRequiresSession`,
  `TestUserInfoMatchesProfile`, `TestIdentityGetProfile`,
  `TestGetIdentityIdRoundTrip` (`internal/server/main/profile_test.go`).
- `TestAvatarUploadAndServe`, `TestAvatarRejectsOversizeAndWrongType`,
  `TestAvatarPathTraversal` (`internal/server/main/avatar_test.go`).
- `TestImportUserProfileRoundTrip` (`internal/server/database/legacy/import_test.go`).

Deviations:

1. **Avatar processing is server-side.** R1 says the client crops; the shell
   does send the original file, and the server center-crops and scales anyway
   (defence in depth, and the API stays usable without JS canvas tricks). This
   added `golang.org/x/image` (WebP decode, Catmull-Rom scaling), the first
   non-stdlib image dependency.
2. **`identityForAccount` is a `*server` method**, not the free function in
   R5, because `Profile.picture` needs the configured scheme (http/https) and
   root domain. `identityImpl` stores the capability-free profile and rebuilds
   a fresh `Profile` message per `getProfile` call, so the picture capability
   is owned by the result message.
3. **`Profile.picture` is omitted when no avatar file exists.** The public
   route would 404; an invalid/404 URL in an app is worse than no picture.
4. `UserInfo.identityId` and `UserInfo.identity` were unset here. R7 lists only
   displayName/preferredHandle/pronouns/pictureUrl; `M4-01` later set
   `identityId` to a 32-byte digest of the account id (the bridge requires that
   length). `M17-15` later set `UserInfo.identity` to a session-scoped Identity
   capability for the acting user; `M4-04a` shipped the powerbox foundation
   only, and `M4-04c` returns an empty result for identity requests in release
   1 (its R2), so a contacts/powerbox Identity source remains future work.
5. `POST /account/profile` accepts partial JSON (any subset of the three
   fields), so the shell can save one control without resending all of them.

Legacy import parity: `importUsers` now reads Sandstorm's `profile.pronoun`
and maps the same four enum names; profile pictures remain unimported (the
`StaticAssets`/GridFS mapping does not exist yet). The parity table in
`M7-05a-import-fixtures-and-mappings.md` carries both rows.

The manual Definition-of-done check (open a grain and see the new name in the
test-app) needs a privileged `make dev` and was not run here; the automated
`TestUserInfoMatchesProfile` and `TestIdentityGetProfile` cover the server
side of the same path. `./scripts/run-tests.sh` and `make build` pass.

This step unblocks `M3-07b`, which is why it was implemented ahead of it
(`M3-07b` lists `M3-03` as a dependency).
