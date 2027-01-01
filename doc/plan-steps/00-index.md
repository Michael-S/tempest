# Tempest implementation steps

One file per step in `../tempest_plan.md`. Each file is written so that a fresh
LLM session (or a new engineer) can implement that step without re-deriving the
state of the codebase. Read the step's **Context** first; it states what exists
today, with file paths and line numbers as of 2026-12-11 (commit `54663de`).

Repository: `/home/mswierczek/Documents/projects/tempest`
Plan: `/home/mswierczek/Documents/projects/tempest_plan.md`
Reference implementation (read-only): `/home/mswierczek/Documents/projects/sandstorm_code`
  (branch `dev`, HEAD `9e77f23f9`; its `docs/` tree was removed from the repo
  and is hosted at `https://docs.sandstorm.org/`. See **Corrections** at the
  end of this file.)

## How to use a step file

1. Check **Depends on**. If any dependency is not complete, stop and do that first.
2. Read **Context** and **Goal**.
3. Implement **Requirements** in the order of **Steps**.
4. Make **Tests** pass.
5. Satisfy **Definition of done** (it lists the exact commands).
6. Commit.
7. Merge the step branch into `main` and delete it: once the Definition of done
   is met the step is finished, and finished work belongs on `main`. Do not
   leave completed steps parked on feature branches (later steps build on
   `main`, and a chain of unmerged branches makes dependencies ambiguous).

Every step is scoped to one reviewable change. If a step needs a refactor that
is not in its Requirements, do the refactor inside the step but call it out in
the commit message.

Implemented steps carry a `Status:` line in their header and an
**Implementation notes** section at the end: post-step line numbers, tests that
were added, and deviations (with the step that will close them). Trust those
over the Context section, which describes the tree *before* the step.

Since `M5-03` the schema DDL lives in
`internal/server/database/migrations.go` (`initialSchemaStatements`), not in
`schema.go` (which now holds only `Package` and `InitDB`). Older step files that
cite `schema.go:NNN` for a table or column are anchored to the commit they
name; look the table up in the migration that creates it.

## Progress

| Step | Status |
|---|---|
| `M0-01` | implemented |
| `M0-02` | implemented |
| `M0-03` | implemented |
| `M0-04` | implemented |
| `M0-05` | implemented |
| `M0-06` | implemented |
| `M0-07` | implemented |
| `M0-08` | implemented |
| `M0-09` | implemented |
| `M1-01` | implemented |
| `M1-02a` | implemented |
| `M1-02b` | implemented |
| `M1-03a` | implemented |
| `M1-06` | implemented |
| `M1-03b` | implemented |
| `M1-04` | implemented |
| `M1-05` | implemented |
| `M1-07` | implemented |
| `M1-08` | implemented |
| `M1-09` | implemented |
| `M1-10` | implemented |
| `M2-01` | implemented |
| `M2-02` | implemented |
| `M2-03` | implemented |
| `M2-04` | implemented |
| `M3-01` | implemented |
| `M3-02` | implemented |
| `M3-03` | implemented |
| `M3-04` | implemented |
| `M3-07a` | implemented |
| `M3-05` | implemented |
| `M3-07b` | implemented |
| `M2-05` | implemented |
| `M3-07c` | implemented |
| `M3-08` | implemented |
| `M3-09` | implemented |
| `M4-01` | implemented |
| `M4-02a` | implemented |
| `M4-03a` | implemented |
| `M4-02b` | implemented |
| `M4-04a` | implemented |
| `M4-04b` | implemented |
| `M4-04c` | implemented |
| `M4-03b` | implemented |
| `M4-06a` | implemented |
| `M4-05` | implemented |
| `M4-06b` | implemented |
| `M4-07` | implemented |
| `M4-08` | implemented |
| `M4-09a` | implemented |
| `M4-09b` | implemented |
| `M5-01` | implemented |
| `M5-02` | implemented |
| `M5-03` | implemented |
| `M5-04` | implemented |
| `M5-05a` | implemented |
| `M5-05b` | implemented |
| `M5-06` | implemented |
| `M5-07` | implemented |
| `M5-08` | implemented |
| `M6-01a` | implemented |
| `M6-01b` | implemented |
| `M6-02` | implemented |
| `M6-03a` | implemented |
| `M6-03b` | implemented |
| `M6-05a` | implemented |
| `M6-05b` | implemented |
| `M6-06` | implemented |
| `M7-01a` | implemented |
| `M7-01b` | implemented |
| `M7-02` | implemented |
| `M7-03a` | implemented |
| `M7-03b` | implemented |
| `M7-04` | implemented |
| `M7-05a` | implemented |
| `M7-05b` | implemented |
| `M8-01` | implemented |
| `M8-02` | implemented |
| `M8-03` | implemented |
| `M9-01` | implemented |
| `M9-02` | implemented |
| `M9-03` | implemented |
| `M9-04` | implemented |
| `M9-05` | implemented |
| `M9-06` | implemented |
| `M10-01` | implemented |
| `M10-02` | implemented |
| `M10-03` | implemented |
| `M10-04` | implemented |
| `M10-05` | implemented |
| `M10-06` | implemented |
| `M10-07` | implemented |
| `M10-08` | implemented |
| `M10-09` | implemented |
| `M10-10` | implemented |
| `M10-11` | implemented |
| `M10-12` | implemented |
| `M10-13` | implemented |
| `M11-01` | implemented |
| `M11-02a` | implemented |
| `M11-02b` | implemented |
| `M11-02c` | implemented |
| `M12-01` | implemented |
| `M12-02` | implemented |
| `M12-03` | implemented |
| `M12-04` | implemented |
| `M12-05` | implemented |
| `M12-06` | implemented |
| `M12-07` | implemented |
| `M12-08` | implemented |
| `M12-09` | implemented |
| `M12-10` | implemented |
| `M12-11` | implemented |
| `M12-12` | implemented |
| `M12-13` | implemented |
| `M12-14` | implemented |
| `M12-15` | implemented |
| `M12-16` | implemented |
| `M12-17` | implemented |
| `M12-18` | implemented |
| `M12-19a` | implemented |
| `M12-19b` | implemented |
| `M12-20` | implemented |
| `M12-21` | implemented |
| `M12-22` | implemented |
| `M13-01` | implemented |
| `M13-02` | implemented |
| `M13-03` | implemented |
| `M13-04` | implemented |
| `M13-05` | implemented |
| `M13-06` | implemented |
| `M13-07` | implemented |
| `M13-08` | implemented |
| `M13-09` | implemented |
| `M14-01` | implemented |
| `M14-02` | implemented |
| `M14-03` | implemented |
| `M14-04` | implemented |
| `M14-05` | implemented |
| `M15-01` | implemented |
| `M15-02` | implemented |
| `M15-03` | implemented |
| `M16-01` | implemented |
| `M16-02` | implemented |
| `M16-03` | implemented |
| `M16-04` | implemented |
| `M16-05` | implemented |
| `M16-06` | implemented |
| `M17-01` | implemented |
| `M17-02` | implemented |
| `M17-03` | implemented |
| `M17-04` | implemented |
| `M17-05` | implemented |
| `M17-06` | implemented |
| `M17-07` | implemented |
| `M17-08` | implemented |
| `M17-09` | implemented |
| `M17-10` | implemented |
| `M17-11` | implemented |
| `M17-12` | implemented |
| `M17-13` | implemented |
| `M17-14` | implemented |
| `M17-15` | implemented |
| `M17-16` | implemented |
| `M17-17` | implemented |
| `M17-18` | implemented |
| `M17-19` | implemented |
| `M17-20` | implemented |
| `M17-21` | implemented |
| `M17-22` | implemented |
| `M17-23` | implemented |
| `M17-24` | implemented |
| `M17-25` | implemented |
| `M17-26` | implemented |
| `M17-27` | implemented |
| `M17-28` | implemented |
| `M17-29` | implemented |
| `M18-01` | implemented |
| `M18-02` | implemented |
| `M18-03` | implemented |
| `M18-04` | implemented |
| `M18-05` | implemented |
| `M18-06` | implemented |
| `M19-01` | implemented |

Update this table in the same commit as the step.

## Split steps

Some plan items were too large for one reviewable change and are split into
lettered parts: `M3-07a`, `M3-07b`, `M3-07c`. Rules:

- Each part is its own step file, branch (`step/M3-07b-...`), commit
  (`M3-07b: ...`), and Definition of done.
- Parts normally run in order; a part's `Depends on` names the previous part.
  Where two parts are independent (e.g. `M4-04b`/`M4-04c`), each names the
  shared predecessor instead.
- A bare ID in older prose (`M3-07`) means **all** of its parts. Where a
  dependency needs one specific part, the dependency line names it.
- Do not start a part before its declared dependencies are merged.

## Ground rules

- Branch per step: `git switch -c step/M0-01-fix-permissions-sql`; commit as
  `M0-01: <one-line summary>`. **Merge each finished step to `main` as soon as
  its Definition of done is met** (`git switch main && git merge --ff-only
  step/<name>`, then delete the branch; use a real merge commit if `main` has
  moved). Never start the next step from an unmerged branch.
- Build: `make build`. Test: `./scripts/run-tests.sh` (optionally with `-v`,
  `-run TestX`).
- `make build` is the only whole-tree build check. Do **not** use
  `go build ./...` in a Definition of done: no single `GOOS` compiles
  everything. On a host `GOOS` it fails on `cmd/webui` (imports
  `internal/browser`, which is `GOOS=js` only, see `M0-01` Pitfalls); under
  `GOOS=js GOARCH=wasm` it fails on `pkg/exp/spk` (uses `unix.Mmap`).
- `scripts/run-tests.sh` runs `go test` over `./internal/server/...`,
  `./internal/common/...`, `./internal/make/...`, `./pkg/...`, `./cmd/tempest/...`
  and `./cmd/tempest-make-invite/...`. It deliberately skips `internal/browser/...`
  because that package only builds for `GOOS=js`. Changes under
  `internal/browser/` are type-checked by `make build` (tinygo/wasm), not by
  the test script.
- Tests that need root (namespaces, mounts, cgroups) must be skipped unless
  `TEMPEST_PRIVILEGED_TESTS=1` is set. Never make `./scripts/run-tests.sh`
  fail for an unprivileged developer. The sandbox suite
  (`internal/server/main/sandbox_privileged_test.go`, `M0-08`) also needs the
  installed layout: `make install` puts the launcher in place with its
  `cap_sys_admin,cap_net_admin,cap_mknod` file capabilities and creates
  `sandstorm/mnt`, and the tests install into the real
  `config.PackagesDir`/`config.GrainsDir`. It skips, with the reason, on a tree
  that was never installed.
- Cap'n Proto schemas: edit the `.capnp` file, then `make build` regenerates the
  `*.capnp.go` files (see `internal/make/make.go`). Those generated files are
  gitignored (`.gitignore` line 15, `*.capnp.go`), so do **not** try to commit
  them and do not hand-edit them. **Only ever append fields and methods with new
  ordinals**; never renumber or reuse an ordinal, or existing grains and
  imported data break.
- No SQL outside `internal/server/database/`. If a step needs a query, add a
  method on `database.Tx` or `database.DB`.

## Hard rule: legacy import parity (v1.0.0 gate)

`internal/server/database/legacy/import.go` must keep working for every schema
Tempest ships. End users migrate from Sandstorm once, at feature parity, so the
importer is a supported product surface, not a dev convenience.

Therefore: **any step that changes the database schema or the meaning of an
existing column must, in the same commit,**

1. update `import.go` so imported data lands in the new shape (or explicitly
   document why no import mapping exists), and
2. extend `internal/server/database/legacy/import_test.go` (create it if it does
   not exist) with a case covering the new column/table, and
3. add a row to the parity table in `M7-05a-import-fixtures-and-mappings.md`
   describing what the importer now covers.

Steps that touch the schema say so in a **Legacy import parity** section that
names the exact mapping required. `M7-05` is the release gate that proves the
whole matrix.

## Decisions locked in (2026-12-11)

These were agreed before this series was written. Do not re-litigate them
mid-step; if a step cannot meet one, stop and raise it.

| # | Decision |
|---|---|
| 1 | Compatibility matrix for "done": `cmd/test-app`, EtherCalc, Davros, Wekan, ttrss. M4 steps are written against these. |
| 2 | Sandstorm/MongoDB import must reach parity by v1.0.0. Import is a release gate (see above), not a one-shot bootstrap. |
| 3 | Admin and user roles diverge now, starting in M0 (`M0-05`, `M3-09`). `admin` is no longer "user with a nicer label". |
| 4 | Sharing is link-only for the first release. The data model is fixed in M0 so named grants (M2-04) are additive, not a rewrite. |
| 5 | LDAP/SAML are **not** in the first release (`M3-06` is deferred). Email + Google + GitHub OAuth ship in M3. |
| 6 | Grain view subdomains must be stable per grain and route-compatible with base64url grain IDs (`M0-09`). |
| 7 | `installPackage: call on null client` is a visitor-role authorization bug, not a capnp regression (`M0-05`). |
| 8 | Sandcats, hosting an app market service, payments, and Oasis/Blackrock orchestration stay out of scope; stated once here, not repeated per file. Consuming the hosted Sandstorm App Market index is in scope as an explicit opt-in (`APP_INDEX_FORMAT=sandstorm-market`, `M11-01`). |
| 9 | Every step ends with build/test commands and new named tests; privileged tests are env-gated. |

## Milestones

| Milestone | Files | Priority | Notes |
|---|---|---|---|
| M0 correctness/security | 9 | P0 | Blocks everything. Do not build sharing UI on the broken model. |
| M1 grain/app lifecycle | 12 | P1 | Needs M0. |
| M2 sharing/collaboration | 5 | P1 | Needs M0; M2-04 needs M3-07b (account lookup). |
| M3 accounts/auth/admin | 11 | P1 | M3-06 deferred by decision 5. |
| M4 app platform APIs | 15 | P0/P1 | Critical path for real apps. M4-04 (powerbox) is the riskiest item. |
| M5 deployment/ops | 9 | P1 | Mostly independent; can run in parallel after M0. |
| M6 advanced platform | 10 | P2 | Optional; M6-07 is a scope marker, not work. |
| M7 quality/i18n/a11y | 8 | P1 | M7-05 is the v1.0.0 import gate. |
| M8 post-baseline parity | 3 | P2 | Added 2026-12-16 after re-running the comparison against Sandstorm `dev`; see Corrections at the end. |
| M9 resource monitoring | 6 | P2 | Added 2026-12-16 from `doc/resource-monitoring-options.md` (selected options S2, A1-A4, C6). See "M9 resource monitoring" below. |
| M10 best-practices review | 13 | P2/P3 | Added 2026-12-16 from the Tempest best-practices review (`~/Documents/projects/tempest-best-practices-review.md`, commit `a39ffae`). One-step-per-finding hardening and maintainability work; `M10-01` is the only code defect. See "M10 best-practices review" below. |
| M11 Sandstorm app market | 4 | P2 | Added 2026-12-18: consume the hosted `apps.sandstorm.org` index via an explicit legacy format setting, then follow up with same-version install detection and an explicit reinstall override. See "M11 Sandstorm app market compatibility" below. |
| M12 JavaScript web client | 23 | P1 | Added 2026-12-19: replace the Go/TinyGo WASM shell with a no-dependency JavaScript shell and a session-authenticated JSON/SSE shell bridge, then remove the Go shell and TinyGo build. See "M12 JavaScript web client migration" below. |
| M13 security audit hardening | 9 | P1/P2 | Added 2026-12-21 from the Tempest security audit of commit `1efc46f`: root-host CSRF/Origin gate, backup POST/CSRF, SVG icon XSS, login-email rate limits, `?lang=` open redirect, email-login CSRF, install-by-URL SSRF policy, body timeouts/restore budget, rate-limiter eviction. See "M13 security audit hardening" below. |
| M14 security audit follow-ups | 5 | P2 | Added 2026-12-22 from the follow-up audit of the M13 hardening fixes at commit `53d983d`: deferred backup-download blob cleanup, streaming backup download, longer package-upload body budget, documented opt-in for private-network install-by-URL, per-account restore slots. See "M14 security audit follow-ups" below. |
| M15 HTTP/3 and QUIC | 3 | P2 | Added 2026-12-23: opt-in HTTP/3 (QUIC) listener on UDP `HTTPS_PORT`, handler chain compatibility and `Alt-Svc` advertisement, integration tests and operator docs. See "M15 HTTP/3 and QUIC" below. |
| M16 accessibility audit fixes | 6 | P1/P2 | Added 2026-12-23 from the accessibility review of commit `763b228` (session audit plus live axe-core 4.10.2 run): shell metadata/landmarks/route focus, form labels/submission, live regions/action names/modal isolation, server template accessibility, non-text contrast, regression gates and audit record. See "M16 accessibility audit fixes" below. |
| M17 Sandstorm parity | 29 | P1 | Added 2026-12-24 from the refreshed comparison against Sandstorm `dev` (`560c2ab4`): remaining identity providers, inbound mail, transfers, standby, powerbox/identity/revocation gaps, multi-view keyrings, legacy ApiSession, UDP, guest conversion, spk CLI, admin logs, org admins, packaging/init/ARM64. See "M17 Sandstorm parity completion" below. |
| M18 database concurrency | 6 | P1 | Added 2026-12-30 from the SQLite concurrency/architecture review at commit `09a73b8`: immediate write transactions and busy retry, bounded bulk writes, missing indexes, audit-log retention, database contention metrics, SQLite dialect quarantine. See "M18 Database concurrency and observability" below. |
| M19 best-practices review follow-ups | 1 | P2 | Added 2027-01-01 from the follow-up review of commit `a52f064` (`~/Documents/projects/tempest-best-practices-review-2027-01-01.md`): remove the dead `spk` pkgdef emitter that carries the `0644` directory and unchecked-close defects. See "M19 Best-practices review follow-ups" below. |

## Critical path

```
M0-01 -> M0-02 -> M0-03
        M0-02 -> M0-04 -> M2-01 -> M2-02 -> M2-03
M0-05 -> M1-06 -> M1-03a -> M1-03b (backup metadata needs appId/appVersion)
M0-02 -> M4-01 -> M4-02a -> M4-02b -> M4-03a -> M4-04a -> M4-04c -> M4-05
M15-01 -> M15-02 -> M15-03
M16-01 -> M16-02 -> M16-03 -> M16-04 -> M16-06
M16-01 -> M16-05 -> M16-06
M17-01 -> M17-03
M17-04 -> M17-05 -> M17-06
M17-07 -> M17-08 -> M17-09
M17-10 -> M17-11
M17-12 -> M17-13 -> M17-14
M17-17 -> M17-18
M17-22 -> M17-23
M17-26 -> M17-27
M17-01..M17-28 -> M17-29
M18-01 -> M18-02 -> M18-04
M18-01 -> M18-03
M18-01 -> M18-05 -> M18-06
```

Notes on ordering that differ from the plan's numbering:

- `M1-03a` (grain backup download) writes `appId`/`appVersion` into the backup
  metadata. `appVersion` is read from the package manifest, which already
  exists; `appId` only exists after `M1-06`. `M1-03a` was implemented in plan
  order with an empty `appId`; `M1-06` (done next, ahead of `M1-03b`) filled it
  from the package row, so `M1-03b` relies on metadata carrying a non-empty
  `appId` for any package installed after `M1-06`. `M1-03b` (restore) is done;
  it rejects archives whose `appId` is empty with 400 and archives naming an
  app that is not installed with 409.
- `M2-04` (named grants) needs an account lookup API, which arrives with
  `M3-07b` (admin users). Do not start it earlier.
- `M3-01` (logout and revocation) was implemented next instead: `M2-04` is
  still blocked, and `M3-01` is what `M3-02` and `M3-07b` depend on. It added
  the `sessions` table (`database.Session`), `session.Validator` (30 s positive
  cache with an authoritative in-process revoked set), and
  `server.startSession` / `server.requireSession` on the root host (`/logout`,
  `/account/sessions` JSON routes). Any new login path (`M3-04` providers) must
  call `startSession`, any new authenticated route should use `requireSession`,
  and `M2-05`'s anonymous sessions get a row through `startSession` too.
  Every cookie minted before the step has no row and is rejected, so upgrades
  require one re-login. `M4-03b` does **not** drop capabilities held by an
  already-open capnp connection (it removes stored `sturdyRefs` rows);
  `M17-16` has since added prompt revocation for capabilities the platform
  hands to app connections (including restored saved views on drop/delete),
  while a call already in flight may still complete. See its Implementation
  notes.
- `M3-07a` (settings store) was implemented before `M3-02` because the next
  two steps in plan order were mutually dependent: `M3-02` named `M3-07b` as a
  dependency "for the admin UI to issue invites", while `M3-07b` names `M3-02`
  (its audit log covers invite mutations, and its user deletion NULLs
  `invites.createdBy`). `M3-07a` depends only on `M0-04`, so it is the
  unblocked member of the chain and unblocks `M3-07b`. The cycle is **resolved
  in the step headers**: `M3-02` now depends only on `M3-01` and `M0-05`, ships
  its own plain-HTML invite page plus the `tempest-make-invite` CLI, and
  `M3-07b` (which still lists `M3-02`) re-hosts that page under `/admin`
  without changing the invite model. The order is therefore
  `M3-01 -> M3-02 -> M3-07b -> M3-07c`. `M3-07a` also changed startup config:
  `Main` builds the layered source after opening the DB and passes it to
  `ConfigFromSettings`, so a stored `BASE_URL`/port/cert value applies on the
  next start, while env still wins. See its Implementation notes.
- `M3-03` (profile editing and Identity) is implemented. It shipped the
  `/account/profile`, `/account/avatar` and `/avatar/{accountId}/{size}`
  routes, a shell `#/account/profile` page, `Profile.picture` as a
  `Util.StaticAsset` over the avatar route, `SandstormApi.getIdentityId`, and
  filled `UserInfo` from the stored profile. It also closed the last missing
  dependency of `M3-07b` (`M3-07b` lists `M3-03`); at the time the index said
  `M3-07b` was next, but the following step chose plan order instead (see the
  `M3-04` bullet). Avatars added the `golang.org/x/image` dependency (WebP +
  resizing) and live under `<localstatedir>/sandstorm/avatars/`. The importer
  now maps `profile.pronoun`; profile pictures remain an accepted parity gap.
  See its Implementation notes.
- `M3-04` (generic login-provider framework) is implemented, chosen over
  `M3-07b` because it is lower-numbered and its `M3-01, M3-03` dependencies
  were already merged. It adds `internal/server/auth` (`Provider`,
  `Registry`, `Factory`/`MissingSettingsError`, `Registry.Load`,
  `auth.State`/`NewState`/`CheckState`), the `/login/{type}` and
  `/login/{type}/callback` routes, and a sealed per-provider state cookie
  (`session.AuthState` over a new `cookie.capnp` struct) carrying CSRF state,
  PKCE verifier and invite token. `completeLogin` now owns the account rules
  (existing credential, invite role + redemption, verified-email link, else
  visitor); `database.AccountIDsForEmail` is the email lookup. Dev and email
  login keep their routes and share `loginWithCredential`. `M3-05` (done)
  registers providers with `srv.authRegistry.Load(srv.settings, lg,
  auth.GoogleFactory(), auth.GitHubFactory())` and implements Google/GitHub;
  `M3-07b` is still unblocked. See its Implementation notes.
- `M3-05` (Google and GitHub OAuth login) is implemented. The five settings
  (`GOOGLE_CLIENT_ID`/`_SECRET`, `GITHUB_CLIENT_ID`/`_SECRET`,
  `OAUTH_REDIRECT_BASE`) are appended to `adminSettings`; a missing client
  pair disables that provider with one warning and installs no routes.
  `internal/server/auth/google.go` and `github.go` hand-roll the
  authorization-code flow with PKCE (no new dependency); `scopedId` is Google's
  ID-token `sub` and GitHub's numeric id, never the email. `completeLogin` now
  creates the visitor account itself so it can apply the provider's display
  name and an email-derived `preferredHandle`; `createAccount` is shared with
  the invite path and an email link only fills empty profile fields (R6).
  `logging.RedactAttr` + `logging.Secret` keep `*_SECRET`/`*_PASSWORD`/`*_KEY`
  values out of logs (one predicate, shared with `settings.IsSecret` for
  display masking). The OAuth settings are restart-required: providers are
  built at startup. The signup page offers a button per configured provider
  with `?invite=` carried into the sealed state cookie. The legacy importer now
  maps `services.google.id`/`services.github.id`, closing the M7-05a OAuth row.
  Residual: the shell has no login screen (the plain `/login/*` pages are the
  entry points), and `AccountIDsForEmail` remains case-sensitive. Manual
  GitHub login with real credentials was not run; see its Implementation
  notes. Next step in plan order is `M3-07b`.
- `M3-02` (signup invites) is implemented. `/signup/{token}` accepts a **dev
  name only**: provider logins arrive with `M3-05` (now implemented), on the
  `M3-04` framework (its `loginWithInvite` already applies an invite to a
  provider-created account). `database.InviteByToken` + `database.RedeemInvite`
  are the seam those steps use. `POST /admin/invites`
  with an `email` only delivers the link. `invites.createdBy` is nullable (the
  CLI and importer have no admin to attribute); `M3-07b`'s user deletion must
  NULL it, not delete the invite. Invite create/revoke log via `slog` until
  `M3-07b` adds `writeAudit`. The legacy importer now maps `signupKeys`, and
  the parity table in `M7-05a` is updated. See its Implementation notes.
- `M2-01`'s header lists `M2-03` as a dependency "for the redemption path";
  that is backwards. `M2-03` depends on `M2-01`, and `M2-01` was implemented
  with the critical-path ordering. Only its manual DoD check (redeem a link as
  another account) needs `M2-03`; it was deferred there. `M2-01` also appended
  `UiView.viewInfoKnown @9` and generates hash-shaped links
  (`https://<root>/#/shared/<token>`), not the `/shared/<token>` path in its
  R5 - see its Implementation notes.
- `M2-02` added `UserSession.listSharingTokens @3`, so ordinals 0-3 of
  `UserSession` are taken. It is the cross-grain, owner-only listing behind the
  single grouped `#/sharing` page (not a second per-grain surface; see its
  Implementation notes). The planned `findAccounts @4` (`M3-07b`) keeps its
  ordinal. `M2-05`'s planned `convertAnonymous @5` was **not** implemented (R5
  was skipped for release 1), but capnp rejects a skipped ordinal, so `@5`
  could not stay free: `M4-06a` took `@5-@7` for `activity`, `unreadCount` and
  `markActivityRead`. If account conversion ever lands it appends after `@7`.
- `M2-03` makes `ExternalApi.Restore` attach the token's permission bits to the
  caller's keyring before returning the `UiView`, so a redeemed link no longer
  403s in `getWebSession`. Its `ErrNotLoggedIn` guard refused every caller
  without a credential; `M2-05` has since narrowed it to callers with **no
  credential at all**, so a guest identity can redeem. Unknown, expired and
  revoked tokens all report
  "this link has expired or been revoked". The shell's
  `UiView.Keyring.attach` stays for the post-restore refresh but is now a
  no-op union on the redemption path; it cannot carry permissions.
  `M2-01`'s deferred manual redemption check is still manual (it needs a
  privileged `make dev` and a second account); `M2-03`'s automated tests cover
  the same path at the capnp level.
- `M1-07` made installed apps per-user: `CredentialPackages` returns the
  caller's packages plus global (NULL owner) rows, `Package.controller`
  re-checks ownership, and restore (`M1-03b`) refuses a backup naming another
  user's private app. `Sessions` gained `isAdmin @2 :Bool`; `M2-05` then added
  `isAnonymous @3 :Bool`, so ordinals 0-3 were taken and `M3-09`'s
  `AdminSession` was `admin @4`; `M5-07` later added `demoBannerText @5` and
  `demoResetInterval @6` (next free `@7`).
- `M1-09` must use `packageAccessibleTo` for package visibility;
  `NewestPackageForApp` itself is not account-filtered. `M1-07`'s
  Implementation notes carry the post-step line map. `M1-08` follows the same
  rule in `newestVisiblePackage` (`internal/server/main/viewcontroller.go`), and
  `UpdatableGrains` filters packages with SQL on `ownerAccountId`.
- `M5-03` (versioned migrations) formalised the ad-hoc migration helper that
  `M0-04` introduced, and is implemented: the helper survives only as the
  `PRAGMA table_info` guard the column migrations use.
- `M3-07b` (admin users, audit log, account lookup) is implemented and was
  next in plan order once `M3-05` merged. It adds the server-rendered `/admin`
  pages (users, audit; invites keep their existing page), the `auditLog` table
  with the shared `writeAudit` helper (`M3-02`'s invite create/revoke now write
  rows there), `accounts.disabledAt`, a per-session `sessions.csrfToken` that
  admin forms must echo, and `UserSession.findAccounts @4`
  (`database.FindAccounts`, privacy per `M2-04` R6). Admin mutation logic lives
  in `internal/server/main/admin.go` and `internal/server/database/admin.go`.
  `M2-04` has since added its `grants` rows to `database.DeleteAccount` (both
  the grantor and grantee directions). Later
  admin-mutating steps (`M3-07c`, `M4-07`, `M6-03a`) must audit through
  `writeAudit`, and any new account-deleting code must extend
  `database.DeleteAccount` (it deletes credentials, sessions, keyring entries
  and userkeyring sturdyRefs, NULLs `invites.createdBy`/`usedBy`, and refuses
  while grains remain). Deleting a user's
  grains in the "delete" mode runs `purgeGrain` per grain before the account
  transaction, because `purgeGrain` stops/waits the container and removes the
  directory in its own transaction. `findAccounts` matches an exact email or
  handle for everyone and a capped prefix for role user and above; emails are
  exposed only to admins or for the exact address searched. This departs from
  `M3-09` R4's proposal to make `UserSession.findAccounts` exact-only; that
  requirement was corrected because it would remove `M2-04`'s autocomplete for
  normal users. See `M3-07b`'s Implementation notes.
- `M2-04` (named account grants) is implemented. It adds the `grants` table
  (one row per grain/grantee/grantor, with provenance and note) and
  `UiView.Controller` `addGrant @10`, `listGrants @11`, `removeGrant @12`
  (ordinals 0-9 were taken, ending at `updateApp @9`). Permission resolution
  `UNION ALL`s `keyringEntries` and `grants`; `AllUiViews` merges both sources,
  de-dupes by grain id, and unions the bits. `removeGrant` deletes only the
  caller's own row, so two grantors revoke independently. Legacy import reads
  Sandstorm's `apiTokens` collection (named grants only; webkey links remain
  the accepted gap) because the `grains.users` array named in the step does not
  exist in modern exports; a legacy `users` array is still accepted when
  present. `M3-07c` is implemented and `M3-08` followed it;
  **`M3-09` is the next step in plan order** (`M2-05` is merged; `M2-03`,
  `M2-04`, `M3-08` and the rest are done). The M4/M5/M7 steps remain. See
  `M2-04`'s Implementation notes.
- `M1-10` appended `external.Package.appId @2` (ordinals 0-2 of `Package` are
  taken; the next field is `@3`) and set it in `ListPackages` and
  `installPackage`, so the shell can group installed versions by app id. The
  grouping and manifest-to-App conversion live in
  `internal/common/appinfo`, host-buildable and unit-tested, not in the wasm
  package. Icons are embedded manifest bytes (`Metadata.Icon` is an svg/png
  union, not a `StaticAsset` path), so `/app-icon/{appId}/{size}` reads no
  files: `size` is an icon-context allowlist and the caller's session decides
  which per-user package may be served. Legacy rows (empty appId) group and ask
  for the icon by package id. See its Implementation notes.
- `M2-05` (guest identities) is implemented. A `/_capnp-api` request with no
  live session mints an anonymous credential, a visitor account with an
  `"Anonymous <id>"` profile and a non-login credential, a `sessions` row
  through `startSession`, and a 30-day cookie (`session.WriteCookieMaxAge`).
  `GetSessions` accepts the credential and sets the new `Sessions.isAnonymous
  @3`; `Restore` now refuses only callers with **no** credential at all.
  `internal/server/main/anonymous.go` owns minting and
  `internal/server/main/ratelimit.go` is a reusable sliding-window limiter
  (10 guest accounts per IP per hour, in memory, 429 after that). R6 is
  enforced in `makeSharingToken`: a non-owner below the user role gets
  `ErrVisitorCannotShare`. The shell shows a guest banner, hides the
  account-only nav links, and hides the "Share access" menu item. **R5
  (`convertAnonymous`/`mergeAccounts`) was skipped**, so there is no account
  conversion; `M5-08` documents the limitation. (Its planned `UserSession @5`
  could not be reserved: capnp forbids a hole, and `M4-06a` took `@5-@7`; a
  later conversion must append.) `/_sandstorm-init` does not mint (it is on the `ui-*` host,
  where the root-host cookie is never sent and the grain session already
  carries the account), and the cookie stays `SameSite=Strict` because the
  shell and its websocket are same-site and the grain iframe uses its own
  cookie. No schema change, so no importer mapping was needed. See its
  Implementation notes.
- `M3-07c` (admin apps, settings UI, SMTP test) is implemented. `/admin/apps`
  lists every package (global included) with grain counts and uninstall;
  `/admin/settings` shows effective value, type, default, source
  (`env`/`db`/`default`) and the restart flag, keeps secrets write-only, saves
  all changed fields in one transaction with one `setting.update` audit row per
  name, and rejects a changed restart-required setting with 400;
  `/admin/smtp-test` reads SMTP from the live settings source, returns the
  relay's error verbatim and is limited to one message per admin per minute.
  The M1-09 uninstall decision now lives in `server.uninstallPackage`
  (`internal/server/main/uninstall.go`), shared by the capnp method and the
  admin page. Deviations: the save uses `Tx.SetSetting` + `settings.Validate`
  (not `MutableSource.SetAs`) to keep the whole form in one transaction;
  handlers/templates live in `internal/server/main/admin_apps.go` rather than
  `admin.go`; `emailInvite` now reads SMTP live, so an admin fix applies to
  invites without a restart. No schema change, so no importer mapping was
  needed. **`M3-08` is next in plan order.** See its Implementation notes.
- `M3-08` (organizations) is implemented. It adds the `orgs` and `orgMembers`
  tables (one unique email domain per org; `orgMembers.removedAt` marks an
  admin removal and keeps the next login from re-adding the member), the
  `database.Org` queries in `internal/server/database/orgs.go`, and the policy
  in `internal/server/main/policy.go`. Membership is derived from verified
  email domains: `startSession` syncs on every login, `finishLogin` applies a
  provider's verified address (which is not stored as an email credential), and
  the startup `backfillOrgMembership` covers existing accounts. Enforcement is
  server-side in all three places the step names: `AddGrant` refuses a
  non-member grantee when the grain owner's org disallows outside
  collaboration, `makeSharingToken` refuses to mint a link at all (a link has
  no bounded recipient), and `ExternalApi.Restore` re-checks every redeemer, so
  links minted before the policy was enabled stop working. Guest identities get
  the "log in to continue" message. `/admin/orgs` provides CRUD, the policy
  toggle, terms/privacy links, logo/splash upload and member removal (audited
  through `writeAudit`); `/org/logo` and `/org/splash` are public and the
  signup and dev-login pages show branding. `database.DeleteAccount` now also
  deletes the account's `orgMembers` rows. The legacy importer maps Sandstorm's
  optional `organization` document but not membership (recomputed by the
  backfill); the M7-05a row is updated. Deviations: one domain per org for
  release 1, link minting refused under the policy, no shell branding (the
  wasm shell has no login screen), and org admins are server admins (R7).
  `./scripts/run-tests.sh` and `make build` pass; the manual two-session DoD was
  not run. **`M3-09` is next in plan order.** See its Implementation notes.
- `M3-09` (admin role as a capability) is implemented. `Sessions.admin @4`
  carries an `AdminSession` (`users`, `setRole`, `disable`, `deleteUser`,
  `stats`); `GetSessions` sets it only for role >= admin, and every method
  re-checks the role through `authorizeAdmin`, which `requireAdmin` now also
  uses (R6). The HTTP handlers and the capnp surface share the operations in
  `internal/server/main/admin_ops.go` (`adminChangeRole`,
  `adminChangeDisabled`, `server.adminDeleteUser`) and `writeAudit`; the
  server-rendered `/admin` panel is otherwise unchanged. `AccountInfo` gained
  `role @4`/`disabled @5` (ordinals 0-5 taken), filled only by
  `AdminSession.users`. `deleteUser(id, true)` purges the account's grains and
  `false` transfers them to the acting admin. The shell stores the capability
  and gates admin UI on `HasAdmin()`; its only admin surface is an
  "Administration" nav link to the server-rendered `/admin`. R5 is documented:
  a role change applies to the target's next `GetSessions`/page load, while
  `AdminSession` calls re-read the role immediately. `UserSession.findAccounts`
  keeps its prefix search (R4's exact-only proposal stays corrected). No
  schema column changed, so no importer mapping was needed.
  **`M4-01` is next in plan order.** See `M3-09`'s Implementation notes.
- `M4-01` (session identity) is implemented. `M3-03` had already filled
  displayName/handle/pronouns/pictureUrl, so the change is `identityId`:
  **`sha256(accountID)` as 32 bytes**, not the account id. `sandstorm-http-bridge`
  asserts the id is exactly 32 bytes (`textIdentityId()` in its source) and
  hex-encodes the first 16 into `X-Sandstorm-User-Id`; Tempest account ids are
  22-character base64url strings, so sending the raw id aborts the bridge for
  every app session. `identityIDForAccount` (`internal/server/main/identity.go`)
  is the one helper, used by both `UserInfo` and
  `SandstormApi.getIdentityId`, so apps that compare the two agree. R9 is a
  recorded decision: **a renamed grain's title is still not visible to the
  app** (matching upstream Sandstorm, which has the same TODO); nothing was
  invented here. Adds `GET /whoami` to `cmd/test-app` (JSON of the received
  `X-Sandstorm-*` headers), `TestClientCannotSpoofIdentityHeaders` (identity
  headers are not in `Context_headerWhitelist`; `x-sandstorm-app-*` still
  passes), `TestIdentityIdStable`, and the privileged
  `TestWhoAmIShowsBridgeHeaders`, which was **not run** here (needs an
  installed launcher; the manual `/whoami` check was skipped for the same
  reason). No schema change, so no importer mapping. See `M4-01`'s
  Implementation notes.
- `M4-02a` (tieToUser) is implemented. `SessionContext.tieToUser` returns a
  `tiedHook` (`internal/server/main/tied.go`) wrapping the inner capability in
  a `capnp.ClientSnapshot`; every call re-checks the session account's **live**
  grant with `resolvePermissions`, cached boolean-only for 5 seconds with an
  injected clock, and refuses with
  `exc.Failed "tieToUser: permission revoked"`. Enforcement is on both
  `Send` (local calls) and `Recv` (calls arriving from the grain's app, the
  common path - R2 named only `Send`). `sessionCtxImpl` gained
  `accountID`/`grainID`/`server`/`now`, wired at `server.go:729`. A database
  error fails closed and is cached for the same TTL; an empty
  `requiredPermissions` still needs a grant to exist. `Shutdown` delegates to
  the inner capability, `Brand` identifies the wrapper and `String` reveals
  nothing. No schema change, so no importer mapping. See `M4-02a`'s
  Implementation notes. `M4-03a` is implemented, then `M4-02b` (the next
  bullet); **`M4-04a` is next in plan order.**
- `M4-02b` (openView, close, subscribe) is implemented. `openView` adds a
  non-root view to the caller's keyring: it learns the object id by calling
  `AppPersistent.save` on the passed view (a capability carries no id), requires
  the grain to have saved it already, and writes one `keyringEntries` row plus a
  `userkeyring` sturdyRef whose id and token are derived from
  (account, grain, objectId), so repeat calls are idempotent
  (`Keyring.AddView`/`RemoveView`/`Views`, `internal/server/main/viewregistry.go`).
  `close` removes the entries this session opened and refuses a root-view
  session with a message pointing at the trash; it never detaches or deletes a
  grain. `getSharedPermissions().subscribe` is no longer `Unimplemented`: one
  poller per `(account, grain)` on the server (`server.watches`,
  `internal/server/main/permwatch.go`) resolves the live permissions once a
  second and pushes a `BitList` to every setter, publishing the empty set when
  the last grant is revoked; the subscription ends with its `Util.Handle`, with
  `SessionContext.Shutdown`, or when a setter call fails, and the last
  subscriber stops the goroutine. Deviations (see its Implementation notes):
  `openView @6` has no result in `grain.capnp`, so there is no `Util.Handle` to
  return; the grain list still shows one row per grain because `AllUiViews`
  joins to `grains`, so the manual "second entry" DoD check was not run; and
  `AccountGrainPermissions` still counts only root entries. `types.ViewID` is
  new (a view id is not a grain id). No schema change, so no importer mapping.
  **`M4-04a` is next in plan order** (the powerbox foundation, which `M4-02b`
  blocks).
- `M4-03a` (save/restore) is implemented. `sandstormApiImpl` is now a real
  server carrying the DB, session store, grain id and a `grainMainView`; it is
  built per container in `ContainerSet.Start`, and a new
  `container.Command.OnBootstrap` hook records the bootstrap `MainView`
  before the app's first call. `dropGrainRuntime` clears that view, so a
  restart never restores through a dead connection. `save` downcasts to
  `AppPersistent`, canonicalises the object id (`encodeCapnp`, the same
  encoding `FindGrainObjectRef` queries), dedupes by
  `(grainId, objectId)` under the new partial unique index
  `sturdyrefs_grain_object`, and returns the existing token on a repeat save;
  `restore` resolves the token with owner type `grain` + the grain id and
  calls `MainView.restore`. Schema gains `sturdyRefs.label` and
  `sturdyRefs.token`. The token column is the one deviation from R6: it holds
  the token **sealed with the session key** (`session.Store.SealToken`),
  because reuse across a restart needs the plaintext and a sha256 cannot
  supply it; a DB leak alone still yields no usable token. Non-struct
  `AppObjectId` values are refused. Tests: `TestSaveRestoreRoundTrip`,
  `TestSaveDedupesByObjectID`, `TestSaveConcurrent`, `TestRestoreWrongGrainFails`,
  `TestSaveSurvivesServerRestart`. The manual Wekan restart check was not run
  (needs an installed launcher). Legacy import still skips grain sturdy refs;
  the `M7-05a` row is unchanged. See `M4-03a`'s Implementation notes.
- `M4-04a` (powerbox foundation) is implemented. It ships `doc/powerbox.md`
  (the R0 design note: tokens, registries, iframe messages, picker sources,
  failure modes; it was put to the reviewer with four design questions and no
  answer came back, so the recommended options were taken), the append-only
  `ExternalApi` additions (`events @3`,
  `acceptOffer @4`, `beginPowerboxRequest @5`, `ServerEvents`, `OfferInfo`),
  `internal/server/main/powerbox.go` (offer/request registries bound to
  `(account, grain, session)`, 10-minute expiry, single use, a per-server
  sweeper, capability release on every removal path), and the descriptor
  matcher in `internal/common/powerbox` (not `internal/server/main`, because
  `M4-04c`'s wasm shell needs it). The new `ExternalApi` methods are
  `Unimplemented` stubs naming parts b/c; `SessionContext.offer`/`request`/
  `claimRequest` are unchanged, so there is no user-visible behaviour yet.
  `ExternalApi` ordinals @3-@5 are taken (`events`, `acceptOffer`,
  `beginPowerboxRequest`); `M4-04b` then used @6 for `pendingOffers`, so the
  next free method ordinal is @7. `Sessions` ordinals were untouched by
  `M4-04a` (`M5-07` later took `@5-@6`; the next free `Sessions` field is
  `@7`). Request
  tokens are claimable on the grain's connection because a `GrainSession`
  carries the same user-session id as the shell's.
  `M4-04b` is implemented (below); `M4-04c` has since implemented the last two
  (`beginPowerboxRequest`), so no `ExternalApi` stub remains.
  See `M4-04a`'s Implementation notes.
- `M4-04b` (powerbox offer path) is implemented. `SessionContext.offer`
  registers the capability and pushes `ServerEvents.offer` to every shell
  connection subscribed under the same user session; the shell hands its sink
  to `ExternalApi.events` and fetches `ExternalApi.pendingOffers` on each load,
  so a reload cannot lose an offer. `acceptOffer` implements `add`, `open`,
  `save` and `dismiss`: the first three attach the offered view to the caller's
  keyring through `attachView`, the helper `SessionContext.openView` now shares;
  `open` also navigates to the offering grain, `save` attaches without
  navigating, and every outcome releases the registration. The dialog is
  `viewOfferDialog` in the shell, with no autofocus (R6). Deviations, all in
  its Implementation notes: `events @3` takes the sink as a parameter instead
  of returning one (a returned capability cannot also be called by the
  server); acceptance is bound to account + user session because the shell's
  connection has no grain id (the grain comes from the registration);
  `save` attaches to the keyring rather than calling `M4-03a`'s grain-side
  save, because the shell has no capability store and the step's pitfall rules
  out an invisible persisted entry; `OfferInfo.grainId @5` was added for
  "open"; cross-grain offers are refused until a provenance rule exists; and
  the per-view row limitation from `M4-02b` still applies. `ExternalApi`
  ordinals @3-@6 are taken; the next free method is @7. No database schema
  change, so no importer mapping. The manual Davros DoD was not run (no
  installed launcher); the push, pending, attach, save, dismiss and
  wrong-session paths are test-covered. `M4-04c` is implemented (below).
- `M4-04c` (powerbox request path) is implemented. The shell's window `message`
  listener forwards every event into the tea loop, and the model accepts a
  `powerboxRequest` only when `event.origin` is exactly
  `scheme://ui-<subdomain>.<root>` for a keyring grain
  (`powerbox.OriginSubdomain`); it decodes the query
  (`powerbox.DecodeQuery`, standard or URL-safe base64, packed or not), shows a
  picker of the keyring grains whose `ViewInfo.matchRequests` match
  (`viewPowerboxRequestDialog`, one request at a time), and replies
  `{rpcId, token}` or `{rpcId, error}` to that exact origin — the flat shape
  real apps listen for, not R4's nested one. The shell names the pick by its
  `controller` capability (an `external.UiView` carries no `Grain.UiView`), and
  `ExternalApi.beginPowerboxRequest` recovers the grain id through
  `grainIDOfViewController`, starts the container lazily
  (`server.currentGrainView`) and registers its MainView as the capability to
  hand over. `SessionContext.claimRequest` is single-use, bound to
  (account, requesting grain, session), refuses unless the app's
  `requiredPermissions` are a subset of the user's live grant (re-resolved from
  the database), and returns the capability wrapped in `M4-02a`'s tie membrane;
  `SessionContext.request` stays `Unimplemented` and now names
  `claimRequest`. Matching, descriptor/query codecs and origin parsing live in
  `internal/common/powerbox` so the test script covers them; the wasm picker
  was verified by reading. Deviations, all in its Implementation notes:
  candidates are keyring grains only (identity answers with an explained empty
  result; create-new needs manifest `powerboxApis` and the stubbed
  `UiView.newRequestSession`); the claim does not attenuate a raw UiView's
  `newSession` (no membrane exists) and mints no SturdyRef — apps persist with
  `SandstormApi.save`, the documented upstream flow; R6's attach is an
  idempotent union. No database schema change, so no importer mapping. The
  manual Davros DoD was not run (no installed launcher); mint, claim, clamp,
  tie, replay, wrong grain/user and no-logging paths are test-covered.
  **`M4-03b` followed it** (`drop`/`deleted`/revocation; it was the
  lowest-numbered step whose dependencies were all merged; implemented below).
  See `M4-04c`'s Implementation notes.
- `M4-03b` (drop, `deleted`, revocation data) is implemented, and was next in
  plan order once `M4-04c` merged. `SandstormApi.drop` deletes the grain's own
  `sturdyRefs` row by token (idempotent, scoped to
  `ownerType='grain' AND owner=grainId`) and `deleted(ref)` deletes the grain's
  rows for one object id; both call `MainView.drop` exactly once, outside the
  database transaction, only when no reference to the object remains. **"Last
  reference" counts users' keyring open-views too**
  (`ownerType='userkeyring'` rows with the same `grainId`+`objectId`, written by
  `Keyring.AddView`), because two grain-held tokens for one object cannot
  exist: `M4-03a`'s partial unique index `sturdyrefs_grain_object` forbids it,
  so `M4-03b`'s original "two tokens" test premise was wrong (corrected, with
  the user's agreement, in its Requirements/Tests). `deleted` leaves keyring
  rows in place (not the grain's to delete; invisible in the shell because the
  grain list joins `grains`) but counts them. R6's owner listing is the query
  `database.GrainSavedCapabilities` (8-byte sha256 prefix, label, object id,
  created time; no token); no UI at the time (`M8-02` has since added the grain
  settings listing and revoke surface). R2's "drop cached clients" had no target:
  `restore` never caches a capability. New queries in
  `internal/server/database/queries.go`: `DeleteGrainRefByToken`,
  `CountRefsToObject`, `DeleteRefsToObject`, `GrainSavedCapabilities`. No schema
  change, so no importer mapping. `./scripts/run-tests.sh -race` on
  `internal/server/main` and `internal/server/database` plus `make build`
  pass; the manual two-capability DoD was not run (needs an installed launcher)
  and is covered by the new tests. `M4-03b`'s `Blocks: M4-05` edge was already
  implicit in the critical path and is now also on `M4-05`'s `Depends on` line.
  `M4-06a` (below) closed the last of `M4-05`'s dependencies. `M4-05` has since
  been implemented (see its bullet below), and so has `M4-06b`; `M4-07` has
  since been implemented too (below), and `M4-08` closed the M4 WebDAV gap
  (below), and `M4-09a` closed the M4 IP-policy part (below), and `M4-09b`
  (below) closed the capability itself, which was the last M4 step.
  See `M4-03b`'s Implementation notes.
- `M4-06a` (activity feed) is implemented and was next in plan order once
  `M4-03b` merged. It adds the `activity` table (one row per recipient, because
  read state is per account), the `ActivityForAccount` newest-first cursor
  listing with a read-side visibility filter (owner, live keyring entry or
  grant; trashed grains skipped), `UnreadActivityCount`, `MarkActivityRead`,
  `DeleteActivityBefore`, and a 90-day purge step in the existing loop.
  `SessionContext.activity` and `SandstormApi.backgroundActivity` fan out to
  the users the app marked mentioned/subscribed plus the grain owner when the
  `ActivityTypeDef` sets `notifySubscribers`/`autoSubscribeToGrain`; every
  non-owner is re-checked through `lookupPermissions` (`canView` is only the
  app's claim), and the fan-out is capped at 100 recipients with a logged
  truncation. Titles come from the notification caption, the thread title, or
  the type's verb phrase in the cached `UiView.ViewInfo.eventTypes` (the
  delivery path for type definitions), else a generic "Activity".
  `UserSession.activity @5`, `unreadCount @6`, `markActivityRead @7`
  (`ActivityInfo`, capnp/external.capnp:286-363): mark-read is a capnp method,
  not an HTTP route. **Ordinal correction:** `UserSession @5` could not stay
  reserved for `M2-05`'s deferred `convertAnonymous` (capnp rejects a hole), so
  this step took `@5-@7`; a future conversion must append. The shell has an
  `Activity (N)` nav-link bell (class `activity-bell`), a feed grouped by
  grain, a 30 s poll chain started from `LoginSessionResult`, and click-through
  to `grain/<id><path>` (the path is now part of the iframe URL,
  `OpenGrain.Path`). App-driven `users[].identity` mentions resolve once the
  app is handed an `Identity` capability; `M17-15` now hands the acting user's
  capability in `UserInfo.identity` (the owner and `backgroundActivity` paths
  do not depend on it); see its Implementation
  notes. No importable source, so `import.go` is unchanged and the `M7-05a`
  row now says the feed restarts empty. `M4-05` has since been implemented
  (below), and `M4-06b` (also below) finished the pair: the email digest reads
  the `mentioned`/`actorId` columns it appends.
- `M4-05` (shareCap, shareView, stayAwake, schedule) is implemented. `shareView`
  mints an ordinary sharing token (the app's view permissions minus
  `deniedPermissions`, subject to M3-08's org link policy), returns the same
  `UiView` capability and an in-memory `ViewSharingLink` whose `Shutdown`
  revokes the token; `shareCap` originally returned the documented
  `Unimplemented` (written up in `doc/powerbox.md`) and `M17-14` has since
  replaced it with the schema-faithful in-memory revocable membrane (below).
  `stayAwake` holds a per-grain keepalive
  (`ContainerSet.Acquire`/`ReleaseKeepalive`, R3's `Release` name was taken by
  the container shutdown) and registers the app's `OngoingNotification` in an
  registry (`internal/server/main/stayawake.go`) with a 24 h safety expiry:
  `M4-06b` has since made it mirror each notification into the
  `ongoingNotifications` table and added the dismiss route and the shell strip,
  so `stayAwakeRegistry.register`/`cancel` are now the register/dismiss pair
  the step named. `schedule` adds the `scheduledJobs`
  table, saves the callback through `save()` (the shared
  `savePersistentCap`), and runs due jobs from a 30 s loop that starts the
  grain lazily, restores the object and calls `run()`; one-shot jobs delete
  themselves, periodic jobs re-arm, `DISCONNECTED` backs off, five real
  failures write one owner-only activity row (M4-06b kept that as an activity
  row: an ongoing notification is what an app registers through `stayAwake`,
  and the scheduler is platform code, not the app) and drop the job, and the
  job's saved callback is
  forgotten when no job refers to it any more. No importable source for the new
  table: the `M7-05a` parity row now says the schedule restarts empty.
  `backgroundActivity` was verified, not rebuilt. The manual Wekan/test-app DoD
  was not run (needs an installed launcher); the step seam is test-covered.
  See `M4-05`'s Implementation notes.
- `M4-06b` (email digest and ongoing notifications) is implemented, and was
  next in plan order once `M4-05` merged. It appends `activity.actorId` and
  `activity.mentioned` (the columns `M4-06a` handed off), adds
  `accounts.emailNotifications` (NULL = on, so imported accounts keep
  receiving digests) and the `ongoingNotifications` table, and adds
  `internal/server/main/notify.go`: `SessionContext.activity` enqueues the
  explicit mentions after its commit, and a one-minute ticker sends at most
  one plain-text digest per account per hour (`emailMinInterval`), reading
  SMTP live from the settings source and sending one goroutine per account so
  a slow recipient cannot block another. The digest only goes to a verified
  `email` login credential, honours the account's opt-out (a checkbox on
  `/account/profile`), lists unread mentions whose grain the recipient can
  still see, and folds every app-provided value to one line so a grain title
  cannot forge a mail header. `stayAwakeRegistry` now mirrors each
  registration into `ongoingNotifications` and drops the row on every removal
  path; `SandstormApi.stayAwake` resolves the **grain owner** as the row's
  account (the call carries no user session), so a non-owner collaborator does
  not see another user's notification. `ExternalApi.dismissNotification @7`
  deletes the row (account-scoped, silent for unknown/foreign ids) and calls
  `stayAwakeRegistry.cancel`, which tells the app first and then releases the
  keepalive; `UserSession.ongoingNotifications @8` is the shell's getter,
  polled by the existing 30 s activity chain. Rows are **not** persistent:
  `newServer` clears the table at startup, so an app must call `stayAwake`
  again after a restart. Ordinals: `ExternalApi` @0-@7 and `UserSession`
  @0-@8 are taken; the next free ones are **@8 and @9**. Deviations (all in
  its Implementation notes): one-hour window with in-memory `lastSent`, a
  goroutine per recipient, self-mentions never emailed, failed sends logged
  and dropped, startup-time clear, and the importer maps nothing (no Sandstorm
  source) with an `M7-05a` row saying so. Tests:
  `internal/server/main/notify_test.go` (batching, opt-out, no-email-account,
  failure isolation, plain-text/header folding, dismiss, foreign-id no-op,
  app-cancel, restart, listing), `TestProfileEmailNotificationsOptOut`,
  `TestImportAccountsWantEmailNotifications`; RED proven by mutation. No
  schema *meaning* changed for imported data, so `import.go` only gained the
  explanatory comment. The manual SMTP/test-app DoD was not run (needs an
  installed launcher and a relay) and is covered by the tests above; the shell
  strip was verified by reading. `M4-07` (below) is implemented, `M4-08`
  followed it (below), `M4-09a` after that (below) and `M4-09b` last of M4.
- `M4-07` (email from apps) is implemented. Apps get `EmailSendPort` by
  downcasting the `SessionContext` they receive in `UiView.newSession()` to
  `hack-session.capnp`'s `HackSessionContext`, which every web session is now
  served as (`internal/server/main/server.go`, `getWebSession`); that is
  upstream Sandstorm's pre-powerbox route and what apps actually call. The
  step's R3 named a manifest `powerboxApis` entry, which cannot express
  "this app requests an EmailSendPort" (it describes HTTP APIs an app
  exports), so the route was changed (deviation 1 in its Implementation
  notes). `internal/server/main/email.go` implements
  `emailSendPortImpl{server, grain, account}`: `send` refuses CR/LF in any
  app-supplied address, display name, subject, content type, disposition,
  content id or message-id (R8); enforces 5 MiB per attachment and 10 MiB per
  message before rendering (R7); renders `From` as the configured
  `SMTP_USERNAME` with the app's requested `from.name` as its display name
  and the requested `from.address` as `Reply-To` (R2), so an app cannot forge
  a sender; keeps Bcc in the envelope only; RFC 2047-encodes a non-ASCII
  subject; and nests `text`+`html` as `multipart/alternative` inside
  `multipart/mixed` with base64 attachments. Delivery is rate-limited per
  grain (20/minute, 100/hour, reusing `M2-05`'s `rateLimiter`, in memory, R4),
  audited as `email.send` with the grain as target and
  `recipients=N subject=...` (folded and truncated, never the body, R5), and
  refused with "email is not configured on this server" when SMTP is not set
  (R6). `SMTPConfig` gained `Configured()` and `SendMailContext` (30 s
  deadline; `SendMail` now uses it, so a hung relay no longer blocks an app
  RPC or a digest). `hintAddress` is accepted and discarded;
  `getUserAddress` returns the grain owner's primary verified email and
  display name; `getPublicId` was `Unimplemented` (naming `M6-02`) until
  `M6-02` implemented it, and the
  schema's `obsolete*` methods report their removal. No schema change and no
  new ordinals, so no importer mapping. Tests:
  `internal/server/main/email_test.go` (`TestSendBuildsMime`,
  `TestBccNotInHeaders`, `TestFromCannotBeForged`,
  `TestHeaderInjectionRejected`, `TestRateLimit`, `TestNotConfiguredError`,
  `TestAuditRowWritten`, `TestOversizeRejected`,
  `TestSessionContextImplementsEmailSendPort`), RED proven by mutation. The
  manual MailHog/ttrss check was not run (needs an installed launcher and a
  relay) and is covered by the fake-SMTP tests. See `M4-07`'s Implementation
  notes.
- `M4-08` (WebDAV LOCK, UNLOCK, ACL, OPTIONS) is implemented and was next in
  plan order once `M4-07` merged. It closes the last handler gap:
  `pkg/exp/websession` now routes every method in `web-session.capnp`, so no
  HTTP method returns 405 any more except one the schema does not define.
  `LOCK` forwards the XML body and maps `Depth` onto `shallow` (0 = shallow;
  1/infinity/absent = not shallow; anything else 400); the platform keeps no
  lock state. `UNLOCK` forwards the `Lock-Token` header **verbatim, brackets
  included** (R2 said to strip them; the reference bridge preserves them and
  `x/net/webdav`/SabreDAV strip them themselves - deviation 1). `ACL` passes
  body and response through untouched. `OPTIONS` answers with `DAV` built from
  the app's `davClass1/2/3` plus **every** `davExtensions` token verbatim
  (`DAV: 1, 2, extended-mkcol`; the step's test expected the extensions
  dropped - deviation 2), `Allow` as the fixed list of routed methods (which
  ones an app "refuses" is unobservable - deviation 4), and
  `MS-Author-Via: DAV`; an app that reports `options()` as
  `capnp.Unimplemented` still gets 200, `Allow`, no `DAV`. The `Timeout` header
  is ignored because `lock @12` has no field for it (deviation 3). LOCK/UNLOCK/
  ACL share `callResponseMethod`; LOCK/ACL answer 413 for an oversize body via
  the new `errBodyTooLarge` sentinel (PROPFIND/PROPPATCH keep their 500 -
  deviation 5). `capnp/web-session.capnp` appends `"lock-token"` to
  `Response.headerWhitelist`; without it the token never reaches the client.
  No database schema change, so no importer mapping. Tests: the nine named in
  the step (`TestLockForwardsBodyAndDepth`, `TestLockTokenHeaderForwarded`,
  `TestUnlockForwardsLockToken`, `TestAclPassThrough`,
  `TestOptionsAdvertisesDavClasses`, `TestOptionsNoExtensions`,
  `TestOptionsUnimplemented`, `TestBadDepthRejected`,
  `TestOversizeLockBodyRejected`); the whitelist one was proven RED by
  regenerating the schema without the entry. `./scripts/run-tests.sh` and
  `make build` pass; the manual Davros/cadaver check was not run (no installed
  launcher). See `M4-08`'s Implementation notes.
- `M4-09a` (IP network policy and dialer) is implemented and was next in plan
  order once `M4-08` merged. `internal/server/main/ipnet.go` holds the
  security core `M4-09b`'s capability will use: `networkPolicy` with
  `Check(host)` / `CheckAddr(addr)` / `resolve(ctx, host)` (every DNS answer is
  checked, one denied answer refuses the name, IPv6 first; loopback,
  link-local, multicast, unspecified, `255.255.255.255` and the server's own
  interface addresses always refused; RFC 1918/`fc00::/7` only when the new
  `ALLOW_PRIVATE_NETWORK` setting is on) and `policyDialer.DialContext(ctx,
  host, port) (net.Conn, netip.Addr, error)`, which dials only the checked
  addresses (never the hostname) with a 30s bound and returns the address it
  actually dialed. `ALLOW_PRIVATE_NETWORK` (bool, default false) is appended to
  `adminSettings` and read per check, so it is live-editable (not in
  `restartRequiredSettings`). No database schema change, so no importer
  mapping; `pkg/exp/ip` was untouched (the byte-stream adapter is `M4-09b`'s).
  Deviations (all in its Implementation notes): R2's `Unmap()` is defence in
  depth on Go 1.27 (the `netip` predicates already unmap; proven by probe),
  `Check` keeps R1's no-result signature while `resolve` returns the checked
  addresses, and a name with any denied answer is refused whole. Tests:
  the nine named in the step plus `TestDenylistServerOwnAddresses` and
  `TestDialFallsBackFromIPv6ToIPv4` in `ipnet_test.go`; RED proven by eight
  mutations. `./scripts/run-tests.sh` and `make build` pass; the manual DoD is
  covered by `TestResolvePrefersIPv6` and `TestDenylistLoopback`. Its
  capability half is `M4-09b` (below). See `M4-09a`'s Implementation notes.
- `M4-09b` (IP network capability) is implemented and was the last M4 step.
  `internal/server/main/ipnetwork.go` serves `ip.IpNetwork` /
  `IpRemoteHost` / `TcpPort` over `M4-09a`'s policy and dialer: every call
  re-runs the policy (R7), the capability reaches only the hosts the user
  approved, `TcpPort.connect` enforces R4's 100/minute and 20-concurrent limits
  per grain, and every attempt writes one `network.connect` audit row (the
  error on failure; resolved address plus up/down bytes on close, including at
  shutdown). `IpInterface` is inbound-only in the schema and is not served
  (`getUdpPort` was unimplemented until `M17-20` added UDP support). Granting needed new public surface:
  `beginPowerboxRequest` carries the picked capability, and the shell never
  holds a host-implemented `IpNetwork`, so
  `ExternalApi.beginNetworkCapabilityRequest @8` takes the requesting grain id
  and the approved host list, and the server registers an `ipNetworkImpl` as the claimable request; the shell's
  picker offers a platform "network access" candidate with a host field. The
  two design questions (this path; who may approve) were put to the user and
  the call timed out, so the recommended options were taken: the picker source
  plus the new method, and any logged-in user may approve hosts for a grain
  they can reach, with the M4-09a policy still refusing loopback/private/self.
  Deviations: the step's R1/R2 named a schema shape that does not exist, UDP is
  not proxied, no `net.Conn` adapter was added to `pkg/exp/ip` (the existing
  `bytestream.FromWriteCloser` plus a counting pump covers it), and the step's
  `TestRateLimit` is `TestIPNetworkRateLimit` because M4-07 owns that name. No
  database schema change, so no importer mapping. The manual ttrss DoD was not
  run (needs an installed launcher); the byte-stream, policy, limit and audit
  seams are test-covered. **`M5-01` is next in plan order** (`Depends on:
  nothing`; the rest of M4 is merged). See `M4-09b`'s Implementation notes.
- `M5-01` (listener refactor) is implemented and was next in plan order once
  `M4-09b` merged. `internal/server/main/listeners.go` now builds one
  `http.Server` per `BIND_ADDRESS` entry (comma-separated, empty means all
  interfaces) and per port, binds IPv6 wildcards dual-stack through
  `IPV6_V6ONLY` unless both `0.0.0.0` and `::` are listed, sets the R4
  timeouts, serves TLS from one `tls.Config` with `GetCertificate`, drains
  in-flight requests for 30 s on SIGINT/SIGTERM (a second signal closes
  immediately), closes hijacked websockets at the end of the drain, and
  ignores SIGHUP with a "restart to apply" warning. The handler is no longer
  registered on `http.DefaultServeMux`; the plain-HTTP redirect leaves
  `/health` alone for `M5-05a`. Deviations (see its Implementation notes):
  `listenerSpec` gained a `DualStack` field, SIGHUP does not reload, and the
  manual `make dev` check was not run (needs sudo); `TestDualStackBinding`
  `TestDualStackBinding` does a real IPv4 and IPv6 request instead.
  `M5-06` has since used that seam: `configureTLS`
  (`internal/server/main/certs.go`) builds the shared `tls.Config` either
  from the explicit certificate pair (`tlsConfig`) or from
  `tls.Manager.TLSConfig()`, and the new `HTTPConfig.TLS` field makes
  `listenerSpecs` bind `HTTPS_PORT` when the manager serves the cert.
  A lone `tlsConfig` still handles only the explicit cert-file pair.
  **`M5-02` is next in plan order** (`Depends on: M5-01`; `M5-03` also has all
  its dependencies merged, so either order is valid after this one).
- `M5-02` (systemd unit and the tempest CLI) is implemented. `internal/make`
  now generates `tempest.service` and `<envdir>/env.example` at install time,
  supports `--force`, `--systemd-dir`, `--sysvinit-dir`, `--env-dir` and
  `--with-sysvinit` (also configure flags, stored in config.json and
  defaulted by `Normalize` for old configs), and has `make uninstall`
  (`--purge` removes the data and temp directories; the default preserves
  them and prints the path). `Makefile`/`configure` now invoke
  `go run ./internal/make` instead of the single `make.go` file because the
  install logic lives in `internal/make/service.go`; `make ... ARGS=...`
  forwards flags. `cmd/tempest` dispatches `serve` (default),
  `start|stop|restart|status` (systemctl passthrough with a clear error when
  systemd is missing/not running), `logs [-f]`, `version` (Go build info),
  `help`, and named stubs for `migrate|backup|restore|check-update|update`
  that report "not implemented yet" until `M5-03`/`M5-04`/`M5-05` (`M5-03` has
  since implemented `migrate`, `M5-04` `backup`/`restore`; `check-update` and
  `update` still print the stub). Unknown subcommands
  print usage on stderr and exit 2. Deviations: the unit's `ReadWritePaths`
  lists both `<localstatedir>/sandstorm` and `<localstatedir>/tmp/tempest`
  (the server's package-unpack temp dir is outside sandstorm); install
  writes `env.example` converted from `env.sh.example` (no shell `export`)
  and never creates or overwrites `env`; `sysvinitScript` is generated only
  with `--with-sysvinit`; `./cmd/tempest/...` was added to
  `scripts/run-tests.sh`; `internal/server/main/server_test.go`'s
  `newTestServerWithHTTP` now releases servers through `t.Cleanup` (a
  pre-existing leaked-notifier flake that panicked once the suite took
  >60 s). The manual clean-container/systemd DoD was not run (needs sudo and
  a systemd PID 1); the unit passed `systemd-analyze verify` for syntax and
  the CLI was run manually (`version`, `help`, unknown exit 2, `status`).
  `M5-04` has since been implemented (below).
- `M5-03` (versioned database migrations) is implemented. `migrations.go`
  carries the ordered, append-only `Migration` list: version 1 is the old
  `InitDB` DDL verbatim, 2-15 are the column additions the ad-hoc helper made
  (each guarded with `PRAGMA table_info`). `Migrate` applies pending versions
  in order, each in its own transaction with its version row; it refuses a
  database ahead of the binary (`ErrDatabaseNewer`), adopts a pre-versioning
  database as v1 when all 16 v1 tables exist (recording it without replaying
  the DDL, then running the guarded column migrations), and copies the
  database to `<path>.pre-v<N>.bak` with `VACUUM INTO` before the first
  pending migration. `InitDB` is now just `Migrate` (`schema.go:45`), and
  `database.OpenSQL`/`OpenPath` put `_foreign_keys=on&_busy_timeout=5000` in
  the DSN, so foreign keys are enforced on every connection (the legacy
  importer uses `OpenSQL` too). `tempest migrate [--dry-run] [--db PATH]` is
  wired into the CLI; `--dry-run` lists pending versions and exits 1 while any
  are pending. `PendingMigrations`/`LatestVersion` are the read-side API for
  later steps. Deviations (all in its Implementation notes): the backup path
  is read from `PRAGMA database_list` so `Migrate` keeps its R2 signature (R6
  said it "takes a path"); adoption checks every v1 table, not only
  `packages`, because an older database may lack tables v1 creates;
  `addColumnIfMissing` is kept as the column guard (R4's "prefer guards") even
  though Step 2 said to delete it; the M1-06 nullable package columns were
  **not** tightened to `NOT NULL` (a row with no `appId` has no truthful
  value, and it would need a table rebuild) - that is an explicit follow-up
  migration appended after 15, never an edit to migration 1; and several
  legacy-import test fixtures had to seed the package/owner rows their grains
  referenced once foreign keys were on. Most suites still open plain
  `:memory:` DSNs without enforcement; only `TestForeignKeysEnforced` and the
  importer tests exercise it. Next free migration version is **24**; append,
  never renumber. See `M5-03`'s Implementation notes.
- `M5-04` (whole-server backup and restore) is implemented. The engine is
  `internal/server/backup` (host-buildable, no server dependency): `Backup` writes
  one `.tar.zst` (manifest at `tempest-backup.json`, a `database.VacuumInto`
  snapshot as `sandstorm.sqlite3`, `session-key`, `apps/<pkgID>/`,
  `grains/<id>/sandbox/` and `env`; `mnt/` and sockets never appear) and
  `Restore` validates the manifest and `PRAGMA integrity_check`, moves the live
  `sandstorm/` to `sandstorm.restore-<ts>`, swaps the staged tree in, re-chowns it
  and runs `Migrate` (R6). `tempest backup PATH` and `tempest restore PATH
  [--force]` are the CLI; `check-update`/`update` keep their stub. **R3's grain
  stop needed a new surface:** the CLI is a separate process, so
  `internal/server/main/control.go` serves a 0600 unix socket at
  `<localstatedir>/sandstorm/control.sock` (`SO_PEERCRED`, same uid or root) with
  `ping` and `stop-grain <id>`; the CLI stops one grain at a time and, with no
  server listening, warns and copies live data. That was the recommended option on
  a design question that timed out, as was restoring `env` only over an existing
  env file. M1-03a's sandbox walk moved to `backup.WalkTree` so the grain zip
  download and this archive share it. `M5-06`'s "include `acme/`" pitfall is
  corrected: this archive originally did not contain `acme/`, and `M5-06`
  has since extended `Backup` with both `acme/` and `certs/` (user
  decision); the layout and restore round-trip tests cover both trees.
  `M5-05b`'s DB backup is `backup.Backup(dest, opts)` with
  `ExcludeGrains: true`, called in-process (no socket). `M5-07` R3's "shared
  lock" does not exist; it is corrected there. No schema change, so no importer
  mapping. The R2 mutation (plain file copy instead of `VACUUM INTO`) could not be
  proven RED; every other new test was. `./scripts/run-tests.sh` and `make build`
  pass; the manual 3-grain restore-and-log-in DoD was not run (no installed
  launcher, no browser). `M5-05a` followed it (see its bullet below). See
  `M5-04`'s Implementation notes.
- `M5-05a` (release manifest, `check-update`, `/health`) is implemented and was
  next in plan order once `M5-04` merged. `internal/server/update/` (new) holds
  `Manifest` / `FetchAndVerify(url, key)` (Ed25519 over the exact fetched
  bytes; detached `<url>.sig` sibling preferred, appended inline `"signature"`
  member accepted), `ReleaseKey()` (`TEMPEST_RELEASE_KEY` over a build-time
  pin; no key configured is an error), `ResolveManifestURL` (`--manifest-url` >
  `TEMPEST_MANIFEST_URL` > build-time pin, `{channel}` substitution; **no
  default release URL is baked in**, so an unconfigured check exits 2),
  semver `ParseVersion`/`Compare`, and `Check`/`Report` (reports
  `requires intermediate <minFromVersion>` and `major update needs
  --allow-major`; enforcement is `M5-05b`). `cmd/tempest check-update` is
  read-only: exit 0 when fetch and verification succeed (up to date or not),
  1 on verify/key/channel-mismatch failure, 2 on usage errors;
  `version --json` prints `{"version","commit","buildDate"}`.
  `cmd/tempest-release-key` (new, built but not installed) is the keygen/sign
  helper; `internal/make` now builds via `goBuildArgs` with `-ldflags` before
  the package path, stamps `main.buildDate`, and passes
  `TEMPEST_BUILD_RELEASE_KEY` / `TEMPEST_BUILD_MANIFEST_URL` into
  `update.pinnedReleaseKey` / `pinnedManifestURL` when set (both empty today).
  `GET /health` on the root host returns `{"status":"ok"}` 200 while
  `database.DB.Ping(ctx)` (new) answers, `{"status":"unavailable"}` 503 after
  the DB closes; DB ping only, no SMTP/cgroups; it closes `M5-01`'s `/health`
  carve-out. No schema change (only the `Ping` wrapper), so no importer
  mapping. `./scripts/run-tests.sh` and `make build` pass; the manual local
  signed-manifest check ran. `M5-05b` has since added `Manifest.Files`
  (`json:"files"`, path -> sha256, required by `Validate`) for its R2; see
  `M5-05b`'s bullet. **`M5-06` followed in plan order** (`Depends on: M5-01,
  M3-07a`; both merged). See `M5-05a`'s Implementation notes.
- `M5-05b` (atomic update apply and rollback) is implemented and was next in
  plan order once `M5-05a` merged. `internal/server/update/apply.go` holds
  `Apply(ctx, ApplyOptions)`: it enforces the running version being semver,
  `minFromVersion` and `--allow-major`, downloads the `.tar.zst` to
  `<prefix>/lib/tempest/staging/<version>/`, verifies the archive sha256 and
  each file's sha256 against `Manifest.Files` (only the listed regular files
  are accepted), writes the database-only backup
  (`backup.Backup(dest, opts)` with `ExcludeGrains: true`, under
  `<sandstormDir>/backups/pre-update-<old>-<UTC>.tar.zst`), stops the systemd
  unit, renames the current version to `<version>.old`, renames staging into
  place, swaps the `current` symlink atomically, starts the unit, polls
  `GET /health` for 60s, rolls back on start/health failure (old dir and
  symlink restored, old service started) and prunes `.old` dirs to the two
  most recent. **Layout change (R1):** all three binaries live in
  `<prefix>/lib/tempest/<version>/`; `container.go` resolves the launcher
  beside `os.Executable()`, `c/sandbox-launcher.c` resolves the grain agent
  beside `/proc/self/exe`, `<prefix>/bin/tempest` is the stable symlink
  `../lib/tempest/current/tempest`, and `make install` derives the version
  directory from the built binary's `version --json` (sanitized). The systemd
  unit is unchanged (`ExecStart=<bindir>/tempest`, now through the symlink).
  The manifest gained `Files map[string]string` (`json:"files"`), checked by
  `Validate`. `cmd/tempest update` adds `--check-only` (delegates to
  `check-update`), `--yes` (mandatory when stdin is not a terminal;
  `isTerminal` uses `TCGETS` so `/dev/null` is refused), `--allow-major`, and
  test/operator overrides `--prefix`, `--sandstorm-dir`, `--env-file`,
  `--health-url`. The health probe reads the service env file + process env +
  DB settings + defaults (`settings.NewLayeredWithEnv`), dials the first
  `BIND_ADDRESS` entry (loopback for empty/wildcard) on `HTTP_PORT` with
  `Host: <BASE_URL host>`. Decisions taken with the user: all three binaries
  versioned, `make install` version from `version --json`, local settings-
  derived health probe, owner/group copied from `current/tempest` + 0750 modes
  + `setcap`, systemd-only service manager. Deviations: `--rotate-session-key`
  mentioned in `M3-01` is not in this step's Requirements and was not
  implemented (note corrected); `check-update` now refuses manifests without
  `files`; the `M5-05a` `FetchAndVerify` tests use `reflect.DeepEqual` now that
  `Manifest` holds a map. No database schema change, so no importer mapping.
  Tests: the eight named in the step plus rollback-on-start-failure, archive
  entry rejection, backup aborts, up-to-date, non-release refusal, missing
  manifest binary, installed-version mismatch, CLI check-only/prompt/apply
  paths, local health check/settings and probe-address/env-file helpers,
  `TestIsTerminalRejectsDevNull`, and `internal/make` layout/symlink helpers;
  RED proven by eight mutations. `./scripts/run-tests.sh -count=1` and
  `make build` pass; the manual DoD was not run (no installed layout or
  systemd on this host; the binary smoke check caught the `/dev/null` bug).
  **`M5-06` followed it** (`Depends on: M5-01, M3-07a`; both merged). See
  `M5-05b`'s Implementation notes.
- `M5-06` (TLS: wire ACME, self-signed certs) is implemented. It adds the
  certificate store `<localstatedir>/sandstorm/certs/<root>/`
  (`cert.pem`, `key.pem` 0600, `meta.json`) and `internal/server/tls`
  (`tls.Manager`: atomic `*tls.Certificate` pointer served via
  `GetCertificate`, 30-day renewal threshold, 12h `Run` loop, persisted
  5-orders/day limit in `acme/attempts.json`, keep-old-cert on failure).
  `internal/server/acme.Obtain(ctx, domains)` uses DNS-01 and
  persists `acme/account.key` (0600) and `acme/account.json`;
  `ACME_DIRECTORY_URL` now defaults to Let's Encrypt production in
  `settings.capnp`, and the schema comment/`env.sh.example` document that
  lego reads provider credentials from the process env only.
  `internal/server/main/certs.go` (`configureTLS`/`setupCertificates`)
  selects explicit cert files, a stored cert (ACME disabled), or ACME
  (`ACME_DNS_PROVIDER` set); an invalid provider logs and disables ACME
  rather than crashing (R5). `HTTPConfig.TLS` enables the HTTPS listener
  without a cert pair. First boot with ACME binds HTTPS immediately and
  refuses handshakes until the async `Obtain` succeeds (user decision);
  plain HTTP keeps serving. `cmd/tempest cert self-signed [--hosts]` and
  `cert show` implemented; whole-server backup now includes both `acme/`
  and `certs/` (user decision). No database schema change, so no importer
  mapping. `./scripts/run-tests.sh -count=1` and `make build` pass; the
  manual HTTPS check was not run (needs an installed layout) and is
  covered by `TestConfigureTLSStoredSelfSignedCert` + `TestServeTLS`.
  **`M5-07` is next in plan order.** See `M5-06`'s Implementation notes.
- `M5-07` (demo mode and offline operation) is implemented and was next in plan
  order once `M5-06` merged. Settings appended to `capnp/settings.capnp`:
  `DEMO_MODE` (false), `DEMO_RESET_INTERVAL` (`24h`),
  `DEMO_BANNER_TEXT`, `DEMO_KEEP_ACCOUNTS` (comma-separated ids/handles/
  emails), `DEMO_RESET_APPS` (false) and `OFFLINE_MODE` (false).
  `internal/server/main/demo.go` runs the reset loop from `main.go` when demo
  mode is on: it snapshots admins at startup, keeps them plus
  `DEMO_KEEP_ACCOUNTS`, deletes all grains, sessions, activity, invites and
  other accounts in one transaction, purges grain directories/containers after
  the commit, keeps packages (making them global) unless `DEMO_RESET_APPS` is
  true, and skips while a backup holds the new `flock` at
  `<sandstormDir>/backup.lock` (`internal/server/backup/lock.go`, also held by
  `tempest backup`). Demo mode disables all email paths and renders the banner
  in `/login/dev`, `/signup/{token}` and the shell; `Sessions` gained
  `demoBannerText @5`/`demoResetInterval @6` (ordinals 0-6 taken, next free
  `@7`). Offline mode blocks `check-update`/`update` ("offline mode") and
  disables ACME unless `ACME_DIRECTORY_URL` is local (`localhost`, `.local`,
  loopback/RFC 1918); its app-index and install-by-URL gates plus
  `TestOfflineModeBlocksIndexFetch` are deferred to `M6-01a`/`M6-01b`.
  `tempest install-package FILE.spk` (`--account ID` for private, default
  global) installs from a local `.spk`. No database schema change, so no
  importer mapping. `./scripts/run-tests.sh -count=1` and `make build` pass;
  the manual `make dev` check was not run (needs privileged dev server).
  `M5-08` has since been implemented (below), `M6-01a` (also below) closed
  the app-index fetch gate and its `TestOfflineModeBlocksIndexFetch` test, and
  `M6-01b` (also below) closed the install-by-URL route/UI gate with
  `TestOfflineModeHidesInstallByURL`. All of `M6-01b`'s dependencies
  (`M6-01a`, `M1-07`, `M1-08`, `M1-09`, `M1-10`) are implemented; `M6-02`,
  `M6-03a` and `M6-03b` have since been implemented (below); `M6-04` is conditional (not scheduled), `M6-05a` and `M6-05b` are implemented (below), and `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**.
  See `M5-07`'s Implementation notes.
- `M5-08` (operational documentation) is implemented and was next in plan
  order once `M5-07` merged. It adds the MkDocs-compatible `doc/` pages
  (index, install, configure, demo, offline, tls, users, sharing, backup,
  upgrade, migrate-from-sandstorm, troubleshoot, hardening,
  `develop/{packaging,debugging,api-compat}`), `mkdocs.yml`, and
  `scripts/doc-check.sh` wired into `make check`: the script checks required
  pages, that all 26 `capnp/settings.capnp` settings appear in
  `doc/configure.md`, and that every `tempest <subcommand>` invocation in
  README/`doc/` (excluding `doc/plan-steps/`) exists in `tempest --help`
  (including `tempest cert self-signed`/`show`). `README.md` shrinks to an
  overview, quick start, and links into `doc/`. Deviations: the clean-VM
  manual DoD was not run; `doc/develop/*` was a baseline that `M7-04` has
  since deepened; `doc/offline.md` marks `APP_INDEX_MIRROR_DIR`/URL installs as not
  yet implemented; SMTP notes that port 465 implicit TLS is unsupported;
  capnp logging documents `rpc.Options.Logger` (no `CAPNP_TRACE` in the
  pinned go-capnp). No schema change, so no importer mapping. The doc-check
  script passed (47 commands, 16 pages, 26/26 settings), `make build` and
  `./scripts/run-tests.sh -count=1` pass. `M6-01a`, `M6-01b`, `M6-02`,
  `M6-03a` and `M6-03b` have since been implemented (below); `M6-04` is conditional (not scheduled), `M6-05a` and `M6-05b` are implemented (below), and `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**. See `M5-08`'s
  Implementation notes.
- `M6-01a` (app-index backend) is implemented. It adds `APP_INDEX_URL`
  (default empty = disabled), `APP_INDEX_PUBLIC_KEY` and
  `APP_INDEX_MIRROR_DIR` to `capnp/settings.capnp`, and
  `internal/server/market` for fetch/verify/cache/normalise/icon-proxy:
  the index is the step's Design JSON shape with an inline Ed25519
  `"signature"` member (last; signed bytes are the object up to that member
  closed by `}`, reusing exported `update.SplitInlineSignature`/
  `DecodeSignature`), cached at `<localstatedir>/sandstorm/index/index.json`
  with `index.meta.json` ETag/Last-Modified metadata (30 s timeout, 10 MiB
  limit, 304 revalidation, atomic writes) and icons at `icons/<appId>.png`.
  `internal/server/main/market.go` serves `GET /account/apps/index`
  (`{"apps":[...]}` with `installedVersion` from the caller's visible
  packages via new `database.AccountPackages`), `GET
  /account/apps/index/icon/{appId}` (session-gated proxy) and `POST
  /account/apps/index/refresh`; a 6-hour `server.marketLoop` refreshes the
  cache. Mirror layout is `<dir>/index.json` + `<dir>/icons/<appId>.png`,
  wins even online and still verifies; with `OFFLINE_MODE` and no mirror the
  fetch is refused (`market.ErrOffline`) while cached copies still serve.
  `logging.IsSecret` now exempts `*_PUBLIC_KEY` so the key is displayed in
  `/admin/settings`; changing it writes an `index.key` audit row with old/new
  fingerprints alongside `setting.update`. Design questions (index format,
  signature scope, HTTP surface, default URL, public-key display) timed out,
  so the recommended options were taken; all are recorded as deviations in
  the step's Implementation notes. No database schema change, so the
  importer and `M7-05a` table are unchanged. Tests: the eight named in the
  step plus `TestAppIndexRoutesRequireSession`,
  `TestAppIndexHandlerServesNormalisedListAndIcon` and the `IsSecret` case;
  RED proven by seven mutations. `./scripts/run-tests.sh -count=1` and
  `make build` pass; the manual curl/kill-network DoD was not run (covered by
  the cached-serve and 304 tests). `M6-01b`, `M6-02`, `M6-03a` and `M6-03b`
  have since been implemented (below); `M6-04` is conditional (not scheduled),
  `M6-05a` and `M6-05b` are implemented (below), and `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**. See
  `M6-01a`'s Implementation notes.
- `M6-01b` (Market UI and install by URL) is implemented and was next in plan
  order once `M6-01a` merged. It adds `POST /account/apps/install-url` (JSON
  `{"url","global"}` for the shell/user, response `{"packageId","appId",
  "appVersion","global"}`) and `POST /admin/apps/install-url` (CSRF admin form,
  always global, writes an `app.install` audit row and redirects to
  `/admin/apps`). Both validate HTTPS-only, no URL credentials, max 200 MiB
  streamed to a temp file, and at most 3 redirects (also HTTPS-only/no
  credentials per hop), then call `startInstallStream` so `spk.Unpack` verifies
  the package signature/API version and the existing cleanup removes the unpack
  dir; role checks are user (global additionally admin) and offline returns
  403. `OFFLINE_MODE` refuses both routes and hides the admin form;
  `capnp/external.capnp` appends `Sessions.offlineMode @7 :Bool` (**Sessions
  ordinals 0-7 are taken; the next free field is @8**), set by `GetSessions`.
  The wasm shell gains a Market tab (`#/market`, `FocusMarket`) in
  `internal/browser/main/market.go`: M6-01a's normalized list, proxied icon
  URLs, search and category filter, `Installed vN`, Install/Update, admin
  global checkbox, Refresh with cached-list-plus-banner failure, and offline
  hides the URL-install controls. Design questions (update rule, shell
  transport, admin URL form) timed out, so the recommended options were taken:
  installed apps always show Update (index `latestVersion` string and decimal
  `installedVersion` are incomparable; the server install is idempotent and
  M1-08 grain Update migrates grains); the shell uses `fetch()` on the HTTP
  JSON routes with `Sessions.offlineMode @7` as the only capnp addition (not new
  capnp market/install methods); and `/admin/apps` also renders a URL-install
  form. The Market tab tracks in-flight installs per appId, so installs for
  several apps can run simultaneously (only each in-flight card is disabled;
  `TestMarketAllowsConcurrentInstalls` covers this). Refactors: `fetchProfileEndpoint` -> `fetchJSONEndpoint`, and
  `listPackagesCommand` extracted for `ReloadPackages`. No database schema
  change, so the legacy importer and the M7-05a parity table are unchanged.
  Tests: the eight named in the step plus `TestInstallByURLRoleChecks`,
  `TestAdminInstallByURLForm`, and `TestAppIndexRoutesRequireSession` extended
  with the install route; RED proven by ten compiling mutations (including the
  archive-hash check in `pkg/exp/spk/unpack.go`). `make build` and
  `./scripts/run-tests.sh -count=1` pass; the manual browser DoD was not run
  (no browser/installed launcher), and the shell path was verified by reading.
  `doc/index.md`, `doc/offline.md` and `doc/develop/api-compat.md` were updated
  in a separate docs commit. `M6-02`, `M6-03a` and `M6-03b` have since been
  implemented (below); **`M6-04` is conditional (not scheduled)**; `M6-05a`, `M6-05b` and `M6-06` are done (the last is below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**. See `M6-01b`'s Implementation notes.
- `M6-02` (web publishing) is implemented and was next in plan order once
  `M6-01b` merged. **R1's premise was false**: neither `sandstorm_code` nor
  Tempest has `capnp/web-publishing.capnp` or a `WebPublishing` interface.
  The design questions (mechanism, owner control, static vs proxied serving)
  were put to the user in one `clarify` call and timed out, so the recommended
  options were taken: `HackSessionContext.getPublicId` allocates a stable
  22-character base64url id (never starting with `ui-`) and the host
  `<publicId>.<root>` serves files straight from the grain's
  `<grainsDir>/<id>/sandbox/www` (which is `/var/www` in the sandbox): no app
  process, no `WebSession` proxy, no cookie or session unsealed, GET/HEAD
  only. Migration **16** adds `publishedSites` with `publicId, grainId,
  accountId, path, createdAt, revokedAt` plus `published` and `allowScripts`
  and a unique index on `(grainId, path)`. `getPublicId` only allocates; the
  grain owner explicitly publishes/unpublishes from the shell's Published
  sites page (`#/published`) through `GET /account/published-sites`,
  `POST /account/published-sites/publish` (also allocates if the app never
  asked) and `POST /account/published-sites/{publicId}/unpublish`; unpublish
  sets `revokedAt` and 404s immediately, and the purge loop deletes revoked
  rows after 30 days. Serving sets `Cache-Control: public, max-age=60`, nosniff,
  `Referrer-Policy: no-referrer`, and a CSP with `script-src 'none'`/`'self'`
  (the owner's `allowScripts` checkbox); requests are rate-limited 1000/min per
  public id and 100/min per IP (429), and traversal/symlink escapes and trashed
  grains 404. `PermanentlyDeleteGrain`, `TransferGrains` and `DeleteAccount`
  clean up the new rows. Legacy import maps Sandstorm's `grains.publicId` to a
  published row (`published=1`, `allowScripts=1`, owner as `accountId`) with
  `TestImportPublicId`; the `M7-05a` row is added. Deviations (all in its
  Implementation notes): no new capnp schema, static serving, the two extra
  columns, owner-chosen `allowScripts`, `TestRateLimit` renamed
  `TestPublicHostRateLimit` (name collision), manual DoD not run. No new
  ordinals were touched. Next free migration version is **24** (18 was used by
  `M6-05a`, 19 by `M6-05b`). The doc updates are in a separate commit per the user's
  request. `M6-03a` and `M6-03b` have since been implemented (below);
  **`M6-04` is conditional (not scheduled)**; `M6-05a` and `M6-05b` are done;
  `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**. See `M6-02`'s Implementation notes.
- `M6-03a` (API token model and management) is implemented and was next in
  plan order once `M6-02` merged. Migration **17** adds `apiTokens`
  (`tokenHash` PK = raw sha256 of the token, `accountId`, nullable `grainId`,
  `label`, `permissions` t/f string, `delivery`, `createdAt`, `expiresAt`,
  `lastUsedAt`, `revokedAt`); `internal/server/database/apitokens.go` holds
  `APIToken` and `AddAPIToken`/`APITokenByHash`/`APITokensForAccount`/
  `RevokeAPIToken`/`TouchAPIToken`/`ValidAPITokenDelivery`; grain tokens are
  deleted by `PermanentlyDeleteGrain`, all the account's tokens by
  `DeleteAccount`. `internal/server/main/apitoken.go` serves JSON
  `GET/POST /account/api-tokens` and `POST /account/api-tokens/{id}/revoke`
  (session + user role for create; list/revoke account-scoped; only the
  create response carries the 43-character base64url plaintext token), and
  the wasm shell has an `#/api-tokens` page with create form, show-once
  token box, listing and revoke. Audit actions `apitoken.create`/
  `apitoken.revoke` (target = full hash hex, detail never the token).
  Deviations (all in its Implementation notes): transport is HTTP JSON routes
  + shell page, not new capnp `UserSession` methods (question timed out,
  recommended option; no ordinals consumed); `apiTokens.delivery`
  (`host`|`bearer`) added to R1's table because M6-03b R2 needs the form
  chosen at creation; account-wide tokens store `permissions=''` and reject
  a non-empty selection (M6-03b re-checks live); creating a grain token
  needs the grain's cached ViewInfo (409 until opened once); visitors get
  403; `HackSessionContext` token stubs now report removal (the current
  schemas define no token-creating methods; `ApiSession` adds none).
  Legacy parity: the importer now maps Sandstorm webkey-owned API tokens
  (`forSharing` false) into `apiTokens` by decoding the base64 sha256 `_id`
  (creator `accountId`, `petname`, permissions from `roleAssignment`,
  `delivery='bearer'`); webkey share links stay the accepted gap. The
  `M7-05a` parity table has the new row. Tests: the six named in the step
  plus `TestAPITokenCreateRequiresUserRole`, `TestAPITokenCreateValidation`,
  `TestAPITokenCRUD`, `TestAPITokenCleanup`, `TestImportAPIWebkeyTokens`;
  RED proven by seven mutations. `make build` and
  `./scripts/run-tests.sh -count=1` pass; the manual browser DoD was not run
  and the page was verified by reading. Next free migration version is **24**
  (18 was used by `M6-05a`, 19 by `M6-05b`).
  `M6-03b` has since been implemented (below); `M6-04` is conditional (not scheduled), `M6-05a` and `M6-05b` are implemented (below), and `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**. See `M6-03a`'s Implementation notes.
- `M6-03b` (API token serving) is implemented and was next in plan order once
  `M6-03a` merged. It adds the serving half in
  `internal/server/main/apitoken.go`: host tokens at `<token>.<root>`
  (`apiTokenLabelPattern` `[A-Za-z0-9_-]{22,64}`, route registered after the
  public-site host route) and `Authorization: Bearer` on the root host,
  dispatched before the router (`server.dispatchBearerToken`). Each token
  accepts only its stored `delivery`; the wrong form is refused with generic
  403 and never retried in the other form. Auth fails closed with one 403 for
  unknown/revoked/expired/wrong-form/disabled-account/unknown-grain/trashed,
  and `/_capnp-api` answers 404 on token paths. A grain-scoped token serves its
  grain with its stored permission set (`webSessionOptions.fixed`, sized to the
  app's list) as the session's authority; an account-wide token names its
  grain with the **`X-Tempest-Grain` header** (user decision) and re-resolves
  the account's live grant, so a changed grant opens a new session and a
  revoked grant answers 403. `tieToUser` and `claimRequest` are capped by the
  token's permission set (`tiedPermissions.cap`, user decision) in addition to
  the live re-check; ordinary sessions leave the cap nil. Responses on a token
  host carry `Access-Control-Allow-Origin: *` and `OPTIONS` preflight (204,
  `Allow-Headers: Authorization, Content-Type, X-Tempest-Grain`, `Max-Age:
  600`); bearer responses on the root host get no wildcard origin. Incoming
  `Cookie` and `Authorization` are stripped before the app sees the request
  and app `Set-Cookie` is stripped before headers commit. R7: 600/min per
  token (429); R6: one `apitoken.use` audit row per 100 requests per token
  (target = hash hex, detail = folded `METHOD /path`); R8: `TouchAPIToken` at
  most once/minute. No database schema change, so the importer and `M7-05a`
  parity table are unchanged. Tests are the ten named in the step in
  `internal/server/main/apitoken_serving_test.go` plus
  `TestDisabledAccountToken403`, `TestAPITokenLastUsedThrottled`,
  `TestAPITokenAuditSampling` and `TestTieToUserCappedByTokenPermissions`;
  RED proven by 17 compiling mutations. `./scripts/run-tests.sh -count=1` and
  `make build` pass; the manual curl/wildcard-TLS DoD was not run (no
  installed launcher). See `M6-03b`'s Implementation notes.
- `M6-05a` (cgroup memory/CPU/PID limits) is implemented. `M6-04` (inbound
  email) is conditional and was not started: a `clarify` call about whether to
  skip it timed out, so the recommended option (skip the conditional step and
  implement the lowest-numbered unmerged step whose dependencies were met) was
  taken. The launcher creates `/sys/fs/cgroup/tempest/<grain-id>` with
  `memory.max`/`cpu.max`/`pids.max`/`memory.oom.group=1` **before** unsharing
  `CLONE_NEWCGROUP` (a cgroup namespace roots paths at the caller's cgroup, so
  creating it after the unshare puts it inside the server's slice), then
  unshares the cgroup namespace rooted at the grain. `MEMORY_MAX`/`CPU_MAX`/
  `PIDS_MAX` are new text settings (defaults `2147483648`/`50000 100000`/`512`,
  live-editable, validated) and migration **18** adds nullable
  `grains.memoryMax`/`grains.cpuMax` with a server-rendered `/admin/grains`
  override page (audited `grain.limits`). The supervisor reads
  memory.events
  `oom_kill` counts and removes the cgroup after `Wait`; `Container.CgroupOOMKills()`
  exposes the count. The shell shows live usage via a new
  `external.UiView.Controller.getUsage @13` + `GrainUsage` struct (Controller
  @0-@13 taken, next free @14), polled every 5 s on the focused grain; no
  cgroup v2 degrades to a warning and `available=false`. Legacy import leaves
  both override columns NULL (no Sandstorm source), covered by
  `TestImportGrainLimitsDefault` and the `M7-05a` row. Privileged tests added
  (`TestCgroupCreatedWithLimits`, `TestMemoryLimitKillsGrain`, `TestPidLimit`,
  `TestCgroupCleanedUpOnExit`) but not run here; `cmd/test-app` gained
  `/allocate?bytes=N`. Migration 19 was later used by `M6-05b` (next free is
  **20**). See `M6-05a`'s Implementation notes. `M6-05b` is implemented
  (below); `M6-06` has since been implemented (below); **`M7-01a`, `M7-01b`, `M7-02`, `M7-03b`, `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed and closed the plan (below)**.
- `M6-05b` (disk quotas for grains) is implemented. Migration **19** adds
  `grains.diskQuota` (TEXT, NULL = `DISK_QUOTA_BYTES` server default),
  `diskUsed`/`diskOverQuota` (INTEGER NOT NULL DEFAULT 0, written by the
  size-check pass) and `projectId` (INTEGER, NULL = none); project ids are
  allocated as `MAX(projectId)+1`, never reused. New setting
  `DISK_QUOTA_BYTES` (text, default `1073741824`, `max` = unlimited,
  live-editable, validated by `settings.Validate`). `internal/server/diskquota`
  holds the pure logic: `ValidateQuota`/`ParseQuota`, `OverQuota` (usage at or
  above the limit), `MeasureDir` (apparent regular-file bytes, no symlink
  following), `CheckInterval = 5m`, and `ProjectQuotaAvailable` (reads
  `/proc/self/mountinfo` for `prjquota`/`pquota` on the longest mount containing
  the grains dir). `internal/server/main/diskquota.go` runs the 5-minute
  `measureGrainDisksAt` pass from `newServer` (`diskQuotaLoop`, cancelled and
  waited in `Release`; the grains root is captured at start so tests that
  redirect `grainsDir` cannot race it), resolves the effective quota
  (override > setting > default, malformed values logged and ignored), and
  provides `grainOverQuota`, `grainDiskStatusFor` and
  `applyGrainDiskQuotaLimit`. Enforcement: `getWebSessionWithOptions` refuses
  a **new** session with `ErrGrainOverQuota` (cached sessions keep working);
  the ui-host route and `serveAPIToken` refuse any non-GET/HEAD/OPTIONS app
  request with HTTP 507 when the stored flag is set; GET/HEAD/OPTIONS stay
  readable; `/admin/grains` also stores a per-grain `diskQuota` override
  (validated, audited in the same `grain.limits` row as `diskQuota=%q`) and
  shows measured usage; a running grain is never killed. Shell: `GrainUsage`
  gained `diskUsedBytes @8`, `diskQuotaBytes @9`, `diskOverQuota @10`,
  `diskQuotaEnforced @11` (struct fields are appended, no method ordinal
  moved; next free Controller method is still @14); the existing 5 s `getUsage`
  poll renders a Disk row. `doc/configure.md` gained the setting row and a
  "Disk quotas and the filesystem" section with the ext4 `mkfs -O project` /
  `prjquota` and XFS `pquota` setup; `doc/hardening.md` updates the honesty
  section and checklist. Legacy import: no Sandstorm source, columns keep
  their defaults (NULL/0), covered by `TestImportGrainDiskQuotaDefault`; the
  `M7-05a` parity row was added in the separate docs commit per the user's
  request.
  Design questions were put to the user in one `clarify` call and timed out,
  so the recommended options were taken (all are deviations, numbered in the
  step's Implementation notes): **(1) project quotas** — the server runs
  unprivileged, so a one-shot `--assign-project <dir> <projid> <quota|max>
  [--recursive]` helper mode in `c/sandbox-launcher.c` (which carries
  `cap_sys_admin` via file capabilities) does `FS_IOC_FSSETXATTR`
  (PROJINHERIT) and `quotactl_fd(Q_SETQUOTA, PRJQUOTA)`; the server invokes it
  through `container.ApplyProjectQuota` when a grain directory is created
  (`pkgController.Create`), on the size-check pass (new grains recursive,
  existing non-recursive limit updates), and after an admin changes a limit;
  project ids are allocated only when `ProjectQuotaAvailable` says the mount
  has `prjquota`/`pquota`, otherwise the size-check fallback applies. Note:
  the shipped systemd unit sets `NoNewPrivs=yes`, which makes the kernel
  ignore file capabilities on exec; this pre-existing conflict affects the
  launcher's sandbox setup and cgroups too and is called out in
  `doc/hardening.md` (not fixed here; `M6-06`, the hardening step, has since
  been implemented and left it as a documented accepted risk).
  **(2) fallback write enforcement** — refuse non-GET/HEAD/OPTIONS requests to
  the app with 507 and refuse new sessions; GET/HEAD/OPTIONS stay readable
  (one-tick bound documented). **(3) storage** — columns on `grains` (not a
  side table). **(4) shell transport** — appended fields on `GrainUsage` with
  the existing `getUsage @13` poll. Other deviations: R1's literal "assign
  when the directory is created in the server" is satisfied via the launcher
  helper because of privileges; `TestProjectQuotaAssigned` is privileged and
  skipped without `TEMPEST_PRIVILEGED_TESTS=1` plus a project-quota-capable
  grains filesystem; `grainDiskStatusFor` reads `/proc/self/mountinfo` on each
  poll to report `diskQuotaEnforced`; `diskQuota` is stored as TEXT (bytes or
  `"max"`, mirroring `memoryMax`) rather than INTEGER; `Create` still commits
  the grain row and project id before invoking the helper (a helper failure
  logs a warning and the size-check fallback still covers the grain);
  `measureGrainDisksAt` skips a grain whose directory is missing (used 0, no
  project assignment); the first tick is one interval after start (no
  immediate pass, matching the other loops and avoiding a startup race with
  the grains dir in tests). Tests (all unprivileged ones run and pass):
  `internal/server/diskquota/diskquota_test.go` (`TestValidateAndParseQuota`,
  `TestOverQuota`, `TestMeasureDir`, `TestDiskQuotaCheckInterval`,
  `TestProjectQuotaEnabled`), `database/diskquota_test.go`
  (`TestGrainDiskQuotaCRUD`), `database/legacy/import_test.go`
  (`TestImportGrainDiskQuotaDefault`), `container/diskquota_test.go`
  (`TestApplyProjectQuotaRejectsInvalidArgs`),
  `settings/diskquota_settings_test.go` (`TestDiskQuotaSetting`),
  `main/diskquota_test.go` (`TestDiskQuotaRefusesSessionWhenOver`,
  `TestOverQuotaDoesNotKillRunningGrain`, `TestDiskSizeMeasuredPeriodically`,
  `TestDiskQuotaPerGrainOverride`, `TestGetUsageReportsDiskUsage`),
  `main/diskquota_creation_test.go` (`TestGrainCreationAssignsProjectQuota`),
  and privileged `main/diskquota_privileged_test.go`
  (`TestProjectQuotaAssigned`, not run here: gated and needs a prjquota/pquota
  grains filesystem). RED was proven by 12 compiling mutations (session
  refusal, route write gate, over-quota flag, `MeasureDir` sum, override
  precedence, admin disk save, `getUsage` disk field, create allocation,
  mountinfo parser XFS option, project-id idempotence, migration column,
  settings validation). `make build`, `./scripts/run-tests.sh -count=1` and
  `scripts/doc-check.sh` pass; the manual tiny-quota DoD was not run (needs an
  installed launcher) and is covered by the size-check/session/route tests;
  the shell Disk row was type-checked by `make build` (wasm) and verified by
  reading. Next free migration version is **24**.

- `M6-06` (sandbox hardening and audit follow-up) is implemented and was next
  in plan order once `M6-05b` merged. **R2's named API does not exist in the
  pinned go-capnp v3.1.0-alpha.2** (`rpc.Options` has no
  `MessageLimits`/`Pool`, and `websocket-capnp`'s `Decode` allocates
  `make([]byte, hdr.Length)` before any check), so `internal/common/capnplimit`
  enforces them at the codec layer: `NewStreamTransport`/`NewStreamCodec` set
  `capnp.Decoder.MaxMessageSize`, cap every encoded/decoded message at **16
  MiB** and set `TraverseLimit` **64 MiB** / `DepthLimit` **64** before the
  first read; `NewWebsocketCodec`/`UpgradeWebsocketHTTP` replace
  `websocket-capnp`'s codec on `/_capnp-api` and reject the declared websocket
  frame length before allocating. The browser websocket and the grain
  connection (both directions, `container.go`) use the wrapper; streaming
  (`Util.ByteStream`, `putStreaming`/`getStreaming`, `spk` installs) is
  unaffected. R4 was resolved as the **build-time arch guard**:
  `c/Makefile` derives `ARCH` from `$(CC) -dumpmachine` and errors on
  non-x86_64 with a clear message, `gen-clean-h.c` has a little-endian
  compile-time `#error`, and `filter.s`'s flag TODO became an accepted risk.
  R3: `c/sandbox-launcher.c` retries `waitpid`/`wait` on `EINTR`,
  `report_grain_pid` closes fd 4 on every path (fdopen failure, fork failure,
  report failure kills and reaps the init), and documents exit statuses (0
  signal-terminated init, 1 launcher failure, 2 grain agent exited);
  `container.isGrainExitStatus` now accepts exit 2 as a normal grain exit
  instead of panicking (the Kill path still exits 0; `reportCgroupExit` still
  removes the cgroup). `capset` uses `syscall(SYS_capset, ...)` (no
  `<sys/capability.h>` without libcap-dev); the no-`setuid` rationale and
  capability-drop ordering comment are in place (`M0-08`'s
  capset-before-seccomp ordering kept); the launcher's resource-cleanup,
  `setsid` and exit-code TODOs are resolved. R1: every
  `FIXME`/`TODO(security)`/`XXX` was triaged — fixed: launcher `EINTR`, the
  email magic-link address header injection
  (`sanitizeEmailLoginAddress`), the websession non-streaming body cap (no
  `Content-Length` is read cap+1 and 413s instead of truncating), ETag value
  validation (RFC 9110 etagc), the `query_test.go` Manifest fixture, stale
  TODOs/XXX in `server.go`/`external-api.go`/`session-context.go`/
  `session/store.go`/`acme.go`/`migrations.go`; accepted and documented in
  `doc/hardening.md` + `scripts/fixme-allowlist.txt`: the two wasm-shell
  go-capnp workarounds (`internal/browser/main/message.go`,
  `main.go`), seccomp argument-flag filtering, manual session-key rotation
  (M5-05b deferred CLI), env-only ACME provider credentials and the
  pre-existing `NoNewPrivs=yes` vs file-capabilities conflict. R6: `BLOCKERS`
  rewritten with every item closed and its test/step reference;
  `scripts/check-fixmes.sh` runs in `make check` (allowlist paths must be
  documented in `doc/hardening.md`, stale rows fail). Tests:
  `TestCapnpMessageLimitRejectsOversize`,
  `TestCapnpMessageLimitAppliesTraversalLimit`,
  `TestCapnpMessageLimitAllowsStreaming` (20 MiB over the capped stream),
  `TestOversizeErrorIsWrapped`, `TestGrainExitStatusAcceptance`,
  `TestReadNonStreamingBodyWithoutContentLengthCaps`, `TestETagValueValidation`,
  `TestEmailLoginAddressValidation`, `TestUnsupportedArchFailsBuild`,
  `TestNoBareFixmes`, and privileged `TestSandboxLauncherWaitpidEINTR`
  (SIGSTOP/SIGCONT storm; not run here — no installed launcher/sudo, and
  SIGSTOP/SIGCONT cannot force `EINTR` without a catchable handler). RED was
  proven by eight compiling mutations. `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh` and
  `scripts/check-fixmes.sh` pass; the privileged suite was not run. No database
  schema change, so no importer mapping. **`M7-01a` has since been implemented
  (below)** (`M7-01a`'s dependencies were all
  implemented; `M6-04` stays conditional). See `M6-06`'s Implementation notes.
- `M7-01a` (e2e harness and core journeys) is implemented. `internal/e2e`
  holds the harness (`New`, `LoginDev`, `InstallSPK`, `CreateGrain`,
  `OpenGrain`, `Close`) and five parallel journey tests: install/open/`/whoami`,
  share link -> B redeems -> one permission, revoked link -> B denied,
  rename/trash/restore/permanent delete, and backup download -> restore ->
  data intact. The server runs in-process through `servermain.NewForTest`
  (`internal/server/main/dirs.go:79`, exported `Server` alias at `:22`); the
  harness sets `Config.Dirs` (`internal/server/main/config.go:32`) to its temp
  root so `t.Parallel()` is safe. `config.Localstatedir` and the derived dirs
  are now variables with `config.SetLocalstatedir`
  (`internal/config/derived.go:57`), `internal/make` generates them as `var`,
  and `database.DBPath` is a function (`database.go:21`). **The app side is an
  in-process test double** (`internal/e2e/app.go`, a `grain.MainView` +
  `WebSession` injected with `Server.SetContainerFactories`): a clean-checkout
  run is unprivileged and the C launcher's data paths are compile-time, so a
  real sandbox cannot run here; the double derives bridge-equivalent
  `X-Sandstorm-*` headers from the real `UserInfo` and serves `/whoami`, `/`
  and `PUT`/`GET /note`. Real sandbox/bridge behaviour stays covered by the
  `TEMPEST_PRIVILEGED_TESTS` suite. Other deviations: `LoginDev` seeds a
  user-role dev account before the real `POST /login/dev` because a fresh login
  creates a visitor; the design `clarify` call timed out, so the recommended
  options were taken. Journey 3 revokes the link before B redeems, because
  M2-03 deliberately leaves already-redeemed grants in place; the test asserts
  redemption fails and B's grain request is denied. `InstallSPK` writes 512 KiB
  chunks (16 MiB capnp message cap), though spk unpacking still dominates the
  ~47 s suite. `scripts/run-e2e.sh` requires `_build/test-app.spk`, forwards
  `go test` flags, and diffs `pgrep -f tempest-sandbox-launcher` before/after;
  `make check` runs it after the unit suite. `doc/develop/testing.md` is new
  and is now a required page in `scripts/doc-check.sh`; `doc/index.md` and
  `mkdocs.yml` link it. Tests:
  `TestJourneyInstallOpenWhoAmI`, `TestJourneyShareLinkOnePermission`,
  `TestJourneyRevokeLinkDeniesB`, `TestJourneyRenameTrashRestoreDelete`,
  `TestJourneyBackupRestoreDataIntact`, `TestHarnessUsesTempLocalstatedir`,
  `TestHarnessCleanupLeavesNoProcesses`; RED spot-checked by mutating
  attach-on-redeem and `Trash` (each failed its journey). `make build`,
  `./scripts/run-tests.sh -count=1`, `./scripts/run-e2e.sh`,
  `scripts/doc-check.sh` and `scripts/check-fixmes.sh` pass; no database schema
  change, so no importer mapping. **`M7-01b` has since been implemented
  (below)** (all its dependencies are implemented; `M6-04` stays conditional).
  See `M7-01a`'s Implementation notes.
- `M7-01b` (e2e lifecycle, identity, and real-app journeys) is implemented.
  `internal/e2e/lifecycle_test.go` adds journeys 6-10:
  `TestJourneyRestartNewPid` (+ `TestRestartChangesPid`),
  `TestJourneyUpdateAppDataIntact`, `TestJourneyUninstallBlockedByGrain`,
  `TestJourneyAnonymousVisitorRedeemsLink`, `TestJourneyLogoutRejectsSession`.
  `make test-app` now also builds `_build/test-app-v2.spk` (same keyring,
  `appVersion = 1`, staged copy of `cmd/test-app`) for the update journey.
  Deviations (clarify timed out; recommended options taken): (1) journey 6's
  pid is synthetic in the in-process double (`container.NewTestContainerWithPid`,
  double `GET /pid`; real pids stay in the privileged suite); the harness now
  caches fake containers per grain and the server records containers from an
  injected factory so restart/trash/purge/backup stop them. (2) Real-app
  tests (`internal/e2e/apps_test.go`: EtherCalc, Davros, Wekan, ttrss) run
  the real sandbox only: the C launcher resolves packages/grains from
  compile-time `LOCALSTATEDIR`, so R5 was corrected and they need
  `TEMPEST_APPS_DIR` (case-insensitive `<app>.spk`), `TEMPEST_PRIVILEGED_TESTS=1`
  and the installed launcher; `Options.RealSandbox` uses the installed state
  dirs (DB/session key still temp). Probes are smoke level (GET `/` 200
  non-empty; Davros PROPFIND `/` 200/207) before and after restart.
  `TestRealAppsSkippedWithoutSpks` proves the gate reports a visible SKIP.
  `scripts/run-e2e.sh -apps` requires the env, the four packages and the
  privileged sandbox and sets `TEMPEST_APPS_REQUIRED=1` so it fails instead of
  all-skipping; a plain run requires both test-app .spk files. Production
  fixes exposed by the journeys: the `/_capnp-api` handler now forwards
  `Set-Cookie` on the 101 upgrade response (guest cookie and rejected-session
  expiry were dropped by the hijack), and `getWebSessionWithOptions`/grain
  create record containers from injected factories. `doc/develop/testing.md`
  documents the journeys, `-apps` and how to fetch the real-app packages;
  `doc/develop/api-compat.md` notes the opt-in tests. Verification: `make
  build`, `./scripts/run-tests.sh -count=1`, `./scripts/run-e2e.sh` (66 s),
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` pass; RED spot-checked on
  restart and uninstall. Real-app tests were not run here (no spks, host
  unprivileged with unwritable installed state dirs); `TestConnectProxiesBytes`
  in `internal/server/main` was a pre-existing intermittent TempDir-cleanup
  flake (since fixed). No database schema change, so no importer mapping.
  **`M7-02` has since been implemented (below); `M7-03b` and `M7-04` have
  since been implemented too** (`Depends on: M7-03a, M2-01, M1-10` and
  `M1-10`, `M4-01`, `M4-04c`; all merged); `M7-05a` and `M7-05b` followed and
  closed the plan (below).
  See `M7-01b`'s Implementation notes.
- `M7-02` (CI with a privileged runner) is implemented. It adds
  `.github/workflows/ci.yml` (jobs `unit`, `lint`, `privileged`) and
  `.github/workflows/nightly.yml` (`real-apps`: schedule + dispatch).
  `scripts/ci-install-tools.sh` installs the pinned toolchain (Go 1.27.5,
  capnpc-go from `go.mod`, TinyGo 0.45.0, `spk` from Sandstorm bundle build 308
  with the schema include dir, and `bpf_asm` built from Linux 6.3.1) into
  `~/.local` for the hosted jobs and `/usr/local` for the VM;
  `~/.local/go`, `~/.local/bin` and the Go module/build cache are cached by
  script+`go.mod` hash, and `bpf_asm` in its own entry keyed by `uname -r`.
  `scripts/run-privileged-tests.sh` requires `TEMPEST_PRIVILEGED_TESTS=1`
  (exit 2 otherwise), runs the verbose suite and pipes it through
  `scripts/check-test-skips.sh`, which fails on a `TestSandbox*`/`TestCgroup*`/
  `TestMemoryLimit*`/`TestPidLimit*`/`TestWhoAmIShowsBridgeHeaders` skip, on a
  skip whose reason names a missing sandbox prerequisite, or when no
  `TestSandbox*` passed (a quota-filesystem skip of `TestProjectQuotaAssigned`
  is allowed). `scripts/collect-ci-artifacts.sh` uploads failure artifacts
  (journalctl, test/e2e logs, grain `*.log`, and a SQLite backup with secret
  settings redacted, `sessions` deleted and `VACUUM`ed; the session-key file
  is never read). The privileged job follows `doc/install.md` (clean state,
  `make build && make test-app`, `sudo env PATH="$PATH" make install`, then
  creates/chowns the state dirs and `/sys/fs/cgroup/tempest` to `sandstorm`
  after enabling `cpu`/`memory`/`pids` subtree controllers) and runs tests and
  e2e as `sandstorm`; `doc/develop/ci.md` documents the runner VM (VM not
  container, cgroup v2, userns not needed, provisioning, registration,
  snapshots) and the nightly cache `/var/lib/tempest-ci/apps` (key
  `tempest-apps-v1`, seeded by hand from the App Market; missing packages fail
  `run-e2e.sh -apps`). Deviations: `go vet ./...` was replaced by an explicit
  host package list plus `GOOS=js GOARCH=wasm` vet for `internal/browser/...`
  and `cmd/webui/`; `gofmt -l .` over the whole tree required
  `internal/make`'s `buildConfig` to run generated `config.go` through
  `go/format`; the pre-existing shellcheck warnings in `scripts/run-tests.sh`
  and `scripts/run-e2e.sh` and two pre-existing `go vet` findings (unkeyed
  `credential` literal, `pkgCommand.Start` cancel leak) were fixed. Design
  choices (clarify timed out; recommended options taken): pinned Sandstorm
  bundle 308 for `spk`/schemas, runner-local cached apps directory for
  nightly, and job-side chown rather than changing `make install`. Tests:
  `TestCheckTestSkipsGate`, `TestRunPrivilegedTestsRequiresEnv`,
  `TestCollectCIArtifactsScrubsSessionKey` in
  `internal/make/ci_scripts_test.go`; RED proven by three mutations.
  `make build`, `./scripts/run-tests.sh -count=1`, `./scripts/run-e2e.sh`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh`, `scripts/ci-lint.sh`,
  shellcheck 0.10.0 and actionlint 1.7.7 pass. The manual DoD was not run: no
  GitHub-hosted timing run and no self-hosted VM (job pass/fail, unset-env red
  and broken-sandbox red were not observed there; the wrapper refusal and skip
  gate are test-covered). No database schema change, so no importer mapping
  and no `M7-05a` parity row. See `M7-02`'s Implementation notes.

- `M7-03a` (translation catalog and string extraction) is implemented and was
  next in plan order once `M7-02` merged. `internal/browser/intl` embeds
  `locales/*.json` with `go:embed`; `en.json` holds 403 flat dotted keys with
  `{0}`/`{name}`/`{count}` interpolation and one/other plural objects.
  `intl.Negotiate` handles `Accept-Language` q-values and primary subtags,
  `?lang=xx` on the root host sets the `lang` cookie (302, parameter removed),
  and `capnp/external.capnp` appends `Sessions.locale @8 :Text` (Sessions 0-8
  taken, next free `@9`; the shell reads it in `LoginSessionResult`). All shell
  strings in `internal/browser/main` and every server-rendered template use the
  shared catalogue; `renderHTML` clones templates per request so languages do
  not race. `internal/browser/intl/cmd/intlgen` extracts keys from the shell
  AST and templates, normalizes `en.json` on `go generate`, and `-check` fails
  on missing/unused/unnormalized entries; `scripts/ci-lint.sh` runs the gate
  and `scripts/run-tests.sh` includes `./internal/browser/intl/...`.
  `TestNoHardcodedStringsInShell` is the AST gate with
  `string-allowlist.txt` for 449 non-UI literals. `doc/develop/i18n.md`
  documents the workflow (required page, linked from `mkdocs.yml`,
  `doc/index.md`). No database schema change, so the importer and `M7-05a`
  parity table are unchanged. `make build`, `go generate` (no diff),
  `intlgen -check`, `scripts/ci-lint.sh` and `scripts/doc-check.sh` pass; the
  full suite had only the since-fixed `TestConnectProxiesBytes` TempDir flake
  (passes standalone). Browser manual check was not run. **`M7-03b`,
  `M7-04` and `M7-05a` have since been implemented (below); `M7-05b` followed
  and closed the plan** (`Depends on: M5-03, M1-02a, M1-06, M1-07, M2-04,
  M3-01, M3-02, M3-04`; all implemented; `M6-04` stays conditional). See
  `M7-03a`'s Implementation notes.

- `M7-03b` (accessibility and responsive layout) is implemented. It adds
  `internal/common/a11y.FocusTrap`/`NextIndex` (host-tested by
  `TestModalFocusTrapReleases`) and a thin wasm adapter in
  `internal/browser/main/a11y.go`: `viewModal` renders `role="dialog"`,
  `aria-modal="true"` and an `aria-label`, the shell traps Tab/Shift+Tab
  inside the modal, handles Escape via a new `EscapeKey` message, and restores
  focus to the opener when the dialog closes or the route changes. Every
  `.close-button` icon control has an `aria-label` (new
  `TestIconsHaveAriaLabels` AST gate) and every grain iframe has a `title`
  naming the grain. CSS gains a `:focus-visible` ring, light/dark palette
  tokens (`--muted-color`, `--error-color`, `--success-color`,
  `--warning-color`, `--focus-color`) that pass `TestContrastRatios` (a
  stylesheet-parsing WCAG 4.5:1 gate in `internal/server/embed`), a
  `prefers-reduced-motion` block, and `max-width: 640px` rules: the sidebar
  becomes a collapsible top bar (`Model.SidebarCollapsed`, `ToggleSidebar`),
  dialogs go full-width/scrollable, and app cards/grain lists wrap. Three new
  catalog keys (`nav.menu`, `nav.toggle_label`, `grain.iframe_title`). Docs:
  new `doc/develop/accessibility.md` (required page, linked from
  `doc/develop/i18n.md`, `doc/index.md`, `mkdocs.yml`) records the automated
  gates and the manual keyboard/VoiceOver/NVDA/Lighthouse checklist.
  Deviations: the manual keyboard pass, VoiceOver/NVDA smoke test and
  Lighthouse/360px browser checks were not run here (no installed launcher or
  browser); the a11y doc records them as pending with the checklist. The DOM
  focus trap/trigger restoration cannot be unit-tested in the wasm-only
  package, so the pure state machine is tested on the host and the DOM wiring
  was type-checked by `make build` and verified by reading. No database schema
  change, so the importer and `M7-05a` parity table are unchanged.
  `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (ci-lint after the
  commit). RED was proven by mutating the muted palette colour (contrast test),
  `FocusTrap.Close` (trap test), and one close-button `aria-label` (AST gate).
  Next free migration version is **24**. `M7-05a` and `M7-05b` followed and
  closed the plan (`Depends on: M5-03, M1-02a, M1-06, M1-07, M2-04, M3-01,
  M3-02, M3-04`; all implemented; `M6-04` stays conditional and is the only
  unscheduled step left besides the out-of-scope `M6-07`). See `M7-03b`'s
  Implementation notes.

- `M7-04` (developer documentation) is implemented. `doc/develop/packaging.md`
  now documents the real Sandstorm `spk` workflow (layout, `spk init`/`keygen`/
  `listkeys`/`getkey`/`pack`/`verify`/`unpack`, app-id derivation from the
  signing public key, key custody, manifest fields, the `cmd/test-app` template,
  `make test-app` artifacts) plus an executable from-scratch walkthrough. New
  `doc/develop/sandbox.md` describes namespaces, filesystem/network layout,
  authority drop ordering, cgroup/disk-quota/capnp limits, missing features and
  local reproduction with `TEMPEST_PRIVILEGED_TESTS=1`.
  `doc/develop/debugging.md` gains the full bridge header table (`X-Sandstorm-
  Preferred-Handle`, `Session-Type`, `Session-Id`, `Base-Path`, `X-Real-IP`,
  `Api` included), proxy variables, and common failures; `api-compat.md` is
  dated/committed at `6d2775f` (2026-12-16) with a known-gaps table and current
  state (cgroup limits, disk quotas, capnp limits and `subscribe` implemented;
  `M6-04` inbound email absent); `CONTRIBUTING.md` (new) covers build/test, the
  step-file workflow and the legacy import-parity rule. `scripts/doc-check.sh`
  now also requires `sandbox.md`/`CONTRIBUTING.md`, validates `spk` subcommands
  against `spk --help` (built-in fallback list when `spk` is off `PATH`),
  `make` targets against `Makefile` and repository-relative paths in code spans
  and shell blocks; it exposed an invented `spk query` reference in
  `doc/powerbox.md`, which was reworded. `internal/e2e/packaging_docs_test.go`
  adds `TestDocsPackagingWalkthrough`, which extracts and runs the packaging
  walkthrough with real `spk` (isolated `HOME`), installs the `.spk` through
  `UserSession.installPackage` and opens a grain. Deviations: the step named
  `spk sign`, which does not exist (the Sandstorm tool signs inside `spk pack`;
  documented that way rather than inventing flags); the doc test's app is the
  shared in-process double, with the real sandbox left to the privileged
  suite; the walkthrough's manual fresh-reader run was not separately performed
  (the test automates it); `bpf_asm` is allowlisted as a `make` target because
  `doc/install.md` builds it in the Linux kernel tree. RED proved by mutating
  `spk verify` to an unknown subcommand (doc-check fails), `c/filter.s` to a
  missing path, `make test-app` to an unknown target, and the walkthrough's
  `spk verify hello.spk` to a missing file (TestDocsPackagingWalkthrough fails).
  `make build`, `./scripts/run-tests.sh -count=1` (only the since-fixed
  `TestConnectProxiesBytes` TempDir flake, passes standalone),
  `./scripts/run-e2e.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass. No database schema
  change, so no importer or `M7-05a` parity-table change.
  `M7-05a` and `M7-05b` followed and closed the plan; `M6-04` stays
  conditional (not scheduled). See `M7-04`'s Implementation notes.

- `M7-05a` (import fixtures and mappings) is implemented. `legacy.Import` now
  returns `(Summary, error)`: counts only (accounts by role, credentials plus a
  `CredentialTypes` map, packages, grains, grants, invites, apiTokens, orgs,
  publishedSites) and `Warnings` (unknown credential service names, unresolved
  apiToken permissions, missing package appId), never credential or token
  material. A target database with any row in a non-`schemaVersion` table is
  refused via `database.ErrDatabaseNotEmpty`
  (`internal/server/database/importtarget.go`); `cmd/sandstorm-import-tool`
  prints the counts and warning lines. The committed deterministic fixture
  under `internal/server/database/legacy/testdata/` (`snapshot/` plus `apps/`)
  is regenerated by `testdata/make-fixture.sh` through
  `internal/server/database/legacy/fixturegen`; it has 3 accounts (1 admin, 2
  users), 5 credentials (dev/email/Google/GitHub), 2 packages with distinct
  appIds and manifest versions 2/5, 3 grains, a shared grain with 2 grants
  (`[true,false,false]` and `[true,true,true]`), 1 unused invite, 1 published
  site and 1 webkey API token. Tests: `TestImportFixtureMatrix`, `TestImportTwiceRefused`,
  `TestImportReportsUnknownCredentialService`,
  `TestImportDoesNotStartContainers`, `TestImportFixtureIsDeterministic`, plus
  the extended missing-appId warning assertions; RED proven by five compiling
  mutations. Deviations (all in its Implementation notes): the fixture has 3
  accounts (owner plus two non-owner grantees) though the DoD bullet says "2
  accounts"; "grains openable" is asserted at the data layer (starting a
  container stays in `internal/server/main`'s fake-container tests); the
  design sketch's `Options` parameter was deferred to and landed in `M7-05b`;
  and `TestImportDoesNotStartContainers` uses a decoy launcher on `PATH`. No
  database schema change, so no new migration or parity-table row. Next free
  migration version is **20**; `M7-05b` followed and closed the plan (below).
  See `M7-05a`'s Implementation
  notes.

- `M7-05b` (import dry-run, verification, and release gate) is implemented and
  was the last step in plan order; the plan is now closed (`M6-04` remains
  conditional and unscheduled, `M6-07` is an out-of-scope scope marker).
  `legacy.Import(sqlitePath, snapshotDir, Options)` now takes `Options{DryRun}`
  and runs a verification pass before commit: `expectedCounts` re-reads the
  snapshot (through the same `decodeGrainDoc`/`decodeAPITokenDoc` decoders the
  importer uses) to derive the counts a faithful import must produce,
  `database.Tx.ImportCounts` reads back the rows actually inserted for
  `accounts` (by role), `credentials` (by type), `packages`, `grains`,
  `grants`, `invites`, `apiTokens`, `orgs` and `publishedSites`, and
  `verifyCounts` fails with `ErrVerificationMismatch` on any difference; a
  failed import rolls back and returns a zero `Summary`. `Import` warns about
  every skipped item (unsupported credential service, skipped legacy share,
  each skipped `apiTokens` entry), naming the service/grain but never a
  credential or token. `Summary.Format(dryRun)` prints the R1 summary (users
  by role, credentials by type, packages, grains+grants, invites, apiTokens,
  orgs, publishedSites, warning count and lines, plus `dry-run: no changes
  written`). A dry run runs the whole import and verification against an
  in-memory SQLite database and never opens, creates or writes the target file
  (`TestDryRunWritesNothing`); migrations still run first (`InitDB`), covered by
  `TestImportMigratesToLatest`. New CLI `tempest import [--snapshot-dir DIR]
  [--sqlite-path PATH] [--dry-run]` (`cmd/tempest/import.go`, wired into
  `usageText`/`cliDeps`); exit 0 on success, 1 with a one-line reason
  (`tempest: import: ...`) on refusal/failure, 2 on usage errors. The old
  `sandstorm-import-tool import` keeps working with the same flags and
  formatting. R4: `doc/migrate-from-sandstorm.md` now carries one table
  matching the `M7-05a` parity table row for row (same labels and order), with
  a consequence sentence for every row not fully imported, and
  `TestMigrateDocMatchesParityTable` enforces the match and the sentence
  requirement. Tests: `TestDryRunWritesNothing`, `TestSummaryCounts`,
  `TestVerificationMismatchFailsImport`, `TestSummaryRedactsSecrets`,
  `TestVerificationComparesEveryCount`, `TestMigrateDocMatchesParityTable`
  (legacy) and `TestImportExitCodes` (`cmd/tempest`). RED proven by seven
  compiling mutations (dry-run branch, verification call, warning content,
  CLI dry-run option, CLI failure exit code, doc consequence sentence,
  expected-grain count). `./scripts/run-tests.sh -count=1`,
  `./scripts/run-tests.sh ./internal/server/database/legacy/`, `make build`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass (shellcheck skipped: not installed here). Deviations: a dry run
  ignores the target database entirely (in-memory, sanctioned by the step's
  Pitfalls) so it reports what an import would do even when the target exists
  and is non-empty (a real import still refuses it); dead/non-applicable
  `apiTokens` entries (revoked, expired, saved capabilities, share links) now
  warn too, so a snapshot with many share links prints many warning lines
  (there is no warning cap); the expectation pass mirrors importer resolution
  rules rather than counting raw documents, because skipped items are
  excluded; `Options.DryRun` is the only option added (no `Verify` flag —
  verification always runs). No database schema change, so no importer mapping
  change and no new migration (next free version is still **20**).
  **Release sign-off (this step's DoD):** signed off on 2026-12-16 — the
  import gate is met (fixture dry-run prints the expected summary without
  writing, real import migrates/imports/verifies and exits 0, parity doc
  matches row for row); tagging v1.0.0 is the remaining release action. See
  `M7-05b`'s Implementation notes.
- `M8-01` (app-ID replacements) is implemented. New host-buildable
  `internal/common/appids` carries Sandstorm's `appIdReplacementList` verbatim
  from `src/sandstorm/appid-replacements.capnp` (`dev` HEAD `9e77f23f9`):
  `Resolve` follows `original -> replacement` chains to a fixed point (cycles
  return the input) and `Aliases` returns the input plus every table ID with the
  same canonical ID (stable order). `database.PackagesByAppIDs` does a
  placeholder `IN` query; `UpdatableGrains` keys its newest-visible map by
  canonical ID; `newestVisiblePackage` queries all aliases and still applies
  `packageAccessibleTo`/readiness/`minUpgradableAppVersion`; `UpdateApp` picks
  the replacement package through that helper and switches `grains.packageId`
  without rewriting stored `appId` values; `appinfo.Group` groups alias packages
  under the canonical replacement ID with the newest metadata/icon while
  keeping every package version visible. No schema change, so `import.go` did
  not change: the `M7-05a` parity table gains a `done` row (matching
  `doc/migrate-from-sandstorm.md`) and `TestImportOldAppIdBecomesUpdatable`
  proves an imported old-app-ID grain becomes updatable after the replacement
  package is installed. `doc/develop/packaging.md` documents the table and how
  to add an entry. New tests: `TestResolveAppID`, `TestAliases`,
  `TestUpdatableGrainsUsesAppIdReplacement`,
  `TestUpdateAppSwitchesToReplacementPackage`,
  `TestUpdateAppRespectsReplacementVisibility`,
  `TestAppInfoGroupsReplacementAppIds`, `TestImportOldAppIdBecomesUpdatable`;
  RED proven by three compiling mutations. `make build`,
  `./scripts/run-tests.sh -count=1` and `scripts/doc-check.sh` pass. Next
  unimplemented step in plan order was **`M8-02`** (`M8-02` and `M8-03` were
  both unblocked; `M8-02` was lower-numbered and has since been implemented
  below). See `M8-01`'s Implementation notes.
- `M8-02` (grain settings: offered and saved capabilities) is implemented and
  was next in plan order once `M8-01` merged. `capnp/external.capnp` appends
  `UiView.Controller.listCapabilities @14` and `revokeCapability @15`
  (**Controller ordinals @0-@15 taken; next free @16**) plus
  `OfferedCapability`, `OfferedCapabilityTag` and `SavedCapabilityInfo`
  structs. The host-tested decoder lives in
  `internal/common/powerbox/capabilities.go` (`OfferedFromDescriptors`), the
  server bodies in `internal/server/main/viewcontroller.go` with helpers in
  `internal/server/main/capabilities.go`, and the DB prefix delete in
  `database.DeleteGrainRefByHashPrefix`. Offered capabilities decode cached
  `ViewInfo.matchRequests` (quality/tags, ApiSession details, `unreadable` for
  opaque or undecodable tag values; missing/corrupt cache -> empty). Saved
  capabilities list only the grain's `ownerType='grain'` rows with a token
  **hash prefix**, folded/capped label, kind (`grainObject`/`grainView`/
  `unknown`), created time and provider grain id; keyring rows are excluded and
  no token/object id reaches the browser. Revoke resolves one prefix scoped to
  the grain (ambiguous -> `ok=false`, no match -> idempotent `ok=true`), deletes
  the row and writes `capability.revoke` (target grain id, detail prefix +
  folded label, never a token) in one transaction, then calls
  `MainView.drop` outside it only when `CountRefsToObject` is zero (keyring
  views count) via a shared `notifyMainViewDropped` helper; a trashed grain is
  refused with `ErrGrainTrashed`. The shell adds `#/grain-settings/<id>`
  (`FocusGrainSettings`), a **Settings** item in the open-grain menu, offered
  and saved tables, an in-shell focus-trapped confirmation modal, inline
  errors and refresh, with 32 new catalog keys and CSS. Deviations (in its
  Implementation notes): offered list reads `matchRequests` only (Sandstorm's
  `offeredCapabilityFields` does; `matchOffers` is the opposite direction),
  non-ApiSession tag payloads are marked `unreadable`, `providerRole` stays
  empty (sturdyRefs has no role assignment), route is `#/grain-settings/<id>`
  rather than `#/grain/<id>/settings`, revoke confirmation is an in-shell modal
  (not `confirm()`), and the manual browser DoD was not run (verified by
  reading; wasm type-checked by `make build`). Docs: `doc/powerbox.md`,
  `doc/develop/api-compat.md`, `doc/migrate-from-sandstorm.md`. Tests:
  `TestListCapabilitiesOfferedDecodesDescriptors`,
  `TestListCapabilitiesSavedOmitsToken`, `TestRevokeCapabilityRequiresOwnerOrAdmin`,
  `TestRevokeCapabilityPrefixAmbiguousRejected`,
  `TestRevokeCapabilityDropsWhenLastRefGone`, `TestRevokeCapabilityWritesAudit`,
  `TestRevokeCapabilityScopedToGrain`,
  `TestOfferedFromDescriptorsDecodesTags`; RED proven by seven compiling
  mutations. No schema change, so no importer mapping; the `M7-05a` parity row
  notes the capability UI is runtime state. `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh` and
  `scripts/ci-lint.sh` pass. Next unimplemented step in plan order was
  **`M8-03`** (its dependencies were merged; it has since been implemented
  below). See `M8-02`'s Implementation notes.
- `M8-03` (restore open grain tabs after reload) is implemented and was the
  last unimplemented step in the M0-M8 plan (`M9-01` has since been
  implemented below). New host-tested
  `internal/common/tabstate` (`Tab`/`State` JSON with `Version = 1`,
  `ValidGrainID`, `Sanitize`, `Encode`, `Decode`, `Filter`, `ChooseFocus`,
  `ShouldSave`, `StorageKey = "tempest-open-grains"`) holds the bounded
  100-entry / 2048-char-path validation, dedupe, visibility filter and >1
  rule. `internal/browser/main/tabstate.go` adds try/catch-style
  (`recover`-wrapped) `localStorage` helpers, `persistOpenTabs` (called on
  every open/focus/path change), a `pagehide` listener skipping
  `event.persisted`, and `openGrainTab`. `ResyncGrains` now sends
  `GrainsSynced{}` after a successful grain sync; its one-time handler
  restores the saved tabs that are still in `Model.Grains`, adopts the saved
  focus only when the route is the default grain list (an explicit hash deep
  link or another page keeps its focus), never starts containers for
  invisible ids, and re-persists the filtered list. `persistOpenTabs` is
  disabled until `TabStateReady` so a deep link loading before the keyring
  cannot erase the stored list. Six non-UI literals were added to
  `string-allowlist.txt` and `doc/develop/debugging.md` gained a
  "Browser-local shell state" section (R6). Deviations (all in its
  Implementation notes): focus adoption restricted to the default route (not
  just a grain deep link), the >1 rule counts valid visible tabs, tab order
  follows `GrainDomOrder`, and the manual browser DoD was not run (no
  browser/installed launcher; wasm type-checked by `make build` and verified
  by reading). Tests: `TestTabStateRoundTrip`, `TestTabStateRejectsInvalid`,
  `TestTabStateDedupes`, `TestTabStateOversized`,
  `TestTabStateFiltersVisible`, `TestTabStatePreservesFocus`,
  `TestTabStateSaveRule`; RED proven by ten compiling mutations. No
  database/capnp change, so the legacy importer and `M7-05a` parity table are
  untouched. `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass. Every non-conditional step in M0-M8 is now implemented (`M6-04`
  remains conditional/unscheduled; `M6-07` is a scope marker); `M9-01` has
  since been implemented below and `M9-02` has also been implemented below. See `M8-03`'s
  Implementation notes.
- `M9-01` (server self-metrics and `tempest stats`) is implemented and was the
  first M9 step. New host-buildable `internal/server/resourcemon` (exported
  `ProcRoot`/`CgroupRoot` seams) reads `/proc/self/status` and
  `smaps_rollup`, the Go runtime's memory/GC/goroutine state, and the
  service's own cgroup v2 `memory.current`/`memory.max`/`memory.stat`/
  `memory.events`; missing inputs degrade to `available=false` or omitted
  metrics rather than errors. `logging.Ring.Bytes`/`LineCount` account for
  retained debug-log memory. `server.Snapshot()` counts running containers,
  cached grain sessions and rings (with a `collectServiceCgroup` package-var
  seam for tests) and the control socket serves it as one-line JSON via the
  new `stats` command. `cmd/tempest stats [--format table|json|prometheus]
  [--control-socket PATH]` prints a human table, compact JSON or Prometheus
  text (`resourcemon.Prometheus`, no grain ids; process/cgroup metrics omitted
  when unavailable; `memory_max_bytes 0` means unlimited). `doc/troubleshoot.md`
  documents the command and notes that Prometheus output is textfile-collector
  friendly, with no `/metrics` HTTP listener added. No database schema change,
  so the legacy importer and `M7-05a` parity table are untouched.
  **`M9-02` has since been implemented (below).** See `M9-01`'s Implementation notes.
- `M9-02` (grain memory details in cgroup usage and the shell panel) is
  implemented. `cgroup.Usage` gains `MemoryPeak`, the six `memory.stat`
  breakdown fields (`anon`, `file`, `kernel`, `slab`, `sock`, `shmem`), the
  four running `memory.events` counters (`high`, `max`, `oom`, `oom_kill`),
  the internal `MemoryEventsOOMGroupKill`, and `SampledAt`; missing optional
  files (`memory.peak`, `memory.stat`, `memory.events`) degrade to zero
  without making `Available` false, malformed lines are skipped by the shared
  `parseKeyedUint64`, and required-file behaviour is unchanged.
  `capnp/external.capnp` appends `memoryPeak @12` through
  `sampledAtMillis @23` to `GrainUsage` (next free field **@24**;
  `UiView.Controller` method ordinals unchanged, next free **@16**), and
  `GetUsage` sets them (timestamp 0 when unavailable). The shell copies the
  fields and shows a peak row (when non-zero), a breakdown row (when any field
  is non-zero), and a limit-hit note (when `memory.events max` or `oom_kill` is
  non-zero); new catalog keys `grain.memory_peak`, `grain.memory_breakdown`,
  `grain.memory_limit_hit`, plus two combined CSS class literals in
  `string-allowlist.txt`. `doc/resource-monitoring-options.md` "What the shell
  reads today" updated. No schema change, so no importer mapping/deviations.
  Tests: `TestReadUsageMemoryDetails`, `TestReadUsageOptionalFilesMissing`,
  `TestReadUsageStatsParserSkipsMalformed` (cgroup) and the extended
  `TestGetUsage`/`TestNoCgroupV2Degrades`; RED proven by six compiling
  mutations. `make build`, `./scripts/run-tests.sh -count=1` (after the
  since-fixed `TestConnectProxiesBytes` flake passed standalone),
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass; the manual browser check was not run (panel verified by reading).
  **`M9-03` was next in plan order and has since been implemented (below).**
  See `M9-02`'s Implementation notes.
- `M9-03` (periodic grain resource sampler with bounded history) is
  implemented. `internal/server/main/grainresources.go` holds `GrainSample`
  and `resourceSampler` (120 samples per grain, 4096 tracked grains with
  least-recently-updated eviction, `now`/`readUsage` seams); `server.go` runs
  a 15 s `grainResourceLoop` started in `newServer` with a synchronous initial
  sample, stops/waits in `Release`, exposes `sampleResourcesOnce` for tests,
  and forgets a grain's history in `dropGrainData` **after waiting for the
  killed container**. `container.Command.OnCgroupExit` (wired through
  `ContainerSet.onCgroupExit` to `s.resources.recordFinal`) receives the final
  `cgroup.ReadUsage` captured in `reportCgroupExit` before `cgroup.Remove`,
  with the existing `ReadOOMEvents` fallback preserved. No database schema
  change, so the importer and `M7-05a` parity table are untouched. Tests:
  the sampler unit/concurrency/cap tests, `TestServerSampleResourcesOnce`,
  `TestDropGrainDataForgetsResourceHistory` and
  `TestReportCgroupExitRecordsFinalUsage`; RED proven by eight compiling
  mutations. `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass; the manual dev-server/sandbox check was not run (fake-cgroup tests
  cover the path). **`M9-04` has since been implemented (below); `M9-05` has
  also been implemented (below); `M9-06` has since been implemented too
  (below), closing M9 and the plan** (`Depends on: M9-01, M9-04`, both
  merged; no unconditional steps remain). See `M9-03`'s
  Implementation notes.
- `M9-04` (admin resources overview page) is implemented and was next in plan
  order once `M9-03` merged. `database.AdminGrainRow`/`ListGrainsWithLimits`
  gained `PackageID` and joined `AppID` (no schema change; importer and
  `M7-05a` parity table untouched). `internal/server/main/admin_resources.go`
  serves the admin-only read-only `GET /admin/resources` (linked from
  `/admin`): the M9-01 server snapshot, grain rows from the M9-03 sampler
  history (current/peak/limit/anon-file/limit events/sample count/last
  sample, sorted by current descending), totals labelled as charged cgroup
  memory, and a by-app table; a running grain with no sample yet shows
  pending zeros/`not yet sampled` without reading cgroup files in the
  request path. `adminResourcesTmpl` uses new `admin.resources.*` catalog
  keys (normalized via `go generate ./internal/browser/intl/...`),
  `doc/troubleshoot.md` gained the "Grain and server memory" subsection.
  Tests: `TestListGrainsWithLimitsIncludesPackageIdentity`,
  `TestAdminResourcesPageShowsServerAndGrains`,
  `TestAdminResourcesPageNoCgroupDegrades`, `TestAdminResourcesPageEmpty`,
  `TestAdminResourcesPageRequiresAdmin`; RED proven by six compiling
  mutations. `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass (the baseline's only failure was the since-fixed
  `TestConnectProxiesBytes` flake, green on the final run); the manual
  browser DoD was not run and the page is test-covered. **`M9-05` has since
  been implemented (below); `M9-06` has since been implemented too (below),
  closing the plan.** See `M9-04`'s Implementation notes.
- `M9-05` (per-process memory breakdown inside a grain) is implemented and
  was next in plan order once `M9-04` merged. New host-tested
  `internal/server/resourcemon/processes.go` holds `ProcessUsage`,
  `ProcessBreakdown` and `ReadGrainProcesses(grainID)`: it resolves
  `cgroup.Dir(grainID)`, returns `Available=false` with a nil error for a
  missing cgroup, reads pids only from `cgroup.procs` (strict positive
  decimal pids, no `../`, sign, zero, leading zero or over-long lines, at
  most 200 rows), and for each pid reads only `comm`, `cmdline` and
  `smaps_rollup` from `resourcemon.ProcRoot` (never `/environ` or map paths).
  Control characters fold to spaces, the command is truncated to 160 runes
  (UTF-8 safe), missing `comm`/`cmdline` fall back to `?`/the name, a vanished
  process or unreadable rollup skips the row, and rows sort by PSS descending
  then PID ascending with summed PSS/RSS totals. `internal/server/main/admin_grain_resources.go`
  serves the admin-only read-only `GET /admin/grains/{id}/resources`:
  `requireAdmin`, `tx.GrainInfo`/`tx.GrainAppInfo`/`tx.AccountByID` in a
  transaction rolled back before reading the sampler or `/proc` (404 for an
  unknown grain, 400 for an empty id), the grain's latest sample and history
  peak from `s.resources.history`, and the live process table via
  `adminGrainResourcesTmpl` (15 new `admin.grain_resources.*` catalog keys,
  normalized by `go generate`); command lines are `html/template`-escaped.
  Each `/admin/resources` grain row now links to the breakdown page.
  `database.Tx.GrainInfo` now maps `sql.ErrNoRows` to `ErrNoSuchGrain`
  (matching `GrainAppInfo`, which the handler's 404 path needs).
  `doc/troubleshoot.md` documents the page and that command lines are shown
  to admins only. No database schema change, so the importer and `M7-05a`
  parity table are untouched. Tests: `TestReadGrainProcessesAggregatesAndSorts`,
  `TestReadGrainProcessesSkipsVanishedAndMalformedPids`,
  `TestReadGrainProcessesMissingCgroupIsUnavailable`,
  `TestReadGrainProcessesRejectsNonNumericPids`,
  `TestReadGrainProcessesNeverReadsEnvOrFollowsEscape`,
  `TestAdminGrainResourcesPage`, `TestAdminGrainResourcesPageRequiresAdmin`,
  `TestAdminGrainResourcesPageNoCgroup`; RED proven by five compiling
  mutations (sort direction, pid-0 acceptance, control-char folding, 404
  mapping, resources-page link); the digit loop is redundant with
  `ParseUint`, so the pid-0 guard carries that test. Deviations: both R3's
  `NeverReadsEnvOrFollowsEscape` and the Tests list's `RejectsNonNumericPids`
  were added; when the cgroup is absent the page shows `cgroup unavailable`
  plus the existing `grain.unlimited`/`no_sample` wording rather than server
  default limits; 160-rune command truncation and the 200-row cap are the
  concrete bounds chosen. `make build`, `./scripts/run-tests.sh -count=1`,
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass (shellcheck not installed); the manual real-sandbox check was not run
  (no installed launcher) and is covered by the temp-proc/temp-cgroup tests.
  **`M9-06` has since been implemented (below); it was the last step in the
  plan.** See `M9-05`'s Implementation notes.
- `M9-06` (server-side per-interface cost attribution) is implemented and was
  the last step of M9 and of the plan (`M6-04` remains conditional and
  unscheduled; `M6-07` is an out-of-scope scope marker). New host-tested
  `internal/server/main/interfacemetrics.go`: `interfaceCategory` (`shell`,
  `capnp-api`, `app-proxy`, `other`), bounded `interfaceMetrics` (a
  lazily-initialized value field `s.interfaceMetrics`; 1024-entry per-grain map
  with an overflow bucket; validated 22-char base64url grain ids),
  `classifyInterface(rootHost, host, path)`, and the outermost
  `observeInterfaces` middleware wired as
  `s.observeInterfaces(s.checkExternalHost(...))`. It counts requests, active
  requests, request-body bytes (counting `ReadCloser`) and response bytes
  (wrapper preserving `Hijacker`/`Flusher`/`Unwrap`) and runs handlers under
  `pprof` `component`/`grainID` labels (no pprof endpoint added).
  `capnplimit.websocketCodec` gained atomic `CodecStats`/`Stats()`; the
  `/_capnp-api` handler tracks `capnpOpen` and adds a connection's cumulative
  messages/bytes to the global totals on close. `resourcemon.Snapshot` gained
  `Interfaces InterfaceStats` (categories in fixed order, grains sorted by id,
  `grainProxyOverflow`, capnp totals); Prometheus emits the
  `tempest_interface_*` series (escaped labels), and `tempest stats` prints the
  section in table/JSON/Prometheus. `/admin/resources` gains the "Interface
  serving cost (server process)" section (category table, capnp bullets, top 20
  per-grain rows, overflow line, boundary note) with 14 new `en.json` keys.
  `doc/troubleshoot.md` documents the section and metrics and corrects the
  earlier "no grain identifiers" wording. No database schema change, so the
  legacy importer and `M7-05a` parity table are untouched. Tests:
  `TestClassifyInterface`, `TestObserveInterfacesCountsRequestsBytesAndActive`,
  `TestObserveInterfacesResponseWriterPreservesCapabilities`,
  `TestObserveInterfacesGrainMapBounded`,
  `TestInterfaceMetricsSnapshotAndPrometheus`, `TestInterfacePprofLabels`,
  `TestAdminResourcesShowsInterfaceCosts`, `TestWebsocketCodecStats`, plus the
  CLI stats assertions; RED proven by nine compiling mutations. `make build`,
  `./scripts/run-tests.sh -count=1` (after the since-fixed
  `TestConnectProxiesBytes` flake passed standalone),
  `scripts/doc-check.sh`, `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  pass; the manual browser/installed-launcher DoD was not run. Deviations
  (all small, in its Implementation notes): prefixed constant names, value
  field instead of `newServer` init, no Prometheus series for the overflow
  bucket, Decode counted after successful decode, admin page shows the top 20
  grains, and `doc/troubleshoot.md` chosen over `doc/develop/debugging.md`.
  See `M9-06`'s Implementation notes.

## M9 resource monitoring

These steps implement the options selected from
`doc/resource-monitoring-options.md`: S2 (server self-metrics), A1-A4
(per-grain usage details, sampler/history, admin overview, per-process PSS),
and C6 (server-side per-interface cost attribution). S1/S3/S4, A5, and
C1-C5 were not selected; do not implement them as part of M9.

| Step | File | Status | Depends on |
|---|---|---|---|
| `M9-01` | `M9-01-server-metrics-and-stats-cli.md` | implemented | M5-02, M5-04 |
| `M9-02` | `M9-02-grain-usage-details.md` | implemented | M6-05a, M7-03a |
| `M9-03` | `M9-03-grain-resource-sampler.md` | implemented | M9-02 |
| `M9-04` | `M9-04-admin-resources-overview.md` | implemented | M9-01, M9-03 |
| `M9-05` | `M9-05-grain-process-breakdown.md` | implemented | M9-04 |
| `M9-06` | `M9-06-interface-cost-attribution.md` | implemented | M9-01, M9-04 |

## M10 best-practices review

These 13 steps come from a static best-practices review of commit `a39ffae`
(2026-12-16); the full findings are in
`~/Documents/projects/tempest-best-practices-review.md`. Each finding has one
step. Steps are deliberately small and mostly independent; none changes the
database schema or capnp schema, so none touches the legacy importer or the
`M7-05a` parity table. Line numbers in the step files are as of `a39ffae`.

| Step | File | Finding | Priority | Depends on |
|---|---|---|---|---|
| `M10-01` | `M10-01-init-unseal-missing-return.md` | Missing `return` in `/_sandstorm-init` error path (High) | P1 | — |
| `M10-02` | `M10-02-make-clean-stale-paths.md` | `make clean` stale `go/...` paths | P2 | — |
| `M10-03` | `M10-03-sqlite-wal-pool-context.md` | SQLite WAL, pool bounds, `BeginTx` | P2 | — |
| `M10-04` | `M10-04-foreign-key-comments-and-enforcement.md` | Stale FK comments vs enforced DSN | P2 | — |
| `M10-05` | `M10-05-ci-security-hardening.md` | Gate privileged runner, pin actions, Dependabot | P2 | — |
| `M10-06` | `M10-06-static-analysis-toolchain.md` | staticcheck/gosec/govulncheck/actionlint in CI | P2 | M10-05 |
| `M10-07` | `M10-07-central-security-headers.md` | Central spoofing/framing/HSTS headers | P2 | — |
| `M10-08` | `M10-08-split-large-files-and-templates.md` | Split large files; embed server templates | P3 | — |
| `M10-09` | `M10-09-wasm-tests-and-coverage.md` | Wasm shell tests + coverage baseline | P3 | — |
| `M10-10` | `M10-10-nonewprivs-unit-hardening-doc.md` | `NoNewPrivileges` unit vs launcher caps contradiction | P2 | — |
| `M10-11` | `M10-11-makefile-phony-and-script-strictness.md` | Complete `.PHONY`; strict `run-tests.sh` | P3 | M10-02 |
| `M10-12` | `M10-12-dependencies-and-repo-hygiene.md` | Drop `tj/assert`; SECURITY.md/CODEOWNERS; release notes | P3 | — |
| `M10-13` | `M10-13-ignored-error-audit-and-errcheck.md` | Audit ignored errors; enable `errcheck` | P3 | M10-06 |

Implementation notes for all M10 steps:

- `M10-01` is implemented (the only behavioral security fix, and the first step
  done). `M10-02` is implemented too: `make clean` now removes
  `internal/server/embed/webui.wasm`, `internal/config/config.go` and
  `c/config.h`, sweeps `*.capnp.go`/`*.cgr` from a repository-rooted `find .`
  (pruning `.git`, `_build`, `node_modules`) and prunes empty directories with
  `find . -depth` — not `-prune ... -delete`, which GNU find rejects — and the
  Makefile's `check`/`nuke`/`.PHONY` lines moved down by 5 (`M10-11`'s refs
  updated). Verified: `make build`, `make clean` (files gone, untouched tracked
  tree), `make build` again and `scripts/doc-check.sh` all pass. The remaining
  M10 steps have no Implementation notes yet;
  when one is implemented, set its `Status:` line to `implemented`, add an
  Implementation notes section in the step file, and flip its Progress row.
  `M10-05` runs before `M10-06` (both edit `.github/workflows/ci.yml` and
  `scripts/ci-lint.sh`); `M10-11` runs after `M10-02` (both edit `Makefile`);
  `M10-06` must land before `M10-13` enables `errcheck`. `M10-04` and `M10-03`
  both discuss `database.go`; they are independent but coordinate the merge.
  `M10-03` is implemented: `sqliteDSN` enables WAL/`synchronous=NORMAL` for
  file paths, `OpenSQL` bounds the pool (8 open / 4 idle; 1 connection and no
  WAL for in-memory paths), `DB.BeginTx(ctx)` exists and `Begin()` wraps
  `BeginTx(context.Background())`, and ~100 `Begin()` sites with a context in
  scope now use `BeginTx(ctx)`. `database.go` moved: see `M10-03`'s
  Implementation notes for the post-step line map, and `M10-04`'s context now
  cites `database.go:57-82`. `M10-04` is implemented: the four stale
  FK comments (`queries.go` x3, `admin.go` x1) and the `purge_test.go`
  comment now describe enforced FKs and why explicit checks/ordering remain
  (friendly error types; `keyringEntries.sha256`, `grants.grainId` and
  `publishedSites.grainId` have no `ON DELETE` clause), and
  `TestForeignKeyCascadeAndNoCascade` locks enforcement, cascade and
  no-cascade behaviour; no production logic or schema changed. `M10-05` is
  implemented: the `privileged` job is gated off pull requests
  (`if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'`),
  all 12 `uses:` lines are pinned to full commit SHAs with version comments,
  `.github/dependabot.yml` tracks `gomod` and `github-actions`,
  `scripts/check-workflows.sh` enforces all three rules from
  `scripts/ci-lint.sh`, and `doc/develop/ci.md` documents the policy and the
  required-checks advice; see its Implementation notes (the R4 `uses:` regex
  was widened to catch the `- uses:` list form). `M10-06` is implemented:
  `scripts/ci-install-tools.sh` pins/install `golangci-lint` 2.16.0,
  `actionlint` 1.7.12 and `govulncheck` 1.11.0 in both modes,
  `.golangci.yml` (v2) enables staticcheck/gosec/misspell/revive/errorlint/
  unconvert/unused/ineffassign (with documented gosec rule exclusions and
  `errcheck` left for `M10-13`), `scripts/ci-lint.sh` runs them plus
  govulncheck over the host/wasm split, and dependency bumps cleared all
  govulncheck findings. See its Implementation notes. The lowest-numbered
  unblocked step was `M10-09` (`M10-10` and `M10-12` were also unblocked);
  `M10-09` has since been implemented (below).
- `M10-07` is implemented: `internal/server/main/headers.go`'s
  `securityHeaders` wraps the
  whole handler (outside `observeInterfaces` and `checkExternalHost`) and sets
  `X-Content-Type-Options: nosniff`, `Referrer-Policy:
  strict-origin-when-cross-origin`, HSTS `max-age=31536000; includeSubDomains`
  on HTTPS only (no `preload`), and `X-Frame-Options: DENY` on the root host
  only (public sites and grain/token hosts keep none). `uiContentSecurityPolicy`
  appends `frame-ancestors 'self'` plus both root origins (requested scheme
  first, because `ServeApp`'s `req.URL.Scheme` is empty on ordinary requests;
  recorded as a deviation in its Implementation notes). `doc/hardening.md`
  documents the headers. No schema change, so no importer mapping.
- `M10-08` is implemented: `internal/server/database/queries.go` is split
  verbatim into ten `queries_*.go` domain files; `internal/browser/main/message.go`
  and `view.go` are reduced to core wiring plus `messages_*.go`/`view_*.go`
  feature files; the 16 server HTML templates moved to
  `internal/server/main/templates/*.html` embedded via `templates.go`, and
  `intlgen` gained a dedicated pass scanning that directory (all 16 keys still
  found, `en.json` unchanged). The accepted-risk FIXME followed its handler to
  `messages_packages.go` (allowlist and `doc/hardening.md` updated). Splitting
  the `internal/server/main` package into subpackages remains future work and
  was deliberately out of scope; see its Implementation notes.
- `M10-09` is implemented: `scripts/run-wasm-tests.sh` runs the shell tests
  (`internal/browser/main`, `cmd/webui`) under Node via the Go wasm exec
  wrapper with a minimal environment (the wasm loader's 12 KiB argv+env limit);
  `TestValidTabID`, pure shell helper tests and a `cmd/webui` smoke test run
  there, and both shell/server `validTabID` now reject CR/LF.
  `scripts/coverage.sh` gates host statement coverage against the measured 65.4%
  baseline (`scripts/coverage-baseline.txt`, `COVERAGE_SLACK` override,
  `--check-file`, `--update-baseline`); CI runs the coverage gate, wasm tests
  and uploads the `coverage` artifact; `make check` runs the wasm tests;
  `doc/develop/testing.md`, `CONTRIBUTING.md` and `doc/develop/ci.md` document
  them. No schema change. See its Implementation notes.
  `M10-11`, `M10-10` and `M10-12` have since been implemented (below), and
  `M10-13` too (below; `M19-01` is now implemented too, leaving no planned
  steps, while `M6-04` stays conditional and unscheduled). `M10-10` is implemented: the
  generated systemd unit no
  longer sets `NoNewPrivileges=yes` (the kernel ignores the sandbox launcher's
  file capabilities on exec under it, breaking namespace/mount/cgroup setup and
  disk-quota project assignment); the unit template comment records why, and
  `service.go`'s doc comment explains the trade-off (chosen with the user:
  remove the directive, keep the file-capability design). `service_test.go`'s
  `TestUnitFileContainsUserAndExecStart` now asserts `NoNewPrivileges` is
  absent from the parsed `[Service]` map and the new
  `TestSystemdUnitDoesNotDisableCapabilities` asserts no
  `NoNewPrivileges=` line and all other hardening directives present; RED
  proven by re-adding the line. `doc/hardening.md` (accepted-risk note and
  operational checklist), `doc/develop/sandbox.md`, `doc/troubleshoot.md` and
  `doc/upgrade.md` (reinstall with `sudo make install ARGS=--force` when the
  unit template changes) now agree; the launcher's in-sandbox
  `PR_SET_NO_NEW_PRIVS` is untouched. No schema change. See its Implementation
  notes.
- `M10-11` is implemented: `Makefile`'s `.PHONY` now includes `dev`,
  `test-app`, `export-import` and `update-deps` (existing entries kept,
  including the harmless `configure`/`run`), and `scripts/run-tests.sh` opens
  with `set -euo pipefail` while keeping `cd ... || exit 1`, the exact package
  list and `go test "$@"` as the last command. No CI check for `.PHONY` was
  added (R2 optional; verified with `make -n`). No schema change. See its
  Implementation notes.
- `M10-12` is implemented: the two test files that imported `github.com/tj/assert`
  (`pkg/exp/websession/handler_test.go`, `pkg/exp/util/bytestream/bytestream_test.go`)
  now import `github.com/stretchr/testify/assert`; every call used
  (`Equal`, `Contains`, `Len`, `Nil`, `NoError`, `NotNil`, `True`) is
  API-compatible, so only the import line changed. `go mod tidy` dropped the
  direct `github.com/tj/assert` requirement from `go.mod`; `go.sum` still
  carries its entries because `capnproto.org/go/capnp/v3`'s test package
  imports it (`go mod why -m`), so nothing was hacked in `go.mod`. Added
  `SECURITY.md` (GitHub private vulnerability reporting, scope, 90-day target,
  no bounty, links `doc/hardening.md`'s accepted risks; no invented email
  address), `.github/CODEOWNERS` (`* @Michael-S` first, then the specific
  sandbox/auth/session/database/workflow/make paths, because the last matching
  CODEOWNERS line wins; branch protection is still needed for enforcement),
  a "Releasing" and "Security" section in `CONTRIBUTING.md` (prerequisites,
  annotated `vX.Y.Z` tag on `main`, release notes from `git log`, no
  `CHANGELOG`, first tag is a maintainer action), and a `SECURITY.md` link in
  `README.md`. No schema change, so no importer mapping. `make build`,
  `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh` pass (shellcheck skipped:
  not installed on this host). See its Implementation notes.
- `M10-13` is implemented, the last planned step. `errcheck` is enabled in
  `.golangci.yml` (`check-blank: false`, so explicit `_ =` marks a deliberate
  ignore) with only two documented `exclude-functions` groups:
  `database.Tx.Rollback`/`*sql.Tx.Rollback` (commit is checked) and
  `fmt.Fprint`/`Fprintf`/`Fprintln`. Enabling it surfaced 918 findings (608
  non-test, 304 test), far above the step's estimate; the user chose the
  strict policy (fix everything else, no `Close`/`Remove`/`Write` exclusions).
  User-visible paths now handle and log errors: `renderHTML` and
  `authErrorPage` are `(s *server)` methods logging clone/execute failures,
  `health.go`/`restore.go` check JSON encodes, the init/signup cookie writes
  log failures, `update/apply.go`'s rollback/staging paths log `Stop`/`Rename`/
  `RemoveAll` failures, and remaining response-body writes log at Debug.
  Deliberate cleanup everywhere (including tests) is an explicit `_ =` or
  wrapped `defer func() { _ = ... }()`. New test
  `TestRenderHTMLLogsExecuteError` in `render_logging_test.go`; RED proven by
  reverting the `Execute` check. No schema change, so no importer mapping.
  `doc/develop/ci.md` documents the lint policy.
  `make build`, `./scripts/run-tests.sh -count=1`, `scripts/doc-check.sh`,
  `scripts/check-fixmes.sh` and `scripts/ci-lint.sh`
  (`GOVULNCHECK_OFFLINE=1`, shellcheck not installed) pass. See its
  Implementation notes.

Follow-up (M19): a fresh review of commit `a52f064` (2027-01-01) found one
remaining latent defect in dead `spk` code (the legacy `newApp.go` pkgdef
emitter carrying a `0644` directory mode and an unchecked close). It is
`M19-01` in "M19 Best-practices review follow-ups" below; all other M10
items are verified addressed or superseded, see the status notes in the
2026-12-16 review file.

## M11 Sandstorm app market compatibility

Added 2026-12-18 after checking the public Sandstorm App Market
(`https://apps.sandstorm.org`) against Tempest's Market. Its index
(`/apps/index.json`) is unsigned and uses legacy fields (`shortDescription`,
`packageId`, `imageId`), with packages at `/packages/<packageId>` and icons at
`/images/<imageId>` (PNG or SVG); Tempest's M6-01a format requires an Ed25519
inline signature, `packageUrl`/`iconUrl`, and serves icons as `image/png`.
Consuming this hosted catalogue as an explicit opt-in format replaces the
working assumption in "Decisions locked in" #8 only for *consuming* the hosted
market: running or hosting an app-market service remains out of scope.

| Step | File | Status | Depends on |
|---|---|---|---|
| `M11-01` | `M11-01-sandstorm-app-market-compatibility.md` | implemented | M6-01a, M6-01b |
| `M11-02a` | `M11-02a-market-version-metadata-and-up-to-date-ui.md` | implemented | M11-01, M6-01a, M6-01b |
| `M11-02b` | `M11-02b-market-install-duplicate-guard-and-reinstall.md` | implemented | M11-02a, M6-01b |
| `M11-02c` | `M11-02c-signed-index-optional-package-metadata.md` | implemented | M11-02a, M11-02b |

Selected follow-up design: use the legacy index's `packageId` and
`versionNumber` (equal to `manifest.appVersion`) to mark installed entries
up to date in the Market listing and hide/disable Update; enforce same-version
detection server-side with a pre-download check against the verified/cached
index plus an authoritative post-unpack exact-package-ID guard; keep an
explicit Reinstall override (`force:true` and the admin install-by-URL form);
and allow optional `packageId`/`appVersion` in signed indexes so they get the
same pre-download detection while indexes without them fall back to the
post-unpack guard. Excluded: comparing the human `version` string with
`manifest.appMarketingVersion` (fragile, unordered, empty on some entries) and
adding a separate market-specific install endpoint (reuse the existing
install-by-URL route with optional `appId`/`force` fields).

`M11-01` is implemented: `APP_INDEX_FORMAT=sandstorm-market` with
`APP_INDEX_URL=https://apps.sandstorm.org/apps/index.json` consumes the hosted
market's legacy unsigned index (blank `APP_INDEX_PUBLIC_KEY`), deriving
`/packages/<packageId>` and `/images/<imageId>` from the index origin. The
default `signed` format and its verification rules are unchanged. Icons carry
their real media type (PNG/SVG/JPEG/WebP) through `market.Service.Icon` and
the proxy, and the cache/mirror accepts `icons/<appId>.<ext>`. An admin can
still install individual packages with the existing Install-by-URL form using
`https://apps.sandstorm.org/packages/<packageId>`. Browser verification against
the hosted index found and fixed a pre-existing wasm-shell crash in the
activity poll (released capnp result views were read after release), after
which the Market page renders the legacy listing and installs from it. See the
step's Implementation notes.

`M11-02a` is implemented: `parseSandstormIndex` keeps the validated `packageId`
on `IndexApp.PackageID` and decodes `versionNumber` into `AppVersion *uint32`
(nil when absent, 0 preserved; negative/non-integer/overflow rejects the
document). `market.Listing` gained `PackageID`, `LatestAppVersion *uint32` and
`UpToDate`; `serveAppIndex` computes `UpToDate` with `marketEntryUpToDate`
against the caller's visible `installedApps` summary (package ID in the
visible set OR installed max `appVersion >= *AppVersion`) and the shell shows a
disabled "Up to date" status (`market.up_to_date`) instead of **Update** for
current entries. Signed indexes without the metadata keep the old listing and
`UpToDate: false`; `M11-02b` (implemented next in plan order) added the
server-side install guards and the explicit Reinstall override. The same
commit fixed a pre-existing `intlgen -check` failure caused by `view_apps.go`
passing a `versionKey` variable to `t()` (now literal catalog keys). See the
step's Implementation notes.

`M11-02b` is implemented: `Tx.GlobalPackages` (`ownerAccountId IS NULL`) is
the explicit global-install scope, and `installedAppsScoped(accountID, global)`
in `internal/server/main/market.go` is the shared installed summary (highest
appVersion, highest package ID, visible package-ID set) used by both the
listing and the install guard. `POST /account/apps/install-url` accepts
optional `appId`/`force` and returns `unchanged`; the pre-download guard skips
fetching only when the verified index names `appId` with the exact same
`packageUrl` and the shared `marketEntryUpToDate` rule marks the requested
scope current. The authoritative post-unpack guard in `install-app.go` checks
the unpacked package ID against ready rows in scope before any DB/filesystem
mutation, builds the capability from the stored row, and leaves the cleanup
defer to remove the fresh unpack directory. `force: true` (from the shell's
Reinstall button or the admin form) bypasses both guards;
`InstallPackageFile` (CLI) is unchanged. No schema change, so the importer and
`M7-05a` parity table are unchanged. `doc/develop/api-compat.md` documents the
wire fields. See the step's Implementation notes.

`M11-02c` is implemented: signed index entries may optionally carry
`packageId` and numeric `appVersion`; `parseIndex` decodes `appVersion` raw
and validates both (the shared `indexID` validator, renamed from `legacyID`,
and `parseOptionalAppVersion`, which rejects negative/fractional/non-integer/
string/overflowing values and preserves 0), covered by the existing inline
Ed25519 signature. Signed entries without the fields keep the old listing
(`UpToDate: false`) and post-unpack-only duplicate detection, and the
`M11-02b` listing/guard paths consume the metadata with no further code
change. No schema change, so the importer and `M7-05a` parity table are
unchanged. This was the last planned step in the M11 series. See the step's
Implementation notes.

## M12 JavaScript web client migration

Added 2026-12-19. Goal: replace the Go/TinyGo WebAssembly shell
(`internal/browser/main`, `cmd/webui`, the loader in
`internal/server/embed/index.html`, `internal/server/embed/wasm_exec.js` and
`webui.wasm`) with a plain JavaScript web client under
`internal/server/embed/shell/`, served and embedded by the existing Go server
with no external JavaScript dependencies. The server-side capnp API stays for
apps; the shell gets a small JSON/SSE bridge that reuses the server's existing
operation and authorization code.

Decisions locked in with the user (2026-12-19):

1. **Transport:** a server-side shell bridge: session-authenticated HTTP JSON
   under `/shell/api/` plus SSE for server pushes. Existing capnp API and
   schemas stay unchanged.
2. **Rollout:** develop the JS shell in parallel behind a runtime selector,
   port feature by feature, then delete the Go shell and TinyGo/WASM build in
   the final step.
3. **Rendering:** vanilla ES modules with explicit targeted DOM updates and a
   small in-repo helper; no virtual DOM, no framework.
4. **Tests:** Node's built-in `node:test` for pure logic and a small in-repo
   DOM stub for view tests, plus browser/Go e2e for real DOM and
   accessibility. No external JS packages: `package.json` exists only to set
   `"type": "module"`, there is no npm install, bundler or minifier.
5. **Layout:** plain ES modules under `internal/server/embed/shell/` embedded
   directly, no build step; tests under `internal/server/embed/jstest/` (not
   embedded). The plan ends by deleting `cmd/webui`, `internal/browser/main`,
   the TinyGo/wasm build and test tooling and unused Go dependencies.

### M12 bridge contract (every bridge step)

- **Namespace and placement.** Root-host routes under `/shell/api/...`.
  Handlers live in new `internal/server/main/shell_bridge*.go` files in
  package `servermain`; register them on `r.Host(s.cfg.HTTP.RootDomain)` in
  `server.go`'s `Handler()` near the existing JSON routes. Tests use the
  existing `newTestServer`/`serveHTTP` helpers.
- **Bootstrap:** `GET /shell/api/bootstrap` mirrors the `/_capnp-api`
  session setup exactly: a live session cookie wins; a rejected cookie is
  cleared; otherwise mint a guest with `mintAnonymousSession` (429 on the
  limiter, 500 on error). It returns
  `{"csrf":"...","hasUser":bool,"isAdmin":bool,"isAnonymous":bool,
  "locale":"...","demoBannerText":"...","demoResetInterval":"...",
  "offline":bool}` and sets any guest cookie on the response.
- **Other endpoints:** `requireShellSession` reads the live user session
  (`readUserSession`); a rejected cookie is cleared and the response is 401
  JSON. Guest (anonymous) sessions are valid; `hasUser` is false for them.
  Never mint a guest outside bootstrap.
- **CSRF:** every non-GET request must carry header `X-Tempest-CSRF` equal
  (constant-time) to the session's `csrfToken(sess)`; return 403 JSON on a
  mismatch. The cookie is `SameSite=Strict` as today.
- **JSON conventions:** `writeJSON`/`writeJSONError` (already
  `Cache-Control: no-store`), errors are `{"error":"message"}`, success is
  200 unless a step says otherwise. Status mapping: 400 validation, 401 no
  live session, 403 forbidden/role/CSRF, 404 unknown/not visible, 409 state
  conflict, 429 rate limited, 500 internal. Only user-facing sentinel errors
  are echoed; unexpected errors are logged and reported generically.
- **DTO conventions:** camelCase fields; ids are strings; `Data` values
  (token hashes, hash prefixes, descriptor bytes) are unpadded base64url
  strings; permission sets are JSON arrays of booleans; timestamps are
  RFC3339 strings where the equivalent existing JSON route uses strings and
  Unix seconds where the capnp field is Unix seconds - each step states its
  exact shape. Never expose a capability handle: operations name the grain
  or account id and re-run the same authorization predicates as capnp
  (`authorizeGrainWrite`, `requireGrainOwner`, `lookupPermissions`,
  `packageAccessibleTo`, role checks).
- **No SQL in bridge files.** Use `database.Tx` methods. When a capnp handler
  body is the only implementation of an operation, extract an unexported
  helper and call it from both the capnp method and the bridge handler; never
  duplicate authorization, state transitions or validation.
- **SSE `GET /shell/api/events`:** session authenticated, headers
  `Content-Type: text/event-stream`, `Cache-Control: no-cache`,
  `X-Accel-Buffering: no`; flush each event; offer events are
  `event: offer\ndata: <JSON>\n\n` with the offer DTO; send `: keepalive\n\n`
  every 25 s; subscribe through the existing `powerboxRegistries` as a
  `ServerEvents` sink bound to account and user session, and unsubscribe +
  release on disconnect. A reload's catch-up remains `GET
  /shell/api/powerbox/offers`.
- **No schema/capnp changes** in this milestone; no legacy-import parity
  mapping is needed (each step states "no schema change").

### M12 JS conventions

- **Layout:** `internal/server/embed/shell/`: `main.js` (boot and window
  listeners), `api.js` (fetch, CSRF header, JSON error handling), `state.js`
  (state + message dispatch + render scheduling), `router.js` (hash route
  parsing), `dom.js` (element/attribute/text/event helpers and stable node
  reuse), `i18n.js`, `a11y.js`, `tabs.js`, `powerbox.js`, `views/*.js`.
  `internal/server/embed/index.html` loads
  `<script type="module" src="shell/main.js"></script>` and `style.css`
  (M12-22 made this the only shell document; `index-js.html` is gone).
  Keep all existing CSS class names, element structure, ARIA attributes,
  strings/keys and route hashes (`#/apps`, `#/market`, `#/grains`, `#/trash`,
  `#/sharing`, `#/published`, `#/api-tokens`, `#/account/sessions`,
  `#/account/profile`, `#/activity`, `#/grain/<id>[/path]`,
  `#/share-grain/<id>`, `#/grain-settings/<id>`, `#/shared/<token>`).
- **DOM:** never assign `innerHTML` with dynamic, app or user content; build
  nodes with `createElement` and `textContent`. Use stable listeners or event
  delegation. Grain iframes must keep DOM node identity and stable order
  (dummy slots, hidden with the same classes) exactly like `GrainDomOrder`:
  never remove/recreate an open iframe except on explicit close.
- **Selector (removed by M12-22):** during the migration `HTTPConfig.Shell`
  read from env `WEBUI_SHELL` (`wasm` default, `js`), `GET /` and `GET
  /index.html` served `index.html` for wasm or `index-js.html` for js, and an
  invalid value logged a warning and fell back to wasm. The final step removed
  the selector, `WEBUI_SHELL`, `index-js.html` and the Go/WASM shell;
  `/` and `/index.html` now unconditionally serve the embedded `index.html`
  (the JS loader) with `Cache-Control: no-cache`.
- **Tests:** `scripts/run-js-tests.sh` (introduced alongside the deleted
  wasm test runner) requires `node` (exit 2 locally, exit 1 under `CI` when
  missing), runs `node --test internal/server/embed/jstest`, and is the
  client suite now that M12-22 removed the Go/WASM shell.
  `internal/server/embed/jstest/dom_stub.js`
  is a minimal in-repo DOM stub (createElement, textContent, attributes,
  classList, appendChild, addEventListener, querySelector/All,
  localStorage/sessionStorage, confirm) with no external packages.
  `internal/server/embed/package.json` contains only `{"type":"module"}`.
  `make check` runs the JS tests (and no longer needs TinyGo, M12-22).
- **i18n:** catalog stays in `internal/browser/intl/locales/en.json`; JS calls
  `t("key", ...args)` and loads the catalog from `GET /shell/api/locale/{locale}`
  (added in `M12-03`); `t` reproduces `intl.L10N.T` semantics: `{0}`/`{1}`
  positional args, `{name}` from a single object argument, `{count}` plus
  one/other plural selection for num/`{count}`.
- **Accessibility:** port `internal/common/a11y`'s focus trap to JS, keep the
  document Escape/Tab handler, modal `role="dialog"`/`aria-modal`/
  `aria-label`, `.close-button` `aria-label`, skip links/landmark structure
  and the no-autofocus rule for offer dialogs.

### M12 steps

| Step | File | Status | Depends on |
|---|---|---|---|
| `M12-01` | `M12-01-js-shell-scaffold-and-test-harness.md` | implemented | nothing |
| `M12-02` | `M12-02-shell-bridge-foundation.md` | implemented | nothing |
| `M12-03` | `M12-03-js-shell-core-and-auth-pages.md` | implemented | M12-01, M12-02 |
| `M12-04` | `M12-04-bridge-grains-and-lifecycle.md` | implemented | M12-02 |
| `M12-05` | `M12-05-js-grain-list-and-lifecycle.md` | implemented | M12-03, M12-04 |
| `M12-06` | `M12-06-js-open-grain-tabs-and-backup-restore.md` | implemented | M12-05 |
| `M12-07` | `M12-07-bridge-apps-and-package-install.md` | implemented | M12-02 |
| `M12-08` | `M12-08-js-apps-page.md` | implemented | M12-03, M12-07 |
| `M12-09` | `M12-09-bridge-grain-panels-and-capabilities.md` | implemented | M12-04 |
| `M12-10` | `M12-10-js-grain-panels-and-settings.md` | implemented | M12-06, M12-09 |
| `M12-11` | `M12-11-bridge-sharing-and-redeem.md` | implemented | M12-04 |
| `M12-12` | `M12-12-js-share-dialog-and-shared-links.md` | implemented | M12-03, M12-05, M12-11 |
| `M12-13` | `M12-13-js-share-link-redemption.md` | implemented | M12-05, M12-11 |
| `M12-14` | `M12-14-bridge-activity-and-notifications.md` | implemented | M12-02 |
| `M12-15` | `M12-15-js-activity-and-notifications.md` | implemented | M12-03, M12-05, M12-14 |
| `M12-16` | `M12-16-bridge-powerbox-events-and-requests.md` | implemented | M12-02, M12-04 |
| `M12-17` | `M12-17-js-powerbox-dialogs-and-postmessage.md` | implemented | M12-03, M12-06, M12-16 |
| `M12-18` | `M12-18-js-market-page.md` | implemented | M12-03, M12-07 |
| `M12-19a` | `M12-19a-js-account-sessions-and-profile.md` | implemented | M12-03 |
| `M12-19b` | `M12-19b-js-published-sites-and-api-tokens.md` | implemented | M12-03, M12-19a |
| `M12-20` | `M12-20-js-i18n-and-accessibility-gates.md` | implemented | M12-03, M12-05, M12-06, M12-08, M12-10, M12-12, M12-13, M12-15, M12-17, M12-18, M12-19a, M12-19b |
| `M12-21` | `M12-21-browser-parity-verification.md` | implemented | M12-20 (and all JS feature steps above) |
| `M12-22` | `M12-22-remove-go-wasm-shell-and-tinygo.md` | implemented | M12-21 |

All M12 steps are implemented. `M12-22` removed the `WEBUI_SHELL` selector,
`index-js.html`, `cmd/webui`, `internal/browser/main`, the TinyGo/wasm build
and test tooling and the unused Go shell dependencies; `/` and `/index.html`
now always serve the single JavaScript shell, and `make check` runs the JS
tests without TinyGo.

The existing HTTP routes the JS shell reuses unchanged (do not duplicate them
under `/shell/api/`): `/logout`, `/account/sessions*`, `/account/profile`,
`/account/avatar`, `/avatar/{accountId}/{size}`, `/account/published-sites*`,
`/account/api-tokens*`, `/account/apps/index*`, `/account/apps/install-url`,
`/grain/{id}/backup`, `/grain/restore`, `/app-icon/{appId}/{size}`,
`/login/dev`, `/login/email/{token}`, `/admin*`. These routes have their own
session checks; they are reached with the same session cookie and
`credentials: "same-origin"`.

## M13 security audit hardening

Added 2026-12-21 from a security audit of commit `1efc46f`. The audit
covered SQL injection, CSRF, XSS, DoS, path traversal, open redirect, SSRF
and related HTTP hardening. No SQL injection, path traversal or template XSS
was found; the steps below address the actionable findings. Each finding's
full Context, Requirements, Design, Tests and Pitfalls live in its step file;
there is no separate audit report file in the repo. None of these steps
changes the database or capnp schema, so none touches the legacy importer or
the `M7-05a` parity table. Line numbers in the step files are as of commit
`1efc46f`.

| Step | File | Finding | Priority | Depends on |
|---|---|---|---|---|
| `M13-01` | `M13-01-root-host-origin-csrf-gate.md` | Root-host mutating routes lack Origin/Referer CSRF protection (same-site subdomains) | P1 | — |
| `M13-02` | `M13-02-grain-backup-post-and-csrf.md` | `GET /grain/{id}/backup` has a stop-grain side effect; move to CSRF-protected POST | P1 | M13-01 |
| `M13-03` | `M13-03-svg-icon-stored-xss.md` | SVG app/market icons served unsandboxed on the root origin (stored XSS) | P1 | — |
| `M13-04` | `M13-04-email-login-token-rate-limits.md` | Login-email endpoint has no per-address/per-session rate limit (mail abuse/DoS) | P2 | — |
| `M13-05` | `M13-05-language-redirect-open-redirect.md` | `?lang=` redirects to protocol-relative `//host` paths (open redirect) | P2 | — |
| `M13-06` | `M13-06-email-login-csrf-confirmation.md` | Magic-link GET logs the browser in automatically (login CSRF) | P2 | M13-04 |
| `M13-07` | `M13-07-install-url-ssrf-policy.md` | Install-by-URL fetches arbitrary hosts without the SSRF network policy | P2 | — |
| `M13-08` | `M13-08-request-body-timeouts-and-restore-budget.md` | No body read deadlines; unbounded concurrent 2 GiB restore uploads | P2 | — |
| `M13-09` | `M13-09-rate-limiter-eviction.md` | Rate limiter fails open when the key map is full | P3 | — |

Ordering and coordination notes:

- `M13-01` should land first; `M13-02`'s tests assume its root-host Origin
  gate, and both edit `server.go`'s route/middleware area (independent edits
  otherwise). Both are implemented.
- `M13-04` precedes `M13-06`; both touch the email-login flow, and `M13-06`
  must not move the send rate limit.
- `M13-03`, `M13-05`, `M13-07`, `M13-08` and `M13-09` are independent and can
  run in parallel once their own dependencies are satisfied.
- The audit's remaining note (no SQL injection in the parameterized database
  layer, no path traversal in publish/restore/orgs/backup paths, html/template
  escaping in server-rendered pages) needed no code change; do not add a step
  for those unless a later audit finds a counterexample.
- Implementing a step sets its `Status:` line to `implemented`, adds an
  Implementation notes section, and flips its row in the Progress table above.
- `M13-01` is implemented: `HTTPConfig.originMatchesRoot` (`host.go:103-145`)
  and `server.rootOriginGate` (`origin.go:18`), wired inside
  `checkExternalHost` before `languageOverride` in `server.go:986`. Unsafe
  root-host requests must have an `Origin` (else `Referer`) naming
  `RootDomain`; `Origin: null` and multiple/foreign values are rejected 403.
  Tests are in `origin_test.go`; no schema change.
- `M13-02` is implemented: `POST /grain/{id}/backup` requires
  `X-Tempest-CSRF` (checked in `handleGrainBackup` before authorization and
  `dropGrainRuntime`) and `GET` returns 405 with `Allow: POST`. Because the
  root-host static `http.FileServer` catch-all matches every method, mux's
  method-mismatch 405 would have become a file-server 404; `server.go` keeps an
  explicit GET route returning 405 that never reaches the backup handler. The
  shell's menu item is a `<button>` calling `downloadBackup(id)` from
  `state.js` (`rawFetch` POST + CSRF, Blob download, `errors.backup_failed`).
  Tests: `TestBackupRequiresPost`, `TestBackupRequiresCSRF`,
  `TestBackupAcceptsCSRF`, the updated `backupRequest` helper, the JS menu test
  in `open_grains.test.js`, and the updated e2e journey. `doc/backup.md` and
  `doc/develop/shell-bridge.md` state POST + `X-Tempest-CSRF`; no schema change.
  A package `TestMain` in `internal/server/main` sets `DEV_LOGIN_ENABLED=true`
  for the suite so parallel tests no longer panic on `t.Setenv`.
- `M13-03` is implemented: `writeIconBytes`/`isSVGIconType`/`iconSVGCSP` in
  `internal/server/main/icons.go` add a script-forbidding, sandboxed CSP
  (`default-src 'none'; style-src 'unsafe-inline'; sandbox`) plus nosniff to
  SVG responses from `/app-icon/{appId}/{size}` and
  `/account/apps/index/icon/{appId}`; `isSVGIconType` parses the media type
  so `; charset=utf-8` does not bypass it. PNG/JPEG/WebP responses keep their
  content type and get no CSP. Tests: `TestAppIconServesManifestAsset` and
  `TestAppIndexIconSVGContentType` extended, `TestAppIconPNGHasNoSVGCSP` and
  `TestAppIndexIconPNGHasNoSVGCSP` added; no schema change.
- `M13-04` is implemented: `loginEmailAddressLimiter` (5 per 15 min per
  lower-cased target address) and `loginEmailSourceLimiter` (10 per hour per
  session, keyed by base64url `session.SessionID`) are initialised in
  `newServer`; `sendEmailAuthToken` takes `sourceKey`, validates demo mode and
  the address first, then charges the source limiter before the address
  limiter, all before the DB transaction and SMTP. The shell bridge maps
  `errLoginEmailRateLimited` to HTTP 429 JSON with a debug log; the capnp
  `Authenticator` surfaces the error through `exc.Failed`. Tests:
  `TestShellLoginEmailRateLimitedByAddress`,
  `TestShellLoginEmailRateLimitedBySession`,
  `TestShellLoginEmailInvalidAddressNotCounted`,
  `TestShellLoginEmailUnauthenticatedUnaffected`; the existing
  `TestShellLoginEmailSendsToken` and `TestShellLoginEmailDemoRefused` pass
  unchanged. RED proven by four mutations; no schema change, importer and
  `M7-05a` parity table untouched. `M13-06`'s dependency is satisfied.
  `M13-05`, `M13-06`, `M13-07`, `M13-08` and `M13-09` have since been
  implemented (below); all M13 steps are done.
- `M13-05` is implemented: `languageOverride` in `internal/server/main/i18n.go`
  normalizes `req.URL.Path` before building the redirect target — empty becomes
  `/`, any run of leading slashes collapses to one `/`, and
  `isLocalRedirectPath` rejects a surviving backslash/control character with a
  `/` fallback — while the `lang` cookie and remaining-query behaviour are
  unchanged. Tests: `TestLanguageOverride` gained protocol-relative `//evil`,
  `///evil?lang=en&x=1`, `//`, `/admin` and backslash cases; RED proven by
  reverting the normalization (test failed with `Location: //evil.example`).
  `go test ./internal/server/main -run TestLanguageOverride -count=1`,
  `go test ./internal/server/main -count=1` and `make check` pass; no schema
  change, importer and `M7-05a` parity table untouched.
- `M13-06` is implemented: `internal/server/main/email_login.go` splits
  `/login/email/{token}` into `handleEmailLoginGet` (read-only lookup via
  `emailLoginTokenAddress`, sets the sealed `tempest-email-login-intent`
  cookie scoped to `/login/email` with `SameSite=Lax`, renders
  `templates/login-email.html` 200, consumes nothing) and
  `handleEmailLoginPost` (intent check via `UnsealToken` +
  `subtle.ConstantTimeCompare`, then `consumeEmailLoginToken` deletes/commits
  and `loginWithCredential` runs; rejects mismatched/missing intent with 400
  and no session cookie). Four `login_email.*` keys added to `en.json`;
  `doc/users.md` describes the confirmation page. Deviation: the POST checks
  the token type before deleting, so a wrong-type ref stays intact. Tests:
  rewritten `TestEmailLinkStillWorks` plus
  `TestEmailLinkPostWithoutIntentRejected`,
  `TestEmailLinkCrossOriginPostRejected`,
  `TestEmailLinkInvalidTokenConfirmedPage`,
  `TestEmailLinkPostSetsNoSessionOnFailure`; RED proven by mutating the
  intent check. `make check`, `gofmt`, `intlgen -check` pass; no schema
  change, importer and `M7-05a` parity table untouched.
- `M13-07` is implemented: new `internal/server/main/install_fetch.go` builds
  a policy-backed `*http.Transport` for install-by-URL (`installURLPolicy`
  with `net.DefaultResolver` + `localAddresses()` and no settings source, so
  `ALLOW_PRIVATE_NETWORK` is ignored; `Proxy: nil`; `policyDialer`-based
  `DialContext`; 10-30 s timeouts) cached behind a `sync.Once`, and
  `installRedirectCheck` keeps the HTTPS/no-credentials/limit rules and rejects
  a redirect hostname failing `policy.Check`. `fetchInstallPackage` uses it
  when `installURLTransport` is nil. Deviation: an injected test transport
  skips the policy and redirect hostname check so the existing loopback
  `httptest` tests (and `TestInstallByURLRedirectLimit`) pass unchanged; the
  production path and redirect check are covered directly. Tests:
  `TestInstallURLFetchRejectsLoopback`,
  `TestInstallURLTransportRejectsDeniedAddress`,
  `TestInstallURLTransportUsesCheckedAddress`,
  `TestInstallURLRejectsRedirectToPrivateHost`; RED proven by three compiling
  mutations. `doc/hardening.md` gained an SSRF bullet under "What the sandbox
  protects against"; no schema change, importer and `M7-05a` parity table
  untouched. `make check` passes.
- `M13-08` is implemented: new `internal/server/main/bodytimeout.go` holds
  `requestBodyReadTimeout` (60 s), `restoreBodyReadTimeout` (15 min),
  `restoreMaxConcurrent` (2), the `bodyReadDeadline` middleware (only
  GET/HEAD/OPTIONS and absent/zero-length bodies are skipped; `ContentLength
  == -1` still gets a deadline; `ErrNotSupported` from
  `httptest.ResponseRecorder` is ignored) and `setRestoreBodyDeadline`. The
  middleware is wired inside `checkExternalHost` in `server.go`'s `Handler()`
  next to `rootOriginGate`; `server.restoreSlots` was a channel semaphore
  initialised in `newServer` (replaced by the per-account `restoreSlots`
  limiter in `M14-05`), acquired non-blockingly in `handleGrainRestore`
  after the session/role check (429 via `respondRestoreError` before the body
  is read, released by `defer` on every path), and
  `receiveRestoreUpload(w, req)` overrides the deadline for the upload and
  clears it afterwards. `http.Server` timeouts, the restore size limits and
  the zip checks are unchanged. Tests:
  `TestBodyReadDeadlineAbortsSlowBody`,
  `TestBodyReadDeadlineAllowsNormalBody`,
  `TestBodyReadDeadlineClearsAfterHandler`,
  `TestHandlerAppliesBodyReadDeadline`, `TestRestoreOverridesBodyDeadline`,
  `TestRestoreConcurrencyLimit`, `TestRestoreSlotReleasedOnError`; RED proven
  by six compiling mutations (deadline value, missing clear, missing restore
  override, missing slot acquire, missing slot release, middleware not wired).
  The clear-after-handler test uses a recording `ResponseWriter`, because
  net/http resets the read deadline before reading the next request on a
  keep-alive connection and masks a missing clear. `doc/hardening.md` gained a
  bullet under "What the sandbox protects against"; no schema change, importer
  and `M7-05a` parity table untouched. `make check` passes.
- `M13-09` is implemented: `rateLimiter` (`internal/server/main/ratelimit.go`)
  gained `maxKeys int` (default `maxRateLimiterKeys`, `<= 0` falls back to the
  constant), and the full-map branch in `Allow` now prunes expired entries and
  then calls `evictOldestLocked`, which drops the key with the oldest last hit
  from `l.hits` under `l.mu`. Every allowed request is recorded — there is no
  fail-open return — and the `limit` check stays ahead of capacity handling.
  The type doc comment now documents oldest-key eviction, the key-cardinality
  reset tradeoff and the speed-bump contract. Tests added in a new
  `internal/server/main/ratelimit_test.go`:
  `TestRateLimiterEvictsOldestKeyWhenFull`,
  `TestRateLimiterFullMapDoesNotBypassLimit`,
  `TestRateLimiterPrunesExpiredBeforeEviction`,
  `TestRateLimiterExistingKeyAtLimitStillDenied`; `TestRateLimiterPrunesExpiredKeys`,
  `TestPublicHostRateLimit` and the anonymous/guest limit tests pass
  unchanged. RED proven by restoring the old fail-open `return true` (both
  capacity tests failed). `make check` passes; no schema change, importer and
  `M7-05a` parity table untouched. This was the last planned step in the M13
  series (all steps are implemented).
- Follow-up regressions found in the M13 steps by the 2026-12-22 re-audit are
  tracked in the M14 milestone section below (`M14-01`..`M14-05`); the M13
  step files whose behavior is affected carry a "Follow-up (M14)" note.
- `M14-01` (deferred backup-download blob cleanup) is implemented. `downloadBackup`
  in `internal/server/embed/shell/state.js` schedules the anchor removal and
  `URL.revokeObjectURL` in one `setTimeout` after a 60 s
  `BACKUP_DOWNLOAD_REVOKE_DELAY_MS` delay instead of revoking synchronously
  after `link.click()`. The fetch/CSRF/error path is unchanged. The
  `open_grains.test.js` download test spies on the URL functions and captures
  the long timer to assert no synchronous revoke and cleanup afterwards (RED
  proven against the pre-step `state.js`). `make check` passes; no schema
  change, so the importer and `M7-05a` parity table are untouched.
  `M14-02` followed it (below).
- `M14-02` (streaming backup download) is implemented and was next in plan
  order once `M14-01` merged. `internal/server/main/backup.go` gains
  `requireBackupCSRF`, called from `handleGrainBackup` in place of
  `requireShellCSRF`: it accepts the `X-Tempest-CSRF` header first without
  reading the body, or (when the header is absent) a `csrf` field in an
  `application/x-www-form-urlencoded` body capped at 4096 bytes with
  `http.MaxBytesReader`; anything missing, wrong or oversize gets the same 403
  JSON error and never stops the grain. `requireShellCSRF` is unchanged for
  every other endpoint. The shell's `downloadBackup` in
  `internal/server/embed/shell/state.js` no longer fetches the zip into a JS
  Blob: it posts a hidden form (`method=post`, `action=/grain/<id>/backup`,
  hidden `csrf` input, target a hidden iframe) appended to `document.body`,
  removes the form right after `submit()`, and removes the hidden iframe after
  a 60 s timer, so the browser streams the zip straight to disk. A missing
  DOM part or empty CSRF token records `errors.backup_failed`. `dom_stub.js`
  gained a `submit()` that sets `submitted` and dispatches `submit`; the
  `open_grains.test.js` focused-tab test now asserts form/iframe/CSRF/no-fetch
  and missing-token error instead of URL spies, and the fake server's unused
  backup route was removed. Tests: `TestBackupAcceptsFormCSRF` and
  `TestBackupRejectsFormCSRF` (five refusal cases) in `backup_test.go`; RED
  proven by two Go mutations and one JS mutation. The new form literals were
  added to `internal/server/embed/jstest/string-allowlist.txt` for
  `TestJSNoHardcodedStrings`. `doc/backup.md` and
  `doc/develop/shell-bridge.md` were updated in the code commit. No database
  schema change, so the importer and `M7-05a` parity table are untouched.
  `M14-03` followed it (below) and `M14-04` is implemented (below);
  `M14-05` has since been implemented (below) and closed the M14 series.
  See `M14-03`'s Implementation notes below.
- `M14-03` (longer package-upload body budget) is implemented and was next in
  plan order once `M14-02` merged. `internal/server/main/bodytimeout.go` gains
  `packageUploadBodyReadTimeout = 15 * time.Minute` (matching the 200 MiB
  `installURLMaxSize` cap) and a generalised
  `setBodyReadDeadline(w, d) (clear func())`; `setRestoreBodyDeadline` is now
  a thin wrapper delegating to it, keeping restore behaviour unchanged.
  `handleShellInstallPackage` in `internal/server/main/shell_bridge_apps.go`
  calls `setBodyReadDeadline(w, packageUploadBodyReadTimeout)` with
  `defer clearDeadline()` after the session/CSRF/flag/role/global checks and
  immediately before `MaxBytesReader`/`installPackageFromReader`, so refused
  requests (401/403/400) never get the longer budget. The 200 MiB cap and
  response shapes are unchanged; ordinary requests stay on
  `requestBodyReadTimeout` (60 s). Tests:
  `TestPackageUploadOverridesBodyDeadline` in `bodytimeout_test.go` (real
  `httptest.NewServer`, 100 ms ordinary / 5 s upload budgets restored in
  `t.Cleanup`, `io.Pipe` two-half slow upload of a `shellTestSPKBytes` `.spk`
  with a 500 ms pause, asserts 200 and a ready owned package row with its
  transaction closed before the request); RED proven by making the deadline
  call a no-op (400 invalid package). `TestRestoreOverridesBodyDeadline`,
  `TestHandlerAppliesBodyReadDeadline` and `TestShellInstallPackageUpload`
  pass unchanged. `doc/hardening.md`'s stalled-body bullet was updated in the
  code commit. Full `internal/server/main` package and `make check` pass. No
  database schema change, so importer and `M7-05a` parity table untouched.
  `M14-04` followed it (below), and `M14-05` has since been implemented
  (below).
  See `M14-03`'s Implementation notes.
- `M14-04` (install-by-URL private-network opt-in) is implemented.
  `capnp/settings.capnp` appends `INSTALL_URL_ALLOW_PRIVATE_NETWORK` (bool,
  default false) after `ALLOW_PRIVATE_NETWORK`. `networkPolicy` gains an
  optional `privateSetting` key (`privateSettingName()` falls back to
  `ALLOW_PRIVATE_NETWORK`), read live by `allowPrivate()` and named in the
  private-address refusal message; a nil settings source stays closed. The
  package-level `installURLPolicy`/`installURLDefaultOnce`/
  `installURLDefaultTransport` globals in `internal/server/main/install_fetch.go`
  are replaced by per-server `installURLPolicy()` /
  `defaultInstallURLTransport()` methods backed by `server.installURLHTTPOnce`
  and `server.installURLHTTP` in `server.go`; `fetchInstallPackage` keeps the
  `installURLTransport` test seam and otherwise uses the server policy for
  both the transport and `installRedirectCheck`, so toggling the setting
  applies to the next resolution/connection without a restart (and
  `ALLOW_PRIVATE_NETWORK` still has no effect on install-by-URL). Admin
  caveat: turning the setting off does not close already-idle pooled
  connections to a previously allowed private host until the transport's
  `IdleConnTimeout` expires (30 s). Tests:
  `TestInstallURLPolicyPrivateNetworkOptIn` (ipnet_test.go: private ranges
  allowed when on, refused off with the install setting named,
  `ALLOW_PRIVATE_NETWORK` alone ineffective, always-refused addresses and
  server self-address still refused with no dial, live toggle on the same
  policy/dialer) and `TestServerInstallURLPolicyUsesOwnSetting`
  (install_fetch_test.go: server policy uses the install key and live
  settings, transport cached per server); RED proven by making
  `privateSettingName()` return `ALLOW_PRIVATE_NETWORK`. `TestGetBool` asserts
  the new default; `doc/configure.md`, `doc/hardening.md` and
  `env.sh.example` were updated in the code commit. No database schema change,
  so the importer and `M7-05a` parity table are untouched. See `M14-04`'s
  Implementation notes.
- `M14-05` (cap restore uploads per account) is implemented and was the last
  step of the M14 series. `internal/server/main/bodytimeout.go` replaces the
  `chan struct{}` semaphore with `restoreSlots` (`sync.Mutex`, `active int`,
  `perAccount map[types.AccountID]int`), `restoreMaxConcurrent = 2` and
  `restoreMaxConcurrentPerAccount = 1`, and an atomic
  `Acquire(account) (release func(), ok bool)` that returns an idempotent
  release closure deleting the map entry at zero; the zero value is usable.
  `server.restoreSlots` (`server.go`) is now that value type, so `newServer`
  no longer initialises a channel. `handleGrainRestore` acquires after
  `restoreAccountID` and before `receiveRestoreUpload`, keeps the same 429
  message/JSON shape, and `defer release()`. Tests in
  `restore_test.go`: `TestRestoreConcurrencyLimit` and
  `TestRestoreSlotReleasedOnError` rewritten for the limiter API;
  `TestRestorePerAccountLimit` (alice's second restore 429 with no temp
  file/grain, bob succeeds on the remaining global slot) and
  `TestRestoreGlobalConcurrencyLimit` (two accounts hold the two slots, a
  third gets 429, releasing one lets it succeed); a helper asserts the
  limiter returns to zero active and no map entry after success and errors.
  RED proven by three mutations (no per-account cap, no global cap, no map
  cleanup). `doc/hardening.md`'s restore-flooding bullet was updated in the
  code commit. No database schema change, so the importer and `M7-05a` parity
  table are untouched. See `M14-05`'s Implementation notes.
- `M15-01` (opt-in HTTP/3 listener) is implemented and was the first step of
  the M15 series (`Depends on: nothing`). It pins `github.com/quic-go/quic-go
  v0.67.0` (supports `go 1.27.5`), appends the `HTTP3_ENABLED` setting (bool,
  default false, restart-required) and wires it through `HTTPConfig.HTTP3` into
  `listenerSpecs`: when true, every HTTPS bind also yields a UDP/QUIC spec on
  `HTTPS_PORT` with the same address family and dual-stack rule (`listenerSpec`
  gained `UDP bool`, `Network` is `udp`/`udp4`/`udp6`), and UDP sockets do not
  collide with the TCP listener in the duplicate check. `bindUDPListener`,
  `http3TLSConfig` (clone with `NextProtos: ["h3"]`, shared `GetCertificate`)
  and `newHTTP3Server`/`http3Server`/`serveHTTP3` in `listeners.go` serve the
  same `srv.Handler()` over QUIC; `warnHTTP3WithoutTLS` logs the startup
  warning when HTTP/3 is enabled without an HTTPS listener.
  `awaitShutdown`/`shutdownAll` now take a `drainServer` interface (satisfied
  by `*http.Server` and `*http3Server`), so TCP and QUIC listeners drain
  against the same 30 s grace and `closeEventStreams` runs on the QUIC path
  too. Tests: `TestHTTP3ListenerSpecs`, `TestHTTP3RequiresTLS`,
  `TestHTTP3TLSConfig`, `TestBindUDPListener`, `TestHTTP3GracefulShutdown` in
  `listeners_http3_test.go`, `TestHTTP3Setting` in the main and settings
  packages; existing listener tests pass unchanged. `doc/configure.md` and
  `env.sh.example` document the setting in the code commit; no database schema
  change, so no importer mapping. The manual smoke check was replaced by the
  real-HTTP/3 shutdown test. `M15-02` is implemented (below) and `M15-03`
  (also below) finished the series. See `M15-01`'s Implementation notes.
- `M15-02` (HTTP/3 handler compatibility and `Alt-Svc`) is implemented and was
  next in plan order once `M15-01` merged. `headers.go` gains
  `altSvcHeader(req)`, which `securityHeaders` sets as a default before the
  handler (`h3=":<HTTPS_PORT>"; ma=86400`) only when `HTTP3` is on and
  `req.TLS != nil` (not `isHTTPS(req)`, so a `TRUST_PROXY` X-Forwarded-Proto
  request does not advertise Tempest's local UDP port); an invalid
  `HTTPS_PORT` is omitted. The `/_capnp-api` handler rejects
  `req.ProtoMajor >= 3` with 400 and the explanatory message before the
  Origin check and `shellSessionForRequest`, so HTTP/3 cannot mint a guest
  session or write a cookie; browsers keep using TCP for the WebSocket.
  New `http3_handler_test.go` adds `newHTTP3HandlerFixture` (loopback UDP
  socket bound first, `RootDomain` `localhost:<port>`, real `srv.Handler()`
  served through `http3TLSConfig` + `newHTTP3Server`, `http3.Transport`
  client) and `TestHTTP3RejectsCapnpWebsocket`, `TestHTTP3SSEStream`,
  `TestHTTP3MiddlewareCompatibility` (headers/metrics, foreign Host/Origin,
  `Secure` cookie, stalled body bound, wrapper `Flush`/`Unwrap`/`Hijack` and
  `stripSetCookieWriter`), plus `TestAltSvcHeader` in `headers_test.go`.
  Finding: quic-go v0.67's HTTP/3 response writer implements
  `SetReadDeadline` on the QUIC stream, so `bodyReadDeadline`'s 60 s bound and
  the longer restore/package-upload overrides already work over HTTP/3 with no
  code change (comment updated in `bodytimeout.go`; no wrapper bug exposed).
  No database schema change, so the importer and `M7-05a` parity table are
  untouched. `M15-03` is implemented (below).
- `M15-03` (HTTP/3 integration tests, certificate rotation and operator docs)
  is implemented and closed the M15 series. `internal/server/main/http3_integration_test.go`
  adds `TestHTTP3IntegrationJourney`, reusing `newHTTP3HandlerFixture` over the
  real handler and UDP socket: root shell page over `HTTP/3.0` with HSTS and
  `Alt-Svc`, a `/login/dev` `Secure` cookie authorizing `/account/profile`, a
  JSON POST with a request body, a full read of the ~91 KB `/shell/state.js`
  asset, foreign `Host`/`Origin` rejections (no profile mutation), a POST
  `/_capnp-api` 400 with no `Set-Cookie` and unchanged account count, and an
  SSE offer frame followed by `awaitShutdown` returning promptly (<3 s, no 30 s
  grace wait) with the QUIC server in the drain set. `TestHTTP3CertRotationWithoutRestart`
  uses a `certtls.Manager` with two generated certificates, advances the clock
  into the renewal window, swaps the obtainer, and asserts a fresh HTTP/3
  handshake receives the new leaf serial from the same server without a
  restart. `TestHTTP3SettingEnvOverride` (config) and `TestHTTP3SettingListed`
  (settings) cover the real layered source, stored-DB-at-startup, env override,
  `Names()` listing and default false. Operator docs updated in the code
  commit: `doc/configure.md` (row complete), `doc/tls.md` ("HTTP/3 and QUIC"
  section after the reverse-proxy section), `doc/troubleshoot.md` (symptoms,
  UDP firewall, `curl --http3`/`curl -V`, cached `Alt-Svc`, WebSocket 400,
  enforced 60 s body deadline) and `env.sh.example`. No database schema change,
  so the legacy importer and `M7-05a` parity table are unchanged. See
  `M15-03`'s Implementation notes.
- `M16-01` (shell metadata, landmarks and route focus) is implemented and was
  the first step of the M16 series. `index.html` declares `lang="en"` and a
  viewport meta; `shell.js` adds the first-in-DOM skip link, a `<main
  id="main" class="main-ui__content">`, an `<aside>` sidebar, labelled
  primary/active-grain navs, a polite route-title live region that announces
  only on route changes (full page-title text) and `documentElement` `lang`
  tracking, and removes the Menu toggle's `aria-label` (visible text `Menu`
  is now the accessible name; `nav.toggle_label` dropped from `en.json`).
  `apps.js` and `grains.js` render stable `h2` page headings and the
  grain-list nav is labelled; `open_grains.js` labels each focused row's nav
  `Actions for <title>`. `style.css` gains `.visually-hidden` and
  `.skip-link`; new literals are allowlisted. A pre-existing `intlgen -check`
  failure (`capabilities.kind_*` keys passed via `translateKey(t, ...)` in
  `format.js`) was fixed by calling `t(key)` directly, with no behaviour
  change. No database schema change, so the legacy importer and `M7-05a`
  parity table are untouched. `./scripts/run-js-tests.sh`, the named Go tests,
  `intlgen -check`, `./scripts/doc-check.sh` and `make check` pass; no
  design questions or blockers came up. **`M16-02` is implemented (below).**
  See `M16-01`'s Implementation notes.
- `M16-02` (shell form labels and keyboard submission) is implemented. The
  login dev/email/token inputs gained `id`s, `autocomplete` values and
  (for the email field) an `aria-describedby` help paragraph; the email and
  token sections are now `<form>` elements with one `submit` listener and
  `type="submit"` buttons, so Enter and button click submit once, and an
  invalid non-empty email shows `login.email_invalid` and `aria-invalid`.
  Apps package/global controls, the market global checkbox, the per-card
  action select, the open-grain rename input, the share people/link inputs,
  the powerbox network hosts input and the profile display-name/handle inputs
  received matching `id`s or `aria-label`s; `powerbox-network-explain` links
  the hosts input to its explanation. Seven catalog keys added and new
  literals allowlisted. No schema change; importer and `M7-05a` parity table
  untouched. `./scripts/run-js-tests.sh`, `intlgen -check`, the named Go tests,
  `./scripts/doc-check.sh` and `make check` pass. **`M16-03` is implemented
  (below), `M16-04` is implemented, `M16-05` is implemented and `M16-06` is
  implemented (below).** See
  `M16-02`'s Implementation notes.
- `M16-03` (shell live regions, action names and modal isolation) is
  implemented. Global errors in `views/shell.js` are reconciled by a signature
  of their texts, created as `role="alert"` and appended inside `<main>`
  instead of `root`; every view's error notice is `role="alert"`, loading
  placeholders are `<p role="status">` elements (including the former bare
  text nodes in account, API tokens and published), and saved/copy feedback is
  `role="status"` (the show-once token box keeps its dismiss button outside
  the live regions). Repeated row actions (session/token/people revoke/remove,
  shared-link revoke, publish/unpublish, uninstall version) gained row-specific
  `aria-label`s from seven new catalog keys. `shell/a11y.js` adds
  `applyBackgroundInert` and `syncModalFocus` marks sibling branches off the
  modal's ancestor path `inert`, restoring only nodes it marked and preserving
  authored `inert`; switching or closing dialogs restores first. `"inert"` is
  allowlisted. No database or `.capnp` schema change, so the legacy importer
  and `M7-05a` parity table are untouched. `./scripts/run-js-tests.sh` (163
  pass), `intlgen -check`, the named Go tests, `./scripts/doc-check.sh` and
  `make check` pass; RED was proven by four mutations. **`M16-04` is
  implemented (below); `M16-05` is implemented and `M16-06` is implemented
  (below).** See `M16-03`'s Implementation notes.
- `M16-04` (server-rendered admin and login page accessibility) is
  implemented. All 17 templates under `internal/server/main/templates/` now
  declare `<html lang="en">`, start `<body>` with the
  `a.skip-link[href="#main"]` skip link and wrap the remaining content in
  `<main id="main">`. Admin navigation links are wrapped in labelled `<nav>`
  elements (`nav.administration`; `admin-home` wraps its list and back link in
  one nav), every `<th>` carries `scope="col"`, `admin-settings` inputs and
  the `admin-users` role select have `aria-label`s, and repeated row actions
  (uninstall, set role, enable, disable, delete, save, remove, revoke) carry
  `<span class="visually-hidden">` row context; `admin-grains` label text uses
  the existing `admin.grains.*` catalog keys. No new catalog keys, no schema
  change (importer and `M7-05a` table untouched). `TestTemplatesAccessibilityBasics`
  in `templates_test.go` enforces the invariants (count stays 17). `./scripts/run-tests.sh
  -count=1`, `intlgen -check`, `./scripts/run-js-tests.sh` (163 pass),
  `./scripts/doc-check.sh` and `GOFLAGS=-timeout=30m make check` pass; RED was
  proven by three mutations. Deviations: the bottom cross-links on
  `admin-resources`/`admin-grain-resources` are in separate navs labelled by
  destination title (avoiding two same-labelled landmarks, no new keys), and
  `admin-audit`'s whole back-link paragraph is inside its nav to keep layout
  and valid HTML. **`M16-05` is implemented (below); `M16-06` is implemented
  (below)** (all of its dependencies are now implemented). See `M16-04`'s
  Implementation notes.
- `M16-05` (non-text contrast and contrast gate) is implemented. Light
  `--input-border-color`/`--button-border-color` are now `hsl(270 8% 52%)`
  (from `hsl(270 8% 78%)`/`hsl(270 8% 80%)`), dark both are
  `hsl(270 8% 55%)` (from `hsl(270 8% 32%)`), so input/button boundaries
  meet WCAG 1.4.11 3:1 on every surface they delineate; `input::placeholder`
  and `textarea::placeholder` use `var(--muted-color)` at `opacity: 1`.
  `contrast_test.go` adds `TestNonTextContrastRatios` (13 control-border/focus
  pairs at >= 3:1 in both themes) and the `muted-color`/`input-bgcolor` text
  pair to `TestContrastRatios` (22 pairs now). No JS/catalog, database or
  `.capnp` schema change, so the legacy importer and `M7-05a` parity table are
  untouched. `go test ./internal/server/embed -count=1`,
  `./scripts/run-js-tests.sh` (163 pass), `./scripts/doc-check.sh` and
  `GOFLAGS=-timeout=30m make check` pass; RED was proven by restoring the old
  border tokens (16 pairs fail below 3:1). No design questions or blockers came
  up. **`M16-06` is implemented (below), closing the M16 series and the
  documented plan.** See `M16-05`'s Implementation notes.
- `M16-06` (accessibility regression gates and audit record) is implemented and
  closed the M16 series. `a11y_gate.test.js` gained two source-scan gates: every
  label `for` literal in the shell must have a same-module `id` declaration
  (`id: "..."`, `["id", "..."]` or `setAttr(..., "id", "...")`), asserting at
  least 20 labels checked (21 today, all resolve); and every module registering
  a route must create an `h2` heading (`el("h2"`), asserting at least 9 route
  modules checked (9 today). The heading gate matches a `registerRoute(` call
  at the start of a statement rather than any mention, so `state.js`'s
  definition is not counted as a route module (the step's sketch would have
  flagged it). Both gates were proven RED by temporary mutations (removing the
  `address` id in `shell.js`; replacing `el("h2")` in `activity.js`) and
  restored byte-identical; JS suite 165 pass. `doc/develop/accessibility.md`
  gained rows for the new gates and the M16-01..05 tests, updated shell
  behaviour sections, and a dated audit record (axe-core 4.10.2 at `763b228`:
  `html-has-lang`, `landmark-one-main`, `landmark-unique`, `region` on every
  guest route; authenticated pages reviewed from source; post-fix live
  axe/Lighthouse, keyboard-only and screen-reader checks not run and recorded
  as pending). `doc/roadmap.md` now says all milestones through M16 are
  implemented and summarizes M16-01..06; `doc/develop/i18n.md` notes M16 ARIA
  labels live in `en.json` and non-UI literals in `string-allowlist.txt`. No
  database or `.capnp` schema change, so the legacy importer and `M7-05a`
  parity table are untouched. `./scripts/run-js-tests.sh` (165 pass), the
  named Go tests, `intlgen -check`, `./scripts/doc-check.sh` and
  `GOFLAGS=-timeout=30m make check` pass. No design questions or blockers came
  up; `M16-06` was the last planned step.

## M14 security audit follow-ups

Added 2026-12-22 from a follow-up security audit of the M13 hardening fixes,
inspected at commit `53d983d`. This was a session audit with no separate
report file; each finding's full Context, Requirements, Design, Tests and
Pitfalls live in its step file. The audit re-checked SQL injection, path
injection, CSRF, XSS, open redirect, SSRF and DoS on the current tree:
`M13-01` (root-host Origin gate) and `M13-05` (`?lang` redirect) had no
regression, and no SQL injection, path traversal or template XSS was found.
The actionable findings are all regressions or operator-visible side effects
of the M13 fixes, one step per finding. Only `M14-04` touches a schema — a new
`capnp/settings.capnp` admin setting, not a database column — so no step
changes the database schema and none touches the legacy importer or the
`M7-05a` parity table. Line numbers in the step files are as of commit
`53d983d`.

| Step | File | Finding | Priority | Depends on |
|---|---|---|---|---|
| `M14-01` | `M14-01-backup-download-deferred-revoke.md` | `downloadBackup` revokes the blob object URL synchronously after `link.click()`, cancelling downloads in Firefox/Safari | P2 | M13-02 |
| `M14-02` | `M14-02-stream-backup-download.md` | Backup download buffers the whole zip in a JS Blob instead of streaming to disk | P2 | M13-02, M14-01 |
| `M14-03` | `M14-03-package-upload-body-budget.md` | 60 s body read deadline caps the 200 MiB package upload; restore has a 15 min override | P2 | M13-08 |
| `M14-04` | `M14-04-install-url-private-network-opt-in.md` | Install-by-URL always refuses private hosts with no documented opt-in; add default-off `INSTALL_URL_ALLOW_PRIVATE_NETWORK` and docs | P2 | M13-07 |
| `M14-05` | `M14-05-per-account-restore-slots.md` | Global 2-slot restore semaphore lets one account hold both slots for 15 minutes | P2 | M13-08, M14-03 |

Ordering and coordination notes:

- `M14-01` landed before `M14-02` (both implemented): both edited
  `downloadBackup` in `internal/server/embed/shell/state.js` and its
  `open_grains.test.js` test. `M14-01` was the small deferred-revoke
  correctness fix; `M14-02` replaced the blob fetch with a streaming form
  POST (header or `csrf` form field).
- `M14-03` landed before `M14-05` (both edit `bodytimeout.go`, and `M14-05`
  builds on `M14-03`'s generalised `setBodyReadDeadline` and keeps
  `packageUploadBodyReadTimeout`): the `server` struct in `server.go`
  and the restore slot channel are `M14-05`'s; the restore tests and
  `doc/hardening.md` bullets overlap, so sequence them. `M14-03`, `M14-04`
  and `M14-05` are implemented; the M14 series is complete.
- `M14-04` is independent of the others and can run in parallel; it is the
  only step that edits `capnp/settings.capnp`, `doc/configure.md` and
  `env.sh.example` (regenerate `*.capnp.go` with `make build`; the generated
  files are gitignored).
- Audit observations recorded with no step: the rate-limiter oldest-key
  eviction tradeoff (`M13-09`) remains documented in `ratelimit.go`; the SVG
  icon CSP (`M13-03`) intentionally blocks embedded data/external resources if
  an icon is opened directly (inline styles still work); the email-login
  confirmation flow (`M13-06`) intentionally adds a click to token login; and
  `M13-01`/`M13-05` were re-verified clean.
- Implementing a step sets its `Status:` line to `implemented`, adds an
  Implementation notes section, and flips its row in the Progress table above.

## M15 HTTP/3 and QUIC support

Added 2026-12-23 from a design review of the listener and HTTP stack at commit
`100c495`. Tempest currently serves HTTP/2 and HTTP/1.1 over TLS on TCP
(`NextProtos: ["h2", "http/1.1"]`, `listeners.go:199`) and HTTP/1.1 over
plaintext; there is no HTTP/3, QUIC or `quic-go` dependency. This milestone
adds an **opt-in** HTTP/3 listener, makes the existing handler chain behave
over HTTP/3, advertises it with `Alt-Svc`, and covers it with integration
tests and operator docs. Line numbers in the step files are as of commit
`100c495`.

Decisions locked in for this milestone (each step implements them; do not
re-litigate them mid-step, raise a blocker in `design_choices.md` instead):

- **Opt-in, default off.** New admin setting `HTTP3_ENABLED` (bool, default
  `false`, restart-required). With it off, every listener, header and
  behaviour is byte-for-byte the current TCP behaviour. UDP reachability is
  deployment-specific (firewalls/NAT), so the operator turns it on knowingly.
- **HTTP/3 is TLS-only.** QUIC always uses TLS 1.3, so the UDP listener exists
  only where an HTTPS listener exists (`HTTPS_CERT_FILE`/`HTTPS_KEY_FILE` or
  stored/ACME certificate manager). There is no plaintext HTTP/3 or h2c-style
  cleartext HTTP/2.
- **Same numeric port as `HTTPS_PORT`, protocol UDP**, on every
  `BIND_ADDRESS` entry, with the same IPv4/IPv6 address-family and
  dual-stack rules as the TCP listeners. The UDP socket does not collide with
  the TCP `HTTPS_PORT` listener.
- **Shared certificate path.** The HTTP/3 server uses a clone of the shared
  TLS config with `NextProtos: ["h3"]` and the same `GetCertificate`, so
  ACME/self-signed certificate rotation applies without restart.
- **One handler chain.** The HTTP/3 listener serves `srv.Handler()`
  unchanged; differences are handled in the existing middleware/handlers.
  `Alt-Svc` is sent only when `HTTP3_ENABLED` is true and the request arrived
  over a direct TLS connection (`req.TLS != nil`), never for proxied
  plain-HTTP requests with `X-Forwarded-Proto: https` — a TLS-terminating
  proxy owns HTTP/3 discovery.
- **WebSocket stays on TCP.** `/_capnp-api` uses `http.Hijacker`, which HTTP/3
  does not provide. Browsers open WebSocket over TCP anyway, so the shell
  keeps working on the TCP listeners; an explicit HTTP/3 upgrade attempt gets
  a clear 400 before any session/cookie side effects. WebTransport is out of
  scope.
- **No new infrastructure beyond the transport.** HTTP/3 uses the existing
  handler, settings store, certificate manager and graceful-shutdown flow.
  The e2e harness (`internal/e2e/harness.go`) stays on `httptest`/TCP;
  HTTP/3 integration tests live in `internal/server/main` (which
  `scripts/run-tests.sh` runs).
- **Out of scope:** WebTransport, DNS HTTPS/SVCB records, HTTP/3 termination
  inside Tempest for a reverse proxy, plaintext QUIC, changing the browser
  shell or shell JS.

| Step | File | Work | Priority | Depends on |
|---|---|---|---|---|
| `M15-01` | `M15-01-http3-listener-and-config.md` | Opt-in UDP/QUIC listener on `HTTPS_PORT`, `HTTP3_ENABLED` setting, `h3` TLS clone sharing `GetCertificate`, graceful-shutdown and fatal-listener wiring | P2 | — |
| `M15-02` | `M15-02-http3-handler-compat-and-altsvc.md` | `Alt-Svc` advertisement, clean 400 for `/_capnp-api` over HTTP/3, HTTP/3-compatible middleware/wrappers, real-HTTP/3 handler tests | P2 | M15-01 |
| `M15-03` | `M15-03-http3-integration-tests-and-docs.md` | End-to-end HTTP/3 journey over a real UDP socket and cert, certificate-rotation test, config coverage, operator docs and troubleshooting | P2 | M15-02 |

Ordering and coordination notes:

- Run strictly `M15-01` → `M15-02` → `M15-03`; each step's tests build on the
  previous step's helpers and server configuration.
- Only `M15-01` touches `capnp/settings.capnp` (`HTTP3_ENABLED`, an appended
  `adminSettings` entry — no ordinals to allocate), `doc/configure.md` and
  `env.sh.example`; regenerate `*.capnp.go` with `make build` (gitignored,
  never committed). No step changes the database schema or legacy importer.
- First action of `M15-01` is verifying a pinned `quic-go` release supports
  the repository's Go toolchain (`go 1.27.5` at authoring time) and reading
  `go doc` for the pinned API; the `http3.Server` API has moved between
  releases. If the toolchain is unsupported, stop and record the blocker in
  `design_choices.md` rather than changing Go or vendoring.
- `M15-02` records the observed request-body deadline behaviour over HTTP/3
  in the code comment; it found that the pinned quic-go supports
  `SetReadDeadline`, so the 60 s request-body bound (and the longer
  restore/package-upload overrides) is enforced over HTTP/3. `M15-03`
  documents that actual behaviour in `doc/troubleshoot.md`/`doc/tls.md` — do
  not claim a deadline that is not enforced.
- Implementing each step sets its `Status:` to `implemented`, adds
  Implementation notes, flips its Progress-table row, and updates
  `doc/roadmap.md`. `M15-01`, `M15-02` and `M15-03` are implemented (see their
  bullets above and Implementation notes); the M15 series is complete.

## M16 accessibility audit fixes

Added 2026-12-23 from an accessibility review of commit `763b228`. The review
combined a source audit of the JavaScript shell, stylesheet, server templates
and existing gates with an axe-core 4.10.2 run on the live instance (all
guest-reachable shell hash routes and the login view). Every shell route
reported `html-has-lang` (serious), `landmark-one-main`, `landmark-unique`
and `region` (moderate) violations; source review also found unassociated
labels, missing form control names, unannounced errors/statuses, ambiguous
repeated action names, unlabelled/headless admin pages, sub-3:1 control
boundaries and missing regression gates. This was a session audit with no
separate report file; each finding's full Context, Requirements, Design,
Tests and Pitfalls live in its step file. Line numbers in the step files are
as of commit `763b228`.

No step changes the database schema, a `.capnp` schema or a setting, so none
touches the legacy importer or the `M7-05a` parity table. The series reuses
existing catalog keys where possible and adds only English catalog keys for
new accessible names/help text; every new JS literal must be allowlisted.

Decisions locked in for this milestone (each step implements them; do not
re-litigate them mid-step, raise a blocker in `design_choices.md` instead):

- **Semantics without a visual redesign.** Keep the documented sidebar layout,
  class names and visible text; add landmarks, labels, roles, focus behavior
  and contrast where the audit found gaps. Do not move elements or change
  page structure beyond semantic wrappers and heading additions.
- **New JS tests use the existing `node --test` + DOM stub harness; new Go
  gates live in the packages that own the code.** Do not add npm packages,
  Playwright or axe-core to the CI test path. The axe run was audit evidence;
  the regression gates are the repository's existing Go/JS test surfaces.
- **Reuse existing catalog keys and components.** `nav.apps`, `nav.grains`,
  `nav.administration`, `admin.grains.*`, `grain.rename`, `share.people`,
  `capabilities.revoke_aria` and the `.visually-hidden`/`.skip-link` classes
  (introduced by `M16-01`) are reused rather than duplicated.
- **Out of scope:** grain app iframe content (owned by apps), non-English
  translations beyond `en.json`, browser-driven accessibility CI, VoiceOver/
  NVDA automation, and changing the `.close-button`/focus-trap behavior
  already covered by M12-20.

| Step | File | Finding / work | Priority | Depends on |
|---|---|---|---|---|
| `M16-01` | `M16-01-shell-metadata-landmarks-and-route-focus.md` | Shell `lang`/viewport, skip link, `<main>`/landmarks/labelled navs, route-title live region + `documentElement.lang`, Apps/Grains headings, Menu toggle name, `.visually-hidden`/`.skip-link` CSS | P1 | M12-20, M12-22 |
| `M16-02` | `M16-02-shell-form-labels-and-keyboard-submission.md` | Associate login/apps/market labels with control ids, name placeholder-only inputs and app selects, form/submit login with Enter, email help/`aria-invalid`, profile `autocomplete` | P1 | M16-01 |
| `M16-03` | `M16-03-shell-live-regions-action-names-and-modal-isolation.md` | `role="alert"` errors with reconciliation, `role="status"` saved/copy/loading feedback, row-specific action `aria-label`s, `inert` modal background | P1 | M16-02 |
| `M16-04` | `M16-04-server-template-accessibility.md` | All 17 server templates: `lang`, skip link, `<main>`, labelled navs, `scope="col"` on table headers, labelled settings/users controls and row context, template regression test | P1 | M16-01 |
| `M16-05` | `M16-05-non-text-contrast-and-gate.md` | Raise input/button border tokens to >= 3:1 in light and dark, explicit muted placeholder color, new `TestNonTextContrastRatios` gate | P2 | M16-01 |
| `M16-06` | `M16-06-accessibility-regression-gates-and-audit-record.md` | Cross-cutting JS source gates (label `for` ↔ id, route-module `h2`), RED proof, update `doc/develop/accessibility.md` audit record and `doc/roadmap.md` | P2 | M16-01, M16-02, M16-03, M16-04, M16-05 |

Ordering and coordination notes:

- Run the shell chain in order: `M16-01` → `M16-02` → `M16-03`. All three
  edit `internal/server/embed/shell/views/shell.js` and the JS catalog keys;
  `M16-02` edits `views/shell.js` login labels/forms after `M16-01` changes
  the shell structure, and `M16-03` edits the error/status code and
  `shell/a11y.js` after `M16-02`'s labels. `M16-01` also adds the
  `.visually-hidden`/`.skip-link` CSS and `nav.skip_to_main`/`nav.primary`
  keys that `M16-04` reuses.
- `M16-04` edits only `internal/server/main/templates/*.html` and
  `templates_test.go`, plus optional shared docs; it can run in parallel with
  `M16-02`/`M16-03` once `M16-01` has merged, but run it before `M16-06`.
- `M16-05` edits only `style.css` color tokens/rules and
  `contrast_test.go`; it can run after `M16-01` independently of
  `M16-02`/`M16-03`/`M16-04`, and is required before `M16-06`.
- `M16-06` is the closing gate/doc step: it depends on all five fix steps,
  adds the two static JS source gates, updates the manual audit record in
  `doc/develop/accessibility.md`, and flips the M16 status wording in
  `doc/roadmap.md` from planned to implemented.
- Tests: `./scripts/run-js-tests.sh` needs Node >= 20 (do not prepend the
  Sandstorm bundle's Node 14 directory); `make check` needs `spk` on `PATH`
  per the Environment section below. `go generate
  ./internal/browser/intl/...` must be run whenever catalog keys change, and
  `intlgen -check` fails on missing/unused/un-normalized keys.
- Implementing a step sets its `Status:` line to `implemented`, adds an
  Implementation notes section, and flips its row in the Progress table above
  (and the `doc/roadmap.md` status if it closes the milestone).

## M17 Sandstorm parity completion

Added 2026-12-24 from `~/Documents/projects/tempest_plan.md` comparing this
repository at `9e1fb85` against Sandstorm `dev` at
`560c2ab4568e9a6db5ddcb735143d2085c5f40a7`. The series closes the remaining
self-hosted feature gaps. The M17 design decisions (originally collected in a
`design_choices.md` handoff, now applied and deleted) are reflected in the step
files; use the step file as the specification (the resolved answers are
recorded in the ordering notes below).

Cross-cutting rules: all new settings are appended to `capnp/settings.capnp`
(no field ordinals for list entries), secret settings use the existing
`_SECRET`/`_PASSWORD` redaction path, any database schema change follows the
legacy import parity rule in this file, and capability-schema changes append
ordinals only. Shell work must update `en.json`, run
`go generate ./internal/browser/intl/...`, and pass `./scripts/run-js-tests.sh`;
server work must pass `make build`, `./scripts/run-tests.sh`, and
`./scripts/doc-check.sh`. Privileged/network tests remain env-gated.

| Step | File | Work | Priority | Depends on |
|---|---|---|---|---|
| `M17-01` | `M17-01-generic-oidc-provider.md` | Generic OIDC login provider with discovery, PKCE, verified-email linking | P1 | M3-04, M3-07a |
| `M17-02` | `M17-02-ldap-login.md` | LDAP form login, TLS policy, group-to-role mapping/admin confirmation | P1 | M3-04, M3-07a |
| `M17-03` | `M17-03-saml-login.md` | SP-initiated SAML login with signature/replay/timing validation | P1 | M17-01, M3-04, M3-07a |
| `M17-04` | `M17-04-inbound-email-addresses.md` | Mailbox table, addresses, rotation/revocation, storage/eviction model | P1 | M4-06a, M5-03 |
| `M17-05` | `M17-05-inbound-smtp-delivery.md` | SMTP listener, MIME parsing, limits, notification/fetch route and `HackEmailSession` delivery | P1 | M17-04 |
| `M17-06` | `M17-06-inbound-email-shell-and-admin.md` | Grain mailbox shell controls and admin mail status/policy UI | P1 | M17-04, M17-05 |
| `M17-07` | `M17-07-sandstorm-grain-backup-format.md` | Sandstorm-compatible grain backup zip reader/writer and format detection | P1 | M1-03a, M1-03b |
| `M17-08` | `M17-08-grain-transfer-protocol.md` | Tokenized server-to-server grain transfer endpoints, SSRF pinning, staging | P1 | M17-07, M2-01, M5-01 |
| `M17-09` | `M17-09-grain-transfer-shell-and-policy.md` | Transfer shell UI, admin policy and per-grain progress | P1 | M17-08 |
| `M17-10` | `M17-10-grain-standby-lifecycle.md` | Idle grain standby/suspend and wake-on-request lifecycle | P1 | M4-05, M6-05a |
| `M17-11` | `M17-11-grain-standby-ui-and-settings.md` | Standby status, per-grain/admin timeout controls | P2 | M17-10 |
| `M17-12` | `M17-12-powerbox-create-new-and-publish-sources.md` | Full powerbox provider parity: provider sessions (`newRequestSession`/`newOfferSession`/`fulfillRequest`), manifest APIs (provider-side ApiSession), create-new/offer providers, quality/specificity matching | P1 | M4-04a, M4-04b, M4-04c |
| `M17-13` | `M17-13-powerbox-cross-grain-offers-and-attenuation.md` | Cross-grain offers, persisted views, attenuated claims | P1 | M17-12 |
| `M17-14` | `M17-14-powerbox-share-cap.md` | Implement schema-faithful `SandstormApi.shareCap` revocable membrane | P1 | M17-12 |
| `M17-15` | `M17-15-identity-capability-handoff.md` | Hand Identity capability to app sessions; activity mentions resolve | P1 | M4-01, M4-06a |
| `M17-16` | `M17-16-open-connection-revocation.md` | Invalidate capabilities on already-open app connections | P1 | M4-03b |
| `M17-17` | `M17-17-multiview-keyring-model.md` | First-class per-view keyring rows/backfill and listing queries | P1 | M4-02b, M1-02a |
| `M17-18` | `M17-18-multiview-shell-and-sharing-ui.md` | Shell per-view grain list/tabs/rename/drop and labeled grain-level sharing from saved views | P1 | M17-17 |
| `M17-19` | `M17-19-api-session-and-webkey-compatibility.md` | Legacy ApiSession/WebKey capability compatibility over API tokens | P1 | M6-03a, M6-03b |
| `M17-20` | `M17-20-udp-ip-network.md` | UDP IpNetwork port capability with policy/audit/limits | P1 | M4-09a, M4-09b |
| `M17-21` | `M17-21-guest-account-conversion.md` | Guest conversion and explicit merge preserving grains/shares: CTA + sealed intent/pending cookies, guest id in provider auth state, `#/account/convert` + `/account/conversion*` JSON, DB merge helpers with target-wins permission-union conflicts | P1 | M2-03, M3-01, M3-02 |
| `M17-22` | `M17-22-spk-cli-core.md` | Self-contained spk CLI: init/keygen/listkeys/getkey/pack/verify/unpack | P1 | M3-04, M1-06 |
| `M17-23` | `M17-23-spk-dev-and-publish.md` | spk dev proxy, publish/query app-index workflow | P2 | M17-22, M6-01a |
| `M17-24` | `M17-24-admin-system-log-download.md` | Admin log download with single-use hashed tokens | P2 | M3-07b, M5-02 |
| `M17-25` | `M17-25-organization-admin-role.md` | Organization-scoped admin role and scoped org UI | P2 | M3-08 |
| `M17-26` | `M17-26-installer-bundle-uninstall-and-channels.md` | Signed self-contained bundle, install/uninstall, default update channel | P2 | M5-02, M5-05a, M5-05b |
| `M17-27` | `M17-27-alternative-init-service-support.md` | SysV/OpenRC service abstraction and logs fallback | P3 | M5-02, M17-26 |
| `M17-28` | `M17-28-arm64-sandbox-support.md` | ARM64 seccomp filter and architecture-neutral sandbox build | P2 | M6-06 |
| `M17-29` | `M17-29-parity-audit-and-close.md` | Reconcile docs/import parity/comparison and close M17 | P1 | M17-01..M17-28 |

Ordering notes:

- The identity-provider steps are independent after M3-04; run them in the
  listed order so shared provider conventions settle before SAML. M17-03
  depends on M17-01 only for provider conventions. `M17-01` is implemented
  (generic OIDC provider with lazy discovery/JWKS cache, PKCE, nonce in the
  sealed state cookie, issuer-scoped credentials, shell/signup buttons via the
  bootstrap `providers` list). `M17-02` is implemented (LDAP form login via a
  new optional `auth.FormProvider`, `go-ldap/ldap/v3`, mandatory TLS with the
  explicit insecure override and one startup warning, credentials keyed by DN
  with no password stored, migration 20 `groupRoleMap` with admin confirmation
  in `/admin/ldap`, per-login role refresh with the last-admin guard, audit
  actions `ldap.mapping.*`/`ldap.role`, legacy LDAP credential import).
  `M17-03` is implemented (SP-initiated SAML 2.0 at `/login/saml` with SP
  metadata at `/saml/metadata`, signed AuthnRequest, mandatory single signed
  assertion and request-id replay protection, lazy IdP metadata, shared
  `groupRoleMap` mappings with `saml.role`/`saml.config` audit rows, persisted
  SP signing key at `<localstatedir>/sandstorm/saml-sp.key`, legacy bare
  `services.saml.id` import with a login fallback). `M17-04` is implemented
  (inbound email addresses: four `INBOUND_*` settings, migration 21
  `mailboxes`/`mailMessages` with one-active-address unique index,
  `internal/server/database/mailboxes.go` queries, `internal/server/mail`
  storage/eviction helper, and owner JSON routes `GET
  /grain/{id}/mailbox` plus `/rotate`, `/enable`, `/disable` with CSRF; legacy
  import has no source mapping and `TestImportDoesNotCreateMailboxes` asserts
  empty tables). `M17-05` is implemented (go-smtp listener with STARTTLS and
  rate/size/recipient/session limits, MIME parsing with address-group and
  undisclosed-recipient support and envelope-sender recording, transactional
  storage rollback, unread activity rows, `HackEmailSession` receive delivery
  cached per grain, and session-authenticated `/grain/{id}/mail` fetch/read/
  delete routes; `INBOUND_SMTP_LISTEN`/`INBOUND_SMTP_TLS_*` and
  `INBOUND_MAIL_DOMAIN` are restart-required). `M17-06` is implemented (grain
  settings **Inbound email** panel with copy/rotate/disable-enable, accessible
  live status, owner-only policy, disabled-server explanation; `/admin/mail`
  status/counts/TLS diagnostics/last start-stop history and policy form for
  the enable flag and per-grain message/byte caps, audited as `mail.policy`;
  new `MailStats`/`LatestAuditForAction` queries). `M17-07` is implemented
  (Sandstorm-compatible grain backup format: `internal/server/main/
  grain_backup_format.go` detects `data/` + stream-framed metadata versus
  legacy `var/` + unframed metadata and rejects ambiguous/mismatched archives;
  `writeGrainBackupWithFormat` writes `data/` with deflate and a framed
  `GrainInfo`, the download route accepts `format=tempest|sandstorm` (default
  tempest, shell form sends `format=tempest`), and restore auto-detects the
  format; the legacy writer now always emits its `var/` root entry so empty
  sandboxes stay detectable; no SQL schema change, the M7-05a parity row and
  `doc/backup.md` were updated). `M17-08` is implemented (server-to-server
  grain transfers: migration 22 `transfers`/`transferGrains`,
  `internal/server/database/transfers.go`, `internal/server/main/transfers.go`
  with `/transfers/outgoing`, `/transfers/list`, `/transfers/backup/{grainId}`,
  `/transfers/incoming`, `/transfers`, `/transfers/{id}` and
  `/transfers/{incoming,outgoing}/{id}/cancel`; outgoing tokens stored only as
  SHA-256 hashes (shown once) and incoming remote tokens sealed under the
  session key; incoming downloads go through the SSRF-pinned transport, are
  bounded by `TRANSFERS_MAX_BYTES`, validated as Sandstorm-format backups and
  restored per grain, with missing apps refused per grain and temp/staging
  cleaned on failure; five live `TRANSFERS_*` settings added and documented;
  `doc/transfers.md` added). `M17-09` is implemented (grain transfer shell UI
  and admin policy: `#/transfers` shell page with a Transfers sidebar link for
  outgoing token creation with a once-only copyable token box, incoming
  source/token preview/select/confirm flow, per-grain progress with retry on
  failed grains and cancel, and history; `GET /transfers/outgoing/grains` and
  `POST /transfers/incoming/{id}/retry` reusing the sealed token, audited as
  `transfer.retry`; `enabled`/`offline`/`maxActive`/`allowPrivate` policy
  fields on `GET /transfers` and `GET /transfers/{id}`; `/admin/transfers`
  page editing the five live settings, showing active counts and the 20 newest
  failed grains plus failed transfers, one `transfer.policy` audit row per
  changed setting; `doc/transfers.md` updated). `M17-10` is implemented (grain
  standby lifecycle: `GRAIN_STANDBY_ENABLED`/`GRAIN_STANDBY_TIMEOUT` settings,
  migration 23 `grains.standbyTimeout`/`standbyDisabled` with
  `database.Tx.GrainStandby`/`SetGrainStandby`/`AllGrainStandby`, in-memory
  `standbyState` with injectable clock, a cancel/done sweep loop in
  `internal/server/main/standby.go`, suspension through `dropGrainRuntime` +
  `Wait` outside locks, wake-on-request via container start and web-session
  recreation, in-flight request tracking on app/API-token/scheduled-job/
  inbound-mail/powerbox paths, `StandbyStats` counters and a debug log;
  `doc/configure.md` and `env.sh.example` updated; the M7-05a parity row and
  `doc/migrate-from-sandstorm.md` row are added). `M17-11` is implemented
  (grain standby UI and settings: `GET`/`POST /grain/{id}/standby` for the
  owner or an admin through `settings.ParseStandbyOverride`/`FormatStandbyTimeout`
  and `Tx.SetGrainStandby`, a **Standby** section on the grain settings page
  with live Running/Asleep status, server defaults, timeout/disable override
  save and clear, and an admin link to `/admin/settings`; the `/admin/grains`
  limits form gained standby override fields with `grain.limits` audit detail
  and absent fields leave existing overrides untouched; `shellGrainDTO`
  `sleeping`/`running` filled from `grainRuntimeState`, `GET /shell/api/standby`
  polled alongside the activity poll and merged without reloading iframes,
  grain-list and open-tab state badges; `/admin/resources` Grain standby
  summary with running/asleep counts and last sweep result plus `asleep` row
  status, including sleeping grains without samples; no Wake action (R4
  fallback); `doc/configure.md` and `doc/troubleshoot.md` updated).
  `M17-12` is implemented (below). `M17-13` is implemented (below); the next
  free migration version is **27** (25 is `M17-17`'s keyring view columns, 26 is `M17-25`'s orgAdmins/auditLog.orgId).
  `M17-12` resolved choices (now in its
  step file; the
  `design_choices.md` handoff was applied and deleted): provider UI sessions
  through a new additive sealed `cookie.GrainSession.powerbox @4` purpose plus
  `POST /shell/api/powerbox/providers/session` and
  `/providers/{sessionId}/close` endpoints and the existing SSE stream
  (`powerboxFulfilled`); manifest `PowerboxApi` dispatch is provider-side only
  (in-process `ApiSession` capability wrapping the provider grain's
  `WebSession` with `X-Sandstorm-Api` and intersected `X-Sandstorm-Permissions`;
  consumer HTTP exposure deferred to M17-19); provider metadata read on demand
  from stored manifests and cached ViewInfo (no new table, migration, startup
  registry or install hook); shell-bridge JSON candidates carry
  kind/providerId/label/actionLabel/quality, with append-only `OfferInfo`
  fields `kind @6`, `providerId @7`, `quality @8` and no new `ExternalApi`
  method; one postMessage request (`rpcId`) yields at most one token reply
  (query list = disjunction) while a provider session may fulfill repeatedly
  for several request sessions; specificity elimination uses conservative
  syntactic implication over tags with quality order preferred > acceptable >
  unacceptable; sources are keyring, provider grains, create-new
  (`none`/`capability`), manifest APIs, and the existing network source, with
  identity/email/web-publishing omitted explicitly and documented; the offer
  modal gains a "Use with..." provider list and create-new with capability
  input is offered only from the offer flow. `M17-12` is implemented:
  `internal/common/powerbox/match.go` gained `QualityOrder`/specificity/
  `MatchDescriptorLists`/`MatchQuality`; `internal/server/main/powerbox_sources.go`
  builds choices from keyring grains (`matchRequests`/`matchOffers`), create-new
  actions, on-demand `sandstorm-http-bridge-config` `powerboxApis` and the
  network source; `powerbox_session.go` implements the sealed
  `PowerboxSession` purpose (`sessionId @5` added), `newRequestSession`/
  `newOfferSession` dispatch and `powerboxSessionCtxImpl.fulfillRequest`
  (single-use request entries, `powerboxFulfilled` SSE frames on the existing
  stream); `powerbox_provider_handlers.go` serves
  `/shell/api/powerbox/providers/session` and `/providers/{sessionId}/close`
  (provider grain, create-new, manifest-API and offer flows);
  `powerbox_api_session.go` wraps a provider `WebSession` as a provider-side
  `ApiSession` with per-call permission intersection and
  `X-Sandstorm-Api`/`X-Sandstorm-Permissions` headers; the shell bridge
  candidates carry kind/providerId/label/actionLabel/quality and
  `/offers/{token}/choices` serves the offer "Use with..." list; JS shell adds
  provider modal, offer choices, fulfilled-token delivery and close. Deviations
  recorded in the step's Implementation notes (notably BridgeConfig read from
  the on-disk `sandstorm-http-bridge-config`, `/_sandstorm-init` session URL,
  synchronous tokens for create-new/manifest-API flows, and unchanged API
  paths). `doc/powerbox.md`, `doc/develop/api-compat.md` and
  `doc/develop/shell-bridge.md` updated in the code commit.
  `M17-13` resolved choices (formerly in `design_choices.md`, now folded
  into `M17-13-powerbox-cross-grain-offers-and-attenuation.md`; the handoff
  was applied and deleted): cross-grain acceptance persists one grain-owned
  `sturdyRefs` row (`owner=T`, `grainId=S`, `objectId`, `label`, sealed fresh
  token, `attenuatedPermissions` = live grant cap at accept) with migration 24
  adding `sturdyRefs.attenuatedPermissions` and rebuilding
  `sturdyrefs_grain_object` as `UNIQUE(owner, grainId, objectId)`; no
  `keyringEntries` row is created for `T`; targets are owned live grains other
  than the offering grain and `targetGrainId` is valid only with add/save;
  delivery/restore uses append-only `SandstormApi.listAttachedCapabilities
  @12` + `AttachedCapability` fields `@0-@3` and cross-grain
  `SandstormApi.restore` through the source grain's `MainView`; claim
  attenuation is a `UiView` membrane with mask = `requiredPermissions`
  (empty/all-false = current behavior, over-broad masks including masks longer
  than cached ViewInfo permissions refused, live grant resolved per
  session-creating call, non-UiView caps gate-only, per-session
  `attenuatedCapRegistry` released on close/shutdown); transport adds
  `ExternalApi.acceptOfferInto @9` plus optional shell JSON `targetGrainId`
  and `owned` on `shellGrainDTO`, with a target picker built from owned live
  grains; no Sandstorm source mapping is recorded in the M7-05a parity table
  and `doc/migrate-from-sandstorm.md`.
- `M17-13` (cross-grain powerbox offers and claim attenuation) is implemented.
  Migration 24 adds `sturdyRefs.attenuatedPermissions` and rebuilds
  `sturdyrefs_grain_object` as `UNIQUE(owner, grainId, objectId)`;
  `ExternalApi.acceptOfferInto @9` and the shell `targetGrainId` field accept
  an offer into a caller-owned live grain as one grain-owned `sturdyRefs` row
  (`owner=T`, `grainId=S`, live grant as the permission cap, no keyring row);
  `SandstormApi.listAttachedCapabilities @12` + `AttachedCapability` and
  cross-grain `restore` deliver it through the `attenuatedUiView` membrane
  (live ∩ stored cap ∩ session cap, re-read each call, attachment row checked
  per call; revoked/dropped/expired rows and lost grants refuse); non-zero
  `claimRequest` masks use the same membrane for UiViews (over-broad masks are
  refused), empty/all-false masks keep the existing tied behavior, and
  `sessionCtxImpl.close`/`Shutdown` revoke the per-session membranes. The shell
  offer modal gains a target picker over owned live grains and `shellGrainDTO`
  carries `owned`. `M17-14` followed it (below). See `M17-13`'s
  Implementation notes.
- `M17-14` (SandstormApi.shareCap) is implemented using the recorded
  recommendations (formerly in `design_choices.md`, now folded into its step
  file and the handoff deleted): the schema `shareCap @2` has only `cap` and
  `displayInfo`, so `ShareCap` returns a generic in-memory forwarding membrane
  (`internal/server/main/sharecap.go`) plus a `SharingLink` whose petname is
  the folded display title (fallback grain title); dropping the link,
  connection/container teardown, grain trash/purge or owner change revokes the
  membrane (grain liveness/ownership re-checked per call); it is grain-owner
  scoped with `canCreateSharingLink` org-policy refusal and writes one
  `capability.share` audit row (actor owner, target grain id, detail folded
  title); it creates no grants/tokens/sturdyRefs, stores no plaintext token and
  is not persistent (no migration or importer/parity change). Tests are in
  `sharecap_test.go`; `doc/powerbox.md`, `doc/develop/api-compat.md` and
  `doc/roadmap.md` updated in the code commit. `M17-15` followed it (below).
  See `M17-14`'s Implementation notes.
- `M17-15` (Identity capability handoff) is implemented. No capnp append was
  needed: `identity.capnp` already has `UserInfo.identity @7 :Identity`. The
  session path builds the acting user's capability with the new
  `server.identityForProfile(accountID, profile, session)` (used by
  `getWebSessionWithOptions`' `fillUserInfo` for all three session
  constructors and by `ensureHackEmailSession`), and
  `copyUserInfoWithPermissions` forwards it through M17-13's attenuation
  membrane. `identityImpl` carries an `identitySession` revocation state that
  `sessionCtxImpl.Shutdown` revokes, so a capability the app kept refuses
  `getProfile` and is rejected by `SandstormApi.getIdentityId` and
  `accountIDForIdentity`; `accountProfile` now also returns
  `accounts.disabledAt` and a disabled account gets no identity on a new
  session. Activity `users[].identity` mentions of server-minted identities now
  resolve end to end (feed and digest); foreign, malformed and revoked
  identities are skipped. Tests are in `identity_handoff_test.go` (the five
  named in the step plus disabled-account, inbound-session and attenuated-
  session cases); RED proven by seven mutations. `doc/develop/api-compat.md`
  and `doc/roadmap.md` were updated in the code commit; no database schema
  change, so no importer mapping. `M17-16` followed it (implemented). See
  `M17-15`'s Implementation notes.
- `M17-16` (revoke capabilities on already-open connections) is implemented and
  was next in plan order once `M17-15` merged. `internal/server/main/capregistry.go`
  adds a per-server registry of `capLifecycle` entries keyed by grain, source
  grain, account, user session and saved object id, with an idempotent release
  handle; session contexts (including inbound mail sessions), tied/claimed
  capabilities, restored saved-view membranes (`revocableHook` around
  `SandstormApi.restore`), cross-grain attachment views, `shareCap` membranes
  and the session `Identity` capability register there and check their
  lifecycle on every call. Grant removal, logout/session revoke/revoke-all,
  account disable/delete and demo reset, saved-view drop/deleted/revoke,
  grain trash/purge and server shutdown call the shared
  `server.revokeCapabilities(filter)`, so the app's next RPC on an open
  connection returns a clear permission/revoked error instead of waiting for
  the connection to close or the 5s tie cache TTL. Session teardown sweeps only
  its own grain+session keys (a grant removal on one grain must not revoke the
  same user session's other grains); hooks hold an RWMutex read lock across
  forwarding so teardown cannot race an in-flight call. Deviations: the
  lifecycle stores a release handle rather than a strong `capnp.Client` (a
  strong ref would pin the server implementation after connection close);
  "openView/saved view" maps to restored saved views because `openView`
  returns no capability; subscription-handle cancellation stays per-observer
  and session teardown is the registry sweep; shell/bridge `ExternalApi`
  capabilities are not tracked (step scope is app connections); M17-17's
  optional shared registry was not built or reused by M17-17 (this registry
  remains available to later work). Tests are in `capregistry_test.go` (the six named tests plus an
  admin-disable case; the first uses a real in-process RPC connection and the
  suite passes under `-race`); RED proven by seven mutations. No schema
  change, so no importer mapping. `doc/develop/api-compat.md`,
  `doc/sharing.md` and `doc/roadmap.md` were updated in the code commit;
  **`M17-17` followed it (below); `M17-18` followed it (implemented below);
  `M17-19` followed it (implemented below); `M17-20` followed it (implemented
  below); `M17-24` followed and is implemented (below); `M17-25` followed and is implemented (below); `M17-27` followed and is implemented (below); `M17-29` closed M17 (below); `M18-01` is implemented (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below).**
  See `M17-16`'s Implementation notes.
- `M17-17` (multi-view keyring model) is implemented and was next in plan order
  once `M17-16` merged. Migration 25 adds `grainId`, `objectId`, `viewTitle`,
  `isRoot`, `createdAt` and `updatedAt` to `keyringEntries`, backfills them
  from each row's sturdyRef, creates a fresh `userkeyring` sturdyRef plus root
  keyring row for any grain whose owner has none (never for a non-owner), and
  adds the partial unique index on `(accountId, grainId, objectId)` for
  non-root rows. `KeyringView` gained account/owner/title/root/timestamps; one
  shared `listViews` query in `internal/server/database/queries_keyring.go`
  backs `ViewsForAccount`, `ViewsForGrain`, `View` (owner + permission set) and
  `RenameView` (non-root only), while `Views()`, `AllUiViews()` and
  `AllTrashedViews()` remain wrappers so the shell's one-row-per-grain summary
  is unchanged. `AttachGrain`/`AddView` write the new columns and keep
  idempotence; `PermanentlyDeleteGrain` still cascades all views and trashing
  hides them. Sharing stays grain/root-level, documented in `doc/sharing.md`.
  Import maps no per-view rows (each imported grain gets its owner root view);
  the `M7-05a` parity table and `doc/migrate-from-sandstorm.md` have the row,
  and `TestImportedKeyringRowsMapOrRecordNoMapping` covers it. Tests are the
  five named in the step (plus column, rename and trash assertions); RED proven by
  four mutations. `make build`, `./scripts/run-tests.sh` and
  `./scripts/doc-check.sh` pass; see `M17-17`'s Implementation notes.
  Next free migration version is **27**; `M17-18` followed it (implemented
  below); `M17-19` followed it (implemented below); `M17-20` followed it
  (implemented below); `M17-24` followed and is implemented (below);
  `M17-25` followed and is implemented (below); `M17-27` followed and is implemented (below); `M17-29` closed M17 (below); `M18-01` is implemented (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below).
- `M17-18` (multi-view shell list and sharing UI) is implemented and was next in
  plan order once `M17-17` merged. `cookie.GrainSession.viewId @5` carries a
  saved view id; `GET /shell/api/grains` keeps `grains`/`trashed` and adds
  `views` (root + saved views with `viewId`, `grainId`, `title`, `isRoot`,
  `appId`, `iconUrl`, non-nil `permissions`, `sharingScope: "grain"` and a
  freshly sealed per-view session token), built from `ViewsForAccount` plus
  synthetic roots for grant-only grains. `POST /shell/api/views/{id}/rename`
  and `/drop` manage the caller's keyring row only (root 400, foreign/unknown
  404, lost grant 403; drop revokes M17-16 capabilities and notifies
  `MainView.drop` only at zero refs). `getWebSessionWithOptions` resolves the
  live keyring view before the session cache, intersects its stored permissions
  with the live grant, and restores the saved `UiView` for `newSession`;
  root/powerbox sessions keep their path, mixed powerbox+ViewID fails closed.
  The shell keys tabs/focus/dom slots by view id (`#/view/<viewId>[/path]`,
  root `#/grain/<id>` unchanged), renders one list row per view with per-view
  Share/Rename/Drop actions and a live status line, and shows a grain-scope note
  in the share dialog opened via `#/share-grain/<grainId>?view=<viewId>` while
  sharing stays on the grain-id endpoints. Docs updated in the code commit
  (`doc/sharing.md`, `doc/ui-layout-vs-sandstorm.md`,
  `doc/develop/api-compat.md`, `doc/develop/shell-bridge.md`). Tests are the
  six named Go tests plus `TestShellOpenSavedViewRestoresCapability`, JS tests
  in `grains.test.js`/`sharing.test.js`/`router.test.js`/`open_grains.test.js`/
  `tabs.test.js`, and the session `ViewID` round-trip; RED proven by three
  mutations. No database schema change, so no importer mapping; next free
  migration version stays **27**. See `M17-18`'s Implementation notes.
- `M17-18` resolved choices (formerly in `design_choices.md`, now folded into
  `M17-18-multiview-shell-and-sharing-ui.md`; the handoff was applied and
  deleted): opening a saved view restores that saved `UiView` capability through
  an additive `cookie.GrainSession.viewId @5` field and a
  `MainView.restore(objectId)`-then-`newSession()` branch in
  `getWebSessionWithOptions` (root/powerbox sessions unchanged; foreign,
  dropped, trashed or mismatched views fail closed with 403); one tab per view,
  with root views keeping `#/grain/<grainId>`/grain-id tab keys and non-root
  views using `#/view/<viewId>` and view-id tab keys while iframe hosts and API
  calls use `grainId`; and sharing stays grain-level, with every view DTO
  reporting `sharingScope: "grain"` and the share dialog opened from a saved
  view showing a clear grain-scope note (documented in `doc/sharing.md`,
  `doc/ui-layout-vs-sandstorm.md` and `doc/develop/api-compat.md`). The grains
  payload keeps `grains`/`trashed` and adds a `views` array (root + non-root
  rows, icons from `/app-icon/<appId>/grain`, permissions, root marker, sealed
  per-view session tokens, synthetic roots for grant-only grains) plus
  `POST /shell/api/views/{id}/rename` and `/drop` (drop removes only the
  caller's keyring entry/sturdyRef, revokes M17-16 capabilities and notifies
  `MainView.drop` only at zero remaining refs; root rename/drop refused). No
  database migration; next free migration version stays **27**.
- `M17-19` (ApiSession and legacy WebKey compatibility) is implemented and was
  next in plan order once `M17-18` merged. API token sessions now ask
  `UiView.newSession` for the `ApiSession` session type with `ApiSession.Params`
  (`remoteAddress` from the real peer only under `X-Sandstorm-Passthrough:
  address`), use the package's `BridgeConfig.apiPath` as the session base path,
  and retry as `WebSession` with `basePath = "https://sandbox"` when the app
  refuses (matching Sandstorm's gateway). `API_TOKEN_LEGACY_AUTH` (new bool
  setting, default false, live) gates HTTP `Basic` (token as password) and the
  legacy `/.sandstorm-token/<token>/<path>` prefix on token hosts only; the
  presented token must match the host label and be host delivery, the prefix is
  stripped with the query preserved, the root host accepts neither form and no
  query-string token exists. Refused token calls write one `apitoken.denied`
  audit row (target = token's full sha256 hex when resolved, else empty; detail
  = reason + method + path; never the raw token). Consumer-side powerbox
  `ApiSession` exposure is implemented through `SandstormApi.save`/`restore`:
  `save` recognises a claimed `apiSessionImpl` by brand (including through the
  claim's `tiedHook`), records a `system.PlatformObjectId` struct (`magic` +
  per-capability nonce, appended in `internal/capnp/system.capnp`) in
  `sturdyRefs.objectId` and keeps the live client in a per-server registry keyed
  by nonce; `restore` returns it through a revocable membrane without calling
  `MainView.restore`; drop, grain revocation/teardown and server shutdown
  release it. Saved platform capabilities are live-only (not persistent across a
  restart). Deviations: no capnp token/grain-list/session endpoint was invented
  (upstream has none; token requests to `/_capnp-api` stay 404, now also after a
  stripped legacy prefix); the legacy form is Basic + path prefix rather than a
  query parameter; the WebSession fallback triggers on any app refusal (upstream
  catch-all) not only `Unimplemented`, so a real bridge without `apiPath` keeps
  working. Tests are the ten named in the step (`apitoken_apisession_test.go`)
  plus four platform save/restore tests (`platform_saved_test.go`); existing
  revoked/expired/disabled/permission-cap token tests cover the rest. No
  database migration. `doc/develop/api-compat.md`, `doc/powerbox.md`,
  `doc/configure.md` and `env.sh.example` were updated in the code commit.
  Next free migration version is **27**; `M17-20` followed it (implemented
  below); `M17-23` followed it (implemented below); `M17-24` followed and is
  implemented (below); `M17-25` followed and is implemented (below); `M17-27` followed and is implemented (below); `M17-29` closed M17 (below); `M18-01` is implemented (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below).
- M17-19 resolved choices (formerly in `design_choices.md`, now folded into
  `M17-19-api-session-and-webkey-compatibility.md`; the handoff was applied and
  deleted), all using the recorded recommendations: (1) implement Sandstorm's
  legacy HTTP WebKey transports plus the `ApiSession` session type rather than
  inventing a Tempest-only token-authenticated capnp endpoint; (2) make claimed
  powerbox `ApiSession` capabilities saveable/restorable through
  `SandstormApi.save`/`restore` so the real `sandstorm-http-bridge` bearer proxy
  flow works unchanged; (3) one live bool setting `API_TOKEN_LEGACY_AUTH`
  (default false) gating Basic + `/.sandstorm-token/` on token hosts only, with
  one `apitoken.denied` audit row per refusal and no query-string token; (4) the
  conditional capnp `ApiSessionService` schema question did not apply.
- `M17-20` (UDP support in the IpNetwork capability) is implemented and was
  next in plan order once `M17-19` merged. No capnp append was needed:
  `capnp/ip.capnp` already defines `IpRemoteHost.getUdpPort(portNum)` and
  `UdpPort.send(message, returnPort)`. `internal/server/main/ipnetwork_udp.go`
  adds the UDP relay: a `udpDialer` seam (`policyUDPDialer` resolves and
  policy-checks through M4-09a and binds an ephemeral wildcard socket of the
  pinned address's family), per grain/session limits (600 packets/min, 1 MiB/
  min, 20 open sockets), a server-managed socket registry keyed by
  grain/session/destination with a 64-datagram bounded receive queue, 60 s idle
  timeout and 65507-byte datagram cap, reply delivery to the app-supplied
  `returnPort` callback (10 s per callback), and userspace source filtering
  (`udpSourceMatches` drops anything not from the pinned destination). UDP
  writes `network.udp` audit rows (one per socket lifetime plus failure rows,
  same detail shape as `network.connect`, payloads never logged).
  `ipNetworkImpl` gained `sessionID` so each `UdpPort` registers with M17-16's
  revocation registry keyed by grain/account/session: grant removal, session
  revocation, account changes and shutdown close the socket and refuse the
  next send. `getUdpPort` validates port 0, the allowlist and the policy at
  creation. `server.Release` closes UDP sockets before the database closes.
  Deviations (in the step's Implementation notes): no capnp append; replies
  via `returnPort.send`; `network.udp` audit action; limit values are
  constants rather than settings; DNS pinned per socket with policy re-checked
  per datagram; `getUdpPort` validates at creation unlike `getTcpPort`;
  `fakeUDPDialer` test seam for loopback sockets. Tests are the six named in
  `ipnetwork_udp_test.go` (plus the updated `TestInvalidPortRejected`); RED
  proven by seven mutations. No database migration, so the importer and
  `M7-05a` table are unchanged; next free migration version stays **27**.
  `doc/develop/api-compat.md`, `doc/develop/sandbox.md`, `doc/hardening.md`,
  `doc/powerbox.md` and `doc/roadmap.md` were updated in the code commit.
  `M17-21` (guest account conversion and explicit merge) is implemented and
  was next in plan order once `M17-20` merged. It adds the sealed
  `tempest-convert-intent`/`tempest-conversion-pending` cookies (with
  `cookie.AuthState.guestAccountId @6` for provider redirects),
  `internal/server/database/convert.go` (`AccountIsAnonymous`,
  `PreviewAccountMerge` via a rolled-back savepoint, `MergeAccountResources`,
  `ConvertAnonymousAccount`, target-wins conflicts with permission unions) and
  the root-host JSON routes `/account/convert-intent`, `/account/conversion`,
  `/account/conversion/confirm`, `/account/conversion/cancel` (POSTs require
  `X-Tempest-CSRF`; pending cookie bound to the target session). All login
  paths (`completeLogin`/`loginWithInvite` returning the account id and
  `created`, `startSession` returning the account id, `loginWithCredential`
  returning the account id and `created`, LDAP/provider/SAML callbacks and
  signup with the checkbox) end in `finishLoginRedirect`. The shell gets the
  guest `guest-banner__keep` "Save your progress" CTA, `#/account/convert`,
  state actions/messages, router route, `en.json` keys and JS string-allowlist
  entries; the signup template adds the convert checkbox when a live guest
  session is present. Confirm commits the moves, the guest deletion and one
  `account.convert`/`account.merge` audit row in one transaction, then revokes
  the guest session ids in `session.Validator` and `revokeCapabilities`;
  cancel clears the pending cookie only. Deviations (in the step's
  Implementation notes): org conflicts report an empty `grainId` with the org
  name, guest-as-grantee-from-target grants are also dropped as self-grants,
  and published-site/notification-id collision branches are defensive because
  the existing unique index/PK make them unreachable today. Tests are the
  named and supporting tests in `internal/server/database/convert_test.go`
  and `internal/server/main/conversion_test.go` plus JS tests in
  `shell_view.test.js`/`account_pages.test.js`; RED proven by seven mutations.
  No database schema change, so the importer and `M7-05a` table are unchanged;
  next free migration version stays **27**. `doc/sharing.md`, `doc/users.md`,
  `doc/develop/shell-bridge.md` and `doc/roadmap.md` were updated in the docs
  commit. `M17-22` (spk CLI core) is implemented and was next in plan order
  once `M17-21` merged. `cmd/spk` ships the reference's local authoring
  commands (`init`, `keygen`, `listkeys`, `getkey`, `pack`, `verify`,
  `unpack`) with the reference help text and exit codes; the reusable logic
  lives in `pkg/exp/spk` (`InitOptions`/`RenderPkgDef`/`GenerateSchemaID`,
  `PackOptions`/`BuildPackage`/`Pack`/`FindHTTPBridge`, `Keyring.AppIDs`,
  `Key.WriteMessage`, and a shared `Verify`/`Unpack` `readAndVerify` path).
  `pack` builds the archive tree like Sandstorm's spk (special `dev`/`tmp`/
  `var`/`proc/cpuinfo`, synthesized manifest/bridge config/bridge binary,
  fileList + alwaysInclude recursive source-map merge) and signs via
  `PackInto`; `make build` builds `_build/spk`, `make install` links
  `<bindir>/spk`, and `make test-app` plus `TestDocsPackagingWalkthrough`
  prefer `_build/spk` over an external `spk` on `PATH`. Deviations (in the
  step's Implementation notes): `verify` prints the current Sandstorm JSON
  details by default rather than an app-id-only line; pkgdef evaluation still
  shells out to the external `capnp` compiler with `SANDSTORM_INCLUDE`/`-I`
  include dirs; packing resolves `sandstorm-http-bridge` from
  `SANDSTORM_HTTP_BRIDGE`, adjacent paths, `PATH`, or
  `/opt/sandstorm/latest/bin` instead of an install-home lookup; `-k` must
  name an existing keyring file; and `spk sign` is documented as nonexistent,
  with the legacy Sandstorm market signing limitation stated in
  `doc/develop/packaging.md`. Tests are the six named in the step plus the
  extra CLI/round-trip assertions; RED proven by two mutations. No database
  schema change, so the importer and `M7-05a` table are unchanged; next free
  migration version stays **27**. `doc/develop/packaging.md`, `doc/install.md`,
  `doc/develop/testing.md`, `doc/develop/ci.md` and `doc/roadmap.md` were
  updated. **`M17-23` followed it (implemented below); `M17-24` followed and
  is implemented (below); `M17-25` followed and is implemented (below); `M17-27` followed and is implemented (below); `M17-29` closed M17 (below); **`M18-01` is implemented (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below)** (`Depends on: M18-01, M18-05`; implemented).
- `M17-23` (spk dev, publish, and app-index query) is implemented.
  `pkg/exp/spk/dev.go` adds the local dev runner behind `spk dev`: it resolves the manifest
  command's sandstorm-http-bridge wrapper, refuses executable paths outside the
  package definition's directory (lexical and symlink), starts the app with the
  manifest's exact environment, and serves a loopback-only proxy that injects
  mock identity/permission headers and filters `X-Sandstorm-*` headers through
  the existing `web-session.capnp` context/response whitelists.
  `pkg/exp/spk/index.go` adds `spk publish` (packs via `BuildPackage`, dry-run by default,
  uploads with `--yes` or an explicit token via `POST <base>/upload` +
  `Authorization: Bearer`, token from env or a 0600 file, HTTPS with same-host
  redirects only, 64 KiB response cap, token redaction, SSRF policy with
  `--allow-private-network` opt-in and pinned resolved-address dialing) and
  `spk query` (Tempest signed index or legacy `sandstorm-market` index from
  HTTPS or `--mirror-dir`, Ed25519 key verification, 10 MiB cap, 30 s timeout,
  same policy). `internal/server/market` exports `ParseSignedIndex` and
  `ParseSandstormMarketIndex`; `cmd/spk` gets `dev`/`publish`/`query` commands,
  help text and signal-aware `runContext`; `scripts/doc-check.sh` prefers
  Tempest's `_build/spk` and knows `query`. Deviations (in its Implementation
  notes): dev mode emulates the bridge headers without running the real bridge
  or sandbox APIs, source-map paths outside the pkgdef directory are not
  followed, publish implements only the documented `/upload` step and no
  status protocol, query reads index JSON (not the submission service), the
  CLI carries its own SSRF guard, and the command is named `query` (no
  `list`). Tests: the six named tests plus dev path/refusal, query signed/
  legacy/mirror/policy, publish redirect and CLI dev tests; RED proven by seven
  mutations. No database schema change, so `import.go`/`M7-05a` untouched;
  `doc/develop/packaging.md` updated in the code commit.
- `M17-24` (admin system-log download with single-use tokens) is implemented.
  `internal/server/main/systemlog.go` serves `GET /admin/logs` (warning and a
  CSRF form), `POST /admin/logs/token` (admin + CSRF, 10/minute per admin,
  audited `log.token`, 303 to the download URL) and
  `GET /admin/logs/download/{token}` (requireAdmin, single-use sha256-hashed
  128-bit token bound to account + session, 5-minute TTL, max 32 entries,
  concurrency cap 4, audited `log.download`, 404 for any invalid/expired/
  foreign token, token consumed before reading). The log source prefers
  `journalctl -u tempest -n 1000 --no-pager --output=short-iso` (10 s timeout,
  tail buffer) and falls back to a new in-memory stdout ring (`Main` wires the
  logger through `io.MultiWriter`; `Config.SystemLogRing`), bounded to 1000
  lines / 256 KiB by `boundSystemLog` (the tail, starting on a line boundary).
  `doc/troubleshoot.md`, `doc/configure.md` and `doc/develop/api-compat.md`
  were updated in the code commit. Deviations (in its Implementation notes):
  the step's "existing service/log helper" did not exist, a dedicated
  `/admin/logs` page was added, binding is account + session, and the 32-entry
  cap is extra. All five named tests plus a concurrency test pass; RED proven
  by eight mutations. No schema change, so `import.go`/`M7-05a` are untouched;
  next free migration version stays **27**. **`M17-25` followed and is
  implemented (below); `M17-27` followed and is implemented (below); `M17-29` is next in plan order** (`Depends on: M17-01..M17-28`; all implemented).
- `M17-25` (organization-scoped administration) is implemented and was next in
  plan order once `M17-24` merged. Migration 26 adds the `orgAdmins(orgId,
  accountId, createdAt)` designation table and `auditLog.orgId` (plain id, no
  FK, default `''`); an account may administer several orgs and a server admin
  keeps full access. `internal/server/database/orgs.go` adds `AddOrgAdmin`,
  `RemoveOrgAdmin`, `IsOrgAdmin`, `OrgsAdministeredBy`, `OrgAdmins` and
  `ReaddOrgMember` (`ErrOrgMemberNotVerified`); `DeleteOrg` and `DeleteAccount`
  clean up `orgAdmins`; `ListAuditForOrgs` filters the audit view.
  `canAdminOrg(tx, account, orgID)` and `requireOrgAdmin` guard
  `/admin/orgs`, `/admin/orgs/{id}` and `/admin/audit`, with every mutation
  re-checking `canAdminOrg` through `authorizeOrgRoute`. Org admins can edit
  ToS/privacy, outside-collaboration policy and branding, list/remove/readd
  members (readd requires a verified login email at the org domain), see only
  their orgs and their orgs' audit rows; name/domain changes, create/delete,
  org-admin designation (`POST /admin/orgs/{id}/admins` and
  `.../admins/{accountId}/remove`), server roles, apps and settings remain
  server-admin only. All org mutations audit through `writeOrgAudit` with
  `auditLog.orgId` plus `org=<id>` in the detail. Removing an org admin deletes
  only the designation. No Sandstorm org-admin source exists, so the importer
  maps none (Counts gained `OrgAdmins=0`, `TestImportOrganization` asserts it)
  and the `organizations` row in `M7-05a`/`doc/migrate-from-sandstorm.md`
  records "server admins only after import". Next free migration version is
  **27**. All six named tests plus database/import coverage pass; RED proven
  by four mutations. `doc/users.md` updated in the code commit; `make build`,
  `./scripts/run-tests.sh` (one pre-existing TempDir-cleanup flake in
  `TestShellNotifications`, passes standalone) and `./scripts/doc-check.sh`
  pass. See `M17-25`'s Implementation notes.
- `M17-26` (self-contained installer bundle, uninstall, and update channels) is
  implemented and was next in plan order once `M17-25` merged. A host-testable
  `internal/server/bundle` package (`bundle.go`, `unit.go`) builds/verifies the
  signed `.tar.zst` bundle, lays a fresh install into a prefix, runs the M5-05b
  swap on `--upgrade`, writes `<prefix>/bundle-install.json`, and uninstalls
  only recorded paths (refusing a source-install tree, never deleting a newer
  version directory, keeping data unless `--yes`/`--purge`). `make bundle`
  (`internal/make/bundle.go`) writes
  `_build/tempest-<version>-bundle.tar.zst` plus the sibling signed
  `update.Manifest`-shaped `tempest-<version>-bundle.json` and detached `.sig`;
  `tempest install --bundle ...` and `tempest uninstall ...`
  (`cmd/tempest/bundle.go`) are the CLI. `capnp/settings.capnp` appends
  `UPDATE_CHANNEL`/`UPDATE_MANIFEST_URL`; `internal/server/update` gains
  channel/URL resolution (`ResolveChannel`, `ResolveManifestURLSetting`,
  `TEMPEST_UPDATE_CHANNEL`/`TEMPEST_BUILD_DEFAULT_CHANNEL`), the
  `TEMPEST_TRUSTED_KEYS`/`TEMPEST_BUILD_TRUSTED_KEYS` fingerprint allowlist in
  `ReleaseKey`, `ApplyOptions.ArchivePath` for local bundle upgrades, and
  `VerifyArchiveSHA256`/`ExtractVerified`. `check-update`/`update` print the
  channel, manifest URL and key fingerprint. `ldflagsFor` now stamps
  `pinnedReleaseKey` only with `TEMPEST_BUILD_MANIFEST_URL` and adds the two
  new pins. Deviations (in its Implementation notes): local manifest `url` is
  the archive file name, bundle validation allows non-semver versions such as
  `dev` while upgrade stays semver-gated, `make bundle` treats the release-key
  env vars as a private signing key (`ARGS=--sign` requires one; unsigned
  bundles are refused by install), the unit/env example ship as placeholders
  rendered at install, `doc/plan-steps` is excluded from the bundle docs tree,
  unprivileged install skips chown/setcap with warnings, and a successful
  upgrade refreshes the ownership manifest. No database schema change, so
  `import.go`/`M7-05a` are untouched; next free migration version stays **27**.
  All six named tests plus `TestBundleUpgradeSuccessUpdatesOwnership` and
  `TestInstallUninstallCommandsUseTempPrefix` pass; `make build`,
  `./scripts/run-tests.sh -count=1 -timeout 30m` and `./scripts/doc-check.sh`
  pass, and a signed-bundle temp-prefix install/uninstall smoke ran without
  starting a service. `doc/install.md`, `doc/upgrade.md`, `doc/configure.md`,
  `README.md` and `env.sh.example` were updated in the code commit. Bundle
  install/upgrade is still systemd-only (recorded in the docs); `M17-27`
  followed and added the sysvinit/OpenRC service abstraction and
  `tempest install-service`. **`M17-29` closed M17 (below); `M18-01` is
  implemented (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below)** (`Depends on:
  M18-01, M18-05`; implemented). See `M17-26`'s Implementation notes.
- `M17-27` (alternative init and service management) is implemented.
  `cmd/tempest/service.go` adds the `initService` abstraction with systemd,
  sysvinit, OpenRC and no-service implementations: selection prefers systemd
  when `/run/systemd/system` exists, otherwise a configured
  `/etc/init.d/tempest` script (OpenRC when `/run/openrc` exists, else
  sysvinit), else an actionable no-service error naming
  `tempest install-service`. systemd behavior/flags are unchanged. Service
  templates live in `internal/server/bundle/unit.go`
  (`SysvinitScriptTemplate`, `OpenRCServiceTemplate`, `RenderServiceTemplate`)
  with `@USER@`/`@GROUP@`/`@BINDIR@`/`@LOGFILE@` placeholders; `make install`'s
  `--with-sysvinit` now shares the sysvinit template (its args were corrected
  to `serve` and stdout/stderr goes to the log file via
  `start-stop-daemon --output`). `tempest install-service --type
  systemd|sysvinit|openrc` renders the selected template, refuses to overwrite
  an unowned file without `--force`, and records the path in
  `<prefix>/service-install.json`; `tempest uninstall` removes only recorded
  service paths (`bundle.Uninstall` works from that manifest even without
  `bundle-install.json`). `logs` still prefers journalctl when systemd is
  selected and journalctl is on PATH, else prints a bounded (last 64 KiB,
  line-aligned) tail of the configured log file (default
  `<prefix>/var/sandstorm/tempest.log`, `--log-file`/`TEMPEST_LOG_FILE`
  override). No schema change, so `import.go`/`M7-05a` are untouched. Tests
  are the five named in the step (`TestServiceSelectsSystemdThenSysvinit`,
  `TestServiceMissingInitGivesActionableError`,
  `TestInstallServiceWritesOwnedTemplateAndUninstallRemoves`,
  `TestServiceStartStopStatusDispatch`, `TestLogsFallbackBoundAndReadable`)
  in `cmd/tempest/service_test.go`; RED proven by three mutations (selection,
  unowned-overwrite guard, log tail bound). Docs `doc/install.md` (comparison
  and non-systemd cgroup-limits caveat), `doc/upgrade.md`,
  `doc/troubleshoot.md`, `doc/index.md` and `doc/roadmap.md` were updated in
  the code commit.
  `tempest update`/bundle `--upgrade` remain systemd-only (documented).
  `make build`, `./scripts/run-tests.sh` and `./scripts/doc-check.sh` pass.
  **`M17-29` closed M17 (below); `M18-01` is implemented (below); `M18-02` is
  implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below)** (`Depends on: M18-01, M18-05`;
  implemented). See `M17-27`'s Implementation notes.
- `M17-28` (ARM64 sandbox support) is implemented and was next in plan order
  once `M17-27` merged. `c/filter-common.h` holds the shared seccomp policy
  with `__NR_*` names and `#ifdef` guards for legacy syscalls absent on arm64;
  `c/filter-x86_64.s` uses `<sys/syscall.h>` and `c/filter-arm64.s` uses
  `c/arm64-syscalls.h` (arm64's `__ARCH_WANT_*` options over the kernel
  `asm-generic/unistd.h`). `gen-clean-h --arch` emits `AUDIT_ARCH_NATIVE`
  (`AUDIT_ARCH_X86_64` or `AUDIT_ARCH_AARCH64`) and rejects unsupported/
  big-endian hosts; `c/Makefile` accepts `ARCH=x86_64|aarch64`, supports
  `BUILD_DIR`, uses `HOSTCC` for the host-run generator, and refuses other
  architectures. The generated x86_64 filter is byte-identical to the pre-step
  output; the launcher gained compile-time arch/endianness guards.
  `internal/make/filter_test.go` adds a classic-BPF interpreter with
  `TestSandboxFilterArchGuard`, `TestSandboxFilterAllowsExpectedBaselineSyscalls`
  and `TestSandboxPolicyDeniesExpectedSyscalls` over both generated filters,
  plus `TestArm64SyscallNumbersMatchNativeHeader` (arm64 hosts only) and
  `TestArm64LauncherCrossCompile`; RED proven by two mutations.
  `TestUnsupportedArchFailsBuild` now accepts arm64 and rejects riscv64.
  `scripts/check-arm64-build.sh` / `make cross-check` (in `make check`) run
  both filter tests and cross-compile the launcher when
  `aarch64-linux-gnu-gcc` is available; `scripts/ci-install-tools.sh` maps
  amd64/arm64 tool archives and skips the x86_64 Sandstorm bundle on arm64.
  Deviations (in its Implementation notes): arm64 table via an asm-generic
  wrapper instead of a cross libc, Go BPF interpreter instead of a privileged
  kernel load, no new modern syscalls (equivalence only), and no privileged
  ARM64 run because this host has neither an ARM64 kernel nor a cross compiler
  (the gate reports that skip explicitly). Docs `doc/install.md`,
  `doc/hardening.md`, `doc/develop/ci.md`, `doc/develop/sandbox.md`,
  `README.md` and `doc/roadmap.md` were updated in the code commit. No schema
  change, so `import.go`/`M7-05a` are untouched; next free migration version
  stays **27**. `make build`, `./scripts/run-tests.sh -count=1`,
  `./scripts/check-arm64-build.sh` and `./scripts/doc-check.sh` pass.
- `M17-29` (parity audit and milestone close) is implemented and closed M17.
  It reconciled `doc/roadmap.md`, `doc/develop/api-compat.md`,
  `~/Documents/projects/tempest_plan.md` and this index against the tree; all
  `M17-01`..`M17-28` are implemented. No production code or schema change;
  next free migration version stays **27**. **`M18-01` is implemented
  (below); `M18-02` is implemented (below); `M18-03` is implemented (below); `M18-04` is implemented (below); `M18-05` is implemented (below); `M18-06` is implemented (below)** (`Depends on: M18-01, M18-05`;
  implemented).
- Inbound mail is split into data, delivery, and UI; `M17-04`, `M17-05` and
  `M17-06` are merged, so the inbound-mail surfaces are complete.
- Transfers depend on the Sandstorm backup format; do not ship the protocol
  before the reader/writer and format detector exist.
- Powerbox create-new/publish is the shared prerequisite for cross-grain
  attenuation and shareCap; Identity handoff and open-connection revocation are
  independent of powerbox and can run in parallel with it.
- Multi-view data must land before the shell rows. The final audit step depends
  on every M17 feature step, including the optional lower-priority packaging
  and architecture steps; if a step is deferred, record it honestly in M17-29
  rather than marking the milestone complete.
- The M17 design choices were applied to the step files before
  implementation (the `design_choices.md` handoff was deleted). Non-default
  answers: inbound mail delivers both the notification/fetch route and the
  `HackEmailSession` capability (M17-05; the capability is receive-only and
  read/delete use session-authenticated endpoints); grain standby treats only
  in-flight requests as busy, not idle open tabs (M17-10); powerbox `M17-12`
  covers full Sandstorm provider-schema parity in one step with the resolved
  choices in its step file and the ordering note above; and the `spk` docs
  must state Tempest cannot sign apps for the legacy Sandstorm market
  (M17-22/M17-23). All other questions use the recorded recommendation.
  Update this note or the step files if a later decision changes one of
  these. M17-09 used the recorded recommendations: retry via
  `POST /transfers/incoming/{id}/retry` reusing the sealed token, policy
  fields on the list/detail responses, `GET /transfers/outgoing/grains`, a
  `/admin/transfers` page mirroring `/admin/mail`, and expiry shown as
  `expiresAt` with cancel only.
- `M17-21` resolved choices (formerly in `design_choices.md`, now folded into
  `M17-21-guest-account-conversion.md`; the handoff was applied and deleted),
  all using the recorded recommendations: an explicit "Save your progress" CTA
  in the shell guest banner and guest account notice sets a sealed 15-minute
  `tempest-convert-intent` cookie via `POST /account/convert-intent`; same-site
  logins (dev, email-token POST, LDAP form, invite signup checkbox) read that
  cookie plus the live guest session cookie, while redirect providers copy the
  server-read guest account id into the sealed `cookie.AuthState.guestAccountId
  @6` field at `beginAuth`/`beginFormAuth`. After any successful login with
  guest intent the server writes a sealed 15-minute
  `tempest-conversion-pending` cookie (`guestAccountId`, `targetAccountId`,
  `targetCreated`, `issuedAt`) and redirects to `/#/account/convert`. The
  confirmation is the shell route `#/account/convert` backed by
  `GET /account/conversion` (mode, move counts, per-grain conflicts) and
  `POST /account/conversion/confirm|/cancel`, with the POSTs requiring
  `X-Tempest-CSRF`; Cancel keeps the target login, leaves the guest untouched,
  and clears the pending cookie. Merge policy: target wins; duplicate keyring
  entries/grants union their `t`/`f` permission strings and drop the guest
  duplicate (and its userkeyring sturdyRef); a guest grant whose grantee is the
  target is dropped; duplicate org membership keeps the target row including
  `removedAt`; guest private packages move to the target; published-site and
  notification-id collisions keep the target row and report a conflict. Every
  account-scoped row moves (grains, keyring entries + userkeyring sturdyRefs,
  grants both directions, org members, packages, API tokens, activity, ongoing
  notifications, published sites, transfers) and attribution columns
  (`auditLog.actorId`, `settings.updatedBy`, `groupRoleMap.confirmedBy`,
  `invites.createdBy`/`usedBy`) are re-attributed, all in one transaction via
  `database.PreviewAccountMerge`/`MergeAccountResources`/`ConvertAnonymousAccount`.
  Explicit merge is allowed into any live enabled named target including
  admins (target role never changes; new accounts get the existing login
  flow's role); disabled accounts are refused. After moving rows the same
  transaction deletes the guest via the existing `DeleteAccount` conventions (no
  tombstone), guest session ids are collected first and then `MarkRevoked` and
  passed to `revokeCapabilities` after commit, and one audit row
  (`account.convert` when the login created the target, `account.merge`
  otherwise; actor=target, target=guest id, counts detail) is written in the
  transaction. No database schema change (next free migration version stays
  **27**) and no legacy-import mapping.

## M18 Database concurrency and observability

Added 2026-12-30 from an architecture and performance review of Tempest's
SQLite usage at commit `09a73b8` (compared with Sandstorm's MongoDB-backed
shell). SQLite remains the chosen engine: Tempest is a single-process,
single-host self-hosted server whose database is the metadata/control plane,
while grain app data lives in each grain's sandbox filesystem. MongoDB is
rejected (it would reintroduce document-drift, lose relational integrity, and
add a daemon to the flat single-binary install). PostgreSQL is the eventual
escape hatch only if Tempest gains multi-node or high-write multi-tenant
hosting; these steps fix the concrete SQLite concurrency issues and keep the
database layer portable so that port stays mechanical.

Cross-cutting rules:

- Keep the engine and dependencies unchanged; no new database driver or
  daemon in this milestone.
- All new SQL stays inside `internal/server/database`; handlers pass
  transactions/contexts, never raw connections. Do not read settings or open
  a second connection while holding a transaction.
- Write transactions use the M18-01 immediate path
  (`BeginWriteTx`/`BeginWrite`, `RetryWrite`); read transactions keep
  deferred `BeginTx`/`Begin`. Periodic maintenance work batches its writes
  (M18-02); user-visible atomic mutations (legacy import, account merge)
  stay single-transaction.
- Schema changes follow the legacy import parity rule below. M18-03 adds
  migration **27** (indexes only, next free becomes **28**); no other M18
  step changes the schema and no step adds an import mapping.
- New operator output/metrics follow the existing `tempest stats` control
  socket and `doc/troubleshoot.md` documentation; no `/metrics` HTTP
  listener and no new settings entry.
- Tests requiring concurrent connections or background loops use a
  file-backed temp database (the `:memory:` pool is one connection).

| Step | File | Work | Priority | Depends on |
|---|---|---|---|---|
| `M18-01` | `M18-01-immediate-write-transactions-and-busy-retry.md` | Immediate write transactions, writer handle, `database.IsBusy`, uniform `RetryWrite`, convert write handlers | P1 | M0-02, M5-03 |
| `M18-02` | `M18-02-chunk-bulk-write-transactions.md` | Batched disk-quota writes and bounded purge deletes; keep import/merge atomic | P1 | M18-01 |
| `M18-03` | `M18-03-missing-indexes-and-query-plans.md` | Migration 27 indexes for owner/trash/grain-deletion queries plus EXPLAIN QUERY PLAN gate | P1 | M18-01 |
| `M18-04` | `M18-04-audit-log-retention-purge.md` | One-year audit log retention purge using bounded deletes | P2 | M18-02 |
| `M18-05` | `M18-05-database-contention-metrics.md` | Database pool/transaction/busy/WAL metrics in `resourcemon` snapshot, `tempest stats`, Prometheus | P2 | M18-01 |
| `M18-06` | `M18-06-sqlite-dialect-quarantine-and-portability-notes.md` | `doc/develop/database.md`, helper consolidation, driver/SQLite-token gate test | P2 | M18-01, M18-05 |

Ordering notes:

- Run the steps in numeric order. M18-01 settles the write-transaction and
  retry API the later steps build on (M18-02 uses `BeginWriteTx` for batches;
  M18-05 instruments those transaction paths; M18-06 gates the resulting
  driver surface). M18-03 and M18-05 depend only on M18-01, so they can run
  in parallel if needed. `M18-03` added migration 27 (indexes only), so the
  next free migration version is now **28**.
- Out of scope for M18: switching engines (MongoDB or PostgreSQL), adding a
  replication/HA layer, changing the `:memory:` test setup, adding retention
  setting knobs to `capnp/settings.capnp`, or adding an HTTP metrics
  endpoint.

### M18 implementation notes

- `M18-01` (immediate write transactions and busy retry) is implemented.
  `database.DB` gains a single-connection `writeDB` handle opened with
  `_txlock=immediate` for file databases (`InitDB` discovers the file with
  `PRAGMA database_list`; the existing handle stays for in-memory databases),
  plus `BeginWriteTx`/`BeginWrite`, `IsBusy`, and `RetryWrite` (five attempts,
  10/20/40/80 ms backoff, context cancellation). `storeSavedObject` now uses
  `RetryWrite`, `isSQLiteBusy` and the `go-sqlite3` import left `servermain`,
  and write handlers/helpers across `internal/server/main`, `mail`, the CLIs
  and e2e harness use the immediate path; read-only transactions stay
  deferred. The full conversion audit and the database migration-runner note
  are in the step's Implementation notes. No schema change: next free
  migration version is **28** (after `M18-03`'s migration 27). New tests are
  `TestBeginWriteTxAcquiresWriteLockBeforeRead`,
  `TestRetryWriteRetriesBusyAndStopsOnContextCancel`,
  `TestRetryWriteDoesNotRetryNonBusyError`,
  `TestBeginWriteTxOnMemoryDatabase`,
  `TestStoreSavedObjectConcurrentSavesReturnSameToken`, plus `TestIsBusy` and
  `TestSQLiteDSNWriterKeepsSettings`. `M18-06` is implemented (below), the last planned step of M18; `M19-01` is now implemented (below); no planned steps remain (`M6-04` stays
  conditional and unscheduled).
- `M18-02` (bounded bulk write transactions) is implemented. Periodic
  maintenance writes now commit in bounded batches, each in its own
  `RetryWrite`/`BeginWriteTx` transaction: the disk-quota pass stores at most
  `diskQuotaWriteBatchSize` = 100 grains per transaction with project-id
  allocation inside the same transaction (`WriteGrainDiskBatch`) and its
  filesystem quota work after commit, using the `onDiskQuotaBatch` and
  `writeGrainDiskBatch` seams. Retention deletes use
  `purgeDeleteBatchSize` = 1000 with database batch helpers
  (`DeleteActivityBeforeBatch`, `DeleteSessionsRevokedBeforeBatch`,
  `DeleteRevokedSitesBeforeBatch`, `DeleteFinishedTransfersBeforeBatch`,
  rowid-subquery `LIMIT`) looped by `purgeInBatches` with the `onPurgeBatch`
  seam; published-site and finished-transfer deletes were bounded too and the
  transfer expiry `UPDATE` stays one transaction. Legacy import and account
  merge remain single-transaction; the rule is in the database package doc
  comment and in `doc/develop/database.md` (added by `M18-06`). No schema change:
  next free migration version is **28** (after `M18-03`'s migration 27). New tests are
  `TestWriteGrainDiskBatch`,
  `TestDeleteActivityBeforeBatchRespectsLimitAndCutoff`,
  `TestDeleteSessionsRevokedBeforeBatch`, `TestDeleteRevokedSitesBeforeBatch`,
  `TestDeleteFinishedTransfersBeforeBatch`,
  `TestMeasureGrainDisksWritesInBoundedBatches`,
  `TestDiskQuotaBatchFailureContinuesWithRemainingBatches`,
  `TestPurgeActivityDeletesInBoundedBatches` and
  `TestPurgeSessionsDeletesInBoundedBatches`; RED proven by four mutations.
  `M18-06` is implemented (below), the last planned step of M18; `M19-01` is now implemented (below); no planned steps remain (`M6-04` stays
  conditional and unscheduled).
- `M18-03` (missing indexes and query-plan gate) is implemented. Migration
  27 creates `grains_owner(ownerId, id)`, partial
  `grains_deletedAt(deletedAt) WHERE deletedAt IS NOT NULL`,
  `activity_grain(grainId)`, `scheduledJobs_grain(grainId)` and
  `sturdyRefs_grain(grainId)`. Schema version on fresh and upgraded databases
  is 27; the next free migration version is **28**. `query_plan_test.go`
  seeds 600 rows per table, runs `ANALYZE` on the temp database, and asserts
  the admin owner queries, the trash-purge scan, the activity/scheduledJobs
  deletes and the sturdyRefs by-grain lookups use their indexes without a
  table `SCAN` or `TEMP B-TREE`; `migrations_test.go` covers the fresh v27
  schema and the v26-upgrade/idempotency path. RED proven by removing each of
  the five `CREATE INDEX` statements in turn. Deviation: the real
  grain-deletion `DELETE FROM sturdyRefs WHERE grainId = ? OR (ownerType =
  'grain' AND owner = ?)` still scans (the OR's owner branch is unindexable
  and the partial unique index needs `objectId IS NOT NULL`), so the test
  asserts the index-using sturdyRefs forms and the query is unchanged. See
  the step's Implementation notes. `M18-06` is implemented (below), the last planned step of M18; `M19-01` is now implemented (below); no planned steps remain (`M6-04` stays
  conditional and unscheduled).
- `M18-04` (audit log retention purge) is implemented. `auditLogRetention =
  365 * 24 * time.Hour` (fixed, not configurable) lives in
  `internal/server/main/purge.go`; `database.Tx.DeleteAuditLogBeforeBatch`
  deletes at most a limit of rows with `at < cutoff.Unix()` using the M18-02
  rowid-subquery pattern, and `purgeAuditLogBefore` loops it through
  `purgeInBatches("audit log", ...)` with `purgeDeleteBatchSize` (error log
  `purging audit log`, success log `Purged old audit log rows`, `onPurgeBatch`
  kind `"audit log"`). The hourly loop body was extracted into
  `(*server).purgeOnce(now)`, which calls
  `purgeAuditLogBefore(now.Add(-auditLogRetention))`. `doc/users.md` documents
  the one-year retention. No schema change: next free migration version stays
  **28**. New tests: `TestDeleteAuditLogBeforeBatchRespectsLimitAndCutoff`,
  `TestPurgeAuditLogBeforeDeletesOnlyExpiredRows`,
  `TestPurgeLoopIncludesAuditLogRetention` and
  `TestPurgeAuditLogBeforeStopsOnErrorAndKeepsEarlierBatches`; RED proven by
  four mutations. Header correction: `Blocks: M18-05` was wrong (M18-05 depends
  only on M18-01) and now reads `Blocks: nothing`. `M18-06` is implemented
  (below), the last planned step of M18; `M19-01` is now implemented (below); no planned steps remain (`M6-04` stays
  conditional and unscheduled).
- `M18-05` (database contention metrics) is implemented and was next in plan
  order once `M18-01` merged. `internal/server/database/dbstats.go` adds
  `DBStats` and the per-DB atomic counters; `DB.Stats()` merges them with
  `sqlDB.Stats()`/`writeDB.Stats()` and the `<path>-wal` size (0/
  `walAvailable=false` for in-memory or missing files). `Tx` records commit/
  rollback counts, durations and busy errors with `ErrTxDone` dedupe;
  `InitDB` discovers the path once for `openWriteHandle` and the stats value.
  `resourcemon.Snapshot` gains top-level `database` (mirror struct mapped in
  `resources.go`; zero server gives `available:false`), Prometheus appends a
  `tempest_db_*` block after the interface metrics (omitted when unavailable;
  plain-decimal seconds), and `tempest stats` prints a `Database:` table
  section. `doc/troubleshoot.md` documents the fields and interpretation. No
  schema change: next free migration version stays **28**. New tests:
  `TestDBStatsTracksWriteAndReadTransactions`, `TestDBStatsCountsBusyErrors`,
  `TestDBStatsWALBytesFromFileDatabase`, `TestDBStatsPerDatabase`,
  `TestOpenExistingSQLStatsSafe`, `TestPrometheusEmitsDatabaseMetrics`,
  `TestCLIStatsTablePrintsDatabaseSection`,
  `TestSnapshotIncludesDatabaseSection`; RED proven by six mutations. Six
  numbered deviations (flags beyond R1, busy counted at tx sites not in
  `IsBusy`, pooled reader+writer stats, duration includes rolled-back writes,
  extra Prometheus series + gauge-typed wait count, mirrored struct) are in
  the step's Implementation notes. `M18-06` is implemented (below), the last
  planned step (`Depends on: M18-01, M18-05`; implemented).
- `M18-06` (SQLite dialect quarantine and portability notes) is implemented.
  `doc/develop/database.md` covers the architecture, transaction rules, the
  dialect inventory with file/helper references, test-database guidance and
  the engine-porting checklist; it is linked from `mkdocs.yml` and
  `doc/develop/testing.md`, and the `database` package doc comment points at
  it. Both `VACUUM INTO` sites now call `database.VacuumInto`
  (`backupBeforeMigration` in `migrations.go` and the whole-server backup);
  the legacy importer had no driver import left and opens through
  `database.OpenSQL`/`InitDB`; `databaseFilePath` remains the one path helper.
  `internal/server/database/dialect_gate_test.go` adds
  `TestSQLiteDriverImportedOnlyByDatabasePackage`,
  `TestSQLiteOnlyTokensStayInsideDatabasePackage` and
  `TestDialectTokenMatcherUsesAllowlist`, with one commented allowlist entry
  for `internal/make/make.go`'s C `#pragma once` header literal. RED proven by
  a temporary `go-sqlite3` import and `PRAGMA` literal outside the package.
  No schema change (next free migration version stays **28**), no query-result
  or dependency change. `go test ./internal/server/database/...`,
  `go test ./internal/server/backup/...`, `make build`,
  `./scripts/run-tests.sh -count=1 -timeout 30m` and
  `./scripts/doc-check.sh` pass. This was the last planned step of M18; `M19-01` is now implemented (below); no planned steps remain (`M6-04` stays
  conditional and unscheduled).

## M19 Best-practices review follow-ups (2027-01-01)

Added 2027-01-01 from the follow-up best-practices review of commit `a52f064`;
the full report is `~/Documents/projects/tempest-best-practices-review-2027-01-01.md`
(parent of the repo, outside git). The same pass annotated the earlier
2026-12-16 review (`~/Documents/projects/tempest-best-practices-review.md`)
with the status of each finding; most were already closed by M10, M12 and
M18, and the remaining items not turned into steps here (package-list drift,
`make check` not running `ci-lint.sh`/coverage, hosted CI removal, large-file
split, `.PHONY` `run` entry, `update-deps`, doc wording) are recorded as
Medium/Low findings in that report.

Cross-cutting rules:

- No database or capnp schema change, so no legacy importer mapping and no
  `M7-05a` parity-table change.
- No new settings, CLI flags or operator-visible behavior; the only runtime
  outcome is removing unreachable code.
- The review's original "High" finding about `scripts/check-workflows.sh`
  was corrected during this pass: `scripts/ci-lint.sh` already skips the
  workflow gate when `.github/workflows/` is absent, so running
  `check-workflows.sh` directly on a workflow-less tree is a small docs
  wart, not a broken lint gate; no step was created for it.
- Finding 3 of the review (unchecked `Close` in the same dead emitter) is
  folded into `M19-01` because deleting the file closes both defects.

| Step | File | Finding | Priority | Depends on |
|---|---|---|---|---|
| `M19-01` | `M19-01-remove-dead-spk-pkgdef-emitter.md` | Delete unreferenced `pkg/exp/spk/newApp.go` + `template.go` + embedded template (dead `PkgDefParams`/`Emit`/`NewApp`, latent `os.MkdirAll(dir, 0644)` and ignored close error) | P2 | — |

Ordering notes:

- `M19-01` is independent of every earlier step and touches only
  `pkg/exp/spk/` plus one new test file. Run it whenever convenient.
- Out of scope for M19: patching the dead emitter instead of deleting it
  (no caller exists; `spk init` uses `init.go`), changing `cmd/spk`, and the
  Medium/Low findings of the 2027-01-01 review listed above.

Implementing a step sets its `Status:` line to `implemented`, adds
Implementation notes to the step file, and flips its Progress row.

### M19 implementation notes

- `M19-01` (remove dead `spk` pkgdef emitter) is implemented. `git rm`
  removed `pkg/exp/spk/newApp.go`, `pkg/exp/spk/template.go` and
  `pkg/exp/spk/sandstorm-pkgdef.capnp.template`; the supported `spk init` API
  (`InitOptions`/`RenderPkgDef`/`GenerateSchemaID`, `init-pkgdef.template`) and
  `cmd/spk` are untouched. New guard test
  `TestLegacyPkgDefEmitterRemoved` in `pkg/exp/spk/legacy_emitter_test.go`
  fails if any of the three files reappears or a non-test package file calls
  `os.MkdirAll` with mode `0644`; RED proven by restoring the files from
  `HEAD`. `doc/roadmap.md` was updated for the removed path (required by
  `./scripts/doc-check.sh`). No schema change; `M7-05a` parity table untouched.

## Step file template

```
# Mx-yy - Title
Milestone / Plan item / Depends on / Blocks / Size
## Context        what exists now, with paths and line numbers
## Goal           observable end state
## Requirements   numbered, testable
## Design         approach, with sketches for non-obvious parts
## Steps          ordered edits by file
## Tests          named tests and what they assert
## Legacy import parity   (schema-touching steps only)
## Definition of done      exact commands + checklist
## Pitfalls       things in the current code that will bite you
```

## Environment

- Go toolchain and `capnp`/`capnpc-go`/`tinygo`/`bpf_asm` are expected on
  `PATH`. A login shell picks up `~/.local/bin` (where they are installed on
  this machine); a bare `bash -c`/IDE runner may not, so add
  `export PATH="$HOME/.local/bin:$HOME/.local/go/bin:$HOME/go/bin:$PATH"`.
- `make test-app` shells out to Sandstorm's `spk`, which must also be on `PATH`.
  `spk` resolves `import "/sandstorm/package.capnp"` against its default include
  dirs (its own install layout and `/usr/include`). On a machine without a
  Sandstorm install, point `SANDSTORM_INCLUDE` at a Sandstorm source tree's
  schema dir, e.g.
  `SANDSTORM_INCLUDE=$SANDBOX/src/sandstorm_code/bundle/usr/include make test-app`;
  the target then adds `-I <dir>` to `spk pack`.
- `make test-app` produces `_build/test-app.spk` from `cmd/test-app`. Several
  tests use it; CI must run `make test-app` before `./scripts/run-tests.sh`.
- Dev server: `sudo --preserve-env make dev`. Config is environment-only; see
  `capnp/settings.capnp` and `env.sh.example`.

## Corrections from the Sandstorm `dev` baseline review (2026-12-16)

The comparison was re-run with Sandstorm at branch `dev`, HEAD
`9e77f23f96ae69d138028c62b9456aaba3415e01`. The previous baseline was
`026f0d7f9` (on `mongo-upgrade-clean`). The Tempest target is unchanged
(`eb917ce`). All M0-M7 steps remain implemented and valid; the notes below
correct references and assumptions for future work, and M8 files cover gaps
that need new code. Do not rewrite completed step files retroactively unless a
step is reopened.

### Corrections to existing steps

- **M5-07 / M5-08 (docs paths).** Sandstorm removed its in-repo `docs/` tree
  in `57fb50148`; documentation now lives at `https://docs.sandstorm.org/`.
  Where M5-07 cites `docs/administering/demo.md`, and M5-08 says Sandstorm
  ships an extensive `docs/` tree, treat those as external docs-site
  references rather than files under `sandstorm_code`. No implementation
  change is required.
- **M6-01a / M6-01b (app index).** Sandstorm deleted its in-tree app-index
  service (`src/sandstorm/app-index/*`, `343eca123`); `spk publish` now targets
  the hosted endpoint (`src/sandstorm/spk.c++`). The shell still consumes a
  remote app index/marketplace, whose default URLs now use
  `apps.sandstorm.org` (`9d50570ed`, `427e3bc1b`). The
  `app-index.sandstorm.io/apps/index.json` reference in M6-01a is a legacy
  endpoint/field-alias note; do not look for `app-index.c++` in the reference
  tree. Tempest's own index implementation and tests stand.
- **M5-05a / M5-05b (update signatures).** Sandstorm `dev` replaced its
  Ed25519 update signatures/`update-tool.c++` with GPG verification
  (`src/sandstorm/release-signature.c++`, `keys/release-keyring.gpg`,
  `keys/release-key-fingerprint`; `f4433b0b9`, `f6e2303bd`), and moved update
  URLs from `install.sandstorm.io`/`dl.sandstorm.io` to the `.org` domain.
  Tempest's signed release *manifest* remains Ed25519 by design (M5-05a/b);
  this is a recorded implementation difference, not a required change. If
  Tempest ever consumes Sandstorm's release bundles directly, GPG
  verification would be a new step.
- **M3-06 (LDAP/SAML).** LDAP login was implemented in **M17-02**
  (including rejecting empty/blank/NUL passwords before binding and the TLS
  rules) and SAML 2.0 login in **M17-03** (SP-initiated only; signatures
  mandatory; request IDs consumed once; clock skew 2 minutes, issue delay 5
  minutes, request-id TTL 10 minutes). Keep the empty-password/TLS constraints
  for any future SAML-adjacent work.
- **M6-04 (inbound email, conditional).** When scheduled, include Sandstorm
  `dev`'s mailing-list/group address parsing (`90d4e6768`) and handling of
  `undisclosed-recipients` (`8eff5cc97`) in the SMTP receive/parser
  requirements (R2/R5). No action while M6-04 stays conditional.
- **M4-03b (capability data).** Its R6 deliberately added no owner UI. The
  owner-facing offered/saved capability view and revoke action are now
  **M8-02**, built on `GrainSavedCapabilities` and M4-03b's last-reference
  drop rules.
- **M1-08 (app updates).** Exact-`appId` matching is insufficient for apps
  whose signing key changed; Sandstorm's app-ID replacement list (MediaWiki,
  Dillinger and MediaGoblin entries added on `dev`) is now **M8-01**.
- **M7-02 / M10-05 / M10-06 / M10-09 (CI workflows postponed).** The GitHub
  Actions workflows were removed from the repository and hosted CI is postponed
  for now; `doc/develop/ci.md` and `doc/develop/testing.md` describe the
  planned setup and note the postponement. The local checks (`make check`,
  `scripts/ci-lint.sh`, privileged/e2e scripts) remain. If CI is restored,
  re-add `.github/workflows/*.yml` and re-run the workflow supply-chain check.
- **M7-02 (CI Sandstorm bundle URL).** The pinned bundle download URL still
  says `dl.sandstorm.io/sandstorm-308.tar.xz`; Sandstorm `dev` uses
  `dl.sandstorm.org`. Verify the pinned build is still served or mirror it;
  do not silently change the pinned build number.
- **M5-08 / hardening docs (Ubuntu 24.04 AppArmor).** Sandstorm's installer
  now installs an AppArmor profile for unprivileged user namespaces on Ubuntu
  24.04+ (`5a3021ad6`). Tempest's sandbox does not use user namespaces (it
  drops privileges with file capabilities, see `doc/hardening.md`), so no
  profile is required today. Note the Ubuntu 24.04 restriction in install or
  hardening troubleshooting if user namespaces are ever added.
- **M7-03b (responsive).** Sandstorm `dev` lowered its mobile breakpoint below
  900px and added a compact layout (`b85341c87`). Tempest's 640px narrow
  layout already satisfies M7-03b's 360px DoD; no correction is required
  (matching the 900px compact layout is optional visual parity).
- **M5-06 (TLS).** Sandstorm `dev` updated BoringSSL for hybrid post-quantum
  key exchange (`f6e2303bd`). Tempest uses Go `crypto/tls`; no plan change,
  optional future hardening only.
- **M3-07c / admin (system logs).** Sandstorm `dev` changed admin system-log
  downloads to single-use, Map-backed tokens (`fc11776b0`). Tempest does not
  have an admin system-log download surface; if one is added later, use
  single-use tokens, not static URLs.

### New work added in M8

- **M8-01 `M8-01-appid-replacements.md`** - support Sandstorm's app-ID
  replacement pairs so grains of repackaged apps (MediaWiki, Dillinger,
  MediaGoblin, older entries) can be found and updated.
- **M8-02 `M8-02-grain-settings-capabilities-ui.md`** - grain settings page
  listing offered and saved capabilities, with owner revoke (Sandstorm
  `c7f98049b`).
- **M8-03 `M8-03-restore-open-grain-tabs.md`** - persist and restore open
  grain tabs across reload, matching Sandstorm's `pagehide` save behavior
  (`92fb8bd69`).

### Findings that require no adjustment

- Sandstorm's Meteor 3.6 migration and async conversion are internal; no
  parity feature change.
- Account suspension, invite/admin audit, sharing, and notifications were
  already covered by M2/M3/M4 steps; `dev` only added tests/fixes.
- Russian and Finnish translation additions (`1c02a8eba`, `d557c8c77`) are
  i18n progress; Tempest's M7-03a catalog remains the mechanism, with no new
  strings required for existing features.
