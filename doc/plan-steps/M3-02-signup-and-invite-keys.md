# M3-02 - Signup and invite keys

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.2
Depends on: M3-01, M0-05
Blocks: M3-08, M3-07b (moves the invite page under `/admin`)
Size: 3-4 days
Status: implemented

## Context

Accounts are created only by `tempest-make-user` (`cmd/tempest-make-user`) or
implicitly as visitors on first credential login
(`CredentialAccount`, `queries.go:327-354`). There is no self-service signup,
no invite keys, and no way to grant the `user` role without shell access.

Sandstorm's model: an admin creates an invite key (a URL), the invitee signs up,
and the key determines the role. The MongoDB export has a `signupKeys`
collection.

## Goal

An admin can issue single-use invite links with a role and an expiry; an invitee
can open the link, set up a login (dev/email/OAuth), and lands with that role.
Redemption is atomic and auditable.

## Requirements

R1. Table:

```sql
CREATE TABLE IF NOT EXISTS invites (
  tokenHash BLOB PRIMARY KEY,     -- sha256 of the token, never the token
  role TEXT NOT NULL,             -- 'visitor' | 'user' | 'admin'
  note TEXT NOT NULL DEFAULT '',
  email TEXT NOT NULL DEFAULT '', -- address the invite was sent to; '' = link-only
  createdBy TEXT REFERENCES accounts(id), -- NULL for CLI/import invites
  createdAt INTEGER NOT NULL,
  expiresAt INTEGER,              -- NULL = never
  usedBy TEXT REFERENCES accounts(id),
  usedAt INTEGER
);
```

   Store only the hash, matching the `sturdyRefs` convention. `createdBy` is
   nullable so a headless invite (the CLI or the importer) can exist without a
   logged-in admin; a NULL `createdBy` with `note = 'cli'` marks a CLI invite.
   The `email` column is display/parity only in this step: it records the
   address an invite was sent to, but signup itself accepts a dev name (see
   R3).
R2. Admin-only routes: `POST /admin/invites` (role, note, expiryDays) -> returns
   the URL once; `GET /admin/invites` lists (id = hash prefix, role, note,
   created, expires, used-by); `POST /admin/invites/{id}/revoke` deletes.
R3. Signup route: `GET /signup/{token}` renders a form; `POST /signup/{token}`
   creates an account:
   - validates the token hash, expiry, and unused state inside one transaction
   - creates `accounts` (role from the invite) + a `credentials` row for the
     chosen login method. In this step the only login method is a `dev` name:
     the current `email` flow verifies control of an address, not a credential
     row, so an email address is **not** accepted as a signup credential here.
     `M3-04` adds provider/verified-email linking; it can reuse
     `database.InviteByToken` + `database.RedeemInvite` to attach a provider
     credential to an invited account
   - marks the invite used (atomic: `UPDATE invites SET usedBy=?, usedAt=? WHERE
     tokenHash=? AND usedBy IS NULL` and check `RowsAffected()==1`)
   - writes a `UserSession` cookie and a `sessions` row
R4. Email invites: `POST /admin/invites` with `email` sends the link via
   `SMTPConfig.SendMail`; the email contains the URL and the role. If SMTP is
   unconfigured, the response says so and still shows the link for the admin to
   copy (the token is not stored, so this is its only display).
R5. Role assignment is exactly the invite's role. An admin invite can create an
   admin - require a confirmation checkbox in the UI. The durable audit row
   (`M3-07b`'s `writeAudit`) does not exist yet; this step logs the creation via
   `slog` and `M3-07b` routes it through `writeAudit`.
R6. Expiry: default 7 days; the admin may choose never. An expired invite
   returns 410 with "this invite has expired".
R7. Existing accounts: if the signup credential already maps to an account,
   reject with "you already have an account; log in instead" rather than
   creating a duplicate (respect `credentials` PK).
R8. Shell: invite management is a server-rendered plain-HTML page shipping in
   this step, under the admin-only routes from R2; the signup page likewise
   does not require the shell bundle (plain HTML like `/login/dev` at
   `server.go:196-212` as of M0-02; `:181-197` before it). `M3-07b` later
   re-hosts the same page inside its `/admin` shell; it does not gate this
   step.

## Design

Token: `tokenutil.Gen128Base64()`; URL `${BASE_URL}/signup/${token}`.
Hash with `sha256.Sum256([]byte(token))`, store `hash[:]`.

## Steps

1. `schema.go`: table.
2. `queries.go`: `CreateInvite`, `ListInvites`, `RevokeInvite`,
   `RedeemInvite(tokenHash, accountID) (role, error)`.
3. `server.go`: `/signup/{token}` GET/POST; admin invite routes.
4. `cmd/tempest-make-user` or a new `tempest-make-invite` CLI for headless
   deployments: prints the URL (no admin UI needed). Do this - it is the only
   way to bootstrap an admin on a fresh install.
5. Server-rendered invite page (plain HTML, admin-only; `M3-07b` moves it
   under `/admin`).
6. `make build`.

## Tests

- `TestInviteRedeemCreatesAccountWithRole`.
- `TestInviteSingleUse`: second redemption fails.
- `TestExpiredInviteRejected`.
- `TestInviteTokenNotStoredInPlaintext`: row contains the hash, not the token.
- `TestInviteRevokedCannotRedeem`.
- `TestInviteExistingCredentialRejected`.
- `TestAdminInviteRequiresAdmin`.

## Legacy import parity

**Required in this commit.** Sandstorm's `signupKeys` collection stores the
token as `_id` (plaintext), plus `used` (bool), `note`, `email`, `quota`, and
`definitelySent`. It does **not** carry a role, creator, or timestamp: the
signup key is what made a Sandstorm account a `user` (see the importer's
`signupKey` handling in `decodeUser`). Import mapping:

- one row per key, `tokenHash = sha256(_id)`;
- `role` = `user` (or `admin` when the document has `isAdmin`, or a valid
  `role` field — the importer accepts both, but real exports have neither);
- `createdBy` = the first imported admin, else NULL (the first release can be
  bootstrapped without an admin);
- `createdAt` from a `created` timestamp when present, else the import time;
- `used` keys get `usedAt` (best available timestamp; Sandstorm records no
  redeemer) and `usedBy` NULL, so they can never be redeemed;
- `expiresAt` NULL: Sandstorm invite keys do not expire.

Unused Sandstorm invite URLs must keep working after migration, which is why
the plaintext token must be hashed exactly as Tempest hashes its own: Sandstorm
stores the token itself, so `sha256(token)` matches. `TestImportSignupKeysRedeem`
imports one unused and one used key and asserts the first redeems while the
second does not.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `tempest-make-invite --role user` prints a URL; opening it creates a
  user who can install apps; the same URL fails the second time. The CLI's
  database path is compile-time (`/usr/local/var/lib/...`), so on a host without
  the installed layout the automated equivalents are
  `cmd/tempest-make-invite`'s `TestMakeInviteBootstrap` (URL, role, single use,
  NULL creator) plus the `/signup` HTTP tests; the manual check was not run.

## Pitfalls

- Do not put the role in the URL as a query parameter - it is a privilege
  escalation vector. The role lives in the invite row.
- `RedeemInvite` must be one transaction including account creation; a
  half-created account with a used invite is unrecoverable.
- Login after signup: call `server.startSession` (`M3-01`) only *after* the
  signup transaction commits. `CredentialAccount` finds the credential and
  returns the invited account; if the transaction is still open, the new
  `sessions` row's account (and the credential lookup) cannot see the account
  yet, and `CredentialAccount` would try to create a second, visitor account
  with the same `(type, scopedId)`. Commit first, then start the session.
- `createdBy` is nullable (implemented; the CLI leaves it NULL with
  `note = 'cli'`). A NOT NULL column would make a fresh install unable to
  bootstrap an invite before any admin exists.
- Email delivery failures must not consume the invite.

## Implementation notes

Status: implemented (commit `911d443`). Post-step locations:

- `internal/server/database/schema.go:232-261`: the `invites` table.
- `internal/server/database/queries.go:1570-1804`: `Invite`, `CreateInvite`,
  `InviteByToken`, `ListInvites`, `RevokeInvite`, `RedeemInvite`, `AccountRole`,
  `FirstAdminAccountID`, and the NULL helpers. `ErrNoSuchSession` now starts at
  `:1806`.
- `internal/server/tokenutil/tokenutil.go:11-18`: `HashToken`, the single
  sha256 encoding used by the server, the CLI, and the importer.
- `internal/server/main/invites.go`: `requireAdmin` (`:57`), signup handlers
  (`:109`, `:138`), admin list/create/revoke (`:311`, `:381`, `:530`), and the
  templates (`:577`, `:600`).
- `internal/server/main/server.go:490-504`: route registration under the root
  host.
- `cmd/tempest-make-invite/main.go`: the CLI; `createInvite` is factored out and
  unit-tested in `main_test.go`.
- `internal/server/database/legacy/import.go:340-432`: `signupKeyDoc`,
  `decodeSignupKey`, `importSignupKeys`; called from `Import`.
- `internal/make/make.go:388` builds the new command;
  `scripts/run-tests.sh:13` adds its package.

Tests added: `TestInviteRedeemCreatesAccountWithRole`,
`TestInviteSignupFormRenders`, `TestInviteSingleUse`,
`TestExpiredInviteRejected`, `TestInviteRevokedCannotRedeem`,
`TestInviteExistingCredentialRejected`, `TestAdminInviteRequiresAdmin`,
`TestAdminInviteAdminRoleRequiresConfirmation`,
`TestInviteEmailWithoutSMTPShowsLink`, `TestAdminRevokeInvite`,
`TestInviteRoleNotInURL`, `TestInviteTokenNotStoredInPlaintext`,
`TestInviteRedeemReturnsRole`, `TestInviteSingleUse` (database),
`TestExpiredInviteRejected` (database), `TestInviteNeverExpires`,
`TestImportSignupKeysRedeem`, and the CLI's `TestMakeInviteBootstrap`,
`TestMakeInviteAttributesFirstAdmin`, `TestMakeInviteRejectsBadInput`.

Deviations (all were the recommendation offered when the clarify timed out):

1. Signup accepts a dev name only. R3's "email address pending verification"
   contradicts its own requirement to write a UserSession: an unverified email
   cannot safely log in, and no verified-email login flow exists until M3-05's
   providers. `POST /admin/invites` with an email still delivers the link.
   (`M3-04` added the framework those providers use, including the invite-aware
   callback path.)
2. No `auditLog` row in this commit: the table and `writeAudit` helper belong to
   M3-07b. Creation and revocation were logged via `slog`; **`M3-07b` has since
   routed both through `writeAudit`** (`invite.create`/`invite.revoke`) and the
   invite forms now carry the per-session CSRF token.
3. `invites.createdBy` is nullable rather than NOT NULL, as the Pitfalls
   recommend, so the CLI and importer can issue invites before any admin exists.
4. The manual CLI DoD was replaced by `TestMakeInviteBootstrap` (the CLI cannot
   open the compile-time database path on an uninstalled host).

For `M3-07b`: deleting a user must now `UPDATE invites SET createdBy = NULL
WHERE createdBy = target` (and `usedBy`, in `database.DeleteAccount`) rather
than deleting the invites, or an unused link
created by the deleted admin would stop working. `M3-04` consumes the invite
seam in `loginWithInvite` (it calls `InviteByToken` + `RedeemInvite` on an
OAuth-created account); a provider step adds no invite logic.
