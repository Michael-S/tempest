package servermain

import (
	"context"
	"encoding/json"
	"net/http"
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

// shellViewObjectID builds a canonical saved-object id with marker in its
// first data word, matching the shape SandstormApi.save stores.
func shellViewObjectID(t *testing.T, marker uint64) capnp.Struct {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := capnp.NewStruct(seg, capnp.ObjectSize{DataSize: 8})
	require.NoError(t, err)
	oid.SetUint64(0, marker)
	return oid
}

// addShellView stores a saved view in accountID's keyring and returns its
// view id and the object id the drop path later revokes/notifies with.
func addShellView(
	t *testing.T,
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
	marker uint64,
	title string,
	perms []bool,
) (types.ViewID, capnp.Struct) {
	t.Helper()
	oid := shellViewObjectID(t, marker)
	id, err := tx.AccountKeyring(accountID).AddView(grainID, oid, perms)
	require.NoError(t, err)
	if title != "" {
		require.NoError(t, tx.AccountKeyring(accountID).RenameView(id, title))
	}
	return id, oid
}

// TestShellAPIViewsIncludesRootAndNonRoot covers M17-18 R1: the grains
// snapshot keeps grains/trashed and adds the views array with the root view,
// saved views in title order, a synthetic root for a grant-only grain, icons,
// permissions, the grain sharing label and per-view sealed session tokens.
func TestShellAPIViewsIncludesRootAndNonRoot(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g2", PkgID: "pkg1", OwnerID: "id_bob", Title: "Beta Grant",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	require.NoError(t, tx.SetGrainViewInfo("g2", shellTestViewInfo(t)))
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID: "g2", GranteeID: "id_alice", GrantorID: "id_bob",
		Permissions: []bool{true}, CreatedAt: time.Now(),
	}))
	vZeta, _ := addShellView(t, tx, "id_alice", "g1", 1, "Zeta view", []bool{true})
	vAlpha, _ := addShellView(t, tx, "id_alice", "g1", 2, "Alpha view", []bool{false})
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	var userSess session.UserSession
	require.NoError(t, session.ReadCookie(store, shellGrainsGet(cookie), &userSess))

	rec := serveHTTP(t, srv, shellGrainsGet(cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := decodeShellGrains(t, rec)

	// Existing arrays keep their shape; one row per live grain.
	require.Len(t, body.Grains, 2)
	assert.Empty(t, body.Trashed)
	assert.Equal(t, "Alpha Grain", body.Grains[0].Title)
	assert.Equal(t, "Beta Grant", body.Grains[1].Title)

	// Root first, then saved views by title, then the grant-only synthetic root.
	require.Len(t, body.Views, 4)
	root, alpha, zeta, synthetic := body.Views[0], body.Views[1], body.Views[2], body.Views[3]

	assert.Equal(t, "g1", root.ViewID)
	assert.Equal(t, "g1", root.GrainID)
	assert.Equal(t, "Alpha Grain", root.Title)
	assert.True(t, root.IsRoot)
	assert.Equal(t, "app1", root.AppID)
	assert.Equal(t, "/app-icon/app1/grain", root.IconURL)
	assert.NotNil(t, root.Permissions, "permissions is never null")
	assert.Equal(t, "grain", root.SharingScope)
	assert.NotEmpty(t, root.SessionToken)

	assert.Equal(t, string(vAlpha), alpha.ViewID)
	assert.Equal(t, "g1", alpha.GrainID)
	assert.Equal(t, "Alpha view", alpha.Title)
	assert.False(t, alpha.IsRoot)
	assert.Equal(t, []bool{false}, alpha.Permissions)
	assert.Equal(t, "grain", alpha.SharingScope)

	assert.Equal(t, string(vZeta), zeta.ViewID)
	assert.Equal(t, "Zeta view", zeta.Title)
	assert.False(t, zeta.IsRoot)
	assert.Equal(t, []bool{true}, zeta.Permissions)

	assert.Equal(t, "g2", synthetic.ViewID)
	assert.Equal(t, "g2", synthetic.GrainID)
	assert.Equal(t, "Beta Grant", synthetic.Title)
	assert.True(t, synthetic.IsRoot)
	assert.Equal(t, "/app-icon/app1/grain", synthetic.IconURL)
	assert.Equal(t, []bool{true}, synthetic.Permissions,
		"grant-only synthetic root carries the live grant permissions")

	// Tokens unseal as the caller's view sessions: root tokens have no
	// ViewID, non-root tokens carry the keyring view id.
	var rootSess session.GrainSession
	require.NoError(t, rootSess.Unseal(store, session.Payload{Data: root.SessionToken}))
	assert.Equal(t, "g1", string(rootSess.GrainID))
	assert.Equal(t, "", rootSess.ViewID)
	assert.Equal(t, "id_alice", rootSess.AccountID)
	assert.Equal(t, userSess.SessionID, rootSess.SessionID)

	var viewSess session.GrainSession
	require.NoError(t, viewSess.Unseal(store, session.Payload{Data: alpha.SessionToken}))
	assert.Equal(t, "g1", string(viewSess.GrainID))
	assert.Equal(t, string(vAlpha), viewSess.ViewID)
	assert.Equal(t, "id_alice", viewSess.AccountID)
	assert.Equal(t, userSess.SessionID, viewSess.SessionID)
}

// TestShellDropViewKeepsGrainAndRefreshes covers M17-18 R2: dropping a saved
// view removes only the caller's keyring row, revokes tracked capabilities for
// its object, keeps the grain and other views, refreshes the snapshot, and
// refuses root/foreign/unknown/repeated drops without touching anything.
func TestShellDropViewKeepsGrainAndRefreshes(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g2", PkgID: "pkg1", OwnerID: "id_bob", Title: "Bob Grain",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	vOne, oidOne := addShellView(t, tx, "id_alice", "g1", 11, "One", []bool{true})
	vTwo, _ := addShellView(t, tx, "id_alice", "g1", 12, "Two", []bool{true})
	vBob, _ := addShellView(t, tx, "id_bob", "g2", 13, "Bob view", []bool{true})
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	csrf := csrfFor(t, srv, cookie)

	released := false
	lifecycle := srv.trackCapability(
		capKeys{grainID: "g1", objectID: objectIDKey(oidOne)},
		"test-saved-view",
		func() { released = true },
	)

	rec := serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vOne)+"/drop", "", cookie, csrf))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var okBody map[string]bool
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &okBody))
	assert.True(t, okBody["ok"])

	assert.True(t, lifecycle.isRevoked(), "dropping the view revokes tracked capabilities")
	assert.True(t, released, "dropped capability's release ran once")

	readTx, err := db.Begin()
	require.NoError(t, err)
	_, found, err := readTx.AccountKeyring("id_alice").View(vOne)
	require.NoError(t, err)
	assert.False(t, found, "the dropped keyring row is gone")
	_, found, err = readTx.AccountKeyring("id_alice").View(vTwo)
	require.NoError(t, err)
	assert.True(t, found, "the other saved view remains")
	_, found, err = readTx.AccountKeyring("id_alice").View("g1")
	require.NoError(t, err)
	assert.True(t, found, "the root row is untouched")
	info, err := readTx.GrainInfo("g1")
	require.NoError(t, err)
	assert.Equal(t, "Alpha Grain", info.Title, "the grain row is untouched")
	require.NoError(t, readTx.Rollback())

	// A fresh snapshot omits the dropped view and keeps root + other view.
	body := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(cookie)))
	require.Len(t, body.Views, 2)
	assert.Equal(t, "g1", body.Views[0].ViewID)
	assert.Equal(t, string(vTwo), body.Views[1].ViewID)

	// Root rename/drop are refused with 400.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/g1/drop", "", cookie, csrf)), http.StatusBadRequest)
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/g1/rename", `{"title":"Nope"}`, cookie, csrf)), http.StatusBadRequest)

	// Repeated and unknown drops are 404.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vOne)+"/drop", "", cookie, csrf)), http.StatusNotFound)
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/missing/drop", "", cookie, csrf)), http.StatusNotFound)

	// Another account's view is 404 and is not deleted.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vBob)+"/drop", "", cookie, csrf)), http.StatusNotFound)
	readTx, err = db.Begin()
	require.NoError(t, err)
	_, found, err = readTx.AccountKeyring("id_bob").View(vBob)
	require.NoError(t, err)
	assert.True(t, found, "a foreign drop must not delete the owner's view")
	require.NoError(t, readTx.Rollback())
}

// TestShellCannotOpenUnsharedView covers M17-18 R2: a view cookie fails closed
// with ErrNoAccess for a foreign view, a view of another grain, a dropped
// view, a root view id and a powerbox cookie carrying a view id.
func TestShellCannotOpenUnsharedView(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	vAlice, _ := addShellView(t, tx, "id_alice", "g1", 21, "Alice view", []bool{true})
	vDrop, _ := addShellView(t, tx, "id_alice", "g1", 22, "Dropped view", []bool{true})
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	mainView := &fakeMainView{permissionCount: 1}
	fakeContainerFactories(t, srv, mainView)
	wsp := webSessionParams{BasePath: "http://ui-g1.example.com", UserAgent: "test"}

	// Bob presents Alice's view id.
	_, err = srv.getWebSession(context.Background(), wsp, session.GrainSession{
		GrainID: "g1", ViewID: string(vAlice), AccountID: "id_bob", SessionID: []byte("sid"),
	})
	assert.ErrorIs(t, err, ErrNoAccess, "foreign view")

	// View id belongs to g1 but the cookie names another grain.
	_, err = srv.getWebSession(context.Background(), wsp, session.GrainSession{
		GrainID: "g2", ViewID: string(vAlice), AccountID: "id_alice", SessionID: []byte("sid"),
	})
	assert.ErrorIs(t, err, ErrNoAccess, "cross-grain view id")

	// Root view id is never a saved-view session.
	_, err = srv.getWebSession(context.Background(), wsp, session.GrainSession{
		GrainID: "g1", ViewID: "g1", AccountID: "id_alice", SessionID: []byte("sid"),
	})
	assert.ErrorIs(t, err, ErrNoAccess, "root view id")

	// Powerbox provider sessions must not carry a view id.
	_, err = srv.getWebSession(context.Background(), wsp, session.GrainSession{
		GrainID: "g1", ViewID: string(vAlice), AccountID: "id_alice", SessionID: []byte("sid"),
		Powerbox: &session.PowerboxSession{Kind: "request", SessionID: "provider-1"},
	})
	assert.ErrorIs(t, err, ErrNoAccess, "powerbox plus view id")

	// Dropping the view invalidates the next request from its open tab.
	dropTx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, dropTx.AccountKeyring("id_alice").RemoveView(vDrop))
	require.NoError(t, dropTx.Commit())
	_, err = srv.getWebSession(context.Background(), wsp, session.GrainSession{
		GrainID: "g1", ViewID: string(vDrop), AccountID: "id_alice", SessionID: []byte("sid"),
	})
	assert.ErrorIs(t, err, ErrNoAccess, "dropped view")

	assert.Zero(t, mainView.newSessionCalls, "no failed view path opened a session")
}

// TestShellOpenSavedViewRestoresCapability covers M17-18 design choice 1: a
// valid saved-view cookie restores the saved UiView capability and calls
// newSession on it (not on MainView) with the live grant intersected with the
// view's stored permissions.
func TestShellOpenSavedViewRestoresCapability(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	viewID, _ := addShellView(t, tx, "id_alice", "g1", 42, "Saved view", []bool{true, false})
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	restored := &fakeMainView{permissionCount: 2}
	mainView := &fakeMainView{
		permissionCount: 2,
		restoreFunc: func(oid capnp.Struct) (capnp.Client, error) {
			assert.Equal(t, uint64(42), oid.Uint64(0))
			return capnp.Client(grain.MainView_ServerToClient(restored)), nil
		},
	}
	fakeContainerFactories(t, srv, mainView)

	ws, err := srv.getWebSession(context.Background(),
		webSessionParams{BasePath: "http://ui-g1.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID: "g1", ViewID: string(viewID), AccountID: "id_alice",
			SessionID: []byte("sid"), TabID: "tab1",
		})
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, 1, restored.newSessionCalls, "newSession runs on the restored view")
	assert.Equal(t, 0, mainView.newSessionCalls, "not on the grain root MainView")
	assert.Equal(t, []bool{true, false}, restored.gotPermissions,
		"live grant intersected with the stored view permissions")

	// A view whose stored permission set is empty uses the live grant.
	tx2, err := db.Begin()
	require.NoError(t, err)
	openID, _ := addShellView(t, tx2, "id_alice", "g1", 43, "Open view", nil)
	require.NoError(t, tx2.Commit())
	restored.gotPermissions = nil
	mainView.restoreFunc = func(oid capnp.Struct) (capnp.Client, error) {
		assert.Equal(t, uint64(43), oid.Uint64(0))
		return capnp.Client(grain.MainView_ServerToClient(restored)), nil
	}
	ws, err = srv.getWebSession(context.Background(),
		webSessionParams{BasePath: "http://ui-g1.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID: "g1", ViewID: string(openID), AccountID: "id_alice",
			SessionID: []byte("sid"), TabID: "tab2",
		})
	require.NoError(t, err)
	ws.Release()
	assert.Equal(t, []bool{true, true}, restored.gotPermissions,
		"empty stored set means the live grant")
}

// TestShellShareLabelForViewLimitation covers M17-18 R3: non-root view DTOs
// report sharingScope "grain", sharing still works through the grain-id
// endpoints, and no per-view sharing endpoint exists.
func TestShellShareLabelForViewLimitation(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	viewID, _ := addShellView(t, tx, "id_alice", "g1", 51, "Saved view", []bool{true})
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))
	csrf := csrfFor(t, srv, cookie)

	body := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(cookie)))
	require.Len(t, body.Views, 2)
	for _, view := range body.Views {
		assert.Equal(t, "grain", view.SharingScope)
	}
	assert.True(t, body.Views[0].IsRoot)
	assert.False(t, body.Views[1].IsRoot)
	assert.Equal(t, string(viewID), body.Views[1].ViewID)

	// The grain-id grant and token endpoints keep working for a view's grain.
	grantsReq := shellGrainsGet(cookie)
	grantsReq.URL.Path = "/shell/api/grains/g1/grants"
	rec := serveHTTP(t, srv, grantsReq)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	rec = serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/grains/g1/sharing-tokens",
		`{"permissions":[true],"note":"","expiresInSeconds":0}`, cookie, csrf))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var tokenBody shellMakeSharingTokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &tokenBody))
	assert.NotEmpty(t, tokenBody.Token)

	// No per-view sharing endpoint is exposed.
	rec = serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(viewID)+"/sharing-tokens",
		`{"permissions":[true],"note":"","expiresInSeconds":0}`, cookie, csrf))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestShellRenameViewUpdatesTitleOwnOnly covers M17-18 R2: a saved view's own
// title can be renamed by its owner, is reflected in the snapshot, and
// foreign/root/invalid renames are refused.
func TestShellRenameViewUpdatesTitleOwnOnly(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg1", "app1", 1, "", shellTestManifest(t, "Test App", "Grain"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g1", PkgID: "pkg1", OwnerID: "id_alice", Title: "Alpha Grain",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "g2", PkgID: "pkg1", OwnerID: "id_bob", Title: "Bob Grain",
	}))
	require.NoError(t, tx.SetGrainViewInfo("g1", shellTestViewInfo(t)))
	vAlice, _ := addShellView(t, tx, "id_alice", "g1", 61, "Old view", []bool{true})
	vBob, _ := addShellView(t, tx, "id_bob", "g2", 62, "Bob view", []bool{true})
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, devCred("alice"))
	aliceCSRF := csrfFor(t, srv, aliceCookie)
	bobCookie := addLiveSession(t, srv, store, devCred("bob"))
	bobCSRF := csrfFor(t, srv, bobCookie)

	rec := serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vAlice)+"/rename",
		`{"title":"  New title  "}`, aliceCookie, aliceCSRF))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var renamed map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &renamed))
	assert.Equal(t, string(vAlice), renamed["viewId"])
	assert.Equal(t, "New title", renamed["title"])

	body := decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(aliceCookie)))
	require.Len(t, body.Views, 2)
	assert.Equal(t, "New title", body.Views[1].Title)

	// Empty and oversized titles are 400; the stored title is unchanged.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vAlice)+"/rename",
		`{"title":"   "}`, aliceCookie, aliceCSRF)), http.StatusBadRequest)
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vAlice)+"/rename",
		`{"title":"`+strings.Repeat("a", 256)+`"}`, aliceCookie, aliceCSRF)),
		http.StatusBadRequest)
	body = decodeShellGrains(t, serveHTTP(t, srv, shellGrainsGet(aliceCookie)))
	assert.Equal(t, "New title", body.Views[1].Title)

	// Root rename is 400; a foreign view is 404 and unchanged.
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/g1/rename", `{"title":"Root"}`, aliceCookie, aliceCSRF)),
		http.StatusBadRequest)
	assertJSONError(t, serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vBob)+"/rename",
		`{"title":"Stolen"}`, aliceCookie, aliceCSRF)), http.StatusNotFound)

	// Bob can rename his own view.
	rec = serveHTTP(t, srv, shellGrainsPost(
		"/shell/api/views/"+string(vBob)+"/rename",
		`{"title":"Bob renamed"}`, bobCookie, bobCSRF))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	readTx, err := db.Begin()
	require.NoError(t, err)
	view, found, err := readTx.AccountKeyring("id_bob").View(vBob)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "Bob renamed", view.Title)
	require.NoError(t, readTx.Rollback())
}
