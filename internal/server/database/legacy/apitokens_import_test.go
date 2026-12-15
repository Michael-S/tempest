package legacy

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/internal/server/database"
)

// sandstormTokenID is how Sandstorm stores a token in the apiTokens
// collection: the _id is the standard-base64 encoding of the token's sha256.
func sandstormTokenID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func testTokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// TestImportAPIWebkeyTokens covers M6-03a's legacy-parity mapping: a
// Sandstorm webkey-owned API token (forSharing false) becomes an apiTokens
// row keyed by the raw sha256 decoded from the base64 _id, so a client still
// holding the old token matches. Share links (forSharing true), revoked,
// expired, saved-capability and unknown-creator tokens are skipped.
func TestImportAPIWebkeyTokens(t *testing.T) {
	snapshotDir := t.TempDir()
	future := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Millisecond)
	past := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Millisecond)
	createdAt := time.Date(2024, 3, 4, 5, 6, 7, 0, time.UTC)

	writeCollection(t, snapshotDir, "users",
		bson.M{
			"_id": "id_alice", "type": "account", "isAdmin": true,
			"signupKey": true,
			"profile":   bson.M{"name": "Alice", "handle": "alice"},
		},
	)
	writeCollection(t, snapshotDir, "packages", importTestPackage(t, "pkg123"))
	writeCollection(t, snapshotDir, "grains", bson.M{
		"_id":       "grain123",
		"packageId": "pkg123",
		"title":     "API Grain",
		"userId":    "id_alice",
		"cachedViewInfo": bson.M{
			"permissions": []bson.M{{"name": "read"}, {"name": "write"}, {"name": "admin"}},
			"roles": []bson.M{
				{"title": bson.M{"defaultText": "viewer"}, "permissions": []bool{true, false, false}},
			},
		},
	})
	writeCollection(t, snapshotDir, "apiTokens",
		// A real API token: roleAssignment picks the viewer role, and it has
		// a petname, creator and expiry.
		bson.M{
			"_id":            sandstormTokenID("secret-api-token"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"petname":        "deploy key",
			"owner":          bson.M{"webkey": nil},
			"forSharing":     false,
			"roleAssignment": bson.M{"roleId": int32(0)},
			"created":        createdAt,
			"expires":        future,
		},
		// A second token: all access, no petname, no expiry.
		bson.M{
			"_id":            sandstormTokenID("all-access-token"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"webkey": bson.M{}},
			"roleAssignment": bson.M{"allAccess": nil},
			"created":        createdAt.Add(time.Hour),
		},
		// A share link webkey: accepted gap, not an API token.
		bson.M{
			"_id":            sandstormTokenID("share-link-token"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"webkey": nil},
			"forSharing":     true,
			"roleAssignment": bson.M{"allAccess": nil},
		},
		// Revoked, expired, saved capability and unknown-creator tokens.
		bson.M{
			"_id":            sandstormTokenID("revoked-token"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"webkey": nil},
			"revoked":        true,
			"roleAssignment": bson.M{"allAccess": nil},
		},
		bson.M{
			"_id":            sandstormTokenID("expired-token"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"webkey": nil},
			"roleAssignment": bson.M{"allAccess": nil},
			"expires":        past,
		},
		bson.M{
			"_id":            sandstormTokenID("saved-cap"),
			"grainId":        "grain123",
			"accountId":      "id_alice",
			"owner":          bson.M{"webkey": nil},
			"objectId":       "some-object",
			"roleAssignment": bson.M{"allAccess": nil},
		},
		bson.M{
			"_id":            sandstormTokenID("unknown-creator"),
			"grainId":        "grain123",
			"accountId":      "id_nobody",
			"owner":          bson.M{"webkey": nil},
			"roleAssignment": bson.M{"allAccess": nil},
		},
	)

	tx := importSnapshot(t, snapshotDir)

	tokens, err := tx.APITokensForAccount("id_alice")
	require.NoError(t, err)
	require.Len(t, tokens, 2, "only the two live, non-sharing webkey tokens become API tokens")

	viewerHash := testTokenHash("secret-api-token")
	viewer, err := tx.APITokenByHash(viewerHash)
	require.NoError(t, err)
	assert.Equal(t, viewerHash, viewer.TokenHash)
	assert.Equal(t, "id_alice", string(viewer.AccountID))
	assert.Equal(t, "grain123", string(viewer.GrainID))
	assert.Equal(t, "API Grain", viewer.GrainTitle)
	assert.Equal(t, "deploy key", viewer.Label)
	assert.Equal(t, []bool{true, false, false}, viewer.Permissions)
	assert.Equal(t, database.APITokenDeliveryBearer, viewer.Delivery)
	assert.Equal(t, createdAt.Unix(), viewer.CreatedAt.Unix())
	require.NotNil(t, viewer.ExpiresAt, "the future expiry is preserved")
	assert.Equal(t, future.Unix(), viewer.ExpiresAt.Unix())
	assert.False(t, viewer.Revoked())

	allHash := testTokenHash("all-access-token")
	allAccess, err := tx.APITokenByHash(allHash)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true, true}, allAccess.Permissions)
	assert.Equal(t, "Imported Sandstorm API token", allAccess.Label)
	assert.Nil(t, allAccess.ExpiresAt)

	for _, skipped := range []string{
		"share-link-token", "revoked-token", "expired-token", "saved-cap", "unknown-creator",
	} {
		_, err := tx.APITokenByHash(testTokenHash(skipped))
		assert.ErrorIs(t, err, database.ErrNoSuchAPIToken, "skipped token %s", skipped)
	}

	// Webkey-owned docs never become named grants.
	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	assert.Empty(t, grants)
}
