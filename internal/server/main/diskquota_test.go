package servermain

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
	"zenhack.net/go/tempest/internal/server/session"
)

// serveGrainMethod sends one request to the grain's ui host with a sealed
// grain-session cookie. Unlike serveGrainRequest it takes the HTTP method and
// the explicit tab id so a test can reuse an already-open session.
func serveGrainMethod(
	t *testing.T,
	srv *server,
	store session.Store,
	sess session.GrainSession,
	method string,
) *httptest.ResponseRecorder {
	t.Helper()
	token, err := sess.Seal(store)
	require.NoError(t, err)
	req := httptest.NewRequest(method, "http://ui-abc.example.com/", nil)
	req.Host = "ui-abc.example.com"
	req.AddCookie(&http.Cookie{Name: sess.CookieName(), Value: token}) //nolint:gosec // test request cookie, not sent to a browser
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// newOverQuotaGrain seeds the standard "grain123" owned by id_alice and
// returns the server, store, and a client that can touch the grain.
func newOverQuotaGrain(t *testing.T) (database.DB, *server, session.Store, *fakeMainView) {
	t.Helper()
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())
	srv, store := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)
	return db, srv, store, view
}

func markOverQuota(t *testing.T, db database.DB, grainID types.GrainID, over bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.SetGrainDiskUsage(grainID, 2<<30, over))
	require.NoError(t, tx.Commit())
}

// TestDiskQuotaRefusesSessionWhenOver covers R2/R5: a grain marked over quota
// refuses a new web session with ErrGrainOverQuota, the HTTP route answers
// 507 with the clear message for a new session and for non-read methods, an
// already-open session keeps its cached session (reads still work), and
// clearing the flag restores new sessions.
func TestDiskQuotaRefusesSessionWhenOver(t *testing.T) {
	db, srv, store, _ := newOverQuotaGrain(t)

	openSess := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid-open"),
		AccountID: "id_alice",
		TabID:     "tab-open",
	}
	// Open a session over HTTP while the grain is under quota, so it is
	// cached under the exact request shape the later requests reuse.
	rec := serveGrainMethod(t, srv, store, openSess, http.MethodGet)
	assert.NotEqual(t, http.StatusInsufficientStorage, rec.Code)
	require.Equal(t, 1, grainSessionCount(srv), "the open tab's session must be cached")

	markOverQuota(t, db, "grain123", true)

	// A new session (a different tab or any first session) is refused.
	newSess := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid-new"),
		AccountID: "id_alice",
		TabID:     "tab-new",
	}
	_, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		newSess,
	)
	assert.ErrorIs(t, err, ErrGrainOverQuota,
		"a new session must be refused when the grain is over quota")

	// HTTP: the new session is refused with 507 and the clear message.
	rec = serveGrainMethod(t, srv, store, newSess, http.MethodGet)
	assert.Equal(t, http.StatusInsufficientStorage, rec.Code)
	assert.Contains(t, rec.Body.String(), "over its disk quota")

	// HTTP: a write through the app (POST) is refused even for the open tab.
	rec = serveGrainMethod(t, srv, store, openSess, http.MethodPost)
	assert.Equal(t, http.StatusInsufficientStorage, rec.Code)
	assert.Contains(t, rec.Body.String(), "over its disk quota")

	// HTTP: a read from the open tab is not refused by the quota gate.
	rec = serveGrainMethod(t, srv, store, openSess, http.MethodGet)
	assert.NotEqual(t, http.StatusInsufficientStorage, rec.Code,
		"GET on an already-open session must not be refused for quota")
	assert.NotEqual(t, http.StatusForbidden, rec.Code)

	// Once the flag is cleared, a new session opens again.
	markOverQuota(t, db, "grain123", false)
	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		newSess,
	)
	require.NoError(t, err)
	ws.Release()
}

// TestOverQuotaDoesNotKillRunningGrain covers R5's "do not kill a running
// grain": marking a grain over quota refuses sessions and writes but leaves
// its container running and its row untrashed.
func TestOverQuotaDoesNotKillRunningGrain(t *testing.T) {
	db, srv, _, _ := newOverQuotaGrain(t)
	markOverQuota(t, db, "grain123", true)

	sess := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_alice",
		TabID:     "tab",
	}
	_, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		sess,
	)
	require.ErrorIs(t, err, ErrGrainOverQuota)

	// The container is still registered for the grain.
	srv.state.With(func(state *serverState) {
		_, ok := state.containers.containersByGrainID["grain123"]
		assert.True(t, ok, "a running grain must not be killed for being over quota")
		_, hasSess := state.grainSessions[grainSessionKey{tabID: "tab"}]
		assert.False(t, hasSess, "the refused session must not be cached")
	})

	tx, err := db.Begin()
	require.NoError(t, err)
	trashed, err := tx.GrainTrashed("grain123")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.False(t, trashed, "an over-quota grain is not trashed or deleted")
}

// TestDiskSizeMeasuredPeriodically covers R2's size check: the pass walks each
// grain's sandbox, stores the measured bytes, flips the over-quota flag
// against the effective limit, respects a "max" override, and reports a
// missing directory as zero. The tick is five minutes.
func TestDiskSizeMeasuredPeriodically(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	assert.Equal(t, 5*time.Minute, srv.diskQuotaInterval,
		"the size-check tick must be five minutes (R2)")

	root := t.TempDir()
	oldGrainsDir := grainsDir
	grainsDir = root
	t.Cleanup(func() { grainsDir = oldGrainsDir })

	sandbox := filepath.Join(root, "grain123", "sandbox")
	require.NoError(t, os.MkdirAll(sandbox, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "data"), make([]byte, 4096), 0o600))

	// A 1 KiB quota is exceeded by the 4 KiB file.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota("grain123", "1024"))
	require.NoError(t, tx.Commit())

	srv.measureGrainDisks()

	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err := tx.GrainDisk("grain123")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, uint64(4096), rec.DiskUsed)
	assert.True(t, rec.DiskOverQuota)

	// "max" means unlimited: measured but never over quota.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota("grain123", "max"))
	require.NoError(t, tx.Commit())
	srv.measureGrainDisks()
	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err = tx.GrainDisk("grain123")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, uint64(4096), rec.DiskUsed)
	assert.False(t, rec.DiskOverQuota)

	// A missing sandbox measures as zero and clears the flag.
	require.NoError(t, os.RemoveAll(filepath.Join(root, "grain123")))
	srv.measureGrainDisks()
	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err = tx.GrainDisk("grain123")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Zero(t, rec.DiskUsed)
	assert.False(t, rec.DiskOverQuota)
}

// TestDiskQuotaPerGrainOverride covers R3: the resolver prefers a valid
// per-grain override over DISK_QUOTA_BYTES over the 1 GiB default, ignores
// malformed values, and the admin page stores, validates and audits the
// override.
func TestDiskQuotaPerGrainOverride(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())

	// Default, server setting, and per-grain override precedence.
	assert.Equal(t, diskquota.DefaultQuotaBytes,
		resolveGrainDiskQuota(db, nil, "grain123", srvLogger(t)))
	src := mapLimitSettings{"DISK_QUOTA_BYTES": "500"}
	assert.Equal(t, "500", resolveGrainDiskQuota(db, src, "grain123", srvLogger(t)))

	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota("grain123", "200"))
	require.NoError(t, tx.Commit())
	assert.Equal(t, "200", resolveGrainDiskQuota(db, src, "grain123", srvLogger(t)))

	// Bad override falls back to the setting; bad setting falls back to the
	// default.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota("grain123", "not-bytes"))
	require.NoError(t, tx.Commit())
	assert.Equal(t, "500", resolveGrainDiskQuota(db, src, "grain123", srvLogger(t)))
	assert.Equal(t, diskquota.DefaultQuotaBytes,
		resolveGrainDiskQuota(db, mapLimitSettings{"DISK_QUOTA_BYTES": "zero"},
			"grain123", srvLogger(t)))

	// Admin page: the form carries the disk quota field, a valid value is
	// stored and audited, an invalid one is 400 without a write, and a blank
	// save clears it.
	adminDB, srv, adminCookie := newAdminServer(t)
	tx, err = adminDB.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain_page", "id_alice")
	require.NoError(t, tx.Commit())

	rec := withCookie(t, srv, "GET", "/admin/grains", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "name=\"diskQuota\"")
	assert.Contains(t, rec.Body.String(), "1073741824")

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"diskQuota": {"2097152"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = adminDB.Begin()
	require.NoError(t, err)
	adRec, err := tx.GrainDisk("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "2097152", adRec.DiskQuota)
	rows := auditRows(t, adminDB)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionGrainLimits, rows[0].Action)
	assert.Contains(t, rows[0].Detail, "diskQuota=\"2097152\"")

	// Invalid value refused with no write or extra audit row.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"diskQuota": {"lots"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	tx, err = adminDB.Begin()
	require.NoError(t, err)
	adRec, err = tx.GrainDisk("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "2097152", adRec.DiskQuota)
	assert.Len(t, auditRows(t, adminDB), 1)

	// Blank clears to NULL.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"diskQuota": {""}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	tx, err = adminDB.Begin()
	require.NoError(t, err)
	adRec, err = tx.GrainDisk("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Empty(t, adRec.DiskQuota)
	assert.Len(t, auditRows(t, adminDB), 2)
}

// TestGetUsageReportsDiskUsage covers R4's server side: getUsage carries the
// measured disk usage, the effective quota (0 for "max"), the over-quota
// flag, and whether a filesystem project quota enforces the limit.
func TestGetUsageReportsDiskUsage(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, limitsTestGrainID, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: limitsTestGrainID,
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	})
	t.Cleanup(ctrl.Release)
	read := func() (used, quota uint64, over, enforced bool) {
		fut, rel := ctrl.GetUsage(context.Background(), nil)
		defer rel()
		res, err := fut.Struct()
		require.NoError(t, err)
		u, err := res.Usage()
		require.NoError(t, err)
		return u.DiskUsedBytes(), u.DiskQuotaBytes(), u.DiskOverQuota(), u.DiskQuotaEnforced()
	}

	// Defaults: 1 GiB limit, zero measured usage, no project id → no hard
	// quota in force.
	used, quota, over, enforced := read()
	assert.Zero(t, used)
	assert.Equal(t, uint64(1073741824), quota)
	assert.False(t, over)
	assert.False(t, enforced)

	// Measured usage and a per-grain override show up.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota(limitsTestGrainID, "max"))
	require.NoError(t, tx.SetGrainDiskUsage(limitsTestGrainID, 12345, true))
	require.NoError(t, tx.Commit())
	used, quota, over, enforced = read()
	assert.Equal(t, uint64(12345), used)
	assert.Zero(t, quota, "\"max\" is reported as unlimited (0)")
	assert.True(t, over)
	assert.False(t, enforced)

	// With a project id and a quota-capable filesystem the quota is enforced.
	tx, err = db.Begin()
	require.NoError(t, err)
	_, err = tx.AllocateGrainProjectID(limitsTestGrainID)
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainDiskQuota(limitsTestGrainID, "500"))
	require.NoError(t, tx.Commit())
	oldProjectQuota := projectQuotaAvailable
	projectQuotaAvailable = func(string) bool { return true }
	t.Cleanup(func() { projectQuotaAvailable = oldProjectQuota })
	_, quota, _, enforced = read()
	assert.Equal(t, uint64(500), quota)
	assert.True(t, enforced)
}

// seedDiskQuotaGrains creates n grains owned by id_alice, each with a 10-byte
// file in its sandbox under root, and returns their IDs in grain-id order.
func seedDiskQuotaGrains(t *testing.T, db database.DB, root string, n int) []types.GrainID {
	t.Helper()
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	ids := make([]types.GrainID, 0, n)
	for i := 1; i <= n; i++ {
		id := types.GrainID(fmt.Sprintf("grain%03d", i))
		addTestGrain(t, tx, id, "id_alice")
		ids = append(ids, id)
		sandbox := filepath.Join(root, string(id), "sandbox")
		require.NoError(t, os.MkdirAll(sandbox, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(sandbox, "data"), make([]byte, 10), 0o600))
	}
	require.NoError(t, tx.Commit())
	return ids
}

// TestMeasureGrainDisksWritesInBoundedBatches covers M18-02 R1: a pass over
// more than one batch of grains updates every row, allocates project ids in
// the batch transactions, and observes more than one committed batch, none
// larger than diskQuotaWriteBatchSize.
func TestMeasureGrainDisksWritesInBoundedBatches(t *testing.T) {
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	root := t.TempDir()
	const n = 150
	if n <= diskQuotaWriteBatchSize {
		t.Fatalf("test needs more than one batch: %d <= %d", n, diskQuotaWriteBatchSize)
	}
	seedDiskQuotaGrains(t, db, root, n)

	oldQuotaAvailable := projectQuotaAvailable
	projectQuotaAvailable = func(string) bool { return true }
	t.Cleanup(func() { projectQuotaAvailable = oldQuotaAvailable })
	oldApply := applyProjectQuota
	var recursiveCalls int
	applyProjectQuota = func(dir string, projid uint32, limit string, recursive bool) error {
		if recursive {
			recursiveCalls++
		}
		return nil
	}
	t.Cleanup(func() { applyProjectQuota = oldApply })
	oldSeam := onDiskQuotaBatch
	var sizes []int
	onDiskQuotaBatch = func(batchSize int) { sizes = append(sizes, batchSize) }
	t.Cleanup(func() { onDiskQuotaBatch = oldSeam })

	srv.measureGrainDisksAt(root)

	require.Greater(t, len(sizes), 1, "the pass must commit more than one batch")
	total := 0
	for _, size := range sizes {
		assert.LessOrEqual(t, size, diskQuotaWriteBatchSize)
		assert.Greater(t, size, 0)
		total += size
	}
	assert.Equal(t, n, total, "every grain appears in exactly one committed batch")
	assert.Equal(t, n, recursiveCalls, "every grain got its first project quota assignment")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ListGrainDisks()
	require.NoError(t, err)
	require.Len(t, rows, n)
	seenProjectIDs := make(map[int64]bool, n)
	for _, rec := range rows {
		assert.Equal(t, uint64(10), rec.DiskUsed, "grain %s", rec.ID)
		assert.False(t, rec.DiskOverQuota, "grain %s", rec.ID)
		assert.NotZero(t, rec.ProjectID, "grain %s must get a project id", rec.ID)
		assert.False(t, seenProjectIDs[rec.ProjectID], "duplicate project id %d", rec.ProjectID)
		seenProjectIDs[rec.ProjectID] = true
	}
}

// TestDiskQuotaBatchFailureContinuesWithRemainingBatches covers M18-02 R1's
// partial-progress rule: a failing batch is logged and rolled back, earlier
// committed batches stay committed, and later batches still commit.
func TestDiskQuotaBatchFailureContinuesWithRemainingBatches(t *testing.T) {
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	root := t.TempDir()
	const n = 250
	ids := seedDiskQuotaGrains(t, db, root, n)
	failID := types.GrainID("grain150") // second of three batches

	oldQuotaAvailable := projectQuotaAvailable
	projectQuotaAvailable = func(string) bool { return false }
	t.Cleanup(func() { projectQuotaAvailable = oldQuotaAvailable })
	oldSeam := onDiskQuotaBatch
	var sizes []int
	onDiskQuotaBatch = func(batchSize int) { sizes = append(sizes, batchSize) }
	t.Cleanup(func() { onDiskQuotaBatch = oldSeam })
	oldWrite := writeGrainDiskBatch
	writeGrainDiskBatch = func(tx database.Tx, batch []database.GrainDiskUpdate) (map[types.GrainID]int64, error) {
		for _, u := range batch {
			if u.GrainID == failID {
				return nil, errors.New("injected batch failure")
			}
		}
		return tx.WriteGrainDiskBatch(batch)
	}
	t.Cleanup(func() { writeGrainDiskBatch = oldWrite })

	srv.measureGrainDisksAt(root)

	assert.Equal(t, []int{diskQuotaWriteBatchSize, n - 2*diskQuotaWriteBatchSize},
		sizes, "only the committed batches are reported")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	for i, id := range ids {
		rec, err := tx.GrainDisk(id)
		require.NoError(t, err)
		switch {
		case i < diskQuotaWriteBatchSize, i >= 2*diskQuotaWriteBatchSize:
			assert.Equal(t, uint64(10), rec.DiskUsed, "committed batch row %s", id)
		default:
			assert.Zero(t, rec.DiskUsed, "rolled-back batch row %s", id)
		}
	}
}
