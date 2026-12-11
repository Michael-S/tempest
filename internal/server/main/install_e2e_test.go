package servermain

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// testAppSPK returns the path to the test-app package, skipping the test when
// it has not been built.
func testAppSPK(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../../_build/test-app.spk")
	require.NoError(t, err)
	if _, err := os.Stat(path); err != nil {
		t.Skip("_build/test-app.spk is missing; run `make test-app`")
	}
	return path
}

// overrideDataDirs points the installer and grain creation at a temporary
// tree, so the test needs neither root nor the configured localstatedir.
func overrideDataDirs(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	oldTemp, oldPackages, oldGrains := tempDir, packagesDir, grainsDir
	tempDir = filepath.Join(root, "tmp")
	packagesDir = filepath.Join(root, "apps")
	grainsDir = filepath.Join(root, "grains")
	require.NoError(t, os.MkdirAll(tempDir, 0700))
	t.Cleanup(func() {
		tempDir, packagesDir, grainsDir = oldTemp, oldPackages, oldGrains
	})
}

// addTestAccountWithRole creates an account with the given role and a dev
// credential for it.
func addTestAccountWithRole(
	t *testing.T,
	db database.DB,
	account types.AccountID,
	role types.Role,
	cred types.Credential,
) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      account,
		Role:    role,
		Profile: testProfile(t),
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  account,
		Login:      true,
		Credential: cred,
	}))
	require.NoError(t, tx.Commit())
}

func testUserSession(srv *server, store session.Store, cred types.Credential) userSessionImpl {
	return userSessionImpl{
		visitor: visitorSessionImpl{
			externalApiImpl: externalApiImpl{
				server:       srv,
				userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
				sessionStore: store,
			},
		},
	}
}

// getSessionsValidities calls ExternalApi.getSessions through a real client
// and reports whether each session capability is non-null.
func getSessionsValidities(t *testing.T, db database.DB, cred types.Credential) (visitor, user bool) {
	t.Helper()
	srv, store := newTestServer(t, db)
	client := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	})
	defer client.Release()

	fut, rel := client.GetSessions(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	return capnp.Client(res.Visitor()).IsValid(),
		capnp.Client(res.User()).IsValid()
}

func TestGetSessionsVisitorHasNoUserCap(t *testing.T) {
	db := openTestDB(t)
	cred := types.Credential{Type: "dev", ScopedID: "visitor"}
	addTestAccountWithRole(t, db, "id_visitor", types.RoleVisitor, cred)

	visitor, user := getSessionsValidities(t, db, cred)
	assert.True(t, visitor, "visitor session must always be present")
	assert.False(t, user, "a visitor must not get a UserSession capability")
}

func TestGetSessionsUserHasBoth(t *testing.T) {
	db := openTestDB(t)
	cred := types.Credential{Type: "dev", ScopedID: "user"}
	addTestAccountWithRole(t, db, "id_user", types.RoleUser, cred)

	visitor, user := getSessionsValidities(t, db, cred)
	assert.True(t, visitor)
	assert.True(t, user)
}

// installTestApp feeds spkPath through an installStream and returns the
// reported package id.
func installTestApp(t *testing.T, us userSessionImpl, spkPath string) string {
	t.Helper()
	f, err := os.Open(spkPath)
	require.NoError(t, err)
	defer f.Close()

	stream := external.Package_InstallStream_ServerToClient(
		startInstallStream(us, nil, f),
	)
	defer stream.Release()

	fut, rel := stream.GetPackage(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	id, err := res.Id()
	require.NoError(t, err)
	require.NotEmpty(t, id)
	return id
}

func TestInstallPackageTwice(t *testing.T) {
	spkPath := testAppSPK(t)
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	us := testUserSession(srv, store, cred)

	first := installTestApp(t, us, spkPath)
	second := installTestApp(t, us, spkPath)
	assert.Equal(t, first, second, "reinstall must report the same package id")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	pkg, ready, err := tx.PackageByID(types.ID[database.Package](first))
	require.NoError(t, err)
	assert.True(t, ready, "package must be marked ready")
	assert.True(t, capnp.Struct(pkg.Manifest).IsValid(), "manifest must round-trip")

	// Exactly one row, not two.
	pkgs, err := tx.CredentialPackages(cred)
	require.NoError(t, err)
	assert.Len(t, pkgs, 1)
}

func TestInstallStreamCleansUpOnError(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	us := testUserSession(srv, store, types.Credential{Type: "dev", ScopedID: "alice"})

	stream := external.Package_InstallStream_ServerToClient(
		startInstallStream(us, nil, bytes.NewReader([]byte("this is not an spk"))),
	)
	defer stream.Release()

	fut, rel := stream.GetPackage(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "garbage input must fail instead of hanging")

	entries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), "unpack-spk-",
			"failed install must not leave an unpack directory behind")
	}
}

// fakeContainerFactories makes both container seams return a container backed
// by view, so no sandbox is spawned.
func fakeContainerFactories(t *testing.T, srv *server, view *fakeMainView) {
	t.Helper()
	mk := func() container.Container {
		return container.Container{
			Bootstrap: capnp.Client(grain.MainView_ServerToClient(view)),
		}
	}
	srv.state.With(func(st *serverState) {
		st.newContainer = func(
			context.Context, *slog.Logger, database.DB, types.GrainID,
		) (container.Container, error) {
			return mk(), nil
		}
		st.startContainer = func(
			context.Context, *slog.Logger, database.DB, types.GrainID, []string,
		) (container.Container, error) {
			return mk(), nil
		}
	})
}

func TestInstallCreateOpenE2E(t *testing.T) {
	spkPath := testAppSPK(t)
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	view := &fakeMainView{permissionCount: 1}
	fakeContainerFactories(t, srv, view)
	us := testUserSession(srv, store, cred)

	// 1. Install the package.
	id := installTestApp(t, us, spkPath)

	tx, err := db.Begin()
	require.NoError(t, err)
	dbPkg, ready, err := tx.PackageByID(types.ID[database.Package](id))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.True(t, ready, "installed package must be ready")

	// 2. Create a grain from it.
	ctrl := external.Package_Controller_ServerToClient(pkgController{
		visitorSessionImpl: us.visitor,
		pkg:                dbPkg,
	})
	defer ctrl.Release()
	createFut, createRel := ctrl.Create(
		context.Background(),
		func(p external.Package_Controller_create_Params) error {
			if err := p.SetTitle("E2E grain"); err != nil {
				return err
			}
			p.SetActionIndex(0)
			return nil
		},
	)
	defer createRel()
	createRes, err := createFut.Struct()
	require.NoError(t, err)
	grainID, err := createRes.Id()
	require.NoError(t, err)
	require.NotEmpty(t, grainID)

	// 3. Open a session on the grain and assert the app was reached.
	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID:   types.GrainID(grainID),
			SessionID: []byte("sid"),
			AccountID: "id_alice",
		},
	)
	require.NoError(t, err)
	ws.Release()
	assert.NotNil(t, view.gotPermissions, "NewSession was not called on the app")
	assert.Equal(t, []bool{true}, view.gotPermissions)
}

// testManifest builds a manifest declaring n actions, which is all Create
// inspects before starting the grain.
func testManifest(t *testing.T, n int) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	_, err = manifest.NewActions(int32(n))
	require.NoError(t, err)
	return manifest
}

func TestCreateGrainAsVisitorFails(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "visitor"}
	addTestAccountWithRole(t, db, "id_visitor", types.RoleVisitor, cred)
	us := testUserSession(srv, store, cred)

	ctrl := external.Package_Controller_ServerToClient(pkgController{
		visitorSessionImpl: us.visitor,
		pkg: database.Package{
			ID:       "pkg123",
			Manifest: testManifest(t, 1),
		},
	})
	defer ctrl.Release()

	fut, rel := ctrl.Create(
		context.Background(),
		func(p external.Package_Controller_create_Params) error {
			p.SetActionIndex(0)
			return p.SetTitle("should not exist")
		},
	)
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err, "a visitor must not be able to create a grain")
	assert.True(t,
		errors.Is(err, ErrInsufficientRole) ||
			strings.Contains(err.Error(), ErrInsufficientRole.Error()),
		"expected the visitor role error, got %v", err)
}
