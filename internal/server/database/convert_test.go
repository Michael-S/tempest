package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

func TestUnionPermissions(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b []bool
		want []bool
	}{
		{name: "empty", a: nil, b: nil, want: []bool{}},
		{name: "disjoint union", a: []bool{true, false}, b: []bool{false, true}, want: []bool{true, true}},
		{name: "unequal lengths picks longer", a: []bool{true}, b: []bool{false, true}, want: []bool{true, true}},
		{name: "longer left keeps tail", a: []bool{false, true, true}, b: []bool{true}, want: []bool{true, true, true}},
		{name: "no shortening on false tail", a: []bool{true, false, false}, b: []bool{true}, want: []bool{true, false, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := unionPermissions(tc.a, tc.b)
			if len(got) == 0 && len(tc.want) == 0 {
				assert.Empty(t, got)
				return
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

// seedConversionFixture builds two accounts (a guest and a named target with
// login credential) plus one row of every account-scoped resource and
// attribution column, with enough overlaps to exercise every conflict rule.
func seedConversionFixture(t *testing.T, tx Tx) (guest, target types.AccountID) {
	t.Helper()
	addTestData(t, tx) // id_alice (admin), id_bob, package abcdef, grain123

	guest = "id_guest"
	target = "id_target"
	other := types.AccountID("id_other")
	require.NoError(t, tx.AddAnonymousAccount(guest,
		testProfile(t, "Anonymous guest", ""),
		types.Credential{Type: types.AnonymousCredential, ScopedID: "anon-guest"},
	))
	require.NoError(t, tx.AddAccount(NewAccount{
		ID:      target,
		Role:    types.RoleUser,
		Profile: testProfile(t, "Target", "target"),
	}))
	require.NoError(t, tx.AddCredential(NewCredential{
		AccountID:  target,
		Login:      true,
		Credential: types.Credential{Type: types.DevCredential, ScopedID: "target"},
	}))
	require.NoError(t, tx.AddAccount(NewAccount{
		ID:      other,
		Role:    types.RoleUser,
		Profile: testProfile(t, "Other", "other"),
	}))
	require.NoError(t, tx.AddCredential(NewCredential{
		AccountID:  other,
		Login:      true,
		Credential: types.Credential{Type: types.DevCredential, ScopedID: "other"},
	}))

	// Guest owns one grain; its root keyring entry collides with a target
	// entry and unions permissions. A second keyring entry (grain123) moves.
	require.NoError(t, tx.AddGrain(NewGrain{
		GrainID: "grain_guest",
		PkgID:   "abcdef",
		OwnerID: guest,
		Title:   "Guest Grain",
	}))
	require.NoError(t, tx.AccountKeyring(guest).AttachGrain("grain_guest", []bool{false, true}))
	require.NoError(t, tx.AccountKeyring(target).AttachGrain("grain_guest", []bool{true, false}))
	require.NoError(t, tx.AccountKeyring(guest).AttachGrain("grain123", []bool{true, false}))

	// Grants: a collision from the same grantor (union, keep target's
	// note/createdAt), a move, a guest->target self-grant and a
	// guest->guest row, both dropped.
	at := time.Unix(1700000000, 0)
	require.NoError(t, tx.AddGrant(Grant{
		GrainID: "grain123", GranteeID: guest, GrantorID: "id_alice",
		Permissions: []bool{true, true}, Note: "guest note", CreatedAt: at,
	}))
	require.NoError(t, tx.AddGrant(Grant{
		GrainID: "grain123", GranteeID: target, GrantorID: "id_alice",
		Permissions: []bool{true, false}, Note: "target note", CreatedAt: at.Add(time.Hour),
	}))
	require.NoError(t, tx.AddGrant(Grant{
		GrainID: "grain123", GranteeID: other, GrantorID: guest,
		Permissions: []bool{false, true}, Note: "outgoing", CreatedAt: at,
	}))
	require.NoError(t, tx.AddGrant(Grant{
		GrainID: "grain123", GranteeID: target, GrantorID: guest,
		Permissions: []bool{true, true}, Note: "self", CreatedAt: at,
	}))
	require.NoError(t, tx.AddGrant(Grant{
		GrainID: "grain123", GranteeID: guest, GrantorID: guest,
		Permissions: []bool{true}, Note: "both guest", CreatedAt: at,
	}))

	// Organizations: org1 collides (target's removedAt must survive), org2
	// moves.
	require.NoError(t, tx.CreateOrg(Org{ID: "org1", Name: "Org One", Domain: "one.example", CreatedAt: at}))
	require.NoError(t, tx.CreateOrg(Org{ID: "org2", Name: "Org Two", Domain: "two.example", CreatedAt: at}))
	_, err := tx.sqlTx.Exec(
		`INSERT INTO orgMembers (orgId, accountId, joinedAt, removedAt) VALUES
			('org1', ?, 1, 99), ('org1', ?, 2, NULL), ('org2', ?, 3, NULL)`,
		target, guest, guest,
	)
	require.NoError(t, err)

	// Guest private package.
	require.NoError(t, tx.AddPackage(Package{
		ID:       "pkg_guest",
		Manifest: testManifest(t, 1, 0),
		Owner:    guest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_guest"))

	// API token, activity, ongoing notification, published site, transfer.
	_, err = tx.sqlTx.Exec(
		`INSERT INTO apiTokens (tokenHash, accountId, grainId, label, permissions, delivery, createdAt)
		VALUES (?, ?, NULL, 'guest token', '', 'host', 1)`,
		[]byte("token-hash-guest"), guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO activity (grainId, accountId, actorId, path, typeId, title, body, mentioned, createdAt)
		VALUES ('grain123', ?, 'id_alice', '', 1, 'Activity', '', 0, 1)`,
		guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO ongoingNotifications (id, grainId, accountId, caption, createdAt)
		VALUES ('notif-guest', 'grain123', ?, 'Busy', 1), ('notif-target', 'grain123', ?, 'Other', 1)`,
		guest, target,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO publishedSites (publicId, grainId, accountId, path, createdAt, published, allowScripts)
		VALUES ('pubguest', 'grain123', ?, 'guest-path', 1, 1, 0),
		       ('pubtarget', 'grain_guest', ?, 'target-path', 1, 1, 0)`,
		guest, target,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO transfers (id, direction, accountId, remoteUrl, status, createdAt, expiresAt)
		VALUES ('tr1', 'outgoing', ?, '', 'active', 1, 9999999999)`,
		guest,
	)
	require.NoError(t, err)

	// Attribution columns and a guest session row.
	_, err = tx.sqlTx.Exec(
		`INSERT INTO auditLog (at, actorId, action, target, detail) VALUES (1, ?, 'x', '', '')`,
		guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO settings (name, value, updatedAt, updatedBy) VALUES ('BASE_URL', 'x', 1, ?)`,
		guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO groupRoleMap ("group", role, confirmedAt, confirmedBy) VALUES ('g1', 'user', 1, ?)`,
		guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO invites (tokenHash, role, createdAt, createdBy, usedBy, usedAt)
		VALUES (?, 'user', 1, ?, ?, 2)`,
		[]byte("invite-hash-1"), guest, guest,
	)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO sessions (id, accountId, createdAt, lastSeenAt)
		VALUES ('guest-session-1', ?, 1, 1)`,
		guest,
	)
	require.NoError(t, err)
	return guest, target
}

func TestPreviewAccountMergeCounts(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	guest, target := seedConversionFixture(t, tx)

	preview, err := tx.PreviewAccountMerge(guest, target)
	require.NoError(t, err)

	assert.Equal(t, MergeSummary{
		Grains:               1,
		KeyringEntries:       1,
		Grants:               1,
		OrgMembers:           1,
		Packages:             1,
		APITokens:            1,
		Activity:             1,
		OngoingNotifications: 1,
		PublishedSites:       1,
		Transfers:            1,
		Conflicts: []MergeConflict{
			{GrainID: "grain123", Title: "Example Grain", Kinds: []string{"grant"}},
			{GrainID: "grain_guest", Title: "Guest Grain", Kinds: []string{"keyring"}},
			{GrainID: "", Title: "Org One", Kinds: []string{"org"}},
		},
	}, preview)

	// Preview changed nothing: the guest still owns its grain and every row.
	var grains int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM grains WHERE ownerId = ?`, guest).Scan(&grains))
	assert.Equal(t, 1, grains)
	var owner string
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT ownerId FROM grains WHERE id = 'grain_guest'`).Scan(&owner))
	assert.Equal(t, string(guest), owner)
	var keyringGuest int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM keyringEntries WHERE accountId = ?`, guest).Scan(&keyringGuest))
	assert.Equal(t, 2, keyringGuest)
	var pkgOwner string
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT ownerAccountId FROM packages WHERE id = 'pkg_guest'`).Scan(&pkgOwner))
	assert.Equal(t, string(guest), pkgOwner)

	// The merge commits the same counts and conflicts preview reported.
	merged, err := tx.MergeAccountResources(guest, target)
	require.NoError(t, err)
	assert.Equal(t, preview, merged)

	// Spot-check the conflict policy results.
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT ownerId FROM grains WHERE id = 'grain_guest'`).Scan(&owner))
	assert.Equal(t, string(target), owner)
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM keyringEntries WHERE accountId = ?`, guest).Scan(&keyringGuest))
	assert.Equal(t, 0, keyringGuest)
	var perms string
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT appPermissions FROM keyringEntries WHERE accountId = ? AND grainId = 'grain_guest'`,
		target).Scan(&perms))
	assert.Equal(t, "tt", perms)
	var movedPerms string
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT appPermissions FROM keyringEntries WHERE accountId = ? AND grainId = 'grain123'`,
		target).Scan(&movedPerms))
	assert.Equal(t, "tf", movedPerms)

	var note string
	var createdAt int64
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT appPermissions, note, createdAt FROM grants
		WHERE grainId = 'grain123' AND granteeId = ? AND grantorId = 'id_alice'`,
		target).Scan(&perms, &note, &createdAt))
	assert.Equal(t, "tt", perms)
	assert.Equal(t, "target note", note)
	assert.Equal(t, time.Unix(1700000000, 0).Add(time.Hour).Unix(), createdAt)
	var deNulled int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM grants
		WHERE grainId = 'grain123' AND granteeId = ? AND grantorId = 'id_alice'`,
		target).Scan(&deNulled))
	assert.Equal(t, 1, deNulled)
	var selfGrants int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM grants WHERE granteeId = ? AND grantorId = ?`,
		target, target).Scan(&selfGrants))
	assert.Equal(t, 0, selfGrants)
	var otherGrant int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM grants
		WHERE grainId = 'grain123' AND granteeId = 'id_other' AND grantorId = ?`,
		target).Scan(&otherGrant))
	assert.Equal(t, 1, otherGrant)

	var removedAt *int64
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT removedAt FROM orgMembers WHERE orgId = 'org1' AND accountId = ?`,
		target).Scan(&removedAt))
	require.NotNil(t, removedAt, "the target's removedAt must be preserved")
	assert.Equal(t, int64(99), *removedAt)
	var orgCount int
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgMembers WHERE accountId = ?`, guest).Scan(&orgCount))
	assert.Equal(t, 0, orgCount)
	require.NoError(t, tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM orgMembers WHERE orgId = 'org2' AND accountId = ?`,
		target).Scan(&orgCount))
	assert.Equal(t, 1, orgCount)
}

func TestMergeHandlesAllAccountForeignKeys(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	guest, target := seedConversionFixture(t, tx)

	summary, err := tx.ConvertAnonymousAccount(guest, target)
	require.NoError(t, err)
	assert.Equal(t, []string{"guest-session-1"}, summary.GuestSessionIDs)

	// The guest account row is gone (no tombstone).
	_, err = tx.AccountRole(guest)
	assert.ErrorIs(t, err, ErrNoSuchAccount)

	checks := []struct {
		name string
		sql  string
	}{
		{name: "packages.ownerAccountId", sql: `SELECT ownerAccountId FROM packages WHERE id = 'pkg_guest'`},
		{name: "transfers.accountId", sql: `SELECT accountId FROM transfers WHERE id = 'tr1'`},
		{name: "settings.updatedBy", sql: `SELECT updatedBy FROM settings WHERE name = 'BASE_URL'`},
		{name: "auditLog.actorId", sql: `SELECT actorId FROM auditLog WHERE action = 'x'`},
		{name: "groupRoleMap.confirmedBy", sql: `SELECT confirmedBy FROM groupRoleMap WHERE role = 'user'`},
		{name: "invites.createdBy", sql: `SELECT createdBy FROM invites WHERE role = 'user'`},
		{name: "invites.usedBy", sql: `SELECT usedBy FROM invites WHERE role = 'user'`},
	}
	for _, c := range checks {
		var got string
		require.NoError(t, tx.sqlTx.QueryRow(c.sql).Scan(&got), c.name)
		assert.Equal(t, string(target), got, c.name)
	}
}

func TestConvertValidationErrors(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	guest, target := seedConversionFixture(t, tx)

	_, err = tx.ConvertAnonymousAccount(guest, guest)
	assert.ErrorIs(t, err, ErrSelfConversion)

	_, err = tx.ConvertAnonymousAccount("missing", target)
	assert.ErrorIs(t, err, ErrNoSuchAccount)

	_, err = tx.ConvertAnonymousAccount(target, guest)
	assert.ErrorIs(t, err, ErrNotAnonymousAccount)

	// Target must have a login credential.
	_, err = tx.ConvertAnonymousAccount(guest, guest)
	assert.ErrorIs(t, err, ErrSelfConversion)
	require.NoError(t, tx.AddAnonymousAccount("id_guest2",
		testProfile(t, "Anonymous two", ""),
		types.Credential{Type: types.AnonymousCredential, ScopedID: "anon-guest2"},
	))
	_, err = tx.ConvertAnonymousAccount(guest, "id_guest2")
	assert.ErrorIs(t, err, ErrNamedTargetRequired)

	require.NoError(t, tx.SetAccountDisabled(guest, true, time.Now()))
	_, err = tx.ConvertAnonymousAccount(guest, target)
	assert.ErrorIs(t, err, ErrGuestDisabled)
	// Restore the guest, then disable the target.
	require.NoError(t, tx.SetAccountDisabled(guest, false, time.Now()))
	require.NoError(t, tx.SetAccountDisabled(target, true, time.Now()))
	_, err = tx.ConvertAnonymousAccount(guest, target)
	assert.ErrorIs(t, err, ErrTargetDisabled)
}

func TestAccountIsAnonymous(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	guest, target := seedConversionFixture(t, tx)
	anon, err := tx.AccountIsAnonymous(guest)
	require.NoError(t, err)
	assert.True(t, anon)
	anon, err = tx.AccountIsAnonymous(target)
	require.NoError(t, err)
	assert.False(t, anon)
	anon, err = tx.AccountIsAnonymous("missing")
	require.NoError(t, err)
	assert.False(t, anon)
}

// TestPublishedSiteCollisionConflict exercises the defensive published-site
// collision branch. The schema's UNIQUE(grainId, path) index makes this
// collision impossible in a real database, so the test drops the index inside
// its transaction to prove the merge policy keeps the target row and reports
// the conflict if the invariant is ever relaxed.
func TestPublishedSiteCollisionConflict(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()

	addTestData(t, tx)
	guest := types.AccountID("id_guest")
	target := types.AccountID("id_target")
	require.NoError(t, tx.AddAnonymousAccount(guest,
		testProfile(t, "Anonymous guest", ""),
		types.Credential{Type: types.AnonymousCredential, ScopedID: "anon-guest"},
	))
	require.NoError(t, tx.AddAccount(NewAccount{
		ID: target, Role: types.RoleUser, Profile: testProfile(t, "Target", "target"),
	}))
	require.NoError(t, tx.AddCredential(NewCredential{
		AccountID: target, Login: true,
		Credential: types.Credential{Type: types.DevCredential, ScopedID: "target"},
	}))
	_, err = tx.sqlTx.Exec(`DROP INDEX publishedSites_grain_path`)
	require.NoError(t, err)
	_, err = tx.sqlTx.Exec(
		`INSERT INTO publishedSites (publicId, grainId, accountId, path, createdAt, published, allowScripts)
		VALUES ('pubguest', 'grain123', ?, 'docs', 1, 1, 0),
		       ('pubtarget', 'grain123', ?, 'docs', 1, 1, 0)`,
		guest, target,
	)
	require.NoError(t, err)

	preview, err := tx.PreviewAccountMerge(guest, target)
	require.NoError(t, err)
	assert.Equal(t, 0, preview.PublishedSites)
	require.Len(t, preview.Conflicts, 1)
	assert.Equal(t, types.GrainID("grain123"), preview.Conflicts[0].GrainID)
	assert.Equal(t, []string{"published"}, preview.Conflicts[0].Kinds)

	merged, err := tx.MergeAccountResources(guest, target)
	require.NoError(t, err)
	assert.Equal(t, preview, merged)
	var publicIDs []string
	rows, err := tx.sqlTx.Query(
		`SELECT publicId FROM publishedSites WHERE grainId = 'grain123' AND path = 'docs'`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		require.NoError(t, rows.Scan(&id))
		publicIDs = append(publicIDs, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"pubtarget"}, publicIDs)
}
