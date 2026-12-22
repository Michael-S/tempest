package servermain

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"

	spkpkg "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/update"
)

// signedAppIndexEntryWithMeta builds a signed index with one app and the
// optional M11-02b metadata fields (packageId, appVersion) when supplied.
func signedAppIndexEntryWithMeta(
	t *testing.T,
	priv ed25519.PrivateKey,
	appID, iconURL, packageURL, version, packageID string,
	appVersion *uint32,
) []byte {
	t.Helper()
	entry := map[string]any{
		"appId":       appID,
		"name":        "App One",
		"tagline":     "A tagline",
		"description": "A longer description",
		"categories":  []string{"Tools"},
		"version":     version,
		"packageUrl":  packageURL,
		"iconUrl":     iconURL,
	}
	if packageID != "" {
		entry["packageId"] = packageID
	}
	if appVersion != nil {
		entry["appVersion"] = *appVersion
	}
	canonical, err := json.Marshal(map[string]any{"apps": []map[string]any{entry}})
	require.NoError(t, err)
	sig := update.SignManifest(priv, canonical)
	out := make([]byte, 0, len(canonical)+len(sig)*2+32)
	out = append(out, canonical[:len(canonical)-1]...)
	out = append(out, `,"signature":"`...)
	out = append(out, base64.StdEncoding.EncodeToString(sig)...)
	out = append(out, '"', '}')
	return out
}

// installURLTransportFunc adapts a function to http.RoundTripper and counts
// calls, so tests can assert the pre-download guard skipped the package fetch.
type countingInstallTransport struct {
	next  http.RoundTripper
	count atomic.Int64
}

func (c *countingInstallTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.count.Add(1)
	if c.next == nil {
		return nil, errors.New("unexpected package fetch")
	}
	return c.next.RoundTrip(req)
}

// signedAppIndexEntry builds a signed index with one app. appID, version,
// packageURL and iconURL are all fields of the signed document.
func signedAppIndexEntry(t *testing.T, priv ed25519.PrivateKey, appID, iconURL, packageURL, version string) []byte {
	t.Helper()
	return signedAppIndexEntryWithMeta(t, priv, appID, iconURL, packageURL, version, "", nil)
}

// signedAppIndex builds a signed index with one app (app1) whose iconUrl is
// iconURL.
func signedAppIndex(t *testing.T, priv ed25519.PrivateKey, iconURL string) []byte {
	t.Helper()
	return signedAppIndexEntry(t, priv, "app1", iconURL, "https://example.test/app1.spk", "1.0.0")
}

func TestIndexKeyChangeAudited(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	setSetting(t, db, "APP_INDEX_PUBLIC_KEY", "old-public-key")

	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/settings",
		url.Values{"APP_INDEX_PUBLIC_KEY": {"new-public-key"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	rows := auditRows(t, db)
	require.Len(t, rows, 2, "setting.update plus the index.key row")
	assert.Equal(t, auditActionIndexKey, rows[0].Action)
	assert.Equal(t, "APP_INDEX_PUBLIC_KEY", rows[0].Target)
	assert.Contains(t, rows[0].Detail, "old="+market.KeyFingerprint("old-public-key"))
	assert.Contains(t, rows[0].Detail, "new="+market.KeyFingerprint("new-public-key"))
	assert.NotContains(t, rows[0].Detail, "new-public-key",
		"the audit row records fingerprints, not the key value")
	assert.Equal(t, auditActionSetting, rows[1].Action)

	// A public key is displayed normally on the admin page, not as <set>.
	rec = withCookie(t, srv, "GET", "/admin/settings", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "new-public-key")
	assert.NotContains(t, rec.Body.String(), "&lt;set&gt;")
}

func TestAppIndexRoutesRequireSession(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	for _, tc := range []struct{ method, path string }{
		{"GET", "/account/apps/index"},
		{"POST", "/account/apps/index/refresh"},
		{"POST", "/account/apps/install-url"},
		{"GET", "/account/apps/index/icon/app1"},
	} {
		rec := serveHTTP(t, srv, httptest.NewRequest(tc.method, tc.path, nil))
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s", tc.method, tc.path)
	}
}

func TestAppIndexHandlerServesNormalisedListAndIcon(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })

	icon := []byte("\x89PNG\r\n\x1a\nproxied")
	iconSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(icon)
	}))
	t.Cleanup(iconSrv.Close)

	pub, priv, err := update.GenerateKey()
	require.NoError(t, err)
	indexBody := signedAppIndex(t, priv, iconSrv.URL+"/icon.png")
	indexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(indexBody)
	}))
	t.Cleanup(indexSrv.Close)

	t.Setenv("APP_INDEX_URL", indexSrv.URL+"/index.json")
	t.Setenv("APP_INDEX_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("OFFLINE_MODE", "")

	db := openTestDB(t)
	// A global package for app1 at version 7, visible to the logged-in user.
	tx, err := db.Begin()
	require.NoError(t, err)
	manifest := testManifest(t, 0)
	manifest.SetAppVersion(7)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg_app1",
		AppID:       "app1",
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_app1"))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	cookie, _ := loginDev(t, srv, "alice", "")

	rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got appIndexResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), "body: %s", rec.Body.String())
	require.Len(t, got.Apps, 1)
	entry := got.Apps[0]
	assert.Equal(t, "app1", entry.AppID)
	assert.Equal(t, "App One", entry.Name)
	assert.Equal(t, "1.0.0", entry.LatestVersion)
	assert.Equal(t, "7", entry.InstalledVersion,
		"the caller's installed package version must be filled in")
	assert.Equal(t, "/account/apps/index/icon/app1", entry.IconURL,
		"the browser gets a local proxy URL, never the index host")

	rec = withCookie(t, srv, "GET", entry.IconURL, cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.True(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "image/png"))
	assert.Equal(t, icon, rec.Body.Bytes())
}

// useTestTLSInstallTransport makes install-by-URL trust the httptest TLS
// certificate, and restores the production transport afterwards.
func useTestTLSInstallTransport(t *testing.T, ts *httptest.Server) {
	t.Helper()
	old := installURLTransport
	installURLTransport = ts.Client().Transport
	t.Cleanup(func() { installURLTransport = old })
}

// marketUser creates a user-role account and returns its login cookie.
func marketUser(t *testing.T, db database.DB, srv *server, name string) *http.Cookie {
	t.Helper()
	addTestAccountWithRole(t, db, types.AccountID("id_"+name), types.RoleUser, devCred(name))
	cookie, _ := loginDev(t, srv, name, "")
	return cookie
}

// jsonPostRequest builds a root-host JSON POST, optionally with a session.
func jsonPostRequest(t *testing.T, path string, body any, cookie *http.Cookie) *http.Request {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "http://example.com"+path, bytes.NewReader(raw))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func marketPackages(t *testing.T, db database.DB) []database.PackageWithUsage {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	pkgs, err := tx.AllPackages()
	require.NoError(t, err)
	return pkgs
}

// tamperedSPKWithValidSignatureMessage returns a package whose signature
// message is intact but whose archive bytes were changed: xz still decodes,
// so the failure can only come from spk.Unpack's archive-hash/signature check.
func tamperedSPKWithValidSignatureMessage(t *testing.T, spkPath string) []byte {
	t.Helper()
	raw, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	require.Greater(t, len(raw), len(spkpkg.MagicNumber))
	require.Equal(t, spkpkg.MagicNumber, raw[:len(spkpkg.MagicNumber)])

	xr, err := xz.NewReader(bytes.NewReader(raw[len(spkpkg.MagicNumber):]))
	require.NoError(t, err)
	dec := capnp.NewDecoder(xr)
	sigMsg, err := dec.Decode()
	require.NoError(t, err)
	archMsg, err := dec.Decode()
	require.NoError(t, err)
	seg, err := archMsg.Segment(0)
	require.NoError(t, err)
	data := seg.Data()
	require.NotEmpty(t, data)
	data[len(data)/2] ^= 0xff

	var out bytes.Buffer
	_, err = out.Write(spkpkg.MagicNumber)
	require.NoError(t, err)
	zw, err := xz.NewWriter(&out)
	require.NoError(t, err)
	enc := capnp.NewEncoder(zw)
	require.NoError(t, enc.Encode(sigMsg))
	require.NoError(t, enc.Encode(archMsg))
	require.NoError(t, zw.Close())
	return out.Bytes()
}

// TestInstallByURLVerifiesPackageSignature covers R1's installer reuse: a
// valid signed .spk installs privately for the caller, and a package whose
// archive no longer matches its signature is rejected by spk.Unpack without
// adding a row.
func TestInstallByURLVerifiesPackageSignature(t *testing.T) {
	spkPath := testAppSPK(t)
	overrideDataDirs(t)
	t.Setenv("OFFLINE_MODE", "")
	spkBytes, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	tampered := tamperedSPKWithValidSignatureMessage(t, spkPath)

	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad.spk" {
			_, _ = w.Write(tampered)
			return
		}
		_, _ = w.Write(spkBytes)
	}))
	t.Cleanup(pkgSrv.Close)
	useTestTLSInstallTransport(t, pkgSrv)

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgSrv.URL + "/app.spk"}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.PackageID)
	require.NotEmpty(t, resp.AppID)
	assert.False(t, resp.Global)

	pkgs := marketPackages(t, db)
	require.Len(t, pkgs, 1)
	assert.Equal(t, types.AccountID("id_alice"), pkgs[0].Owner,
		"a non-global URL install belongs to the caller")
	assert.Equal(t, resp.PackageID, string(pkgs[0].ID))

	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgSrv.URL + "/bad.spk"}, cookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "package verification failed")
	assert.Len(t, marketPackages(t, db), 1,
		"a package that fails verification must not be added")
}

func TestInstallByURLRejectsHTTP(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "http://example.test/app.spk"}, cookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "must use https")
}

func TestInstallByURLNoCredentials(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "https://user:secret@example.test/app.spk"}, cookie)) //nolint:gosec // deliberately tests that credentials in a URL are rejected
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "must not contain credentials")
}

func TestInstallByURLSizeLimit(t *testing.T) {
	oldMax := installURLMaxSize
	installURLMaxSize = 64
	t.Cleanup(func() { installURLMaxSize = oldMax })
	t.Setenv("OFFLINE_MODE", "")

	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 128))
	}))
	t.Cleanup(pkgSrv.Close)
	useTestTLSInstallTransport(t, pkgSrv)

	overrideDataDirs(t)
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgSrv.URL + "/big.spk"}, cookie))
	assert.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "too large")
	assert.Empty(t, marketPackages(t, db))
}

func TestInstallByURLRedirectLimit(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "")
	redirects := map[string]string{
		"/r0": "/r1", "/r1": "/r2", "/r2": "/r3", "/r3": "/r4",
		"/a0": "/a1", "/a1": "/a2", "/a2": "/a3",
	}
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next, ok := redirects[r.URL.Path]; ok {
			http.Redirect(w, r, next, http.StatusFound)
			return
		}
		if r.URL.Path == "/a3" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("body that should not be reached"))
	}))
	t.Cleanup(pkgSrv.Close)
	useTestTLSInstallTransport(t, pkgSrv)

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	// Four redirects exceed the limit.
	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgSrv.URL + "/r0"}, cookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "too many redirects")

	// Three redirects are followed, so the upstream 404 (not the redirect
	// policy) is the failure.
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgSrv.URL + "/a0"}, cookie))
	assert.Equal(t, http.StatusBadGateway, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "404")
	assert.NotContains(t, rec.Body.String(), "redirects")
}

// TestInstallByURLRoleChecks covers R1/R3's role rules without any network:
// visitors cannot install at all, and only admins may pass global=true.
func TestInstallByURLRoleChecks(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "")
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	visitorCookie, _ := loginDev(t, srv, "visitor", "")
	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "https://example.test/app.spk"}, visitorCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	userCookie := marketUser(t, db, srv, "alice")
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "https://example.test/app.spk", Global: true}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "admin role")

	rec = serveHTTP(t, srv, formRequest(t, "/admin/apps/install-url",
		url.Values{"url": {"https://example.test/app.spk"}}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code,
		"a non-admin must not reach the admin install form")
}

// TestMarketMarksInstalledVersion covers R2/R4 after an install: the listing
// reports the caller's installed package version for the matching appId.
func TestMarketMarksInstalledVersion(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	overrideDataDirs(t)

	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	cred := devCred("alice")
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	us := testUserSession(srv, store, cred)
	pkgID := installTestApp(t, us, testAppSPK(t))

	tx, err := db.Begin()
	require.NoError(t, err)
	pkg, _, err := tx.PackageByID(types.ID[database.Package](pkgID))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.NotEmpty(t, pkg.AppID)

	pub, priv, err := update.GenerateKey()
	require.NoError(t, err)
	body := signedAppIndexEntry(t, priv, pkg.AppID, "https://example.test/icon.png",
		"https://example.test/app.spk", "2.0.0")
	indexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(indexSrv.Close)
	t.Setenv("APP_INDEX_URL", indexSrv.URL+"/index.json")
	t.Setenv("APP_INDEX_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))

	cookie, _ := loginDev(t, srv, "alice", "")
	rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got appIndexResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Apps, 1)
	assert.Equal(t, pkg.AppID, got.Apps[0].AppID)
	assert.Equal(t, "2.0.0", got.Apps[0].LatestVersion)
	assert.Equal(t, strconv.FormatUint(uint64(pkg.AppVersion), 10),
		got.Apps[0].InstalledVersion)
	assert.Equal(t, "/account/apps/index/icon/"+pkg.AppID, got.Apps[0].IconURL)
	assert.False(t, got.Apps[0].UpToDate,
		"a signed index without packageId/appVersion metadata cannot mark an entry up to date")
	assert.Empty(t, got.Apps[0].PackageID)
	assert.Nil(t, got.Apps[0].LatestAppVersion)
}

// TestMarketRefreshKeepsCacheOnFailure covers R5: a failed manual refresh
// returns an error, and GET /account/apps/index keeps serving the cached list.
func TestMarketRefreshKeepsCacheOnFailure(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")

	pub, priv, err := update.GenerateKey()
	require.NoError(t, err)
	body := signedAppIndex(t, priv, "https://example.test/icon.png")
	var fail atomic.Bool
	indexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(indexSrv.Close)
	t.Setenv("APP_INDEX_URL", indexSrv.URL+"/index.json")
	t.Setenv("APP_INDEX_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got appIndexResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Apps, 1)
	assert.Equal(t, "app1", got.Apps[0].AppID)

	fail.Store(true)
	rec = withCookie(t, srv, "POST", "/account/apps/index/refresh", cookie)
	assert.Equal(t, http.StatusBadGateway, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "error")

	rec = withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	got = appIndexResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Len(t, got.Apps, 1, "the cached list must survive a failed refresh")
	assert.Equal(t, "app1", got.Apps[0].AppID)
}

// TestOfflineModeHidesInstallByURL covers R6: both install-by-URL routes refuse
// in OFFLINE_MODE, the admin page omits the URL form, and GetSessions reports
// offlineMode so the shell hides its URL-install controls.
func TestOfflineModeHidesInstallByURL(t *testing.T) {
	t.Setenv("OFFLINE_MODE", "true")
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	adminCookie := adminClient(t, srv, "root")
	userCookie := marketUser(t, db, srv, "alice")

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "https://example.test/app.spk"}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "offline")

	rec = withCookie(t, srv, "GET", "/admin/apps", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "/admin/apps/install-url",
		"the admin page must hide the URL-install form offline")
	assert.Contains(t, rec.Body.String(), "Offline mode is enabled")

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/apps/install-url",
		url.Values{"url": {"https://example.test/app.spk"}}, adminCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	assert.True(t, getSessionValidity(t, srv, store, devCred("root")).Offline,
		"GetSessions must tell the shell offline mode is on")
}

// TestAdminInstallByURLForm covers the server-rendered admin route: it installs
// globally, redirects back to /admin/apps and writes an app.install audit row.
func TestAdminInstallByURLForm(t *testing.T) {
	spkPath := testAppSPK(t)
	overrideDataDirs(t)
	t.Setenv("OFFLINE_MODE", "")
	spkBytes, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(spkBytes)
	}))
	t.Cleanup(pkgSrv.Close)
	useTestTLSInstallTransport(t, pkgSrv)

	db, srv, adminCookie := newAdminServer(t)
	rec := serveHTTP(t, srv, adminForm(t, srv, "/admin/apps/install-url",
		url.Values{"url": {pkgSrv.URL + "/app.spk"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	pkgs := marketPackages(t, db)
	require.Len(t, pkgs, 1)
	assert.Equal(t, types.AccountID(""), pkgs[0].Owner,
		"the admin route always installs globally")

	rows := auditRows(t, db)
	require.NotEmpty(t, rows)
	assert.Equal(t, auditActionAppInstall, rows[0].Action)
	assert.Equal(t, string(pkgs[0].ID), rows[0].Target)
	assert.Contains(t, rows[0].Detail, "source=url")
}

// TestAppIndexSandstormMarketListing covers M11-01: with APP_INDEX_FORMAT
// set to sandstorm-market, GET /account/apps/index normalizes a legacy
// Sandstorm App Market document, derives package and icon URLs from the index
// origin, and still fills the caller's installedVersion.
func TestAppIndexSandstormMarketListing(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })

	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")

	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            "app1",
			"name":             "App One",
			"version":          "13.59~2026-12-15",
			"packageId":        "pkg1",
			"imageId":          "img1.svg",
			"shortDescription": "A short tagline",
			"categories":       []string{"Productivity", "Office"},
			"versionNumber":    1359,
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(indexDir, market.IndexFileName), body, 0600))

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	manifest := testManifest(t, 0)
	manifest.SetAppVersion(7)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg_app1",
		AppID:       "app1",
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_app1"))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	cookie, _ := loginDev(t, srv, "alice", "")

	rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got appIndexResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), "body: %s", rec.Body.String())
	require.Len(t, got.Apps, 1)
	entry := got.Apps[0]
	assert.Equal(t, "app1", entry.AppID)
	assert.Equal(t, "App One", entry.Name)
	assert.Equal(t, "A short tagline", entry.Tagline)
	assert.Equal(t, "", entry.Description)
	assert.Equal(t, "13.59~2026-12-15", entry.LatestVersion)
	assert.Equal(t, "7", entry.InstalledVersion)
	assert.Equal(t, []string{"Productivity", "Office"}, entry.Categories)
	assert.Equal(t, "https://market.example.test/packages/pkg1", entry.PackageURL)
	assert.Equal(t, "/account/apps/index/icon/app1", entry.IconURL)
	assert.Equal(t, "pkg1", entry.PackageID)
	require.NotNil(t, entry.LatestAppVersion)
	assert.Equal(t, uint32(1359), *entry.LatestAppVersion)
	assert.False(t, entry.UpToDate,
		"installed version 7 is older than the index's versionNumber 1359")
}

// TestAppIndexMatchesReplacementAppID covers the app-ID replacement table in
// the Market listing: the index advertises an app under its original ID while
// the installed package was signed with the replacement key, so the listing
// must still report the installed version and Up to date.
func TestAppIndexMatchesReplacementAppID(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })

	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")

	const (
		originalAppID    = "nfqhx83vvzm80edpgkpax8mhqp176qj2vwg67rgq5e3kjc5r4cyh"
		replacementAppID = "a3w50h1435gsxczugm16q0amwkqm9f4crykzea53sv61pt7phk8h"
	)
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            originalAppID,
			"name":             "diagrams.net",
			"version":          "20.5.2",
			"packageId":        "pkg_drawio",
			"imageId":          "img1.svg",
			"shortDescription": "Web Diagramming",
			"categories":       []string{"Office"},
			"versionNumber":    6,
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(indexDir, market.IndexFileName), body, 0600))

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	manifest := testManifest(t, 0)
	manifest.SetAppVersion(6)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg_drawio",
		AppID:       replacementAppID,
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_drawio"))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	cookie, _ := loginDev(t, srv, "alice", "")

	rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got appIndexResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), "body: %s", rec.Body.String())
	require.Len(t, got.Apps, 1)
	entry := got.Apps[0]
	assert.Equal(t, originalAppID, entry.AppID)
	assert.Equal(t, "6", entry.InstalledVersion,
		"installed package signed with the replacement app ID must count for the original ID")
	assert.True(t, entry.UpToDate)
}

// TestInstallByURLSkipsUpToDateReplacementApp covers the same alias rule in
// the pre-download duplicate guard: an up-to-date package stored under the
// replacement app ID must satisfy an install for the original index ID.
func TestInstallByURLSkipsUpToDateReplacementApp(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })
	mirror := t.TempDir()

	const (
		originalAppID    = "nfqhx83vvzm80edpgkpax8mhqp176qj2vwg67rgq5e3kjc5r4cyh"
		replacementAppID = "a3w50h1435gsxczugm16q0amwkqm9f4crykzea53sv61pt7phk8h"
	)
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            originalAppID,
			"name":             "diagrams.net",
			"version":          "20.5.2",
			"packageId":        "pkg_drawio",
			"imageId":          "img1.svg",
			"shortDescription": "Web Diagramming",
			"categories":       []string{"Office"},
			"versionNumber":    6,
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))

	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	manifest := testManifest(t, 0)
	manifest.SetAppVersion(6)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg_drawio",
		AppID:       replacementAppID,
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_drawio"))
	require.NoError(t, tx.Commit())

	transport := &countingInstallTransport{}
	oldTransport := installURLTransport
	installURLTransport = transport
	t.Cleanup(func() { installURLTransport = oldTransport })

	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rawURL := "https://market.example.test/packages/pkg_drawio"
	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: rawURL, AppID: originalAppID}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Unchanged)
	assert.Equal(t, "pkg_drawio", resp.PackageID)
	assert.Equal(t, originalAppID, resp.AppID)
	assert.Equal(t, int64(0), transport.count.Load(),
		"the pre-download guard must match replacement app IDs without fetching")
}

// TestAppIndexMarksUpToDateEntry covers M11-02a R3: UpToDate is true when
// the index names a visible installed package ID, or when its numeric
// version is not newer than the highest visible installed appVersion.
func TestAppIndexMarksUpToDateEntry(t *testing.T) {
	oldIndexDir := indexDir
	t.Cleanup(func() { indexDir = oldIndexDir })
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")

	type seed struct {
		id      string
		appID   string
		owner   string
		version uint32
	}
	cases := []struct {
		name          string
		packageID     string
		versionNumber uint32
		installs      []seed
		wantUpToDate  bool
		wantInstalled string
	}{
		{
			name:          "same package ID even with newer index version",
			packageID:     "pkg_same",
			versionNumber: 2000,
			installs:      []seed{{"pkg_same", "app1", "", 7}},
			wantUpToDate:  true,
			wantInstalled: "7",
		},
		{
			name:          "equal numeric version with different package ID",
			packageID:     "otherpkg",
			versionNumber: 7,
			installs:      []seed{{"pkg_other", "app1", "", 7}},
			wantUpToDate:  true,
			wantInstalled: "7",
		},
		{
			name:          "older index version than installed",
			packageID:     "otherpkg",
			versionNumber: 5,
			installs:      []seed{{"pkg_other", "app1", "", 7}},
			wantUpToDate:  true,
			wantInstalled: "7",
		},
		{
			name:          "zero version matches zero",
			packageID:     "otherpkg",
			versionNumber: 0,
			installs:      []seed{{"pkg_other", "app1", "", 0}},
			wantUpToDate:  true,
			wantInstalled: "0",
		},
		{
			name:          "installed older than index",
			packageID:     "otherpkg",
			versionNumber: 1359,
			installs:      []seed{{"pkg_other", "app1", "", 7}},
			wantUpToDate:  false,
			wantInstalled: "7",
		},
		{
			name:          "not installed",
			packageID:     "pkg_same",
			versionNumber: 1359,
			wantUpToDate:  false,
			wantInstalled: "",
		},
		{
			name:          "private package visible to its owner",
			packageID:     "pkg_private",
			versionNumber: 2000,
			installs:      []seed{{"pkg_private", "app1", "id_alice", 7}},
			wantUpToDate:  true,
			wantInstalled: "7",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			indexDir = t.TempDir()
			entry := map[string]any{
				"appId":            "app1",
				"name":             "App One",
				"version":          "13.59~2026-12-15",
				"packageId":        tc.packageID,
				"imageId":          "img1.svg",
				"shortDescription": "A short tagline",
				"categories":       []string{"Tools"},
				"versionNumber":    tc.versionNumber,
			}
			body, err := json.Marshal(map[string]any{"apps": []map[string]any{entry}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(indexDir, market.IndexFileName), body, 0600))

			db := openTestDB(t)
			tx, err := db.Begin()
			require.NoError(t, err)
			for _, pkg := range tc.installs {
				manifest := testManifest(t, 0)
				manifest.SetAppVersion(pkg.version)
				require.NoError(t, tx.AddPackage(database.Package{
					ID:          types.ID[database.Package](pkg.id),
					AppID:       pkg.appID,
					Owner:       types.AccountID(pkg.owner),
					InstallTime: time.Now(),
					Manifest:    manifest,
				}))
				require.NoError(t, tx.ReadyPackage(types.ID[database.Package](pkg.id)))
			}
			require.NoError(t, tx.Commit())

			srv, _ := newTestServer(t, db)
			cookie := marketUser(t, db, srv, "alice")

			rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
			var got appIndexResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), "body: %s", rec.Body.String())
			require.Len(t, got.Apps, 1)
			entry2 := got.Apps[0]
			assert.Equal(t, tc.wantInstalled, entry2.InstalledVersion)
			assert.Equal(t, tc.wantUpToDate, entry2.UpToDate)
			assert.Equal(t, tc.packageID, entry2.PackageID)
			require.NotNil(t, entry2.LatestAppVersion)
			assert.Equal(t, tc.versionNumber, *entry2.LatestAppVersion)
		})
	}
}

// TestInstallByURLSkipsUpToDateMarketPackage covers M11-02b R3: a verified
// index entry whose URL and appId match the request and whose installed
// package is current returns unchanged without fetching the package.
func TestInstallByURLSkipsUpToDateMarketPackage(t *testing.T) {
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })
	mirror := t.TempDir()
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            "app1",
			"name":             "App One",
			"version":          "13.59~2026-12-15",
			"packageId":        "pkg_app1",
			"imageId":          "img1.svg",
			"shortDescription": "A tagline",
			"categories":       []string{"Tools"},
			"versionNumber":    7,
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))

	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	manifest := testManifest(t, 0)
	manifest.SetAppVersion(7)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          "pkg_app1",
		AppID:       "app1",
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg_app1"))
	seeded, _, err := tx.PackageByID("pkg_app1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	transport := &countingInstallTransport{}
	oldTransport := installURLTransport
	installURLTransport = transport
	t.Cleanup(func() { installURLTransport = oldTransport })

	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")

	rawURL := "https://market.example.test/packages/pkg_app1"
	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: rawURL, AppID: "app1"}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Unchanged)
	assert.Equal(t, "pkg_app1", resp.PackageID)
	assert.Equal(t, "app1", resp.AppID)
	assert.Equal(t, uint32(7), resp.AppVersion)
	assert.Equal(t, int64(0), transport.count.Load(),
		"the pre-download guard must not fetch the package")

	pkgs := marketPackages(t, db)
	require.Len(t, pkgs, 1)
	assert.True(t, pkgs[0].InstallTime.Equal(seeded.InstallTime),
		"the installed row must be untouched")

	// A different URL for the same appId must not take the index shortcut.
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: "https://example.test/other.spk", AppID: "app1"}, cookie))
	assert.Equal(t, http.StatusBadGateway, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, int64(1), transport.count.Load(),
		"an unmatched URL must fall through to the normal download path")
}

// TestInstallByURLForceReinstalls covers R3/R4: force=true skips the guards
// and fetches/installs the package again.
func TestInstallByURLForceReinstalls(t *testing.T) {
	overrideDataDirs(t)
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_URL", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")

	spkPath := testAppSPK(t)
	spkBytes, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(spkBytes)
	}))
	t.Cleanup(pkgSrv.Close)
	transport := &countingInstallTransport{next: pkgSrv.Client().Transport}
	oldTransport := installURLTransport
	installURLTransport = transport
	t.Cleanup(func() { installURLTransport = oldTransport })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")
	pkgURL := pkgSrv.URL + "/app.spk"

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Unchanged, "the first install is not unchanged")
	assert.Equal(t, int64(1), transport.count.Load())

	transport.count.Store(0)
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL, AppID: resp.AppID, Force: true}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	resp = installURLResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.False(t, resp.Unchanged, "force must reinstall even when current")
	assert.Equal(t, int64(1), transport.count.Load(),
		"force must fetch the package despite matching index metadata")
}

// TestInstallByURLPostUnpackGuard covers R4: without index metadata the
// exact unpacked package ID is the authoritative duplicate test; force
// bypasses it.
func TestInstallByURLPostUnpackGuard(t *testing.T) {
	overrideDataDirs(t)
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_URL", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")

	spkPath := testAppSPK(t)
	spkBytes, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(spkBytes)
	}))
	t.Cleanup(pkgSrv.Close)
	transport := &countingInstallTransport{next: pkgSrv.Client().Transport}
	oldTransport := installURLTransport
	installURLTransport = transport
	t.Cleanup(func() { installURLTransport = oldTransport })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")
	pkgURL := pkgSrv.URL + "/app.spk"

	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var first installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &first))
	assert.False(t, first.Unchanged)
	require.NotEmpty(t, first.PackageID)

	pkgs := marketPackages(t, db)
	require.Len(t, pkgs, 1)
	require.True(t, packageReady(t, db, first.PackageID))
	installTime := pkgs[0].InstallTime

	// Same URL again, non-forced: downloaded and verified, but the exact
	// package ID is already ready in scope, so no row/install-time change.
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var second installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &second))
	assert.True(t, second.Unchanged)
	assert.Equal(t, first.PackageID, second.PackageID)
	pkgs = marketPackages(t, db)
	require.Len(t, pkgs, 1)
	assert.True(t, pkgs[0].InstallTime.Equal(installTime),
		"the duplicate guard must preserve the original install time")
	assert.Equal(t, int64(2), transport.count.Load())

	// Force bypasses the post-unpack guard.
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL, Force: true}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var third installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &third))
	assert.False(t, third.Unchanged)
	pkgs = marketPackages(t, db)
	require.Len(t, pkgs, 1)
	require.True(t, packageReady(t, db, first.PackageID))
}

// packageReady reports whether the stored package row is ready.
func packageReady(t *testing.T, db database.DB, id string) bool {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, ready, err := tx.PackageByID(types.ID[database.Package](id))
	require.NoError(t, err)
	return ready
}

// TestInstallByURLGuardScope covers R1's visibility scopes: a private lookup
// sees global plus the caller's own packages; a global lookup sees only
// ownerAccountId IS NULL rows.
func TestInstallByURLGuardScope(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	seed := func(id, appID, owner string, version uint32) {
		manifest := testManifest(t, 0)
		manifest.SetAppVersion(version)
		require.NoError(t, tx.AddPackage(database.Package{
			ID:          types.ID[database.Package](id),
			AppID:       appID,
			Owner:       types.AccountID(owner),
			InstallTime: time.Now(),
			Manifest:    manifest,
		}))
		require.NoError(t, tx.ReadyPackage(types.ID[database.Package](id)))
	}
	seed("pkg_alice", "app1", "id_alice", 9)
	seed("pkg_global", "app2", "", 3)
	seed("pkg_bob", "app3", "id_bob", 5)
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	private, err := srv.installedAppsScoped("id_alice", false)
	require.NoError(t, err)
	assert.Contains(t, private, "app1", "own private package is visible")
	assert.Contains(t, private, "app2", "global package is visible")
	assert.NotContains(t, private, "app3", "another user's private package is not visible")
	assert.Equal(t, types.ID[database.Package]("pkg_alice"), private["app1"].HighestPackageID)
	assert.Equal(t, uint32(9), private["app1"].MaxVersion)

	global, err := srv.installedAppsScoped("id_alice", true)
	require.NoError(t, err)
	assert.Len(t, global, 1)
	assert.Contains(t, global, "app2")
	assert.NotContains(t, global, "app1",
		"a private package must not satisfy a global install scope")
	assert.Equal(t, types.ID[database.Package]("pkg_global"), global["app2"].HighestPackageID)
}

// TestAppIndexIconSVGContentType covers M11-01 R5: an SVG icon read from the
// mirror is served with Content-Type image/svg+xml, not image/png.
func TestAppIndexIconSVGContentType(t *testing.T) {
	mirror := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(mirror, market.IconsDirName), 0700))
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            "app1",
			"name":             "App One",
			"version":          "1.0",
			"packageId":        "pkg1",
			"imageId":          "img1.svg",
			"shortDescription": "A short tagline",
			"categories":       []string{"Tools"},
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IconsDirName, "app1.svg"), svg, 0600))

	t.Setenv("OFFLINE_MODE", "true")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")
	t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie, _ := loginDev(t, srv, "alice", "")

	rec := withCookie(t, srv, "GET", "/account/apps/index/icon/app1", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "image/svg+xml", rec.Header().Get("Content-Type"))
	assert.Equal(t, svg, rec.Body.Bytes())
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	csp := rec.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "default-src 'none'", "an SVG icon must forbid script/fetch loads")
	assert.Contains(t, csp, "sandbox", "an SVG icon must be served in an opaque origin")
}

// TestAppIndexIconPNGHasNoSVGCSP covers M13-03 R3: a proxied PNG icon keeps
// image/png and does not get the SVG sandbox CSP.
func TestAppIndexIconPNGHasNoSVGCSP(t *testing.T) {
	mirror := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(mirror, market.IconsDirName), 0700))
	legacy := map[string]any{
		"apps": []map[string]any{{
			"appId":            "app1",
			"name":             "App One",
			"version":          "1.0",
			"packageId":        "pkg1",
			"imageId":          "img1.png",
			"shortDescription": "A short tagline",
			"categories":       []string{"Tools"},
		}},
	}
	body, err := json.Marshal(legacy)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))
	pngData := []byte("\x89PNG\r\n\x1a\nicon")
	require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IconsDirName, "app1.png"), pngData, 0600))

	t.Setenv("OFFLINE_MODE", "true")
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_FORMAT", "sandstorm-market")
	t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie, _ := loginDev(t, srv, "alice", "")

	rec := withCookie(t, srv, "GET", "/account/apps/index/icon/app1", cookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	assert.Equal(t, pngData, rec.Body.Bytes())
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.NotContains(t, rec.Header().Get("Content-Security-Policy"), "sandbox",
		"a PNG icon must not receive the SVG sandbox CSP")
}

// TestAppIndexSignedMetadataMarksUpToDate covers M11-02c R3/R4: a signed
// index entry's optional packageId/appVersion drives the shared up-to-date
// rule, and an entry without them stays not-up-to-date.
func TestAppIndexSignedMetadataMarksUpToDate(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	require.NoError(t, err)
	pubKey := base64.StdEncoding.EncodeToString(pub)

	oldIndexDir := indexDir
	t.Cleanup(func() { indexDir = oldIndexDir })

	u32 := func(v uint32) *uint32 { return &v }
	cases := []struct {
		name           string
		packageID      string
		appVersion     *uint32
		installID      string
		installVersion uint32
		wantUpToDate   bool
	}{
		{"packageId matches installed", "pkg_same", u32(2000), "pkg_same", 7, true},
		{"installed newer than index appVersion", "otherpkg", u32(5), "pkg_other", 7, true},
		{"equal appVersion", "otherpkg", u32(7), "pkg_other", 7, true},
		{"zero appVersion matches zero", "otherpkg", u32(0), "pkg_other", 0, true},
		{"installed older than index appVersion", "otherpkg", u32(1359), "pkg_other", 7, false},
		{"no metadata", "", nil, "pkg_other", 7, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			indexDir = t.TempDir()
			mirror := t.TempDir()
			body := signedAppIndexEntryWithMeta(t, priv, "app1",
				"https://example.test/icon.png",
				"https://market.example.test/apps/app1.spk", "13.59~2026-12-15",
				tc.packageID, tc.appVersion)
			require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))
			t.Setenv("OFFLINE_MODE", "")
			t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
			t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
			t.Setenv("APP_INDEX_FORMAT", "")
			t.Setenv("APP_INDEX_PUBLIC_KEY", pubKey)

			db := openTestDB(t)
			tx, err := db.Begin()
			require.NoError(t, err)
			manifest := testManifest(t, 0)
			manifest.SetAppVersion(tc.installVersion)
			require.NoError(t, tx.AddPackage(database.Package{
				ID:          types.ID[database.Package](tc.installID),
				AppID:       "app1",
				InstallTime: time.Now(),
				Manifest:    manifest,
			}))
			require.NoError(t, tx.ReadyPackage(types.ID[database.Package](tc.installID)))
			require.NoError(t, tx.Commit())

			srv, _ := newTestServer(t, db)
			cookie := marketUser(t, db, srv, "alice")

			rec := withCookie(t, srv, "GET", "/account/apps/index", cookie)
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
			var got appIndexResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), "body: %s", rec.Body.String())
			require.Len(t, got.Apps, 1)
			entry := got.Apps[0]
			assert.Equal(t, tc.wantUpToDate, entry.UpToDate)
			assert.Equal(t, tc.packageID, entry.PackageID)
			if tc.appVersion == nil {
				assert.Nil(t, entry.LatestAppVersion)
			} else {
				require.NotNil(t, entry.LatestAppVersion)
				assert.Equal(t, *tc.appVersion, *entry.LatestAppVersion)
			}
		})
	}
}

// TestInstallByURLSkipsUpToDateSignedPackage covers M11-02c R3/R4: a signed
// index with optional metadata enables the pre-download skip; force and
// metadata-absent indexes fall through to the normal download and the
// post-unpack guard.
func TestInstallByURLSkipsUpToDateSignedPackage(t *testing.T) {
	overrideDataDirs(t)
	oldIndexDir := indexDir
	indexDir = t.TempDir()
	t.Cleanup(func() { indexDir = oldIndexDir })
	t.Setenv("OFFLINE_MODE", "")
	t.Setenv("APP_INDEX_URL", "")
	t.Setenv("APP_INDEX_MIRROR_DIR", "")
	t.Setenv("APP_INDEX_FORMAT", "")
	t.Setenv("APP_INDEX_PUBLIC_KEY", "")

	spkPath := testAppSPK(t)
	spkBytes, err := os.ReadFile(spkPath)
	require.NoError(t, err)
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(spkBytes)
	}))
	t.Cleanup(pkgSrv.Close)
	transport := &countingInstallTransport{next: pkgSrv.Client().Transport}
	oldTransport := installURLTransport
	installURLTransport = transport
	t.Cleanup(func() { installURLTransport = oldTransport })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	cookie := marketUser(t, db, srv, "alice")
	pkgURL := pkgSrv.URL + "/app.spk"

	// Initial install without an index: no metadata for a pre-download skip.
	rec := serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var first installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &first))
	require.False(t, first.Unchanged)
	require.NotEmpty(t, first.PackageID)
	require.Equal(t, int64(1), transport.count.Load())

	pub, priv, err := update.GenerateKey()
	require.NoError(t, err)
	mirror := t.TempDir()
	writeIndex := func(packageID string, appVersion *uint32) {
		t.Helper()
		body := signedAppIndexEntryWithMeta(t, priv, first.AppID,
			"https://example.test/icon.png", pkgURL, "13.59~2026-12-15",
			packageID, appVersion)
		require.NoError(t, os.WriteFile(filepath.Join(mirror, market.IndexFileName), body, 0600))
	}
	v := first.AppVersion
	writeIndex(first.PackageID, &v)
	t.Setenv("APP_INDEX_MIRROR_DIR", mirror)
	t.Setenv("APP_INDEX_URL", "https://market.example.test/apps/index.json")
	t.Setenv("APP_INDEX_PUBLIC_KEY", base64.StdEncoding.EncodeToString(pub))

	// Exact URL + appId + current metadata: unchanged with zero fetches.
	transport.count.Store(0)
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL, AppID: first.AppID}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.True(t, resp.Unchanged)
	assert.Equal(t, first.PackageID, resp.PackageID)
	assert.Equal(t, first.AppID, resp.AppID)
	assert.Equal(t, first.AppVersion, resp.AppVersion)
	assert.Equal(t, int64(0), transport.count.Load(),
		"the pre-download guard must not fetch the package")

	// A different URL for the same appId must not take the metadata shortcut.
	transport.count.Store(0)
	otherURL := pkgSrv.URL + "/other.spk"
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: otherURL, AppID: first.AppID}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var mismatch installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &mismatch))
	assert.True(t, mismatch.Unchanged, "same package bytes hit the post-unpack guard")
	assert.Equal(t, int64(1), transport.count.Load(),
		"an unmatched URL must fall through to the normal download path")

	// force=true bypasses both guards and fetches the package.
	transport.count.Store(0)
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL, AppID: first.AppID, Force: true}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var forced installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &forced))
	assert.False(t, forced.Unchanged, "force must reinstall even with current metadata")
	assert.Equal(t, int64(1), transport.count.Load())

	// A signed index without optional metadata downloads and relies on the
	// post-unpack exact-package-ID guard.
	writeIndex("", nil)
	transport.count.Store(0)
	rec = serveHTTP(t, srv, jsonPostRequest(t, "/account/apps/install-url",
		installURLRequest{URL: pkgURL, AppID: first.AppID}, cookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var noMeta installURLResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &noMeta))
	assert.True(t, noMeta.Unchanged)
	assert.Equal(t, int64(1), transport.count.Load(),
		"without index metadata the package must be downloaded for the post-unpack guard")
}
