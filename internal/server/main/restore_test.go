package servermain

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// redirectTempDir points the upload temp directory at a temporary tree so a
// test can assert the upload is removed after the request.
func redirectTempDir(t *testing.T) string {
	t.Helper()
	old := tempDir
	dir := t.TempDir()
	tempDir = dir
	t.Cleanup(func() { tempDir = old })
	return dir
}

// seedRestoreApp installs app123 at appVersion and creates a user account with
// a login credential. It does not create a grain.
func seedRestoreApp(t *testing.T, db database.DB, appVersion uint32) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	manifest := testManifest(t, 1)
	manifest.SetAppVersion(appVersion)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg123",
		AppID:    "app123",
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg123"))
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())
	return cred
}

// restoreMetadata encodes a raw canonical GrainInfo, the form M1-03a writes.
func restoreMetadata(t *testing.T, title, appID string, appVersion uint32) []byte {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := grain.NewRootGrainInfo(seg)
	require.NoError(t, err)
	require.NoError(t, info.SetTitle(title))
	require.NoError(t, info.SetAppId(appID))
	info.SetAppVersion(appVersion)
	data, err := capnp.Canonicalize(capnp.Struct(info))
	require.NoError(t, err)
	return data
}

type zipEntry struct {
	name string
	body []byte
	mode fs.FileMode
}

// buildRestoreZip builds a backup-shaped zip from entries, in order. A zero
// mode means 0644. A symlink entry's body is its target.
func buildRestoreZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0644
		}
		hdr := &zip.FileHeader{Name: e.name, Modified: time.Now()}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		require.NoError(t, err)
		_, err = w.Write(e.body)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

// validBackupZip is the common case: metadata plus a var/ tree.
func validBackupZip(t *testing.T, title string, appVersion uint32, files map[string]string) []byte {
	t.Helper()
	entries := []zipEntry{
		{name: "metadata", body: restoreMetadata(t, title, "app123", appVersion)},
		// The legacy format is identified by a var/ tree; even an empty
		// sandbox carries the root directory entry.
		{name: "var/", mode: fs.ModeDir | 0755},
	}
	for name, body := range files {
		entries = append(entries, zipEntry{name: "var/" + name, body: []byte(body)})
	}
	return buildRestoreZip(t, entries...)
}

// restoreRequest posts body to the restore endpoint through the full router.
func restoreRequest(t *testing.T, srv *server, store session.Store, cred types.Credential, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "http://example.com/grain/restore", bytes.NewReader(body))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/zip")
	if cred.Type != "" {
		req.AddCookie(addLiveSession(t, srv, store, cred))
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// restoredGrainID decodes the endpoint's {"id": ...} response.
func restoredGrainID(t *testing.T, rec *httptest.ResponseRecorder) types.GrainID {
	t.Helper()
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	var body struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.ID, 22)
	return types.GrainID(body.ID)
}

// grainCount returns how many live grains the account's keyring lists.
func grainCount(t *testing.T, db database.DB, accountID types.AccountID) int {
	t.Helper()
	tx := beginTestTx(t, db)
	views, err := tx.AccountKeyring(accountID).AllUiViews()
	require.NoError(t, err)
	return len(views)
}

// countAccountGrains returns how many live grains the account's keyring lists
// and closes its transaction before returning (unlike grainCount, which keeps
// it open until the test ends).
func countAccountGrains(t *testing.T, db database.DB, accountID types.AccountID) int {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	views, err := tx.AccountKeyring(accountID).AllUiViews()
	require.NoError(t, err)
	return len(views)
}

// dirEntries returns the names in dir; a missing dir counts as empty.
func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	names := make([]string, len(ents))
	for i, e := range ents {
		names[i] = e.Name()
	}
	return names
}

func TestRestoreRoundTrip(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")
	sandbox := filepath.Join(grainDir, "sandbox")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "sub"), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(sandbox, "sub", "nested"), []byte("hello"), 0644,
	))

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	archive := rec.Body.Bytes()

	// Delete the original grain and its data, as if it had been purged.
	tx := beginTestTx(t, db)
	require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
	require.NoError(t, tx.Commit())
	require.NoError(t, os.RemoveAll(grainDir))
	require.Empty(t, dirEntries(t, dir))

	rec = restoreRequest(t, srv, store, cred, archive)
	newID := restoredGrainID(t, rec)
	assert.NotEqual(t, types.GrainID("grain123"), newID, "restore assigns a fresh id")

	tx = beginTestTx(t, db)
	info, err := tx.GrainInfo(newID)
	require.NoError(t, err)
	assert.Equal(t, "Test grain", info.Title, "the archived title is kept")
	assert.Equal(t, "id_alice", info.Owner)
	pkgID, err := tx.GrainPackageID(newID)
	require.NoError(t, err)
	assert.Equal(t, "pkg123", pkgID)

	accounts, err := tx.GrainKeyringAccountIDs(newID)
	require.NoError(t, err)
	assert.Equal(t, []types.AccountID{"id_alice"}, accounts,
		"the owner's keyring entry is attached")

	newSandbox := filepath.Join(dir, string(newID), "sandbox")
	data, err := os.ReadFile(filepath.Join(newSandbox, "data"))
	require.NoError(t, err)
	assert.Equal(t, "precious", string(data))
	nested, err := os.ReadFile(filepath.Join(newSandbox, "sub", "nested"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(nested))
}

func TestRestoreRejectsNewerAppVersion(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := validBackupZip(t, "Test grain", 5, map[string]string{"data": "x"})
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "5")
	assert.Contains(t, rec.Body.String(), "4")
}

func TestRestoreRejectsZipSlip(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Sneaky", "app123", 4)},
		zipEntry{name: "var/../../etc/passwd", body: []byte("pwned")},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	outside := filepath.Join(filepath.Dir(dir), "etc", "passwd")
	_, err := os.Stat(outside)
	assert.True(t, os.IsNotExist(err), "nothing may be written outside the grain directory")
	assert.Empty(t, dirEntries(t, dir), "the staging directory is removed")
	assert.Equal(t, 0, grainCount(t, db, "id_alice"))
}

func TestRestoreRejectsSymlinkEscape(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Sneaky", "app123", 4)},
		zipEntry{name: "var/link", body: []byte("/etc/passwd"), mode: fs.ModeSymlink | 0777},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Empty(t, dirEntries(t, dir))
	assert.Equal(t, 0, grainCount(t, db, "id_alice"))
}

func TestRestoreRejectsSymlinkEscapeRelative(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Sneaky", "app123", 4)},
		zipEntry{name: "var/link", body: []byte("../../../../etc/passwd"), mode: fs.ModeSymlink | 0777},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Empty(t, dirEntries(t, dir))
}

func TestRestoreUnknownAppId(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Test grain", "no-such-app", 1)},
		zipEntry{name: "var/", mode: fs.ModeDir | 0755},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "no-such-app",
		"the error must name the app the server is missing")
}

func TestRestoreForeignAppRejected(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	manifest := testManifest(t, 1)
	manifest.SetAppVersion(4)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg_alice",
		AppID:    "app123",
		Owner:    "id_alice",
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_alice"))
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())

	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := validBackupZip(t, "Test grain", 4, nil)
	rec := restoreRequest(t, srv, store, bobCred, archive)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "not for this account",
		"another user's private app must not be restorable by name")
}

func TestRestoreRejectsMissingAppId(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Old backup", "", 1)},
		zipEntry{name: "var/", mode: fs.ModeDir | 0755},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "app id")
}

func TestRestoreRejectsUnreadyApp(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	manifest := testManifest(t, 1)
	manifest.SetAppVersion(4)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg123",
		AppID:    "app123",
		Manifest: manifest,
	}))
	// Deliberately not ReadyPackage: the files are not in place yet.
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := validBackupZip(t, "Test grain", 4, nil)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "not ready")
}

func TestRestoreDuplicateMetadata(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	meta := restoreMetadata(t, "Test grain", "app123", 4)
	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: meta},
		zipEntry{name: "metadata", body: meta},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "metadata")
}

func TestRestoreMissingMetadata(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t, zipEntry{name: "var/data", body: []byte("x")})
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "metadata")
}

func TestRestoreCleansUpOnFailure(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	tmp := redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// The zip-slip entry fails after some files have already been written to
	// the staging directory, which is the interesting cleanup case.
	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Test grain", "app123", 4)},
		zipEntry{name: "var/good", body: []byte("written first")},
		zipEntry{name: "var/../../escape", body: []byte("nope")},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	assert.Empty(t, dirEntries(t, dir),
		"no grain directory and no staging directory may survive a failure")
	assert.Empty(t, dirEntries(t, tmp), "the uploaded archive is removed")
	assert.Equal(t, 0, grainCount(t, db, "id_alice"),
		"no grain row is created before the data is in place")
}

func TestRestoreTitleGetsRestoredSuffix(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// The original grain is still there, so the restore must not collide.
	// Both requests run before any test transaction is opened: an open
	// transaction holds the only connection to the in-memory database, and the
	// request would then get a second, empty one.
	archive := validBackupZip(t, "Test grain", 7, map[string]string{"data": "x"})
	rec := restoreRequest(t, srv, store, cred, archive)
	first := restoredGrainID(t, rec)

	// A second restore of the same archive gets a distinct name.
	rec = restoreRequest(t, srv, store, cred, archive)
	second := restoredGrainID(t, rec)

	tx := beginTestTx(t, db)
	info, err := tx.GrainInfo(first)
	require.NoError(t, err)
	assert.Equal(t, "Test grain (restored)", info.Title)
	info, err = tx.GrainInfo(second)
	require.NoError(t, err)
	assert.Equal(t, "Test grain (restored 2)", info.Title)
}

func TestRestoreSanitisesTitle(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := validBackupZip(t, "evil\ntitle\x00 <b>", 4, nil)
	rec := restoreRequest(t, srv, store, cred, archive)
	newID := restoredGrainID(t, rec)

	tx := beginTestTx(t, db)
	info, err := tx.GrainInfo(newID)
	require.NoError(t, err)
	assert.Equal(t, "evil title <b>", info.Title)
	assert.NotContains(t, info.Title, "\n")
}

func TestRestoreDropsSetuidBits(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Modes", "app123", 4)},
		zipEntry{name: "var/setuid", body: []byte("x"), mode: 04755},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	newID := restoredGrainID(t, rec)

	info, err := os.Stat(filepath.Join(dir, string(newID), "sandbox", "setuid"))
	require.NoError(t, err)
	assert.Zero(t, info.Mode()&fs.ModeSetuid, "setuid must never be restored")
	assert.Zero(t, info.Mode()&fs.ModeSetgid, "setgid must never be restored")
	assert.NotZero(t, info.Mode().Perm()&0400, "the executable bit is kept")
}

func TestRestoreRequiresSession(t *testing.T) {
	db := openTestDB(t)
	seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	archive := validBackupZip(t, "Test grain", 4, nil)
	rec := restoreRequest(t, srv, store, types.Credential{}, archive)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestRestoreRequiresUserRole(t *testing.T) {
	db := openTestDB(t)
	seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	// A credential with no account is minted as a visitor, which may not
	// create grains.
	visitor := types.Credential{Type: "dev", ScopedID: "id_visitor"}
	archive := validBackupZip(t, "Test grain", 4, nil)
	rec := restoreRequest(t, srv, store, visitor, archive)
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

func TestRestoreRejectsOversizedArchive(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	old := maxRestoreArchiveBytes
	maxRestoreArchiveBytes = 16
	t.Cleanup(func() { maxRestoreArchiveBytes = old })

	archive := validBackupZip(t, "Test grain", 4, nil)
	require.Greater(t, len(archive), 16)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}

func TestRestoreRejectsOversizedFile(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 4)
	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	old := maxRestoreFileBytes
	maxRestoreFileBytes = 8
	t.Cleanup(func() { maxRestoreFileBytes = old })

	archive := buildRestoreZip(t,
		zipEntry{name: "metadata", body: restoreMetadata(t, "Bomb", "app123", 4)},
		zipEntry{name: "var/big", body: []byte(strings.Repeat("x", 32))},
	)
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Empty(t, dirEntries(t, dir), "the partial extraction is removed")
}

// seedRestoreAccount adds a user account and login credential to an existing
// test database (for tests that need more than seedRestoreApp's alice).
func seedRestoreAccount(t *testing.T, db database.DB, id types.AccountID) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, id)
	cred := addTestCredential(t, tx, id)
	require.NoError(t, tx.Commit())
	return cred
}

// requireRestoreSlotCounts asserts the limiter's active global count and
// per-account map size. The map must be empty when no slot is held, so churn
// across accounts cannot leak entries.
func requireRestoreSlotCounts(t *testing.T, srv *server, wantActive, wantAccounts int) {
	t.Helper()
	srv.restoreSlots.mu.Lock()
	defer srv.restoreSlots.mu.Unlock()
	assert.Equal(t, wantActive, srv.restoreSlots.active, "active restore slots")
	assert.Len(t, srv.restoreSlots.perAccount, wantAccounts, "per-account restore slots")
}

// TestRestoreConcurrencyLimit holds both global restore slots and asserts a
// valid request is refused with 429 before it can read the body, create a
// temp file or create a grain; once a slot is released the same request
// succeeds.
func TestRestoreConcurrencyLimit(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 1)
	grainsDir := redirectGrainsDir(t)
	tempDir := redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	requireRestoreSlotCounts(t, srv, 0, 0)

	releaseA, ok := srv.restoreSlots.Acquire("id_holder_a")
	require.True(t, ok)
	releaseB, ok := srv.restoreSlots.Acquire("id_holder_b")
	require.True(t, ok)
	t.Cleanup(func() { releaseA(); releaseB() })
	requireRestoreSlotCounts(t, srv, restoreMaxConcurrent, 2)

	archive := validBackupZip(t, "Busy grain", 1, map[string]string{"data": "x"})
	rec := restoreRequest(t, srv, store, cred, archive)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), "too many restores", "the 429 uses the restore error shape")

	// Read and close the transaction before the next request: the test DB is
	// an in-memory SQLite database, so a transaction left open pins a pooled
	// connection and the next Begin would land on a fresh, empty database.
	assert.Equal(t, 0, countAccountGrains(t, db, "id_alice"), "a refused restore creates no grain")
	assert.Empty(t, dirEntries(t, tempDir), "a refused restore creates no temp file")
	assert.Empty(t, dirEntries(t, grainsDir), "a refused restore creates no grain directory")

	releaseB()
	rec = restoreRequest(t, srv, store, cred, archive)
	restoredGrainID(t, rec)
	requireRestoreSlotCounts(t, srv, 1, 1) // only holder A remains

	releaseA()
	releaseA() // the release closure is idempotent
	requireRestoreSlotCounts(t, srv, 0, 0)
}

// TestRestoreSlotReleasedOnError acquires the slot, fails validation (a body
// that is not a zip) and asserts the slot is released so the next valid
// request succeeds.
func TestRestoreSlotReleasedOnError(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 1)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	requireRestoreSlotCounts(t, srv, 0, 0)

	rec := restoreRequest(t, srv, store, cred, []byte("this is not a zip archive"))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	requireRestoreSlotCounts(t, srv, 0, 0) // "the slot is released on a validation error"

	archive := validBackupZip(t, "After error", 1, map[string]string{"data": "x"})
	rec = restoreRequest(t, srv, store, cred, archive)
	restoredGrainID(t, rec)
	requireRestoreSlotCounts(t, srv, 0, 0)
}

// TestRestorePerAccountLimit holds alice's restore slot and asserts a second
// restore from alice is refused with 429 (no temp file, no grain) while bob's
// restore still succeeds using the remaining global slot.
func TestRestorePerAccountLimit(t *testing.T) {
	db := openTestDB(t)
	aliceCred := seedRestoreApp(t, db, 1)
	bobCred := seedRestoreAccount(t, db, "id_bob")
	grainsDir := redirectGrainsDir(t)
	tempDir := redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	releaseAlice, ok := srv.restoreSlots.Acquire("id_alice")
	require.True(t, ok)
	t.Cleanup(releaseAlice)
	requireRestoreSlotCounts(t, srv, 1, 1)

	archive := validBackupZip(t, "Alice grain", 1, map[string]string{"data": "x"})
	rec := restoreRequest(t, srv, store, aliceCred, archive)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), "too many restores")
	assert.Equal(t, 0, countAccountGrains(t, db, "id_alice"), "a refused restore creates no grain")
	assert.Empty(t, dirEntries(t, tempDir), "a refused restore creates no temp file")
	assert.Empty(t, dirEntries(t, grainsDir), "a refused restore creates no grain directory")

	// Bob's restore still uses the second global slot.
	rec = restoreRequest(t, srv, store, bobCred, archive)
	restoredGrainID(t, rec)
	assert.Equal(t, 1, countAccountGrains(t, db, "id_bob"))
	requireRestoreSlotCounts(t, srv, 1, 1) // only alice's held slot remains

	releaseAlice()
	releaseAlice()
	requireRestoreSlotCounts(t, srv, 0, 0)
}

// TestRestoreGlobalConcurrencyLimit has two accounts each holding one global
// slot, asserts a third account's restore is refused with 429, and then
// asserts releasing one slot lets that third account succeed.
func TestRestoreGlobalConcurrencyLimit(t *testing.T) {
	db := openTestDB(t)
	seedRestoreApp(t, db, 1)
	seedRestoreAccount(t, db, "id_bob")
	charlieCred := seedRestoreAccount(t, db, "id_charlie")
	redirectGrainsDir(t)
	tempDir := redirectTempDir(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	releaseAlice, ok := srv.restoreSlots.Acquire("id_alice")
	require.True(t, ok)
	releaseBob, ok := srv.restoreSlots.Acquire("id_bob")
	require.True(t, ok)
	t.Cleanup(func() { releaseAlice(); releaseBob() })
	requireRestoreSlotCounts(t, srv, restoreMaxConcurrent, 2)

	archive := validBackupZip(t, "Charlie grain", 1, map[string]string{"data": "x"})
	rec := restoreRequest(t, srv, store, charlieCred, archive)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), "too many restores")
	assert.Equal(t, 0, countAccountGrains(t, db, "id_charlie"))
	assert.Empty(t, dirEntries(t, tempDir))

	releaseBob()
	rec = restoreRequest(t, srv, store, charlieCred, archive)
	restoredGrainID(t, rec)
	assert.Equal(t, 1, countAccountGrains(t, db, "id_charlie"))

	releaseAlice()
	requireRestoreSlotCounts(t, srv, 0, 0)
}

func TestNormalizeZipName(t *testing.T) {
	assert.Equal(t, "var/a/b", normalizeZipName("var//a/b"))
	assert.Equal(t, "var/x", normalizeZipName(`var\x`))
	assert.Equal(t, "../x", normalizeZipName("../x"))
}

func TestSanitizeRestoreTitle(t *testing.T) {
	assert.Equal(t, "Restored grain", sanitizeRestoreTitle("   "))
	assert.Equal(t, "a b", sanitizeRestoreTitle("a\n\tb"))
	assert.Equal(t, "ab", sanitizeRestoreTitle("a\x00b"))
	assert.Equal(t, "a b", sanitizeRestoreTitle("a   b"))
	long := strings.Repeat("x", 400)
	assert.Len(t, sanitizeRestoreTitle(long), maxGrainTitleLen)
}
