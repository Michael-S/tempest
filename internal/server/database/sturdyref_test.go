package database

import (
	"crypto/sha256"
	"database/sql"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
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

// The grain-object unique index is owner-scoped (M17-13): a target grain's
// attachment for a source object must coexist with the source grain's own
// saved reference for the same object, and FindGrainObjectRef must select by
// owner as well as grainId.
func TestSturdyRefUniqueIndexIsOwnerScoped(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		oid := newTestObjectID(t, 12)
		_, err := tx.SaveSturdyRef(
			SturdyRefKey{Token: []byte("source-token"), OwnerType: "grain", Owner: "grainS"},
			SturdyRefValue{
				Expires:     time.Unix(math.MaxInt64, 0),
				GrainID:     "grainS",
				ObjectID:    oid,
				Label:       "source",
				SealedToken: []byte("src-sealed"),
			},
		)
		require.NoError(t, err)
		_, err = tx.SaveSturdyRef(
			SturdyRefKey{Token: []byte("target-token"), OwnerType: "grain", Owner: "grainT"},
			SturdyRefValue{
				Expires:               time.Unix(math.MaxInt64, 0),
				GrainID:               "grainS",
				ObjectID:              oid,
				Label:                 "target",
				SealedToken:           []byte("tgt-sealed"),
				AttenuatedPermissions: "tf",
			},
		)
		require.NoError(t, err, "the target attachment must not collide with the source's own row")

		src, found, err := tx.FindGrainObjectRef("grainS", "grainS", oid)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "source", src.Label)
		assert.Empty(t, src.AttenuatedPermissions)

		tgt, found, err := tx.FindGrainObjectRef("grainT", "grainS", oid)
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "target", tgt.Label)
		assert.Equal(t, "tf", tgt.AttenuatedPermissions)
		assert.NotEqual(t, src.SealedToken, tgt.SealedToken)

		// A second row for the same (owner, grainId, objectId) is refused.
		_, err = tx.SaveSturdyRef(
			SturdyRefKey{Token: []byte("duplicate"), OwnerType: "grain", Owner: "grainT"},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0),
				GrainID:  "grainS",
				ObjectID: oid,
			},
		)
		require.Error(t, err)
	})
}

// Attachment queries (M17-13): a target grain lists only its own cross-grain
// rows, the hash lookup finds them, updating narrows the stored cap, and
// DeleteGrainAttachmentsByOwner removes only that owner's rows.
func TestGrainAttachmentQueries(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		oid := newTestObjectID(t, 13)
		_, err := tx.SaveSturdyRef(
			SturdyRefKey{Token: []byte("source-own"), OwnerType: "grain", Owner: "grainS"},
			SturdyRefValue{Expires: time.Unix(math.MaxInt64, 0), GrainID: "grainS", ObjectID: oid, Label: "own"},
		)
		require.NoError(t, err)
		targetKey := SturdyRefKey{Token: []byte("target-att"), OwnerType: "grain", Owner: "grainT"}
		hash, err := tx.SaveSturdyRef(targetKey, SturdyRefValue{
			Expires:               time.Unix(math.MaxInt64, 0),
			GrainID:               "grainS",
			ObjectID:              oid,
			Label:                 "offered",
			SealedToken:           []byte("sealed"),
			AttenuatedPermissions: "tf",
		})
		require.NoError(t, err)
		_, err = tx.SaveSturdyRef(
			SturdyRefKey{Token: []byte("other-att"), OwnerType: "grain", Owner: "grainU"},
			SturdyRefValue{Expires: time.Unix(math.MaxInt64, 0), GrainID: "grainS", ObjectID: newTestObjectID(t, 14), Label: "u"},
		)
		require.NoError(t, err)

		rows, err := tx.GrainAttachedCapabilities("grainT")
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "offered", rows[0].Label)
		assert.Equal(t, types.GrainID("grainS"), rows[0].SourceGrain)
		assert.Equal(t, "tf", rows[0].AttenuatedPermissions)
		assert.Equal(t, []byte("sealed"), rows[0].SealedToken)

		byHash, found, err := tx.GrainAttachmentByHash("grainT", hash[:])
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "grainS", string(byHash.GrainID))
		_, found, err = tx.GrainAttachmentByHash("grainU", hash[:])
		require.NoError(t, err)
		assert.False(t, found, "another owner must not resolve T's attachment hash")

		require.NoError(t, tx.UpdateGrainAttachmentAttenuation("grainT", "grainS", oid, "ff"))
		byHash, found, err = tx.GrainAttachmentByHash("grainT", hash[:])
		require.NoError(t, err)
		require.True(t, found)
		assert.Equal(t, "ff", byHash.AttenuatedPermissions)

		n, err := tx.DeleteGrainAttachmentsByOwner("grainT")
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		_, found, err = tx.GrainAttachmentByHash("grainT", hash[:])
		require.NoError(t, err)
		assert.False(t, found)
		// The source grain's own row is untouched.
		_, found, err = tx.FindGrainObjectRef("grainS", "grainS", oid)
		require.NoError(t, err)
		assert.True(t, found)
	})
}

// Migration 24 adds sturdyRefs.attenuatedPermissions and rebuilds the unique
// index owner-scoped, preserving existing rows (NULL cap, old token) and is
// idempotent when rerun.
func TestMigration24PreservesExistingSturdyRefs(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, migrateList(sqlDB, quietLog(), migrations[:23]))

	_, err := sqlDB.Exec(
		`INSERT INTO sturdyRefs(sha256, ownerType, owner, expires, createdAt, label, token)
		 VALUES (x'1122', 'grain', 'grainOld', 9999999999, 1, 'old', x'3344')`,
	)
	require.NoError(t, err)

	require.NoError(t, Migrate(sqlDB, quietLog()))

	var (
		capStr sql.NullString
		token  []byte
		label  sql.NullString
	)
	require.NoError(t, sqlDB.QueryRow(
		`SELECT attenuatedPermissions, token, label FROM sturdyRefs WHERE sha256 = x'1122'`,
	).Scan(&capStr, &token, &label))
	assert.False(t, capStr.Valid, "existing rows keep a NULL attenuation cap")
	assert.Equal(t, []byte{0x33, 0x44}, token)
	assert.Equal(t, "old", label.String)

	var indexSQL string
	require.NoError(t, sqlDB.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'sturdyrefs_grain_object'`,
	).Scan(&indexSQL))
	assert.Contains(t, indexSQL, "owner, grainId, objectId")

	// The migration function itself is idempotent.
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	require.NoError(t, upgradeSturdyRefPermissions(tx))
	require.NoError(t, upgradeSturdyRefPermissions(tx))
	require.NoError(t, tx.Commit())
}
