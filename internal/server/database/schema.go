package database

import (
	"database/sql"
	"time"

	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/exn"
)

// A Package records information about a package in the database.
type Package struct {
	ID       types.ID[Package] // The package id.
	Manifest spk.Manifest      // The manifest as encoded in the spk.

	// AppID is the app's identity -- the package signing key, in
	// Sandstorm's base32 text format (spk.AppID.String()). Packages with
	// the same AppID are versions of the same app. Empty means unknown:
	// rows imported or installed before M1-06 (or whose import document had
	// no appId) cannot be updated in place, only reinstalled.
	AppID string

	// AppVersion and MinUpgradableAppVersion are denormalised from the
	// manifest so queries can compare versions without decoding manifests.
	// They are always written from Manifest, never from these fields.
	AppVersion              uint32
	MinUpgradableAppVersion uint32

	// Owner is the account that installed the package. Empty means the
	// package is global: legacy imports, and installs before M1-07.
	Owner types.AccountID

	// InstallTime is when the package was installed. Zero for imported
	// rows whose snapshot carried no timestamp.
	InstallTime time.Time
}

// Initializes the database schema if needed, and returns a DB object.
func InitDB(sqlDB *sql.DB) (DB, error) {
	return exn.Try(func(throw exn.Thrower) DB {
		tx, err := sqlDB.Begin()
		throw(err)
		defer tx.Rollback()

		// Some general notes about the schema:
		//
		// - Anywhere we store a capnp value in a column, it is stored as a single segment
		//   (no headers) in packed encoding.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS packages (
				-- 128-bit prefix of the sha256 hash of the spk file, hex encoded:
				id VARCHAR(32) PRIMARY KEY NOT NULL,

				-- The app id: the package's signing key, in Sandstorm's
				-- base32 text format (spk.AppID.String()). Packages are
				-- versions of the same app iff their appId matches. Empty
				-- means unknown: rows imported before M1-06 (or whose
				-- Mongo document had no appId) cannot be updated, only
				-- reinstalled.
				--
				-- These five columns are declared nullable to match what
				-- addColumnIfMissing can add to pre-existing databases
				-- (SQLite cannot add a NOT NULL column without a default,
				-- and a default would have to be a lie). M5-03 tightens
				-- the schema once every row has been backfilled.
				appId VARCHAR,

				-- appVersion and minUpgradableAppVersion are copied from
				-- the manifest on install so queries can find the newest
				-- version of an app without decoding every manifest.
				appVersion INTEGER,
				minUpgradableAppVersion INTEGER,

				-- The account that installed the package; NULL means the
				-- package is global (legacy import, or installed before
				-- M1-07).
				ownerAccountId VARCHAR REFERENCES accounts(id),

				-- Unix seconds at which the package was installed. NULL for
				-- imported rows whose snapshot had no timestamp.
				installTime INTEGER,

				-- capnp-encoded package manifest
				manifest BLOB NOT NULL,

				-- Is the package ready to use? The process of installing a package
				-- works like:
				--
				-- 1. Add an entry to this table for the package with ready = false
				-- 2. Move the extracted package to the right location
				-- 3. Set ready to true
				ready BOOLEAN NOT NULL
			)`)
		throw(err)
		// Databases created before app identity/version tracking need the
		// package columns added in place. M5-03 replaces addColumnIfMissing
		// with a versioned migration list.
		throw(addColumnIfMissing(tx, "packages", "appId", "VARCHAR"))
		throw(addColumnIfMissing(tx, "packages", "appVersion", "INTEGER"))
		throw(addColumnIfMissing(tx, "packages", "minUpgradableAppVersion", "INTEGER"))
		throw(addColumnIfMissing(tx, "packages", "ownerAccountId", "VARCHAR REFERENCES accounts(id)"))
		throw(addColumnIfMissing(tx, "packages", "installTime", "INTEGER"))
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS accounts (
				id VARCHAR PRIMARY KEY,

				-- Either "visitor", "user", or "admin"
				role VARCHAR NOT NULL,

				-- capnp encoded Profile from identity.capnp
				profile BLOB NOT NULL,

				-- Unix seconds at which an admin disabled the account; NULL
				-- means the account may log in. Disabling revokes the
				-- account's sessions (M3-07b). Nullable to match what
				-- addColumnIfMissing can add to pre-existing databases.
				disabledAt INTEGER,

				-- Whether the account wants email notifications (M4-06b).
				-- 1 means yes; NULL is treated as 1, which covers imported
				-- accounts and rows written before the column existed.
				emailNotifications INTEGER DEFAULT 1
			)`)
		throw(err)
		throw(addColumnIfMissing(tx, "accounts", "disabledAt", "INTEGER"))
		throw(addColumnIfMissing(tx, "accounts", "emailNotifications", "INTEGER DEFAULT 1"))
		_, err = tx.Exec(
			// TODO: research SSO support libraries for Go.
			`CREATE TABLE IF NOT EXISTS credentials (
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				-- Whether this credential is sufficient for logging
				-- in to the account:
				login BOOLEAN NOT NULL,
				-- The type of the credential. Currently always "dev".
				type VARCHAR NOT NULL,
				-- The name of the credential, within the type's naming system.
				-- e.g. for an email authentication system this would just be
				-- the email address.
				scopedId VARCHAR NOT NULL,
				PRIMARY KEY (type, scopedId)
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS grains (
				-- random base64 url-encoded:
				id VARCHAR(22) PRIMARY KEY NOT NULL,
				-- id of the package for this grain:
				packageId VARCHAR(32) NOT NULL REFERENCES packages(id),
				-- Human readable title chosen by the grain owner:
				title VARCHAR NOT NULL,
				ownerId VARCHAR NOT NULL REFERENCES accounts(id),
				-- cached results for .getViewInfo() on the grain's main UiView.
				cachedViewInfo BLOB,
				-- Unix seconds at which the grain was moved to the trash;
				-- NULL means the grain is live.
				deletedAt INTEGER
			)`)
		throw(err)
		throw(addColumnIfMissing(tx, "grains", "deletedAt", "INTEGER"))
		_, err = tx.Exec(
			`-- A SturdyRef is a random token that grants access to a live capability.
			 --
			 -- This table stores information necessary to restore a sturdyRef. We
			 -- do not store the token itself; instead, we store a sha256 hash, so
			 -- that a database leak does not reveal the necessary information to
			 -- actually restore a sturdyref; the original token must be presented,
			 -- and it is not derivable from the contents of the database.
			CREATE TABLE IF NOT EXISTS sturdyRefs (
				-- raw sha256 hash of the token.
				sha256 BLOB PRIMARY KEY NOT NULL,

				-- "ownerType" and "owner" determine who is allowed to restore
				-- the sturdyRef, and from where. The meaning of "owner" depends
				-- on the value of "ownerType":
				-- * 'grain': "owner" is a grain ID, and the sturdyRef must be
				--   restored via SandstormApi.restore(), from the grain with
				--   the specified ID. grainId FOO
				-- * 'userkeyring': "owner" is in accounts.id: not restorable
				--   directly; logically each user has a "keyring" of capabilities
				--   reachable via APIs that require them to be logged in, the
				--   entries of which are stored in keyringEntries. Code that
				--   uses the keyring generally just does a join with this table
				--   rather than keeping track of the token.
				-- * 'external-api': "owner" is the empty string, and the sturdyRef
				--   must be restored via ExternalApi.restore().
				ownerType VARCHAR NOT NULL,
				owner VARCHAR NOT NULL,

				-- Unix timestamp after which this entry is invalid.
				expires INTEGER,

				-- If not null, this is a reference hosted by the grain with
				-- id 'grainId'. Otherwise, this is provided by the platform
				-- itself.
				grainId VARCHAR(22) REFERENCES grains(id) ON DELETE CASCADE,

				-- capnp struct describing the object this sturdyRef refers to.
				--
				-- If grainId is not null, then the root object of the message
				-- is the ObjectId returned by AppPersistent.save() (see grain.capnp).
				-- If this is null, then this sturdyRef refers to the root UiView
				-- exported by the grain.
				--
				-- If grainId is null, then this the root object is a struct of type
				-- SystemObjectId, from system.capnp.
				objectId BLOB,

				-- Unix timestamp at which this entry was created. Nullable,
				-- because databases created before this column existed (and
				-- imported rows) have no value for it.
				createdAt INTEGER,

				-- Human-readable description of a grain-saved capability
				-- (SandstormApi.save's label), so the owner UI can list it.
				-- Nullable: only ownerType='grain' rows use it.
				label TEXT,

				-- The bearer token sealed with the session key (session.Store.
				-- SealToken). Only ownerType='grain' rows use it: re-saving the
				-- same object must return the same token, and the sha256 alone
				-- cannot reproduce it. Sealed so a database leak does not yield
				-- a restorable token.
				token BLOB
				)`)
		throw(err)
		// Databases created before createdAt was added to the CREATE TABLE
		// statement above need the column added in place. This helper is the
		// ad-hoc migration mechanism for now; M5-03 replaces it with a
		// versioned migration list.
		throw(addColumnIfMissing(tx, "sturdyRefs", "createdAt", "INTEGER"))
		throw(addColumnIfMissing(tx, "sturdyRefs", "label", "TEXT"))
		throw(addColumnIfMissing(tx, "sturdyRefs", "token", "BLOB"))
		// Re-saving the same app object must reuse its token, so a grain can
		// hold at most one row per object id. objectId is a BLOB and SQLite
		// compares blobs bytewise, so the canonical encoding is the key.
		// Partial: keyring and external-api rows have no grain/object id.
		_, err = tx.Exec(
			`CREATE UNIQUE INDEX IF NOT EXISTS sturdyrefs_grain_object
			 ON sturdyRefs(grainId, objectId)
			 WHERE ownerType = 'grain' AND objectId IS NOT NULL`)
		throw(err)
		_, err = tx.Exec(
			`-- Entries in users' keyrings -- these hold references to a user's
			 -- capabilities and give them names that can be used in URLs and such.
			 CREATE TABLE IF NOT EXISTS keyringEntries (
				-- base64 url-encoded. If this is a grain's root UiView, we arrange
				-- for this to match. Otherwise we pick something at random.
				id VARCHAR (22) NOT NULL,

				-- The account that owns this capability
				accountId VARCHAR NOT NULL REFERENCES accounts(id),

				-- An entry in sturdyRefs that contains more info about this entry.
				sha256 BLOB UNIQUE NOT NULL REFERENCES sturdyRefs(sha256),

				-- The permissions defined by the app this sturdyref grants on the grain.
				-- This is a logically a PermissionSet from identity.capnp, encoded as a string
				-- of the characters 't' and 'f' indicating boolean values.
				--
				-- NOTE: if the user is the owner of a grain, then they have all
				-- possible permissions, regardless of the value of this field.
				appPermissions VARCHAR NOT NULL,

				UNIQUE (id, accountId)
			)`)
		throw(err)
		// Named account grants (M2-04). A grant is a revocable, provenance-
		// carrying share of a grain to one account, separate from keyringEntries
		// (which exist only by redeeming a link and carry no provenance). There
		// is one row per (grain, grantee, grantor), so two grantors can grant
		// different permission sets and each can revoke their own.
		//
		// appPermissions uses the same 't'/'f' encoding as keyringEntries. The
		// owner is never represented here: resolvePermissions checks ownership
		// first and returns every permission regardless.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS grants (
				grainId VARCHAR(22) NOT NULL REFERENCES grains(id),
				granteeId VARCHAR NOT NULL REFERENCES accounts(id),
				grantorId VARCHAR NOT NULL REFERENCES accounts(id),
				appPermissions VARCHAR NOT NULL,
				note VARCHAR NOT NULL DEFAULT '',
				createdAt INTEGER NOT NULL,
				PRIMARY KEY (grainId, granteeId, grantorId)
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS grants_grantee ON grants(granteeId)`)
		throw(err)
		// Organizations (M3-08). One organization per email domain: a user whose
		// *verified* email matches orgs.domain is a member automatically. Multiple
		// domains per org are a follow-up (an orgDomains table); release 1 has one
		// domain each, which is the UNIQUE constraint below.
		//
		// The domain is stored lower-case; matching is exact (a@sub.example.com
		// does not join an org for example.com) and case-insensitive.
		//
		// logoPath/splashPath are paths relative to config.OrgsDir, so moving the
		// state directory keeps the rows valid; NULL means no branding uploaded.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS orgs (
				id TEXT PRIMARY KEY NOT NULL,
				name TEXT NOT NULL,
				domain TEXT NOT NULL UNIQUE,
				logoPath TEXT,
				splashPath TEXT,
				tosUrl TEXT,
				privacyUrl TEXT,
				disallowOutsideCollaboration INTEGER NOT NULL DEFAULT 0,
				createdAt INTEGER NOT NULL
			)`)
		throw(err)
		// Membership is derived from email domains, never granted by hand. A row
		// with removedAt set is a member an admin removed: it is kept so the next
		// login does not re-add them (SyncOrgMembership inserts only when no row
		// exists). Membership affects sharing only; removing a member leaves their
		// grains and grants intact.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS orgMembers (
				orgId TEXT NOT NULL REFERENCES orgs(id),
				accountId TEXT NOT NULL REFERENCES accounts(id),
				joinedAt INTEGER NOT NULL,
				removedAt INTEGER,
				PRIMARY KEY (orgId, accountId)
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS orgMembers_account ON orgMembers(accountId)`)
		throw(err)
		// Signup invites. Only the sha256 of the token is stored, matching the
		// sturdyRefs convention: a database leak must not reveal a usable
		// invite link. The role lives here, never in the URL.
		//
		// createdBy is nullable: headless invites (the tempest-make-invite CLI,
		// legacy import) have no logged-in admin to attribute. A NULL
		// createdBy with note "cli" marks a CLI invite.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS invites (
			-- raw sha256 hash of the token.
			tokenHash BLOB PRIMARY KEY NOT NULL,

			-- 'visitor' | 'user' | 'admin'
			role TEXT NOT NULL,

			note TEXT NOT NULL DEFAULT '',

			-- Address the invite was emailed to; empty for link-only
			-- invites. Kept for display and legacy parity.
			email TEXT NOT NULL DEFAULT '',

			createdBy TEXT REFERENCES accounts(id),
			createdAt INTEGER NOT NULL,

			-- Unix seconds; NULL means the invite never expires.
			expiresAt INTEGER,

			usedBy TEXT REFERENCES accounts(id),
			usedAt INTEGER
		)`)
		throw(err)
		// Server-side session records. The cookie is still the authority on
		// *who* the caller is; this table records that the session exists and
		// has not been revoked, so logout and revocation are possible. Rows
		// are created at login and deleted by the purge once revoked for
		// longer than the retention period.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS sessions (
				-- base64url of UserSession.SessionID (see session.IDKey).
				id TEXT PRIMARY KEY NOT NULL,

				accountId TEXT NOT NULL REFERENCES accounts(id),

				-- Unix seconds.
				createdAt INTEGER NOT NULL,
				lastSeenAt INTEGER NOT NULL,

				userAgent TEXT NOT NULL DEFAULT '',
				remoteAddr TEXT NOT NULL DEFAULT '',

				-- NULL while the session is live; set once, by logout or an
				-- explicit revoke. A row with revokedAt set is never valid
				-- again; it only survives for the audit trail and the purge.
				revokedAt INTEGER,

				-- Random per-session token that state-changing HTML forms
				-- must echo back (M3-07b). Stored server-side rather than
				-- in a readable cookie: a grain app on a subdomain could
				-- otherwise overwrite a double-submit cookie for the root
				-- domain. Empty for sessions minted before the column
				-- existed; the token is generated on first use.
				csrfToken TEXT NOT NULL DEFAULT ''
			)`)
		throw(err)
		throw(addColumnIfMissing(tx, "sessions", "csrfToken", "TEXT NOT NULL DEFAULT ''"))
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS sessions_account ON sessions(accountId)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS sessions_revokedAt ON sessions(revokedAt)`)
		throw(err)
		// Audit trail for admin mutations (M3-07b). The table is
		// append-only: rows are never updated or deleted, and actorId is
		// nullable because a CLI invite has no logged-in administrator.
		// detail carries ids and field names only, never request bodies or
		// secrets.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS auditLog (
				id INTEGER PRIMARY KEY AUTOINCREMENT,

				-- Unix seconds.
				at INTEGER NOT NULL,

				actorId TEXT REFERENCES accounts(id),
				action TEXT NOT NULL,

				-- The id of the thing acted on (account, invite hash,
				-- ...). Never a display value that could be confused
				-- with an id.
				target TEXT NOT NULL DEFAULT '',

				detail TEXT NOT NULL DEFAULT ''
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS auditLog_at ON auditLog(at)`)
		throw(err)
		// Activity feed (M4-06a). One row per recipient: read state is per
		// user, so the fan-out happens on write; that is the only shape in
		// which one account can mark an event read without affecting another.
		//
		// path/threadPath follow ActivityEvent exactly: no leading '/', and
		// the empty string means the grain root. ActivityEvent carries no
		// title, so `title` is derived when the row is written (notification
		// caption, else thread title, else the app's ActivityTypeDef verb
		// phrase) and kept so the feed renders without the grain running.
		//
		// createdAt/readAt are Unix seconds; a NULL readAt means unread.
		// Rows are never updated except to set readAt, and are deleted by
		// the 90-day retention purge, by PermanentlyDeleteGrain, and by
		// DeleteAccount (there is no foreign key to rely on).
		//
		// actorId is the account whose SessionContext posted the event
		// (activity.capnp: "the activity is attributed to the user whose
		// SessionContext was used"). It is NULL for backgroundActivity,
		// where there is no acting user. mentioned is 1 when the app
		// marked this recipient with ActivityEvent.User.mentioned; it is
		// what the email digest (M4-06b) is allowed to send.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS activity (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				-- The grain the event belongs to.
				grainId VARCHAR(22) NOT NULL,
				-- The recipient. One row per recipient.
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				-- The acting account; NULL when nobody acted.
				actorId VARCHAR,
				path TEXT NOT NULL DEFAULT '',
				threadPath TEXT,
				typeId INTEGER NOT NULL,
				title TEXT NOT NULL,
				body TEXT NOT NULL DEFAULT '',
				mentioned INTEGER NOT NULL DEFAULT 0,
				createdAt INTEGER NOT NULL,
				readAt INTEGER
			)`)
		throw(err)
		throw(addColumnIfMissing(tx, "activity", "actorId", "VARCHAR"))
		throw(addColumnIfMissing(tx, "activity", "mentioned", "INTEGER NOT NULL DEFAULT 0"))
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS activity_account ON activity(accountId, id)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS activity_createdAt ON activity(createdAt)`)
		throw(err)
		// Ongoing notifications an app registered through stayAwake (M4-06b).
		// One row per notification, scoped to the grain and to the account
		// that may dismiss it. The row is deliberately not persistent in the
		// sense R6 means: it exists so the shell can list what to dismiss,
		// but it is cleared at startup (the capability it refers to died with
		// the old process) and disappears when the app cancels, drops its
		// handle, the safety expiry fires, or the owner dismisses it.
		//
		// id is the stay-awake registry's handle id, which is what
		// ExternalApi.dismissNotification takes. caption is app-provided
		// plain text.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS ongoingNotifications (
				id TEXT PRIMARY KEY NOT NULL,
				grainId VARCHAR(22) NOT NULL,
				accountId VARCHAR NOT NULL REFERENCES accounts(id),
				caption TEXT NOT NULL,
				createdAt INTEGER NOT NULL
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS ongoingNotifications_account ON ongoingNotifications(accountId)`)
		throw(err)
		// Admin settings that were changed from the environment default.
		// The schema of each setting (type and default) is the adminSettings
		// constant in capnp/settings.capnp; this table only stores overrides.
		// Reads are layered env > this table > schema default (M3-07a).
		// Secrets are stored here like any other value; redaction happens on
		// the read path, not at rest, so SMTP delivery keeps working.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS settings (
				-- The setting name, matching Setting.name in
				-- capnp/settings.capnp (e.g. "BASE_URL").
				name TEXT PRIMARY KEY NOT NULL,

				-- The value as text; bools are "true"/"false" and numbers
				-- are decimal. An empty string is a valid value, so a
				-- missing row (not "") means "not overridden here".
				value TEXT NOT NULL,

				-- Unix seconds of the last write.
				updatedAt INTEGER NOT NULL,

				-- Account that made the last write; NULL for headless
				-- writes (CLI, import) and rows written before admin
				-- attribution existed.
				updatedBy TEXT REFERENCES accounts(id)
			)`)
		throw(err)
		// Jobs an app scheduled through SandstormApi.schedule (M4-05). One
		// row per job, keyed by the grain: the callback is an app object,
		// stored as its canonical object id (the same encoding sturdyRefs
		// uses) because a capability cannot live in the database.
		//
		// nextRunNs is when the scheduler should run the job; it is set on
		// insert (when + slack for a one-shot, now + period for a periodic
		// job) and rewritten after each run. whenNs/slackNs keep the app's
		// original request for periodic re-arm; `period` is one of the
		// SchedulingPeriod names and empty for a one-shot. lastRunNs is
		// NULL until the job has run once. failures counts consecutive
		// non-disconnected failures; the scheduler deletes the job after
		// five and tells the owner.
		//
		// The rows are not imported: a Sandstorm export carries no
		// scheduled jobs (the callback object id is app-version specific),
		// so a migrated grain starts with an empty schedule. They are
		// deleted with the grain in PermanentlyDeleteGrain.
		_, err = tx.Exec(
			`CREATE TABLE IF NOT EXISTS scheduledJobs (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				grainId VARCHAR(22) NOT NULL,
				name TEXT NOT NULL DEFAULT '',
				callbackObjectId BLOB NOT NULL,
				whenNs INTEGER NOT NULL DEFAULT 0,
				slackNs INTEGER NOT NULL DEFAULT 0,
				period TEXT NOT NULL DEFAULT '',
				nextRunNs INTEGER NOT NULL,
				lastRunNs INTEGER,
				failures INTEGER NOT NULL DEFAULT 0
			)`)
		throw(err)
		_, err = tx.Exec(
			`CREATE INDEX IF NOT EXISTS scheduledJobs_nextRun ON scheduledJobs(nextRunNs)`)
		throw(err)
		throw(tx.Commit())
		return DB{sqlDB: sqlDB}
	})
}

// addColumnIfMissing adds column to table if the current schema does not
// already have it. It is idempotent: running it on a database that already
// has the column is a no-op.
//
// This is the placeholder migration mechanism for databases created before a
// column was added to a CREATE TABLE IF NOT EXISTS statement. M5-03 replaces
// it with a versioned migration list; keep it unexported and generic until
// then.
func addColumnIfMissing(tx *sql.Tx, table, column, decl string) error {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var (
			cid          int
			name         string
			typ          string
			notNull      int
			defaultValue sql.NullString
			pk           int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == column {
			found = true
			break
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + column + " " + decl)
	return err
}
