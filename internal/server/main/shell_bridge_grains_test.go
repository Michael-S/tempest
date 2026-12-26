package servermain

import (
	"encoding/json"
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
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// shellGrainsGet builds a GET /shell/api/grains request.
func shellGrainsGet(cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://example.com/shell/api/grains", nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

// shellGrainsPost builds a POST request for a shell grain/lifecycle endpoint.
func shellGrainsPost(path, body string, cookie *http.Cookie, csrf string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://example.com"+path, strings.NewReader(body))
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	return req
}

// shellTestManifest builds a manifest with one action whose noun phrase is
// nounPhrase and the given app title.
func shellTestManifest(t *testing.T, appTitle, nounPhrase string) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	m, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	m.SetAppVersion(1)
	title, err := m.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, title.SetDefaultText(appTitle))
	actions, err := m.NewActions(1)
	require.NoError(t, err)
	noun, err := actions.At(0).NewNounPhrase()
	require.NoError(t, err)
	require.NoError(t, noun.SetDefaultText(nounPhrase))
	return m
}

// addShellPackage installs a ready package. owner "" makes it global.
func addShellPackage(
	t *testing.T,
	tx database.Tx,
	id, appID string,
	version uint32,
	owner types.AccountID,
	manifest spk.Manifest,
) {
	t.Helper()
	manifest.SetAppVersion(version)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       types.ID[database.Package](id),
		AppID:    appID,
		Owner:    owner,
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage(types.ID[database.Package](id)))
}

// shellTestViewInfo builds a cached ViewInfo with one permission and one role.
func shellTestViewInfo(t *testing.T) grain.UiView_ViewInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	vi, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)

	perms, err := vi.NewPermissions(1)
	require.NoError(t, err)
	perm := perms.At(0)
	require.NoError(t, perm.SetName("editor"))
	pt, err := perm.NewTitle()
	require.NoError(t, err)
	require.NoError(t, pt.SetDefaultText("Editor"))
	pd, err := perm.NewDescription()
	require.NoError(t, err)
	require.NoError(t, pd.SetDefaultText("Can edit"))
	perm.SetObsolete(false)

	roles, err := vi.NewRoles(1)
	require.NoError(t, err)
	role := roles.At(0)
	rt, err := role.NewTitle()
	require.NoError(t, err)
	require.NoError(t, rt.SetDefaultText("Editor role"))
	rv, err := role.NewVerbPhrase()
	require.NoError(t, err)
	require.NoError(t, rv.SetDefaultText("edits"))
	rd, err := role.NewDescription()
	require.NoError(t, err)
	require.NoError(t, rd.SetDefaultText("Can edit the grain"))
	bits, err := role.NewPermissions(1)
	require.NoError(t, err)
	bits.Set(0, true)
	role.SetDefault(true)
	role.SetObsolete(false)
	return vi
}

// decodeShellGrains reads a GET /shell/api/grains response.
func decodeShellGrains(t *testing.T, rec *httptest.ResponseRecorder) shellGrainsResponse {
	t.Helper()
	var body shellGrainsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	return body
}

// TestShellGrainsSnapshot covers M12-04 R1/R3: the snapshot lists the caller's
// live and trashed grains with plain ViewInfo DTOs, update state, fresh session
// tokens and a stable title-then-id order, and hides another user's grain.
func TestShellGrainsSnapshot(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg_v1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	addShellPackage(t, tx, "pkg_v2", "app1", 2, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_alpha", PkgID: "pkg_v1", OwnerID: "id_alice", Title: "Zeta",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_live", PkgID: "pkg_v1", OwnerID: "id_alice", Title: "Alpha",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_trash", PkgID: "pkg_v1", OwnerID: "id_alice", Title: "Beta",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_hidden", PkgID: "pkg_v1", OwnerID: "id_bob", Title: "Hidden",
	}))
	require.NoError(t, tx.TrashGrain("grain_trash", time.Now()))
	require.NoError(t, tx.SetGrainViewInfo("grain_live", shellTestViewInfo(t)))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	rec := serveHTTP(t, srv, shellGrainsGet(cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	body := decodeShellGrains(t, rec)
	require.Len(t, body.Grains, 2)
	require.Len(t, body.Trashed, 1)

	// Stable title-then-id order: the titles put grain_live ("Alpha") first
	// even though its id sorts after grain_alpha.
	assert.Equal(t, "Alpha", body.Grains[0].Title)
	assert.Equal(t, "Zeta", body.Grains[1].Title)

	// The grain with no cached ViewInfo reports viewInfoKnown=false and
	// empty (non-nil) lists.
	alpha := body.Grains[1]
	assert.Equal(t, "grain_alpha", alpha.ID)
	assert.Equal(t, "grain_alpha", alpha.Subdomain)
	assert.False(t, alpha.ViewInfoKnown)
	assert.Empty(t, alpha.ViewInfo.Permissions)
	assert.Empty(t, alpha.ViewInfo.Roles)
	assert.NotEmpty(t, alpha.SessionToken)

	live := body.Grains[0]
	assert.Equal(t, "grain_live", live.ID)
	assert.Equal(t, "grain_live", live.Subdomain)
	assert.NotEmpty(t, live.SessionToken)
	assert.True(t, live.ViewInfoKnown)
	require.Len(t, live.ViewInfo.Permissions, 1)
	assert.Equal(t, "editor", live.ViewInfo.Permissions[0].Name)
	assert.Equal(t, "Editor", live.ViewInfo.Permissions[0].Title)
	assert.Equal(t, "Can edit", live.ViewInfo.Permissions[0].Description)
	assert.False(t, live.ViewInfo.Permissions[0].Obsolete)
	require.Len(t, live.ViewInfo.Roles, 1)
	assert.Equal(t, "Editor role", live.ViewInfo.Roles[0].Title)
	assert.Equal(t, "edits", live.ViewInfo.Roles[0].VerbPhrase)
	assert.Equal(t, "Can edit the grain", live.ViewInfo.Roles[0].Description)
	assert.Equal(t, []bool{true}, live.ViewInfo.Roles[0].Permissions)
	assert.True(t, live.ViewInfo.Roles[0].Default)
	assert.False(t, live.ViewInfo.Roles[0].Obsolete)
	assert.Equal(t, uint32(1), live.AppVersion)
	assert.True(t, live.UpdateAvailable)
	assert.Equal(t, uint32(2), live.UpdateAppVersion)
	assert.True(t, live.UpdateUpgradable)

	trashed := body.Trashed[0]
	assert.Equal(t, "grain_trash", trashed.ID)
	assert.Equal(t, "Beta", trashed.Title)
	assert.False(t, trashed.ViewInfoKnown)
	assert.NotEmpty(t, trashed.SessionToken)

	for _, g := range append(body.Grains, body.Trashed...) {
		assert.NotEqual(t, "grain_hidden", g.ID,
			"another user's grain must not appear in the snapshot")
	}

	// The token is a real grain session for the caller and the filtered
	// account, not just an opaque string.
	var sess session.UserSession
	require.NoError(t, session.ReadCookie(store, shellGrainsGet(cookie), &sess))
	var gs session.GrainSession
	require.NoError(t, gs.Unseal(store, session.Payload{Data: live.SessionToken}))
	assert.Equal(t, "grain_live", string(gs.GrainID))
	assert.Equal(t, "id_alice", gs.AccountID)
	assert.Equal(t, sess.SessionID, gs.SessionID)

	// No live session: 401 JSON.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsGet(nil)), http.StatusUnauthorized)
}

// TestShellCreateGrainFromPackage covers M12-04 R1/R3: create from an
// installed package action computes the localized title server-side, persists
// the grain and sandbox directory, starts the container, caches ViewInfo and
// returns the DTO; visitors, bad action indexes and inaccessible packages are
// refused.
func TestShellCreateGrainFromPackage(t *testing.T) {
	overrideDataDirs(t)
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")
	addNamedAccount(t, db, "id_visitor", types.RoleVisitor, "Visitor", "visitor")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg_global", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	addShellPackage(t, tx, "pkg_private", "app2", 1, "id_bob", shellTestManifest(t, "Bob App", "Thing"))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	fakeContainerFactories(t, srv, &fakeMainView{permissionCount: 1})
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	csrf := csrfFor(t, srv, cookie)

	rec := serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains", `{"pkgId":"pkg_global","actionIndex":0}`, cookie, csrf,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var dto shellGrainDTO
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dto), "body: %s", rec.Body.String())

	assert.Len(t, dto.ID, 22)
	assert.Equal(t, "Untitled Test App Grain", dto.Title)
	assert.Equal(t, dto.ID, dto.Subdomain)
	assert.NotEmpty(t, dto.SessionToken)
	assert.True(t, dto.ViewInfoKnown, "creation must cache the ViewInfo")
	require.Len(t, dto.ViewInfo.Permissions, 1)
	assert.False(t, dto.UpdateAvailable)

	// Database row, sandbox directory and tracked container.
	readTx, err := db.Begin()
	require.NoError(t, err)
	info, err := readTx.GrainInfo(types.GrainID(dto.ID))
	require.NoError(t, err)
	assert.Equal(t, "Untitled Test App Grain", info.Title)
	assert.Equal(t, "id_alice", info.Owner)
	pkgID, err := readTx.GrainPackageID(types.GrainID(dto.ID))
	require.NoError(t, err)
	assert.Equal(t, "pkg_global", pkgID)
	require.NoError(t, readTx.Rollback())

	assert.DirExists(t, filepath.Join(grainsDir, dto.ID, "sandbox"))
	srv.state.With(func(st *serverState) {
		_, running := st.containers.containersByGrainID[types.GrainID(dto.ID)]
		assert.True(t, running, "the new grain's container must be tracked")
	})

	// Bad action index: 400.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains", `{"pkgId":"pkg_global","actionIndex":5}`, cookie, csrf,
	)), http.StatusBadRequest)

	// Another user's private package: 403.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains", `{"pkgId":"pkg_private","actionIndex":0}`, cookie, csrf,
	)), http.StatusForbidden)

	// Unknown package: 404.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains", `{"pkgId":"pkg_missing","actionIndex":0}`, cookie, csrf,
	)), http.StatusNotFound)

	// A visitor has a live session but not the user role: 403.
	visitorCookie := addLiveSession(t, srv, store, devCred("visitor"))
	visitorCSRF := csrfFor(t, srv, visitorCookie)
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains", `{"pkgId":"pkg_global","actionIndex":0}`, visitorCookie, visitorCSRF,
	)), http.StatusForbidden)
}

// TestShellRenameGrain covers M12-04 R1/R3: the title is trimmed and validated,
// a non-owner is refused, and the rename does not mint a new session token.
func TestShellRenameGrain(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123", PkgID: "pkg1", OwnerID: "id_alice", Title: "Original",
	}))
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, devCred("alice"))
	aliceCSRF := csrfFor(t, srv, aliceCookie)
	bobCookie := addLiveSession(t, srv, store, devCred("bob"))
	bobCSRF := csrfFor(t, srv, bobCookie)

	// A snapshot token minted before the rename stays valid afterwards: the
	// rename must not invalidate or rotate the grain session.
	before := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(aliceCookie)))
	require.Len(t, before.Grains, 1)
	tokenBefore := before.Grains[0].SessionToken

	rec := serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/rename", `{"title":"  New Name  "}`, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "grain123", body["id"])
	assert.Equal(t, "New Name", body["title"])
	assert.NotContains(t, body, "sessionToken")

	readTx, err := db.Begin()
	require.NoError(t, err)
	info, err := readTx.GrainInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, "New Name", info.Title)
	require.NoError(t, readTx.Rollback())

	var gs session.GrainSession
	require.NoError(t, gs.Unseal(store, session.Payload{Data: tokenBefore}),
		"the pre-rename token must still unseal")
	assert.Equal(t, "grain123", string(gs.GrainID))

	// Empty and over-long titles: 400, stored title unchanged.
	for _, title := range []string{"", "   ", strings.Repeat("x", 256)} {
		assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
			"/shell/api/grains/grain123/rename",
			`{"title":`+jsonString(title)+`}`, aliceCookie, aliceCSRF,
		)), http.StatusBadRequest)
	}
	readTx, err = db.Begin()
	require.NoError(t, err)
	info, err = readTx.GrainInfo("grain123")
	require.NoError(t, err)
	assert.Equal(t, "New Name", info.Title)
	require.NoError(t, readTx.Rollback())

	// A shared non-owner cannot rename: 403.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/rename", `{"title":"Hijack"}`, bobCookie, bobCSRF,
	)), http.StatusForbidden)

	// Unknown grain: 404.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/no-such/rename", `{"title":"X"}`, aliceCookie, aliceCSRF,
	)), http.StatusNotFound)
}

// jsonString quotes s as a JSON string literal for test request bodies.
func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// TestShellTrashRestoreDelete covers M12-04 R1/R3: trash hides the grain and
// stops its runtime, restore brings it back, a trashed grain cannot restart,
// a non-owner is refused, and delete purges the rows and directory.
func TestShellTrashRestoreDelete(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123", PkgID: "pkg1", OwnerID: "id_alice", Title: "Test grain",
	}))
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	aliceCookie := addLiveSession(t, srv, store, devCred("alice"))
	aliceCSRF := csrfFor(t, srv, aliceCookie)
	bobCookie := addLiveSession(t, srv, store, devCred("bob"))
	bobCSRF := csrfFor(t, srv, bobCookie)

	// A non-owner cannot trash the grain.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/trash", `{}`, bobCookie, bobCSRF,
	)), http.StatusForbidden)

	// Trash: 200, hidden from the live list, present in trash, runtime
	// stopped.
	rec := serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/trash", `{}`, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var okBody map[string]bool
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &okBody))
	assert.True(t, okBody["ok"])
	srv.state.With(func(st *serverState) {
		_, running := st.containers.containersByGrainID["grain123"]
		assert.False(t, running, "trash must stop the container")
	})
	trashed := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(aliceCookie)))
	assert.Empty(t, trashed.Grains, "a trashed grain must leave the live list")
	require.Len(t, trashed.Trashed, 1)
	assert.Equal(t, "grain123", trashed.Trashed[0].ID)

	// A trashed grain cannot be restarted: 409 conflict.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/restart", `{}`, aliceCookie, aliceCSRF,
	)), http.StatusConflict)

	// Restore: 200 and the grain is live again.
	rec = serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/restore", `{}`, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	restored := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(aliceCookie)))
	require.Len(t, restored.Grains, 1)
	assert.Empty(t, restored.Trashed)

	// A non-owner cannot delete the grain; the data stays.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/delete", `{}`, bobCookie, bobCSRF,
	)), http.StatusForbidden)
	assert.DirExists(t, grainDir)

	// Delete: 200 and both the row and the directory are gone.
	rec = serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/grain123/delete", `{}`, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assertGrainGone(t, db, grainDir)
}

// TestShellUpdateGrainApp covers M12-04 R1/R3: a real update returns ok=true
// and switches the package, min-upgradable and no-app-identity refusals are
// 200 with ok=false and a message.
func TestShellUpdateGrainApp(t *testing.T) {
	t.Run("updates to the newer package", func(t *testing.T) {
		db := openTestDB(t)
		cred := seedUpdateFixture(t, db, 0)
		dir := redirectGrainsDir(t)
		backups := redirectBackupsDir(t)
		makeGrainDir(t, dir, "grain123")

		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		cookie := addLiveSession(t, srv, store, cred)
		csrf := csrfFor(t, srv, cookie)

		rec := serveHTTP(t, srv, shellGrainsPost(
			"/shell/api/grains/grain123/update-app", `{}`, cookie, csrf,
		))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var body shellUpdateGrainAppResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.True(t, body.Ok)
		assert.Contains(t, body.Message, "updated from v1 to v2")

		readTx, err := db.Begin()
		require.NoError(t, err)
		_, version, pkgID, err := readTx.GrainAppInfo("grain123")
		require.NoError(t, err)
		assert.Equal(t, uint32(2), version)
		assert.Equal(t, types.ID[database.Package]("pkg_v2"), pkgID)
		require.NoError(t, readTx.Rollback())

		entries, err := os.ReadDir(backups)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "the update must write one pre-update backup")
	})

	t.Run("min-upgradable refusal is ok=false", func(t *testing.T) {
		db := openTestDB(t)
		cred := seedUpdateFixture(t, db, 2)
		redirectGrainsDir(t)
		backups := redirectBackupsDir(t)

		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		cookie := addLiveSession(t, srv, store, cred)
		csrf := csrfFor(t, srv, cookie)

		rec := serveHTTP(t, srv, shellGrainsPost(
			"/shell/api/grains/grain123/update-app", `{}`, cookie, csrf,
		))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var body shellUpdateGrainAppResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.False(t, body.Ok)
		assert.Contains(t, body.Message, "cannot upgrade from v1 to v2")

		entries, err := os.ReadDir(backups)
		require.NoError(t, err)
		assert.Empty(t, entries, "a refused update must not write a backup")
	})

	t.Run("no app identity is ok=false", func(t *testing.T) {
		db := openTestDB(t)
		redirectGrainsDir(t)
		redirectBackupsDir(t)

		tx, err := db.Begin()
		require.NoError(t, err)
		addTestAccount(t, tx, "id_alice")
		addUpdatePackage(t, tx, "pkg_legacy", "", 1, 0, "id_alice")
		require.NoError(t, tx.AddGrain(database.NewGrain{
			GrainID: "grain123", PkgID: "pkg_legacy", OwnerID: "id_alice", Title: "Legacy",
		}))
		cred := addTestCredential(t, tx, "id_alice")
		require.NoError(t, tx.Commit())

		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		cookie := addLiveSession(t, srv, store, cred)
		csrf := csrfFor(t, srv, cookie)

		rec := serveHTTP(t, srv, shellGrainsPost(
			"/shell/api/grains/grain123/update-app", `{}`, cookie, csrf,
		))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var body shellUpdateGrainAppResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		assert.False(t, body.Ok)
		assert.Contains(t, body.Message, "no recorded identity")
	})
}

// TestShellGrainsSnapshotOwnedFlag covers M17-13's additive `owned` DTO field:
// a grain the caller owns is flagged true, a grain merely shared with them is
// false, and the flag appears in the JSON payload.
func TestShellGrainsSnapshotOwnedFlag(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg_v1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_owned", PkgID: "pkg_v1", OwnerID: "id_alice", Title: "Owned",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_shared", PkgID: "pkg_v1", OwnerID: "id_bob", Title: "Shared",
	}))
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grain_shared", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	rec := serveHTTP(t, srv, shellGrainsGet(cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := decodeShellGrains(t, rec)
	byID := make(map[string]shellGrainDTO, len(body.Grains))
	for _, g := range body.Grains {
		byID[g.ID] = g
	}
	require.Len(t, byID, 2)
	assert.True(t, byID["grain_owned"].Owned)
	assert.False(t, byID["grain_shared"].Owned)
	assert.Contains(t, rec.Body.String(), `"owned":true`)
}
