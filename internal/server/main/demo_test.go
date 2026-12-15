package servermain

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
)

// seedDemoFixture redirects the data directories and the demo lock directory,
// and seeds an admin, a user, a package, a grain, a session and an invite.
func seedDemoFixture(t *testing.T, db database.DB) (admin, user types.Credential) {
	t.Helper()
	overrideDataDirs(t)
	oldDemoDir := demoSandstormDir
	demoSandstormDir = t.TempDir()
	t.Cleanup(func() { demoSandstormDir = oldDemoDir })

	admin = devCred("root")
	user = devCred("alice")
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, admin)
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, user)
	tx := beginTestTx(t, db)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg123",
		AppID:       "app123",
		Owner:       "id_alice",
		InstallTime: time.Now(),
		Manifest:    testManifest(t, 1),
	}))
	require.NoError(t, tx.ReadyPackage("pkg123"))
	addTestGrain(t, tx, "grain123", "id_alice")
	now := time.Now()
	require.NoError(t, tx.CreateSession(database.Session{
		ID:         "sess-alice",
		AccountID:  "id_alice",
		CreatedAt:  now,
		LastSeenAt: now,
	}))
	require.NoError(t, tx.CreateInvite(database.Invite{
		TokenHash: []byte("invite-hash"),
		Role:      types.RoleUser,
		CreatedAt: now,
	}))
	require.NoError(t, tx.Commit())
	return admin, user
}

func TestDemoResetDeletesGrainsAndUsersKeepsAdmins(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	db := openTestDB(t)
	seedDemoFixture(t, db)
	grainDir := makeGrainDir(t, grainsDir, "grain123")

	srv, _ := newTestServer(t, db)
	require.NoError(t, srv.captureDemoAdmins())
	require.NoError(t, srv.demoReset())

	// Grain row and directory are gone.
	tx := beginTestTx(t, db)
	ids, err := tx.AllGrainIDs()
	require.NoError(t, err)
	assert.Empty(t, ids)
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(grainDir)
	assert.True(t, os.IsNotExist(err), "grain directory must be removed")

	// The user account, its session and the invite are gone; the admin stays.
	tx = beginTestTx(t, db)
	_, err = tx.AccountByID("id_alice")
	assert.ErrorIs(t, err, database.ErrNoSuchAccount)
	_, err = tx.AccountByID("id_root")
	assert.NoError(t, err, "admin present at startup must be kept")
	invites, err := tx.ListInvites()
	require.NoError(t, err)
	assert.Empty(t, invites)
	sessions, err := tx.AccountSessionIDs("id_root")
	require.NoError(t, err)
	assert.Empty(t, sessions)
	require.NoError(t, tx.Rollback())
}

func TestDemoResetKeepsPackagesByDefault(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	db := openTestDB(t)
	seedDemoFixture(t, db)
	pkgDir := filepath.Join(packagesDir, "pkg123")
	require.NoError(t, os.MkdirAll(pkgDir, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(pkgDir, "marker"), []byte("x"), 0600))

	srv, _ := newTestServer(t, db)
	require.NoError(t, srv.captureDemoAdmins())
	require.NoError(t, srv.demoReset())

	tx := beginTestTx(t, db)
	pkgs, err := tx.AllPackageIDs()
	require.NoError(t, err)
	assert.Equal(t, []types.ID[database.Package]{"pkg123"}, pkgs)
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(pkgDir)
	assert.NoError(t, err, "package directory must remain when DEMO_RESET_APPS is off")

	// With DEMO_RESET_APPS=true the package row and directory are removed too.
	t.Setenv("DEMO_RESET_APPS", "true")
	require.NoError(t, srv.demoReset())
	tx = beginTestTx(t, db)
	pkgs, err = tx.AllPackageIDs()
	require.NoError(t, err)
	assert.Empty(t, pkgs)
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(pkgDir)
	assert.True(t, os.IsNotExist(err), "package directory must be removed when DEMO_RESET_APPS is on")
}

func TestDemoResetSkipsDuringBackup(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	db := openTestDB(t)
	seedDemoFixture(t, db)
	grainDir := makeGrainDir(t, grainsDir, "grain123")

	srv, _ := newTestServer(t, db)
	require.NoError(t, srv.captureDemoAdmins())

	lock, err := backup.AcquireLock(demoSandstormDir)
	require.NoError(t, err)
	require.NoError(t, srv.demoReset())

	// Nothing was deleted while the backup lock was held.
	tx := beginTestTx(t, db)
	ids, err := tx.AllGrainIDs()
	require.NoError(t, err)
	assert.Equal(t, []types.GrainID{"grain123"}, ids)
	_, err = tx.AccountByID("id_alice")
	assert.NoError(t, err)
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(grainDir)
	assert.NoError(t, err)

	require.NoError(t, lock.Release())
	require.NoError(t, srv.demoReset())
	tx = beginTestTx(t, db)
	ids, err = tx.AllGrainIDs()
	require.NoError(t, err)
	assert.Empty(t, ids)
	require.NoError(t, tx.Rollback())
}

func TestDemoBannerRendered(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	t.Setenv("DEMO_BANNER_TEXT", "Welcome to the demo instance")
	t.Setenv("DEMO_RESET_INTERVAL", "2h")

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	req := httptest.NewRequest("GET", "http://example.com/login/dev", nil)
	req.Host = "example.com"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Welcome to the demo instance")
	assert.Contains(t, body, "This instance resets every 2 hours.")
}

func TestDemoResetKeepsConfiguredAccounts(t *testing.T) {
	t.Setenv("DEMO_MODE", "true")
	t.Setenv("DEMO_KEEP_ACCOUNTS", "bob, kept-by-email@example.com")
	db := openTestDB(t)
	overrideDataDirs(t)
	oldDemoDir := demoSandstormDir
	demoSandstormDir = t.TempDir()
	t.Cleanup(func() { demoSandstormDir = oldDemoDir })

	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")
	addTestAccountWithRole(t, db, "id_carol", types.RoleUser, devCred("carol"))
	tx := beginTestTx(t, db)
	addEmailCredential(t, tx, "id_carol", "kept-by-email@example.com")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	require.NoError(t, srv.captureDemoAdmins())
	require.NoError(t, srv.demoReset())

	tx = beginTestTx(t, db)
	_, err := tx.AccountByID("id_root")
	assert.NoError(t, err)
	_, err = tx.AccountByID("id_bob")
	assert.NoError(t, err, "handle in DEMO_KEEP_ACCOUNTS must be kept")
	_, err = tx.AccountByID("id_carol")
	assert.NoError(t, err, "email in DEMO_KEEP_ACCOUNTS must be kept")
	require.NoError(t, tx.Rollback())
}

func TestDemoModeDisablesEmail(t *testing.T) {
	srv, _, sent := newEmailServer(t)
	t.Setenv("DEMO_MODE", "true")

	msg := testMessage{
		fromAddress: "app@example.com",
		to:          [][2]string{{"alice@example.com", "Alice"}},
		subject:     "hello",
		text:        "body",
	}.build(t)
	err := srv.emailPortForTest("grain123", "id_alice").sendForTest(t, msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "demo mode")
	assert.Empty(t, *sent, "demo mode must not hand anything to SMTP")

	// The invite email path refuses too, returning the admin warning and not
	// sending.
	w := srv.emailInvite("alice@example.com", "user", "", "http://example.com/signup/x")
	assert.Contains(t, w, "demo mode")
}
