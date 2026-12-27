package database

import (
	"database/sql"
	"math"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// newTestObjectID builds the canonical object id of a saved view. Tests only
// need distinct, encodable structs; the app decides what the contents mean.
func newTestObjectID(t *testing.T, marker uint64) capnp.Struct {
	t.Helper()
	_, seg, err := capnp.NewMessage(capnp.SingleSegment(nil))
	require.NoError(t, err)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	return oid
}

// viewTestGrain seeds accounts and the grain all view tests use (grain123,
// owned by id_alice, with the root keyring entry AddGrain creates).
func viewTestGrain(t *testing.T, tx Tx) {
	t.Helper()
	addTestData(t, tx)
}

// TestViewKeyringRoundTripAndIdempotentAttach covers M17-17 R1/R2: a keyring
// entry carries its view id, grain id/owner, account, object id, title
// (falling back to the grain title), permissions, root flag and timestamps;
// re-opening the same view is idempotent; resolution by id returns the owner
// and permission set; and only non-root views can be renamed/dropped.
func TestViewKeyringRoundTripAndIdempotentAttach(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		keyring := tx.AccountKeyring("id_alice")

		views, err := keyring.ViewsForAccount()
		require.NoError(t, err)
		require.Len(t, views, 1, "the grain's root view is the first keyring row")
		root := views[0]
		assert.Equal(t, "grain123", string(root.ID))
		assert.Equal(t, "grain123", string(root.GrainID))
		assert.Equal(t, "id_alice", string(root.AccountID))
		assert.Equal(t, "id_alice", string(root.GrainOwner))
		assert.Equal(t, "Example Grain", root.Title)
		assert.True(t, root.IsRoot)
		assert.False(t, root.ObjectID.IsValid())
		assert.NotZero(t, root.CreatedAt)
		assert.NotZero(t, root.UpdatedAt)

		// The keyringEntries row itself carries the migration-25 per-view
		// columns, not only the joined sturdyRef.
		var (
			colGrainID string
			colOID     []byte
			colIsRoot  int
			colCreated sql.NullInt64
		)
		require.NoError(t, tx.sqlTx.QueryRow(
			`SELECT grainId, objectId, isRoot, createdAt FROM keyringEntries
			 WHERE id = 'grain123' AND accountId = 'id_alice'`,
		).Scan(&colGrainID, &colOID, &colIsRoot, &colCreated))
		assert.Equal(t, "grain123", colGrainID)
		assert.Empty(t, colOID)
		assert.Equal(t, 1, colIsRoot)
		assert.True(t, colCreated.Valid)

		oid := newTestObjectID(t, 7)
		first, err := keyring.AddView("grain123", oid, []bool{true, false})
		require.NoError(t, err)
		refsBefore := countRows(t, tx, "sturdyRefs")
		second, err := keyring.AddView("grain123", oid, []bool{false, true})
		require.NoError(t, err)
		assert.Equal(t, first, second, "opening the same view twice reuses the entry")
		assert.Equal(t, refsBefore, countRows(t, tx, "sturdyRefs"),
			"a repeat attach must not mint a second sturdyRef")
		assert.Equal(t, 2, countRows(t, tx, "keyringEntries"))

		views, err = keyring.ViewsForAccount()
		require.NoError(t, err)
		require.Len(t, views, 2)
		saved := views[1]
		assert.Equal(t, first, saved.ID)
		assert.Equal(t, "grain123", string(saved.GrainID))
		assert.Equal(t, "id_alice", string(saved.AccountID))
		assert.Equal(t, "id_alice", string(saved.GrainOwner))
		assert.Equal(t, "Example Grain", saved.Title, "no own title yet: grain title fallback")
		assert.False(t, saved.IsRoot)
		assert.Equal(t, []bool{true, true}, saved.Permissions,
			"the stored permissions are the union, never narrowed")
		require.True(t, saved.ObjectID.IsValid())
		assert.Equal(t, uint64(7), saved.ObjectID.Uint64(0))
		assert.NotZero(t, saved.CreatedAt)
		assert.NotZero(t, saved.UpdatedAt)

		var (
			vGrainID string
			vOID     []byte
			vIsRoot  int
			vTitle   string
			vCreated sql.NullInt64
			vUpdated sql.NullInt64
		)
		require.NoError(t, tx.sqlTx.QueryRow(
			`SELECT grainId, objectId, isRoot, viewTitle, createdAt, updatedAt
			 FROM keyringEntries WHERE id = ? AND accountId = 'id_alice'`, first,
		).Scan(&vGrainID, &vOID, &vIsRoot, &vTitle, &vCreated, &vUpdated))
		assert.Equal(t, "grain123", vGrainID)
		assert.NotEmpty(t, vOID)
		assert.Equal(t, 0, vIsRoot)
		assert.Empty(t, vTitle)
		assert.True(t, vCreated.Valid)
		assert.True(t, vUpdated.Valid)

		resolved, found, err := keyring.View(first)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, saved.ID, resolved.ID)
		assert.Equal(t, "id_alice", string(resolved.GrainOwner))
		assert.Equal(t, []bool{true, true}, resolved.Permissions)
		_, found, err = tx.AccountKeyring("id_bob").View(first)
		require.NoError(t, err)
		assert.False(t, found, "another account must not resolve alice's view id")

		require.NoError(t, keyring.RenameView(first, "Saved Doc"))
		resolved, found, err = keyring.View(first)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "Saved Doc", resolved.Title)
		assert.ErrorIs(t, keyring.RenameView("grain123", "Nope"), ErrCannotRenameRootView)
		assert.ErrorIs(t, keyring.RenameView("missing", "Nope"), ErrNoSuchView)

		nonRoot, err := keyring.Views()
		require.NoError(t, err)
		require.Len(t, nonRoot, 1)
		assert.Equal(t, first, nonRoot[0].ID)
	})
}

// TestGrainListPreservesRootAndShowsMultipleViews checks that the existing
// one-row-per-grain summary (AllUiViews) is unchanged while the new per-view
// listing returns the root row plus every saved view, and that ViewsForGrain
// scopes to one grain.
func TestGrainListPreservesRootAndShowsMultipleViews(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		keyring := tx.AccountKeyring("id_alice")
		first, err := keyring.AddView("grain123", newTestObjectID(t, 7), []bool{true, false})
		require.NoError(t, err)
		second, err := keyring.AddView("grain123", newTestObjectID(t, 8), []bool{true, true})
		require.NoError(t, err)
		require.NotEqual(t, first, second)

		rootList, err := keyring.AllUiViews()
		require.NoError(t, err)
		require.Len(t, rootList, 1, "the grain list stays one row per grain")
		assert.Equal(t, "grain123", string(rootList[0].Grain.ID))
		assert.Equal(t, "Example Grain", rootList[0].Grain.Title)
		assert.Empty(t, rootList[0].Permissions,
			"saved views must not be merged into the root grain summary")

		views, err := keyring.ViewsForAccount()
		require.NoError(t, err)
		require.Len(t, views, 3, "one root row plus the two saved views")
		assert.True(t, views[0].IsRoot)
		assert.Equal(t, "grain123", string(views[0].ID))
		assert.False(t, views[1].IsRoot)
		assert.False(t, views[2].IsRoot)
		seen := map[types.ViewID]bool{}
		for _, v := range views {
			seen[v.ID] = true
		}
		assert.True(t, seen[first] && seen[second])

		forGrain, err := keyring.ViewsForGrain("grain123")
		require.NoError(t, err)
		assert.Len(t, forGrain, 3)
		other, err := keyring.ViewsForGrain("other-grain")
		require.NoError(t, err)
		assert.Empty(t, other)

		// Trashing the grain hides all of its views from the live listing;
		// the trash summary still shows the one root row.
		require.NoError(t, tx.TrashGrain("grain123", time.Unix(100, 0)))
		views, err = keyring.ViewsForAccount()
		require.NoError(t, err)
		assert.Empty(t, views)
		trashed, err := keyring.AllTrashedViews()
		require.NoError(t, err)
		require.Len(t, trashed, 1)
		assert.Equal(t, "grain123", string(trashed[0].Grain.ID))
	})
}

// TestDeleteGrainCascadesAllViewsButDropViewKeepsGrain covers R3: dropping one
// saved view removes only that row (the grain and its other views survive),
// while permanently deleting the grain removes every account's views for it.
func TestDeleteGrainCascadesAllViewsButDropViewKeepsGrain(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		alice := tx.AccountKeyring("id_alice")
		bob := tx.AccountKeyring("id_bob")
		drop, err := alice.AddView("grain123", newTestObjectID(t, 7), []bool{true})
		require.NoError(t, err)
		keep, err := alice.AddView("grain123", newTestObjectID(t, 8), []bool{true})
		require.NoError(t, err)
		bobView, err := bob.AddView("grain123", newTestObjectID(t, 9), []bool{true})
		require.NoError(t, err)
		require.Equal(t, 4, countRows(t, tx, "keyringEntries"))

		require.NoError(t, alice.RemoveView(drop))
		assert.Equal(t, 1, countRows(t, tx, "grains"), "dropping a view keeps the grain")
		assert.Equal(t, 3, countRows(t, tx, "keyringEntries"))
		views, err := alice.ViewsForAccount()
		require.NoError(t, err)
		require.Len(t, views, 2)
		assert.Equal(t, "grain123", string(views[0].ID))
		assert.Equal(t, keep, views[1].ID)

		require.NoError(t, bob.RemoveView(bobView))
		require.NoError(t, alice.RemoveView(keep))
		// Re-add one so the cascade has a non-root row to remove too.
		_, err = alice.AddView("grain123", newTestObjectID(t, 10), []bool{false, true})
		require.NoError(t, err)
		_, err = bob.AddView("grain123", newTestObjectID(t, 11), []bool{true})
		require.NoError(t, err)

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.Equal(t, 0, countRows(t, tx, "grains"))
		assert.Equal(t, 0, countRows(t, tx, "keyringEntries"),
			"every account's root and saved views cascade with the grain")
		assert.Equal(t, 0, countRows(t, tx, "sturdyRefs"),
			"the views' sturdyRefs go with the grain")
	})
}

func TestAddViewIsPerAccount(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		oid := newTestObjectID(t, 7)

		alice, err := tx.AccountKeyring("id_alice").AddView("grain123", oid, []bool{true, true})
		require.NoError(t, err)
		bob, err := tx.AccountKeyring("id_bob").AddView("grain123", oid, []bool{true, false})
		require.NoError(t, err)
		assert.NotEqual(t, alice, bob, "two accounts' entries for one view are separate rows")

		bobViews, err := tx.AccountKeyring("id_bob").Views()
		require.NoError(t, err)
		require.Len(t, bobViews, 1)
		assert.Equal(t, bob, bobViews[0].ID)
	})
}

func TestRemoveViewDeletesEntryAndRef(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		refsBefore := countRows(t, tx, "sturdyRefs")

		id, err := tx.AccountKeyring("id_alice").AddView("grain123", newTestObjectID(t, 7), []bool{true})
		require.NoError(t, err)
		require.NoError(t, tx.AccountKeyring("id_alice").RemoveView(id))

		views, err := tx.AccountKeyring("id_alice").Views()
		require.NoError(t, err)
		assert.Empty(t, views)
		assert.Equal(t, refsBefore, countRows(t, tx, "sturdyRefs"),
			"the entry's sturdyRef goes with it")
		assert.Equal(t, 1, countRows(t, tx, "keyringEntries"),
			"only the grain's own keyring entry is left")

		// Idempotent: removing it again is a no-op, not an error.
		require.NoError(t, tx.AccountKeyring("id_alice").RemoveView(id))
	})
}

func TestRemoveViewRootRefused(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)

		// The grain's root view is keyed by the grain id and has a NULL object
		// id; close() must not be able to detach it.
		err := tx.AccountKeyring("id_alice").RemoveView("grain123")
		require.ErrorIs(t, err, ErrCannotRemoveRootView)
		assert.Equal(t, 1, countRows(t, tx, "keyringEntries"))
		assert.Equal(t, 1, countRows(t, tx, "sturdyRefs"))
	})
}

func TestRemoveViewOnlyTouchesOwnEntry(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)

		id, err := tx.AccountKeyring("id_alice").AddView("grain123", newTestObjectID(t, 7), []bool{true})
		require.NoError(t, err)
		// Another account naming alice's entry id must not delete it.
		require.NoError(t, tx.AccountKeyring("id_bob").RemoveView(id))
		views, err := tx.AccountKeyring("id_alice").Views()
		require.NoError(t, err)
		assert.Len(t, views, 1)
	})
}

func TestAddViewExpiresNever(t *testing.T) {
	// The keyring listing filters stale refs by expiry; an opened view must not
	// disappear from the account's list after a while.
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		_, err := tx.AccountKeyring("id_alice").AddView("grain123", newTestObjectID(t, 7), nil)
		require.NoError(t, err)

		var expires int64
		require.NoError(t, tx.sqlTx.QueryRow(
			`SELECT expires FROM sturdyRefs WHERE objectId IS NOT NULL`).Scan(&expires))
		// The same "never" marker AttachGrain uses; time.Unix overflows at this
		// magnitude, so compare the stored seconds rather than a Time.
		assert.Equal(t, int64(math.MaxInt64), expires)
	})
}
