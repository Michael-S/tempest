package database

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// queryPlanDetails returns the detail column of EXPLAIN QUERY PLAN for query.
func queryPlanDetails(t *testing.T, sqlDB *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := sqlDB.Query("EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
		details = append(details, detail)
	}
	require.NoError(t, rows.Err())
	require.NotEmpty(t, details, "EXPLAIN QUERY PLAN returned no rows for %q", query)
	return details
}

// seedPlanTestData fills the tables touched by the M18-03 queries with enough
// rows (and fresh ANALYZE statistics) that SQLite's planner has a reason to
// choose an index over a full scan.
func seedPlanTestData(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	tx, err := sqlDB.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	_, err = tx.Exec(`INSERT INTO accounts(id, role, profile) VALUES ('acc1', 'user', x'00'), ('acc2', 'user', x'00')`)
	require.NoError(t, err)
	_, err = tx.Exec(`INSERT INTO packages(id, manifest, ready) VALUES ('pkg1', x'00', 1)`)
	require.NoError(t, err)

	// Grains: a few live and trashed for acc1, many for acc2 so the optimizer
	// prefers the owner index for acc1's ordered lookup.
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("g%05d", i)
		owner := "acc2"
		var deletedAt any
		switch {
		case i < 20:
			owner = "acc1"
		case i < 40:
			owner = "acc1"
			deletedAt = 100 + i
		case i < 340:
			deletedAt = 1000 + i
		}
		_, err = tx.Exec(
			`INSERT INTO grains(id, packageId, title, ownerId, deletedAt) VALUES (?, 'pkg1', 't', ?, ?)`,
			id, owner, deletedAt,
		)
		require.NoError(t, err)
	}

	// Activity, scheduled jobs and sturdyRefs spread over many grains.
	for i := 0; i < 600; i++ {
		grainID := fmt.Sprintf("g%05d", i)
		_, err = tx.Exec(
			`INSERT INTO activity(grainId, accountId, typeId, title, createdAt) VALUES (?, 'acc2', 1, 't', 1)`,
			grainID,
		)
		require.NoError(t, err)
		_, err = tx.Exec(
			`INSERT INTO scheduledJobs(grainId, callbackObjectId, nextRunNs) VALUES (?, x'00', 1)`,
			grainID,
		)
		require.NoError(t, err)
		_, err = tx.Exec(
			`INSERT INTO sturdyRefs(sha256, ownerType, owner, grainId) VALUES (?, 'grain', ?, ?)`,
			[]byte(fmt.Sprintf("ref-%05d", i)), grainID, grainID,
		)
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())

	_, err = sqlDB.Exec(`ANALYZE`)
	require.NoError(t, err)
}

func TestQueryPlanUsesOwnerIndexForAdminGrainQueries(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, Migrate(sqlDB, quietLog()))
	seedPlanTestData(t, sqlDB)

	for _, query := range []string{
		`SELECT id FROM grains WHERE ownerId = ? ORDER BY id`,
		`SELECT COUNT(*) FROM grains WHERE ownerId = ?`,
		`UPDATE grains SET ownerId = ? WHERE ownerId = ?`,
	} {
		var args []any
		switch {
		case strings.Contains(query, "UPDATE"):
			args = []any{"acc2", "acc1"}
		default:
			args = []any{"acc1"}
		}
		details := queryPlanDetails(t, sqlDB, query, args...)
		plan := strings.Join(details, "\n")
		require.Contains(t, plan, "grains_owner", "query %q plan:\n%s", query, plan)
		require.NotContains(t, plan, "SCAN grains", "query %q plan:\n%s", query, plan)
		require.NotContains(t, plan, "TEMP B-TREE", "query %q plan:\n%s", query, plan)
	}
}

func TestQueryPlanUsesDeletedAtIndexForTrashPurge(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, Migrate(sqlDB, quietLog()))
	seedPlanTestData(t, sqlDB)

	query := `SELECT id FROM grains WHERE deletedAt IS NOT NULL AND deletedAt < ?`
	details := queryPlanDetails(t, sqlDB, query, 2000)
	plan := strings.Join(details, "\n")
	require.Contains(t, plan, "grains_deletedAt", "plan:\n%s", plan)
	require.NotContains(t, plan, "SCAN grains", "plan:\n%s", plan)
}

func TestQueryPlanUsesGrainIndexesForGrainDeletion(t *testing.T) {
	sqlDB, _ := openMigrateTestDB(t)
	require.NoError(t, Migrate(sqlDB, quietLog()))
	seedPlanTestData(t, sqlDB)

	cases := []struct {
		name  string
		query string
		args  []any
		index string
		table string
	}{
		{
			name:  "activity delete",
			query: `DELETE FROM activity WHERE grainId = ?`,
			args:  []any{"g00001"},
			index: "activity_grain",
			table: "activity",
		},
		{
			name:  "scheduledJobs delete",
			query: `DELETE FROM scheduledJobs WHERE grainId = ?`,
			args:  []any{"g00001"},
			index: "scheduledJobs_grain",
			table: "scheduledJobs",
		},
		{
			name:  "sturdyRefs lookup by grain",
			query: `SELECT sha256 FROM sturdyRefs WHERE grainId = ?`,
			args:  []any{"g00001"},
			index: "sturdyRefs_grain",
			table: "sturdyRefs",
		},
		{
			name:  "keyring sturdyRefs lookup",
			query: `SELECT COUNT(*) FROM sturdyRefs WHERE grainId = ? AND objectId = ?`,
			args:  []any{"g00001", []byte("obj")},
			index: "sturdyRefs_grain",
			table: "sturdyRefs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			details := queryPlanDetails(t, sqlDB, tc.query, tc.args...)
			plan := strings.Join(details, "\n")
			require.Contains(t, plan, tc.index, "plan:\n%s", plan)
			require.NotContains(t, plan, "SCAN "+tc.table, "plan:\n%s", plan)
		})
	}
}
