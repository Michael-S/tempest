package servermain

import (
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// sharingTokenWithNote returns the listed permission set for the token with
// the given note. Notes are unique in these tests.
func sharingTokenWithNote(t *testing.T, tx database.Tx, grainID types.GrainID, note string) []bool {
	t.Helper()
	tokens, err := tx.SharingTokensForGrain(grainID)
	require.NoError(t, err)
	for _, token := range tokens {
		if token.Note == note {
			return token.Permissions
		}
	}
	t.Fatalf("no sharing token with note %q", note)
	return nil
}

// bobWithGrant adds a non-owner account holding the given permissions on
// grain123.
func bobWithGrant(t *testing.T, tx database.Tx, perms []bool) types.AccountID {
	t.Helper()
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", perms))
	return "id_bob"
}

func TestMakeSharingTokenRejectsEmptyRequest(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	bob := bobWithGrant(t, tx, []bool{true, false})

	_, err := makeSharingToken(tx, bob, "grain123", nil, "note", 0)
	assert.ErrorIs(t, err, ErrEmptySharingTokenPermissions)
}

func TestMakeSharingTokenRejectsEmptyRequestForOwner(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)

	// Once the app's permission list is cached, an empty request from the
	// owner is a UI bug too: the owner holds every permission.
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	_, err = viewInfo.NewPermissions(2)
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))

	_, err = makeSharingToken(tx, owner, "grain123", nil, "note", 0)
	assert.ErrorIs(t, err, ErrEmptySharingTokenPermissions)
}

func TestMakeSharingTokenEmptyRequestAllowedWhenCallerHoldsNothing(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	bob := bobWithGrant(t, tx, []bool{false, false})

	_, err := makeSharingToken(tx, bob, "grain123", nil, "note", 0)
	assert.NoError(t, err)
	assert.Empty(t, sharingTokenWithNote(t, tx, "grain123", "note"))
}

func TestMakeSharingTokenClampsToCaller(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	bob := bobWithGrant(t, tx, []bool{true, false})

	_, err := makeSharingToken(
		tx, bob, "grain123", []bool{true, true}, "note", 0,
	)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, false}, sharingTokenWithNote(t, tx, "grain123", "note"))
}

func TestMakeSharingTokenOwnerGetsAll(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)

	// The owner's keyring entry is empty (AddGrain attaches one with an
	// empty set); the owner must still be able to grant every permission.
	_, err := makeSharingToken(
		tx, owner, "grain123", []bool{true, true, true}, "note", 0,
	)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true, true}, sharingTokenWithNote(t, tx, "grain123", "note"))
}

func TestMakeSharingTokenExpiry(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)

	raw, err := makeSharingToken(tx, owner, "grain123", []bool{true}, "expiring", 60)
	require.NoError(t, err)
	ref, err := tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     []byte(raw),
		OwnerType: "external-api",
	})
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now().Add(60*time.Second), ref.Expires, 10*time.Second)

	raw, err = makeSharingToken(tx, owner, "grain123", []bool{true}, "forever", 0)
	require.NoError(t, err)
	ref, err = tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     []byte(raw),
		OwnerType: "external-api",
	})
	require.NoError(t, err)
	// Compare Unix seconds, not time.Time values: time.Unix(math.MaxInt64, 0)
	// overflows Go's internal seconds-since-year-1 representation, so its
	// Time compares as if it were in the past.
	assert.Greater(t, ref.Expires.Unix(), time.Now().Add(100*365*24*time.Hour).Unix())
}

// TestMakeSharingTokenClampsRoleSelection is M2-01's "role-expansion" case:
// the shell turns a role into its permission bits, and the token must carry
// exactly those bits - no more (the caller cannot widen them) and no fewer.
func TestMakeSharingTokenClampsRoleSelection(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)

	// The app declares three permissions with a "viewer" role granting only
	// the middle one. The role's own list is what the shell sends.
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	_, err = viewInfo.NewPermissions(3)
	require.NoError(t, err)
	roles, err := viewInfo.NewRoles(1)
	require.NoError(t, err)
	roleBits, err := roles.At(0).NewPermissions(3)
	require.NoError(t, err)
	roleBits.Set(1, true)
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))

	viewer := []bool{false, true, false}
	_, err = makeSharingToken(tx, owner, "grain123", viewer, "viewer role", 0)
	require.NoError(t, err)
	assert.Equal(t, viewer, sharingTokenWithNote(t, tx, "grain123", "viewer role"))
}

func TestRequireGrainOwner(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      "id_alice",
		Role:    types.RoleUser,
		Profile: testProfile(t),
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123",
		PkgID:   "pkg123",
		OwnerID: "id_alice",
		Title:   "Test grain",
	}))
	addTestAccount(t, tx, "id_bob")

	assert.NoError(t, requireGrainOwner(tx, "id_alice", "grain123"))
	assert.ErrorIs(t, requireGrainOwner(tx, "id_bob", "grain123"), ErrNotGrainOwner)
}
