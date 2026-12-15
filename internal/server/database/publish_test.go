package database

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

func TestEnsurePublicIDStableAndUnpublished(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Unix(1700000000, 0)
		site, err := tx.EnsurePublicID("grain123", "", now)
		require.NoError(t, err)
		assert.Len(t, site.PublicID, 22)
		assert.False(t, strings.HasPrefix(site.PublicID, "ui-"))
		assert.Equal(t, site.PublicID, mustPublicID(t, tx, "grain123", "", now),
			"the public id is stable across calls")
		assert.Equal(t, "id_alice", string(site.AccountID), "owned by the grain owner")
		assert.False(t, site.Published, "getPublicId allocates, it does not publish")
	})
}

func mustPublicID(t *testing.T, tx Tx, grainID types.GrainID, path string, now time.Time) string {
	t.Helper()
	site, err := tx.EnsurePublicID(grainID, path, now)
	require.NoError(t, err)
	return site.PublicID
}

func TestPublishRequiresOwner(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Unix(1700000000, 0)
		_, err := tx.PublishGrainSite("grain123", "id_bob", false, now)
		assert.ErrorIs(t, err, ErrNotPublishedSiteOwner)

		site, err := tx.PublishGrainSite("grain123", "id_alice", true, now)
		require.NoError(t, err)
		assert.True(t, site.Published)
		assert.True(t, site.AllowScripts)
	})
}

func TestPermanentDeleteRemovesPublishedSites(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		_, err := tx.PublishGrainSite("grain123", "id_alice", false, time.Now())
		require.NoError(t, err)
		require.Equal(t, 1, countRows(t, tx, "publishedSites"))

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.Zero(t, countRows(t, tx, "publishedSites"))
	})
}

func TestTransferGrainsMovesPublishedSites(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Unix(1700000000, 0)
		site, err := tx.PublishGrainSite("grain123", "id_alice", false, now)
		require.NoError(t, err)

		_, err = tx.TransferGrains("id_alice", "id_bob")
		require.NoError(t, err)

		got, err := tx.PublishedSiteByPublicID(site.PublicID)
		require.NoError(t, err)
		assert.Equal(t, "id_bob", string(got.AccountID),
			"the site follows the grain to its new owner")

		// The old owner can no longer unpublish it; the new owner can.
		assert.ErrorIs(t, tx.UnpublishPublishedSite(site.PublicID, "id_alice", now),
			ErrNoSuchPublishedSite)
		require.NoError(t, tx.UnpublishPublishedSite(site.PublicID, "id_bob", now))
	})
}
