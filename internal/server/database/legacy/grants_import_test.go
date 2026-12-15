package legacy

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/internal/server/database"
)

// importSnapshot imports a snapshot in a temp dir and returns a tx over the
// resulting database. The caller must not close the returned tx before the
// test ends (it rolls back on cleanup).
func importSnapshot(t *testing.T, snapshotDir string) database.Tx {
	t.Helper()
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	require.NoError(t, Import(sqlitePath, snapshotDir))

	sqlDB, err := sql.Open("sqlite3", sqlitePath)
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { db.Close() })
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { tx.Rollback() })
	return tx
}

// TestImportGrantsFromApiTokens covers M2-04's legacy-parity mapping: modern
// Sandstorm stores grain sharing in apiTokens, and each named grantee must
// become a grants row with the permission set its roleAssignment encodes.
func TestImportGrantsFromApiTokens(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id":       "id_alice",
			"type":      "account",
			"isAdmin":   true,
			"signupKey": true,
			"profile":   bson.M{"name": "Alice", "handle": "alice"},
		},
		bson.M{
			"_id":       "id_bob",
			"type":      "account",
			"signupKey": true,
			"profile":   bson.M{"name": "Bob", "handle": "bob"},
		},
		bson.M{
			"_id":       "id_carol",
			"type":      "account",
			"signupKey": true,
			"profile":   bson.M{"name": "Carol", "handle": "carol"},
		},
	)
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Shared Grain",
		"userId":    "id_alice",
		// Two permissions and one "viewer" role granting only the first.
		"cachedViewInfo": bson.M{
			"permissions": []bson.M{{"name": "read"}, {"name": "write"}},
			"roles": []bson.M{
				{"title": bson.M{"defaultText": "viewer"}, "permissions": []bool{true, false}},
			},
		},
	})
	writeCollection(t, snapshotDir, "apiTokens",
		// Bob gets full access.
		bson.M{
			"_id":            "token_bob",
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"user": bson.M{"accountId": "id_bob"}},
			"roleAssignment": bson.M{"allAccess": nil},
			"created":        time.Now(),
		},
		// Carol gets the viewer role.
		bson.M{
			"_id":            "token_carol",
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"user": bson.M{"accountId": "id_carol"}},
			"roleAssignment": bson.M{"roleId": int32(0)},
		},
		// A plain share link: no named grantee, must be skipped.
		bson.M{
			"_id":     "token_webkey",
			"grainId": "grain123",
			"owner":   bson.M{"webkey": nil},
		},
		// A revoked share must be skipped.
		bson.M{
			"_id":            "token_revoked",
			"grainId":        "grain123",
			"owner":          bson.M{"user": bson.M{"accountId": "id_bob"}},
			"revoked":        true,
			"roleAssignment": bson.M{"allAccess": nil},
		},
	)

	tx := importSnapshot(t, snapshotDir)

	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, grants, 2, "only the two named, live shares become grants")

	byGrantee := map[string][]bool{}
	for _, g := range grants {
		byGrantee[string(g.GranteeID)] = g.Permissions
	}
	assert.Equal(t, []bool{true, true}, byGrantee["id_bob"],
		"allAccess maps to every permission")
	assert.Equal(t, []bool{true, false}, byGrantee["id_carol"],
		"roleId resolves against the grain's cached role table")

	perms, err := tx.AccountGrainPermissions("id_bob", "grain123")
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true}, perms)

	views, err := tx.AccountKeyring("id_carol").AllUiViews()
	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Equal(t, "Shared Grain", views[0].Grain.Title)
	assert.Equal(t, []bool{true, false}, views[0].Permissions)
}

// TestImportGrantsFromLegacyUsers covers the older export shape, where the
// grain document carried a `users` array with explicit permission sets.
func TestImportGrantsFromLegacyUsers(t *testing.T) {
	snapshotDir := t.TempDir()
	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id": "id_alice", "type": "account", "isAdmin": true,
			"signupKey": true,
			"profile":   bson.M{"name": "Alice", "handle": "alice"},
		},
		bson.M{
			"_id": "id_bob", "type": "account", "signupKey": true,
			"profile": bson.M{"name": "Bob", "handle": "bob"},
		},
	)
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "Old Shape Grain",
		"userId":    "id_alice",
		"users": []bson.M{
			{"accountId": "id_bob", "permissions": "tf"},
		},
	})

	tx := importSnapshot(t, snapshotDir)

	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, "id_bob", string(grants[0].GranteeID))
	assert.Equal(t, "id_alice", string(grants[0].GrantorID))
	assert.Equal(t, []bool{true, false}, grants[0].Permissions)
}
