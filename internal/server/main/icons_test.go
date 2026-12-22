package servermain

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// iconTestManifest builds a manifest with the given version, title and appGrid
// SVG icon. An empty svg leaves the icon out.
func iconTestManifest(t *testing.T, version uint32, title, svg string) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	m, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	m.SetAppVersion(version)
	lt, err := m.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(title))
	if svg != "" {
		md, err := m.NewMetadata()
		require.NoError(t, err)
		icon, err := md.Icons().NewAppGrid()
		require.NoError(t, err)
		require.NoError(t, icon.SetSvg(svg))
	}
	return m
}

// addIconTestPackage inserts and readies a package. owner may be empty for a
// global package.
func addIconTestPackage(
	t *testing.T,
	tx database.Tx,
	pkgID, appID string,
	version uint32,
	owner types.AccountID,
	svg string,
) {
	t.Helper()
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       types.ID[database.Package](pkgID),
		AppID:    appID,
		Owner:    owner,
		Manifest: iconTestManifest(t, version, "Test App", svg),
	}))
	require.NoError(t, tx.ReadyPackage(types.ID[database.Package](pkgID)))
}

// iconRequest performs the icon request through the full router, with a user
// session cookie for cred. An empty credential sends no cookie.
func iconRequest(
	t *testing.T,
	srv *server,
	store session.Store,
	cred types.Credential,
	path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "http://example.com/app-icon/"+path, nil)
	req.Host = "example.com"
	if cred.Type != "" {
		req.AddCookie(addLiveSession(t, srv, store, cred))
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestAppIconServesManifestAsset(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>icon</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "app1/"+appinfo.IconAppGrid)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<svg>icon</svg>", rec.Body.String())
	assert.Equal(t, "image/svg+xml; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Equal(t, "public, max-age=86400", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	csp := rec.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "default-src 'none'", "an SVG icon must forbid script/fetch loads")
	assert.Contains(t, csp, "sandbox", "an SVG icon must be served in an opaque origin")
}

// iconTestPNGManifest builds a manifest with an appGrid PNG icon.
func iconTestPNGManifest(t *testing.T, version uint32, title string, pngData []byte) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	m, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	m.SetAppVersion(version)
	lt, err := m.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, lt.SetDefaultText(title))
	md, err := m.NewMetadata()
	require.NoError(t, err)
	icon, err := md.Icons().NewAppGrid()
	require.NoError(t, err)
	icon.SetPng()
	require.NoError(t, icon.Png().SetDpi1x(pngData))
	return m
}

// addIconTestPNGPackage inserts and readies a package with a PNG appGrid icon.
func addIconTestPNGPackage(
	t *testing.T,
	tx database.Tx,
	pkgID, appID string,
	version uint32,
	owner types.AccountID,
	pngData []byte,
) {
	t.Helper()
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       types.ID[database.Package](pkgID),
		AppID:    appID,
		Owner:    owner,
		Manifest: iconTestPNGManifest(t, version, "Test App", pngData),
	}))
	require.NoError(t, tx.ReadyPackage(types.ID[database.Package](pkgID)))
}

// TestAppIconPNGHasNoSVGCSP covers M13-03 R3: a PNG icon keeps its media type
// and does not get the SVG sandbox CSP.
func TestAppIconPNGHasNoSVGCSP(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	pngData := []byte("\x89PNG\r\n\x1a\nicon")
	addIconTestPNGPackage(t, tx, "pkg1", "app1", 1, "id_alice", pngData)
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "app1/"+appinfo.IconAppGrid)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, pngData, rec.Body.Bytes())
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.NotContains(t, rec.Header().Get("Content-Security-Policy"), "sandbox",
		"a PNG icon must not receive the SVG sandbox CSP")
}

func TestAppIconUsesNewestVersion(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>old</svg>")
	addIconTestPackage(t, tx, "pkg2", "app1", 2, "id_alice", "<svg>new</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "app1/"+appinfo.IconAppGrid)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<svg>new</svg>", rec.Body.String())
}

func TestAppIconLegacyPackageID(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	// No appId: the shell groups by package id and asks with that.
	addIconTestPackage(t, tx, "pkg-legacy", "", 1, "id_alice", "<svg>legacy</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "pkg-legacy/"+appinfo.IconAppGrid)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<svg>legacy</svg>", rec.Body.String())
}

func TestAppIconUnknownApp(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "nosuchapp/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestAppIconUnknownSize(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>icon</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "app1/bogus")
	assert.Equal(t, http.StatusNotFound, rec.Code,
		"the size is a fixed allowlist of icon contexts, not a path")
}

func TestAppIconRejectsTraversal(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>icon</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	for _, path := range []string{
		"..%2F..%2Fetc%2Fpasswd/" + appinfo.IconAppGrid,
		"%2e%2e%2f%2e%2e%2fetc%2fpasswd/" + appinfo.IconAppGrid,
	} {
		rec := iconRequest(t, srv, store, cred, path)
		// mux cleans the request path before routing, so an encoded
		// traversal is a redirect (or a 404 after the client follows
		// it), never the file. What matters is that it is not served.
		assert.NotEqual(t, http.StatusOK, rec.Code, "path %q", path)
		assert.NotContains(t, rec.Body.String(), "root:")
		assert.NotContains(t, rec.Header().Get("Location"), "..")
	}
}

func TestAppIconRequiresSession(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>icon</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, types.Credential{}, "app1/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusNotFound, rec.Code,
		"icons are per-user; an anonymous request must not leak one")
}

func TestAppIconPrivatePackageHidden(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	aliceCred := addTestCredential(t, tx, "id_alice")
	bobCred := addTestCredential(t, tx, "id_bob")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "<svg>alice</svg>")
	// A global package (no owner) is visible to everyone.
	addIconTestPackage(t, tx, "pkg-global", "app2", 1, "", "<svg>global</svg>")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, bobCred, "app1/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusNotFound, rec.Code,
		"another user's private package must not leak its icon")

	rec = iconRequest(t, srv, store, bobCred, "app2/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<svg>global</svg>", rec.Body.String())

	rec = iconRequest(t, srv, store, aliceCred, "app1/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "<svg>alice</svg>", rec.Body.String())
}

func TestAppIconNoIcon(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	addIconTestPackage(t, tx, "pkg1", "app1", 1, "id_alice", "")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := iconRequest(t, srv, store, cred, "app1/"+appinfo.IconAppGrid)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
