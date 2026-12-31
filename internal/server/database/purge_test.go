package database

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
)

// countRows counts the rows in table. The table name is a test-local constant,
// never user input, so interpolating it into the query is safe.
func countRows(t *testing.T, tx Tx, table string) int {
	t.Helper()
	var n int
	require.NoError(t, tx.sqlTx.QueryRow(`SELECT COUNT(*) FROM `+table).Scan(&n))
	return n
}

// TestPermanentDeleteRemovesKeyringEntries is the foreign-key trap: with
// foreign keys enforced (as they now are on every connection), deleting the
// grain's sturdyRefs while a keyringEntries row still references one would
// fail with a FOREIGN KEY constraint error, and leaving the entry behind would
// keep a deleted grain in the owner's keyring. It is a guard for
// PermanentlyDeleteGrain's required delete order.
func TestPermanentDeleteRemovesKeyringEntries(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", []bool{true}))
		require.NoError(t, tx.AddGrant(Grant{
			GrainID:     "grain123",
			GranteeID:   "id_bob",
			GrantorID:   "id_alice",
			Permissions: []bool{true},
			CreatedAt:   time.Now(),
		}))
		require.NotZero(t, countRows(t, tx, "keyringEntries"))
		require.NotZero(t, countRows(t, tx, "sturdyRefs"))
		require.NotZero(t, countRows(t, tx, "grants"))

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))

		assert.Zero(t, countRows(t, tx, "keyringEntries"),
			"the grain's keyring entries must be deleted")
		assert.Zero(t, countRows(t, tx, "sturdyRefs"),
			"the grain's sturdyRefs must be deleted")
		assert.Zero(t, countRows(t, tx, "grants"),
			"the grain's named grants must be deleted")
		assert.Zero(t, countRows(t, tx, "grains"),
			"the grain row must be deleted")
	})
}

// TestPermanentDeleteKeepsOtherGrains proves the deletion is scoped to one
// grain: bob's grain and its keyring entry survive.
func TestPermanentDeleteKeepsOtherGrains(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain456",
			PkgID:   "abcdef",
			OwnerID: "id_bob",
			Title:   "Bob's Grain",
		}))
		require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain123", []bool{true}))
		require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true}))

		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))

		assert.Equal(t, 1, countRows(t, tx, "grains"))
		assert.Equal(t, 1, countRows(t, tx, "keyringEntries"))
		assert.Equal(t, 1, countRows(t, tx, "sturdyRefs"))

		views, err := tx.AccountKeyring("id_bob").AllUiViews()
		require.NoError(t, err)
		require.Len(t, views, 1)
		assert.Equal(t, "Bob's Grain", views[0].Grain.Title)
	})
}

// TestPermanentDeleteIsIdempotent: the purge may race the shell's "delete
// forever", and a retried deletion must not fail.
func TestPermanentDeleteIsIdempotent(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
		assert.NoError(t, tx.PermanentlyDeleteGrain("nonexistent"))
	})
}

func TestGrainsTrashedBefore(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()

		require.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain456",
			PkgID:   "abcdef",
			OwnerID: "id_alice",
			Title:   "Old Grain",
		}))
		require.NoError(t, tx.TrashGrain("grain123", now.Add(-31*24*time.Hour)))
		require.NoError(t, tx.TrashGrain("grain456", now.Add(-1*24*time.Hour)))

		ids, err := tx.GrainsTrashedBefore(now.Add(-30 * 24 * time.Hour))
		require.NoError(t, err)
		assert.Equal(t, []types.GrainID{"grain123"}, ids,
			"only trash older than the cutoff is due for purging")
	})
}

// TestDeleteActivityBeforeBatchRespectsLimitAndCutoff covers M18-02's bounded
// activity delete: at most limit rows per call, strict cutoff comparison
// (a row exactly at the cutoff stays), and repeated calls drain only the old
// rows.
func TestDeleteActivityBeforeBatchRespectsLimitAndCutoff(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()
		cutoff := now.Add(-48 * time.Hour)
		mk := func(at time.Time) {
			require.NoError(t, tx.InsertActivity(NewActivity{
				GrainID:   "grain123",
				AccountID: "id_alice",
				Title:     "event",
				CreatedAt: at,
			}))
		}
		for i := 1; i <= 5; i++ {
			mk(cutoff.Add(-time.Duration(i) * time.Hour)) // old
		}
		mk(cutoff)                // exactly at cutoff: kept
		mk(cutoff.Add(time.Hour)) // recent
		require.Equal(t, 7, countRows(t, tx, "activity"))

		n, err := tx.DeleteActivityBeforeBatch(cutoff, 2)
		require.NoError(t, err)
		assert.Equal(t, 2, n, "one batch deletes at most limit rows")
		assert.Equal(t, 5, countRows(t, tx, "activity"))

		n, err = tx.DeleteActivityBeforeBatch(cutoff, 0)
		require.NoError(t, err)
		assert.Zero(t, n, "limit <= 0 deletes nothing")
		n, err = tx.DeleteActivityBeforeBatch(cutoff, -1)
		require.NoError(t, err)
		assert.Zero(t, n, "a negative limit must not act as unbounded")
		assert.Equal(t, 5, countRows(t, tx, "activity"))

		for {
			n, err = tx.DeleteActivityBeforeBatch(cutoff, 10)
			require.NoError(t, err)
			if n == 0 {
				break
			}
		}
		assert.Equal(t, 2, countRows(t, tx, "activity"),
			"only rows strictly before the cutoff are deleted")
	})
}

// TestDeleteAuditLogBeforeBatchRespectsLimitAndCutoff covers M18-04's bounded
// audit delete: at most limit rows per call, strict cutoff comparison (a row
// exactly at the cutoff stays), and repeated calls drain only the old rows.
func TestDeleteAuditLogBeforeBatchRespectsLimitAndCutoff(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		now := time.Now()
		cutoff := now.Add(-48 * time.Hour)
		mk := func(at time.Time, action string) {
			require.NoError(t, tx.WriteAudit(AuditEntry{
				At:     at,
				Action: action,
			}))
		}
		for i := 1; i <= 5; i++ {
			mk(cutoff.Add(-time.Duration(i)*time.Hour), "old.audit")
		}
		mk(cutoff, "at-cutoff.audit")
		mk(cutoff.Add(time.Hour), "recent.audit")
		require.Equal(t, 7, countRows(t, tx, "auditLog"))

		n, err := tx.DeleteAuditLogBeforeBatch(cutoff, 2)
		require.NoError(t, err)
		assert.Equal(t, 2, n, "one batch deletes at most limit rows")
		assert.Equal(t, 5, countRows(t, tx, "auditLog"))

		n, err = tx.DeleteAuditLogBeforeBatch(cutoff, 0)
		require.NoError(t, err)
		assert.Zero(t, n, "limit <= 0 deletes nothing")
		n, err = tx.DeleteAuditLogBeforeBatch(cutoff, -1)
		require.NoError(t, err)
		assert.Zero(t, n, "a negative limit must not act as unbounded")
		assert.Equal(t, 5, countRows(t, tx, "auditLog"))

		for {
			n, err = tx.DeleteAuditLogBeforeBatch(cutoff, 10)
			require.NoError(t, err)
			if n == 0 {
				break
			}
		}
		assert.Equal(t, 2, countRows(t, tx, "auditLog"),
			"only rows strictly before the cutoff are deleted")
	})
}

// TestDeleteSessionsRevokedBeforeBatch covers the sessions batch helper: live
// rows and revocations at/after the cutoff stay.
func TestDeleteSessionsRevokedBeforeBatch(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()
		cutoff := now.Add(-24 * time.Hour)
		mk := func(id string, revokedAt *time.Time) {
			require.NoError(t, tx.CreateSession(Session{
				ID: id, AccountID: "id_alice",
				CreatedAt: now.Add(-72 * time.Hour), LastSeenAt: now.Add(-72 * time.Hour),
			}))
			if revokedAt != nil {
				ok, err := tx.RevokeSession(id, "id_alice", *revokedAt)
				require.NoError(t, err)
				require.True(t, ok)
			}
		}
		oldRevoke := cutoff.Add(-time.Hour)
		for _, id := range []string{"old1", "old2", "old3"} {
			mk(id, &oldRevoke)
		}
		mk("recent", &cutoff) // exactly at cutoff: kept
		mk("live", nil)
		require.Equal(t, 5, countRows(t, tx, "sessions"))

		n, err := tx.DeleteSessionsRevokedBeforeBatch(cutoff, 2)
		require.NoError(t, err)
		assert.Equal(t, int64(2), n)
		assert.Equal(t, 3, countRows(t, tx, "sessions"))

		for {
			n, err = tx.DeleteSessionsRevokedBeforeBatch(cutoff, 10)
			require.NoError(t, err)
			if n == 0 {
				break
			}
		}
		assert.Equal(t, 2, countRows(t, tx, "sessions"),
			"only rows revoked strictly before the cutoff are deleted")
		_, err = tx.SessionByID("live")
		assert.NoError(t, err)
		_, err = tx.SessionByID("recent")
		assert.NoError(t, err)
	})
}

// TestDeleteRevokedSitesBeforeBatch covers the published-sites batch helper.
func TestDeleteRevokedSitesBeforeBatch(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()
		cutoff := now.Add(-24 * time.Hour)
		insert := func(id string, revokedAt any) {
			_, err := tx.sqlTx.Exec(
				`INSERT INTO publishedSites
					(publicId, grainId, accountId, path, createdAt, revokedAt, published, allowScripts)
					VALUES (?, 'grain123', 'id_alice', ?, ?, ?, 0, 0)`,
				id, id, now.Add(-72*time.Hour).Unix(), revokedAt,
			)
			require.NoError(t, err)
		}
		for _, id := range []string{"old1", "old2", "old3"} {
			insert(id, cutoff.Add(-time.Hour).Unix())
		}
		insert("recent", cutoff.Unix())
		insert("live", nil)
		require.Equal(t, 5, countRows(t, tx, "publishedSites"))

		n, err := tx.DeleteRevokedSitesBeforeBatch(cutoff, 2)
		require.NoError(t, err)
		assert.Equal(t, int64(2), n)
		for {
			n, err = tx.DeleteRevokedSitesBeforeBatch(cutoff, 10)
			require.NoError(t, err)
			if n == 0 {
				break
			}
		}
		assert.Equal(t, 2, countRows(t, tx, "publishedSites"),
			"only rows revoked strictly before the cutoff are deleted")
	})
}

// TestDeleteFinishedTransfersBeforeBatch covers the transfer cleanup batch
// helper: each batch removes its transfer rows and their transferGrains rows,
// and active transfers are never touched.
func TestDeleteFinishedTransfersBeforeBatch(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		now := time.Now()
		cutoff := now.Add(-24 * time.Hour)
		old := cutoff.Add(-time.Hour)
		mk := func(id string, status string, completedAt *time.Time) {
			require.NoError(t, tx.AddTransfer(Transfer{
				ID: id, Direction: TransferDirectionIncoming,
				AccountID: "id_alice", Status: status,
				CreatedAt: now.Add(-72 * time.Hour), ExpiresAt: now.Add(-48 * time.Hour),
				CompletedAt: completedAt,
			}))
			require.NoError(t, tx.AddTransferGrain(TransferGrain{
				TransferID: id, GrainID: "grain123",
				Status: TransferGrainDone,
			}))
		}
		for _, id := range []string{"old1", "old2", "old3"} {
			mk(id, TransferStatusCompleted, &old)
		}
		mk("recent", TransferStatusCompleted, &cutoff)
		mk("active", TransferStatusActive, nil)
		require.Equal(t, 5, countRows(t, tx, "transfers"))
		require.Equal(t, 5, countRows(t, tx, "transferGrains"))

		n, err := tx.DeleteFinishedTransfersBeforeBatch(cutoff, 2)
		require.NoError(t, err)
		assert.Equal(t, int64(2), n)
		assert.Equal(t, 3, countRows(t, tx, "transfers"))
		assert.Equal(t, 3, countRows(t, tx, "transferGrains"),
			"the deleted transfers' grain rows go with them")

		for {
			n, err = tx.DeleteFinishedTransfersBeforeBatch(cutoff, 10)
			require.NoError(t, err)
			if n == 0 {
				break
			}
		}
		assert.Equal(t, 2, countRows(t, tx, "transfers"),
			"the recent and active transfers remain")
		assert.Equal(t, 2, countRows(t, tx, "transferGrains"))
		_, err = tx.TransferByID("active")
		assert.NoError(t, err)
		_, err = tx.TransferByID("recent")
		assert.NoError(t, err)
	})
}
