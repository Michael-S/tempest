package database

import (
	"math"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

func TestAddViewInsertsKeyringEntry(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		oid := newTestObjectID(t, 7)

		id, err := tx.AccountKeyring("id_alice").AddView("grain123", oid, []bool{true, false})
		require.NoError(t, err)
		require.NotEmpty(t, id)
		assert.NotEqual(t, "grain123", string(id),
			"a non-root view must not reuse the grain id")

		views, err := tx.AccountKeyring("id_alice").Views()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, id, views[0].ID)
		assert.Equal(t, "grain123", string(views[0].GrainID))
		assert.Equal(t, []bool{true, false}, views[0].Permissions)
		require.True(t, views[0].ObjectID.IsValid())
		assert.Equal(t, uint64(7), views[0].ObjectID.Uint64(0))

		// The root view is not part of this listing, and the grain entry that
		// AddGrain created is untouched.
		assert.Equal(t, 2, countRows(t, tx, "keyringEntries"))
	})
}

func TestAddViewIsIdempotent(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		viewTestGrain(t, tx)
		oid := newTestObjectID(t, 7)

		first, err := tx.AccountKeyring("id_alice").AddView("grain123", oid, []bool{true, false})
		require.NoError(t, err)
		refsBefore := countRows(t, tx, "sturdyRefs")

		second, err := tx.AccountKeyring("id_alice").AddView("grain123", oid, []bool{false, true})
		require.NoError(t, err)
		assert.Equal(t, first, second, "opening the same view twice must reuse the entry")
		assert.Equal(t, refsBefore, countRows(t, tx, "sturdyRefs"),
			"a repeat open must not mint a second sturdyRef")

		views, err := tx.AccountKeyring("id_alice").Views()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, []bool{true, true}, views[0].Permissions,
			"the stored permissions are the union, never narrowed")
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
