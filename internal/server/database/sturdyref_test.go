package database

import (
	"crypto/sha256"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Save and restore a sturdyRef, and verify that the value is the same.
func TestSturdyRefSaveRestore(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		key := SturdyRefKey{
			Token:     tokenutil.GenToken(),
			OwnerType: "grain",
			Owner:     "grain123",
		}
		value := SturdyRefValue{
			Expires: time.Unix(math.MaxInt64, 0), // Effectively never.
			GrainID: "grain456",
			// TODO: fill something in for the struct.
		}

		_, err := tx.SaveSturdyRef(key, value)
		require.NoError(t, err)

		restored, err := tx.RestoreSturdyRef(key)
		require.NoError(t, err)
		require.Equal(t, value, restored)
	})
}

// Save and restore a sturdyRef with an empty grain ID.
func TestSturdyRefSaveRestoreNullGrainID(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		key := SturdyRefKey{
			Token:     tokenutil.GenToken(),
			OwnerType: "grain",
			Owner:     "grain123",
		}
		value := SturdyRefValue{
			Expires: time.Unix(math.MaxInt64, 0), // Effectively never.
			// TODO: fill something in for the struct.
		}

		_, err := tx.SaveSturdyRef(key, value)
		require.NoError(t, err)

		restored, err := tx.RestoreSturdyRef(key)
		require.NoError(t, err)
		require.Equal(t, value, restored)
	})
}

// Try to restore an expired sturdyRef; it should fail.
func TestSturdyRefRestoreExpired(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		key := SturdyRefKey{
			Token:     tokenutil.GenToken(),
			OwnerType: "grain",
			Owner:     "grain123",
		}
		value := SturdyRefValue{
			Expires: time.Now().Add(-1 * time.Second),
			GrainID: "grain456",
		}

		_, err := tx.SaveSturdyRef(key, value)
		require.NoError(t, err)

		_, err = tx.RestoreSturdyRef(key)
		require.NotNil(t, err, "restoring expired sturdyRef should fail")
	})
}

// DeleteGrainRefByToken is the query behind SandstormApi.drop: it must only
// ever remove a row the calling grain saved, and must report a missing row
// rather than failing, because drop is idempotent.
func TestDeleteGrainRefByTokenIsScopedToGrain(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		oid := newTestObjectID(t, 11)
		token := tokenutil.GenToken()
		_, err := tx.SaveSturdyRef(
			SturdyRefKey{Token: token, OwnerType: "grain", Owner: "grain123"},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0),
				GrainID:  "grain123",
				ObjectID: oid,
				Label:    "board",
			},
		)
		require.NoError(t, err)

		// Another grain presenting the same token must not delete the row.
		_, found, err := tx.DeleteGrainRefByToken("grain456", token)
		require.NoError(t, err)
		require.False(t, found)
		_, err = tx.RestoreSturdyRef(SturdyRefKey{
			Token: token, OwnerType: "grain", Owner: "grain123",
		})
		require.NoError(t, err, "only the grain that saved a token may drop it")

		ref, found, err := tx.DeleteGrainRefByToken("grain123", token)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "board", ref.Label)
		require.True(t, ref.ObjectID.IsValid())
		assert.Equal(t, uint64(11), ref.ObjectID.Uint64(0))

		// Idempotent: a second drop finds nothing and does not error.
		_, found, err = tx.DeleteGrainRefByToken("grain123", token)
		require.NoError(t, err)
		assert.False(t, found)
	})
}

// A user's keyring entry for a saved object is a second reference to it:
// CountRefsToObject must see it (so MainView.drop waits), and the grain's
// delete must not remove it.
func TestCountRefsToObjectIncludesKeyringViews(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		oid := newTestObjectID(t, 7)
		_, err := tx.SaveSturdyRef(
			SturdyRefKey{Token: tokenutil.GenToken(), OwnerType: "grain", Owner: "grain123"},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0),
				GrainID:  "grain123",
				ObjectID: oid,
			},
		)
		require.NoError(t, err)

		n, err := tx.CountRefsToObject("grain123", oid)
		require.NoError(t, err)
		assert.Equal(t, 1, n)

		// The root keyring entry AttachGrain created has no object id, so it
		// does not count as a reference to this object.
		_, err = tx.AccountKeyring("id_alice").AddView("grain123", oid, []bool{true})
		require.NoError(t, err)
		n, err = tx.CountRefsToObject("grain123", oid)
		require.NoError(t, err)
		assert.Equal(t, 2, n)

		removed, err := tx.DeleteRefsToObject("grain123", oid)
		require.NoError(t, err)
		assert.Equal(t, 1, removed, "only the grain-held row is the grain's to delete")
		n, err = tx.CountRefsToObject("grain123", oid)
		require.NoError(t, err)
		assert.Equal(t, 1, n, "the user's keyring view survives")
	})
}

func TestGrainSavedCapabilitiesListsOnlyThisGrain(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		token := []byte("super-secret-bearer-token")
		oid := newTestObjectID(t, 9)
		_, err := tx.SaveSturdyRef(
			SturdyRefKey{Token: token, OwnerType: "grain", Owner: "grain123"},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0),
				GrainID:  "grain123",
				ObjectID: oid,
				Label:    "calendar",
			},
		)
		require.NoError(t, err)
		// Another grain's saved capability must not appear in the listing.
		_, err = tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     tokenutil.GenToken(),
				OwnerType: "grain",
				Owner:     "grain456",
			},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0),
				GrainID:  "grain456",
				ObjectID: newTestObjectID(t, 10),
				Label:    "other",
			},
		)
		require.NoError(t, err)

		caps, err := tx.GrainSavedCapabilities("grain123")
		require.NoError(t, err)
		require.Len(t, caps, 1)
		entry := caps[0]
		assert.Equal(t, "calendar", entry.Label)
		require.True(t, entry.ObjectID.IsValid())
		assert.Equal(t, uint64(9), entry.ObjectID.Uint64(0))
		want := sha256.Sum256(token)
		assert.Equal(t, want[:8], entry.TokenHashPrefix,
			"the listing carries a hash prefix, never the token")
		assert.NotContains(t, string(entry.TokenHashPrefix), string(token))
		assert.WithinDuration(t, time.Now(), entry.CreatedAt, time.Minute)
	})
}
