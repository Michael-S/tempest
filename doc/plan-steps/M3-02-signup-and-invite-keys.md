# M3-02 - Signup and invite keys

Milestone: M3 - Accounts, auth providers, admin
Plan item: M3.2
Depends on: M3-01, M0-05
Blocks: M3-08, M3-07b (moves the invite page under `/admin`)
Size: 3-4 days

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
  createdBy TEXT NOT NULL REFERENCES accounts(id),
  createdAt INTEGER NOT NULL,
  expiresAt INTEGER,              -- NULL = never
  usedBy TEXT REFERENCES accounts(id),
  usedAt INTEGER
);
```

   Store only the hash, matching the `sturdyRefs` convention.
R2. Admin-only routes: `POST /admin/invites` (role, note, expiryDays) -> returns
   the URL once; `GET /admin/invites` lists (id = hash prefix, role, note,
   created, expires, used-by); `POST /admin/invites/{id}/revoke` deletes.
R3. Signup route: `GET /signup/{token}` renders a form; `POST /signup/{token}`
   creates an account:
   - validates the token hash, expiry, and unused state inside one transaction
   - creates `accounts` (role from the invite) + a `credentials` row for the
     chosen login method (`dev` name, or `email` address pending verification)
   - marks the invite used (atomic: `UPDATE invites SET usedBy=?, usedAt=? WHERE
     tokenHash=? AND usedBy IS NULL` and check `RowsAffected()==1`)
   - writes a `UserSession` cookie and a `sessions` row
R4. Email invites: `POST /admin/invites` with `email` sends the link via
   `SMTPConfig.SendMail`; the email contains the URL and the role. If SMTP is
   unconfigured, return an error telling the admin to copy the link manually
   (the UI already shows it).
R5. Role assignment is exactly the invite's role. An admin invite can create an
   admin - require a confirmation checkbox in the UI and log it to the audit
   log (`M3-07`).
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

**Required in this commit.** Sandstorm's `signupKeys` collection has
`_id` (the token), `role`/`isAdmin`, `created`, `used`, `owner`. Import:

- insert a row per key with `tokenHash = sha256(_id)`,
- `role` from the document (`admin` when `isAdmin`, else `user`),
- `createdBy` = the key's `owner` if it maps to an imported account, else the
  first imported admin (fall back to a synthetic system account if none),
- `usedAt`/`usedBy` when the document says it was used (map the user id).

Unused Sandstorm invite URLs must keep working after migration, which is why
the plaintext token must be hashed exactly as Tempest hashes its own: Sandstorm
stores the token itself, so `sha256(token)` matches. Add an import test that a
snapshot key redeems successfully.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `tempest-make-invite --role user` prints a URL; opening it creates a
  user who can install apps; the same URL fails the second time.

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
- `createdBy` is `NOT NULL`; a headless CLI invite needs an account to attribute
  it to. Use the first admin, or add a nullable column - decide and document
  (recommend: nullable `createdBy` plus `note = 'cli'`).
- Email delivery failures must not consume the invite.
