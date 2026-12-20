package servermain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spkcapnp "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

// shellTestSPKBytes builds a minimal signed .spk containing only a
// sandstorm-manifest with the given title and version. It returns the bytes
// and the base32 app id of the generated signing key.
func shellTestSPKBytes(t *testing.T, appTitle string, appVersion uint32) ([]byte, string) {
	t.Helper()
	key, err := spk.GenerateKey(nil)
	require.NoError(t, err)
	appID, err := key.AppID()
	require.NoError(t, err)

	_, mseg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spkcapnp.NewRootManifest(mseg)
	require.NoError(t, err)
	manifest.SetAppVersion(appVersion)
	manifest.SetMinApiVersion(0)
	manifest.SetMaxApiVersion(0)
	title, err := manifest.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, title.SetDefaultText(appTitle))
	actions, err := manifest.NewActions(1)
	require.NoError(t, err)
	noun, err := actions.At(0).NewNounPhrase()
	require.NoError(t, err)
	require.NoError(t, noun.SetDefaultText("Thing"))
	desc, err := actions.At(0).NewDescription()
	require.NoError(t, err)
	require.NoError(t, desc.SetDefaultText("A widget"))

	var manifestBuf bytes.Buffer
	require.NoError(t, capnp.NewEncoder(&manifestBuf).Encode(manifest.Segment().Message()))

	_, aseg := capnp.NewSingleSegmentMessage(nil)
	archive, err := spkcapnp.NewRootArchive(aseg)
	require.NoError(t, err)
	files, err := archive.NewFiles(1)
	require.NoError(t, err)
	file := files.At(0)
	require.NoError(t, file.SetName("sandstorm-manifest"))
	require.NoError(t, file.SetRegular(manifestBuf.Bytes()))

	var out bytes.Buffer
	require.NoError(t, spk.PackInto(&out, key, archive))
	return out.Bytes(), appID.String()
}

// shellAppsTestManifest is shellTestManifest plus an action description.
func shellAppsTestManifest(t *testing.T, appTitle, nounPhrase, description string) spkcapnp.Manifest {
	t.Helper()
	m := shellTestManifest(t, appTitle, nounPhrase)
	actions, err := m.Actions()
	require.NoError(t, err)
	desc, err := actions.At(0).NewDescription()
	require.NoError(t, err)
	require.NoError(t, desc.SetDefaultText(description))
	return m
}

// shellAppsGet builds a GET /shell/api/apps request.
func shellAppsGet(cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://example.com/shell/api/apps", nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

// shellAppsUpload builds a POST /shell/api/packages/install request with raw
// .spk bytes, optional query flags and the CSRF header.
func shellAppsUpload(
	path string,
	body []byte,
	cookie *http.Cookie,
	csrf string,
) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://example.com"+path, bytes.NewReader(body))
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	return req
}

// shellAppsPost builds a POST request for an apps/packages bridge endpoint.
func shellAppsPost(path string, cookie *http.Cookie, csrf string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://example.com"+path, nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	return req
}

// TestShellAppsList covers M12-07 R1/R3: the apps endpoint requires the user
// role, groups the caller's visible packages via appinfo.Group (own + global,
// not another user's private package), marks legacy rows without appId as
// unknown, keeps versions newest first, exposes warnings for an unreadable
// manifest and preserves sorted order.
func TestShellAppsList(t *testing.T) {
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_bob", types.RoleUser, "Bob", "bob")
	addNamedAccount(t, db, "id_visitor", types.RoleVisitor, "Visitor", "visitor")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg_private_v1", "app_private", 1, "id_alice",
		shellTestManifest(t, "Old Name", "Old thing"))
	addShellPackage(t, tx, "pkg_private_v2", "app_private", 2, "id_alice",
		shellAppsTestManifest(t, "Alice App", "Thing", "A widget"))
	addShellPackage(t, tx, "pkg_global", "app_global", 4, "",
		shellTestManifest(t, "Global App", "Gadget"))
	addShellPackage(t, tx, "pkg_legacy", "", 1, "",
		shellTestManifest(t, "Legacy App", "Item"))
	addShellPackage(t, tx, "pkg_bob", "app_bob", 1, "id_bob",
		shellTestManifest(t, "Bob App", "Doohickey"))
	// A row whose stored manifest is an invalid capnp struct produces a group
	// warning instead of breaking the whole list.
	require.NoError(t, tx.AddPackage(database.Package{
		ID:    types.ID[database.Package]("pkg_corrupt"),
		Owner: "",
	}))
	require.NoError(t, tx.ReadyPackage(types.ID[database.Package]("pkg_corrupt")))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := addLiveSession(t, srv, store, devCred("alice"))

	rec := serveHTTP(t, srv, shellAppsGet(cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	var body shellAppsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())

	require.Len(t, body.Apps, 3)
	assert.Equal(t, []string{"Alice App", "Global App", ""},
		[]string{body.Apps[0].Title, body.Apps[1].Title, body.Apps[2].Title},
		"apps sort by title with unknown apps last")

	aliceApp := body.Apps[0]
	assert.Equal(t, "app_private", aliceApp.Key)
	assert.False(t, aliceApp.Unknown)
	require.Len(t, aliceApp.Packages, 2)
	assert.Equal(t, "pkg_private_v2", aliceApp.Packages[0].ID)
	assert.Equal(t, uint32(2), aliceApp.Packages[0].Version)
	assert.Equal(t, "pkg_private_v1", aliceApp.Packages[1].ID)
	assert.Equal(t, uint32(1), aliceApp.Packages[1].Version)
	require.Len(t, aliceApp.Actions, 1)
	assert.Equal(t, 0, aliceApp.Actions[0].Index)
	assert.Equal(t, "Thing", aliceApp.Actions[0].NounPhrase)
	assert.Equal(t, "A widget", aliceApp.Actions[0].Description)

	globalApp := body.Apps[1]
	assert.Equal(t, "app_global", globalApp.Key)
	assert.Equal(t, uint32(4), globalApp.Packages[0].Version)

	legacyApp := body.Apps[2]
	assert.True(t, legacyApp.Unknown)
	assert.Equal(t, "pkg_legacy", legacyApp.Key)
	assert.Equal(t, "", legacyApp.Title)

	for _, app := range body.Apps {
		assert.NotEqual(t, "app_bob", app.Key, "another user's private package must not appear")
	}
	require.Len(t, body.Warnings, 1)
	assert.Contains(t, body.Warnings[0], "pkg_corrupt")

	// A visitor may not list apps.
	visitorCookie := addLiveSession(t, srv, store, devCred("visitor"))
	assertJSONError(t, serveHTTP(t, srv, shellAppsGet(visitorCookie)), http.StatusForbidden)
}

// TestShellInstallPackageUpload covers M12-07 R1/R3: an uploaded .spk streams
// through the shared install pipeline, returns the package summary with the
// manifest version, enforces the admin role for global installs, reports
// duplicate installs as unchanged unless forced, and rejects an invalid
// upload with 400 without leaving a row or exposing a temp path.
func TestShellInstallPackageUpload(t *testing.T) {
	overrideDataDirs(t)
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_admin", types.RoleAdmin, "Admin", "admin")

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, devCred("alice"))
	aliceCSRF := csrfFor(t, srv, aliceCookie)

	spkBytes, wantAppID := shellTestSPKBytes(t, "Upload App", 3)
	sum := sha256.Sum256(spkBytes)
	wantPkgID := hex.EncodeToString(sum[:16])

	// A non-admin global install is refused before unpacking.
	rec := serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install?global=true", spkBytes, aliceCookie, aliceCSRF,
	))
	assertJSONError(t, rec, http.StatusForbidden)
	assertNoPackageRows(t, db, "global refusal must not install anything")

	// A normal private upload installs the row and files.
	rec = serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install", spkBytes, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellInstallPackageResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, wantPkgID, resp.PackageID)
	assert.Equal(t, wantAppID, resp.AppID)
	assert.Equal(t, uint32(3), resp.AppVersion)
	assert.False(t, resp.Unchanged)

	tx, err := db.Begin()
	require.NoError(t, err)
	pkg, ready, err := tx.PackageByID(types.ID[database.Package](wantPkgID))
	require.NoError(t, err)
	assert.True(t, ready, "the installed package must be ready")
	assert.Equal(t, types.AccountID("id_alice"), pkg.Owner)
	assert.Equal(t, wantAppID, pkg.AppID)
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(filepath.Join(packagesDir, wantPkgID, "sandstorm-manifest"))
	assert.NoError(t, err, "the package directory must be moved into place")

	// Re-uploading the same package reports unchanged; force reinstalls.
	rec = serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install", spkBytes, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	resp = shellInstallPackageResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, wantPkgID, resp.PackageID)
	assert.True(t, resp.Unchanged)

	rec = serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install?force=true", spkBytes, aliceCookie, aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	resp = shellInstallPackageResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Unchanged)

	// An admin may install globally; use a second package for a distinct row.
	adminCookie := addLiveSession(t, srv, store, devCred("admin"))
	adminCSRF := csrfFor(t, srv, adminCookie)
	globalBytes, globalAppID := shellTestSPKBytes(t, "Everyone App", 1)
	globalSum := sha256.Sum256(globalBytes)
	globalPkgID := hex.EncodeToString(globalSum[:16])
	rec = serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install?global=true", globalBytes, adminCookie, adminCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	resp = shellInstallPackageResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, globalPkgID, resp.PackageID)
	assert.Equal(t, globalAppID, resp.AppID)
	assert.Equal(t, uint32(1), resp.AppVersion)

	tx, err = db.Begin()
	require.NoError(t, err)
	globalPkg, ready, err := tx.PackageByID(types.ID[database.Package](globalPkgID))
	require.NoError(t, err)
	assert.True(t, ready)
	assert.Equal(t, types.AccountID(""), globalPkg.Owner, "a global install has no owner")
	require.NoError(t, tx.Rollback())

	// An invalid upload is 400 with a safe message and leaves no row.
	var before int
	tx, err = db.Begin()
	require.NoError(t, err)
	pkgs, err := tx.CredentialPackages(devCred("alice"))
	require.NoError(t, err)
	before = len(pkgs)
	require.NoError(t, tx.Rollback())

	rec = serveHTTP(t, srv, shellAppsUpload(
		"/shell/api/packages/install", []byte("this is not an spk"), aliceCookie, aliceCSRF,
	))
	assertJSONError(t, rec, http.StatusBadRequest)
	assert.Contains(t, rec.Body.String(), errInvalidPackage.Error())
	assert.NotContains(t, rec.Body.String(), tempDir,
		"the error must not expose an unpack temp path")

	tx, err = db.Begin()
	require.NoError(t, err)
	pkgs, err = tx.CredentialPackages(devCred("alice"))
	require.NoError(t, err)
	assert.Len(t, pkgs, before, "an invalid upload must not create a row")
	require.NoError(t, tx.Rollback())
}

// assertNoPackageRows fails when any package row exists.
func assertNoPackageRows(t *testing.T, db database.DB, msg string) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	pkgs, err := tx.AccountPackages("id_alice")
	require.NoError(t, err)
	assert.Empty(t, pkgs, msg)
}

// TestShellUninstallPackage covers M12-07 R1/R3: a private package uninstalls
// and removes its directory; a package with grains answers 200 ok=false with
// the grain-count reason; a global package is refused for a non-admin and
// removed by an admin; a visitor is refused with ok=false.
func TestShellUninstallPackage(t *testing.T) {
	overrideDataDirs(t)
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	addNamedAccount(t, db, "id_admin", types.RoleAdmin, "Admin", "admin")
	addNamedAccount(t, db, "id_visitor", types.RoleVisitor, "Visitor", "visitor")

	tx, err := db.Begin()
	require.NoError(t, err)
	addShellPackage(t, tx, "pkg_private", "app_private", 1, "id_alice",
		shellTestManifest(t, "Private App", "Thing"))
	addShellPackage(t, tx, "pkg_global", "app_global", 1, "",
		shellTestManifest(t, "Global App", "Gadget"))
	addShellPackage(t, tx, "pkg_used", "app_used", 1, "id_alice",
		shellTestManifest(t, "Used App", "Item"))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain_one", PkgID: "pkg_used", OwnerID: "id_alice", Title: "One",
	}))
	require.NoError(t, tx.Commit())

	for _, id := range []string{"pkg_private", "pkg_global", "pkg_used"} {
		dir := filepath.Join(packagesDir, id)
		require.NoError(t, os.MkdirAll(dir, 0700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "marker"), []byte("x"), 0600))
	}

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, devCred("alice"))
	aliceCSRF := csrfFor(t, srv, aliceCookie)
	adminCookie := addLiveSession(t, srv, store, devCred("admin"))
	adminCSRF := csrfFor(t, srv, adminCookie)
	visitorCookie := addLiveSession(t, srv, store, devCred("visitor"))
	visitorCSRF := csrfFor(t, srv, visitorCookie)

	postUninstall := func(cookie *http.Cookie, csrf, pkgID string) *httptest.ResponseRecorder {
		t.Helper()
		return serveHTTP(t, srv, shellAppsPost(
			"/shell/api/packages/"+pkgID+"/uninstall", cookie, csrf,
		))
	}
	decodeUninstall := func(rec *httptest.ResponseRecorder) shellUninstallPackageResponse {
		t.Helper()
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var resp shellUninstallPackageResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp
	}

	// Visitor: refused inline, nothing removed.
	resp := decodeUninstall(postUninstall(visitorCookie, visitorCSRF, "pkg_private"))
	assert.False(t, resp.Ok)
	assert.Contains(t, resp.Reason, ErrInsufficientRole.Error())
	_, err = os.Stat(filepath.Join(packagesDir, "pkg_private"))
	assert.NoError(t, err)

	// Package with grains: refused inline with the grain count, row and dir kept.
	resp = decodeUninstall(postUninstall(aliceCookie, aliceCSRF, "pkg_used"))
	assert.False(t, resp.Ok)
	assert.Contains(t, resp.Reason, "1 grain(s) still use this app")
	tx, err = db.Begin()
	require.NoError(t, err)
	_, _, err = tx.PackageByID(types.ID[database.Package]("pkg_used"))
	assert.NoError(t, err, "a refused uninstall must leave the row")
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(filepath.Join(packagesDir, "pkg_used"))
	assert.NoError(t, err)

	// Global package: refused for a non-admin.
	resp = decodeUninstall(postUninstall(aliceCookie, aliceCSRF, "pkg_global"))
	assert.False(t, resp.Ok)
	assert.Contains(t, resp.Reason, "only an admin")

	// Unknown package: refused inline.
	resp = decodeUninstall(postUninstall(aliceCookie, aliceCSRF, "pkg_missing"))
	assert.False(t, resp.Ok)
	assert.NotEmpty(t, resp.Reason)

	// Private package: succeeds, row and directory are removed.
	resp = decodeUninstall(postUninstall(aliceCookie, aliceCSRF, "pkg_private"))
	assert.True(t, resp.Ok)
	assert.Empty(t, resp.Reason)
	tx, err = db.Begin()
	require.NoError(t, err)
	_, _, err = tx.PackageByID(types.ID[database.Package]("pkg_private"))
	assert.Error(t, err, "the package row must be gone")
	require.NoError(t, tx.Rollback())
	_, err = os.Stat(filepath.Join(packagesDir, "pkg_private"))
	assert.True(t, os.IsNotExist(err), "the package directory must be removed")

	// Admin may remove a global package.
	resp = decodeUninstall(postUninstall(adminCookie, adminCSRF, "pkg_global"))
	assert.True(t, resp.Ok)
	assert.Empty(t, resp.Reason)
	_, err = os.Stat(filepath.Join(packagesDir, "pkg_global"))
	assert.True(t, os.IsNotExist(err))
}
