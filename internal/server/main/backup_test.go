package servermain

import (
	"archive/zip"
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// seedBackupGrain creates an installed package, an account with a login
// credential, and a grain owned by that account. The manifest's appVersion is
// 7 so tests can prove the backup reads it from the database.
func seedBackupGrain(t *testing.T, db database.DB, title string) types.Credential {
	t.Helper()
	tx := beginTestTx(t, db)
	manifest := testManifest(t, 1)
	manifest.SetAppVersion(7)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg123",
		AppID:    "app123",
		Manifest: manifest,
	}))
	require.NoError(t, tx.ReadyPackage("pkg123"))
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	if title != "" {
		require.NoError(t, tx.RenameGrain("grain123", title))
	}
	require.NoError(t, tx.Commit())
	return cred
}

// backupRequest performs the backup request through the full router, with a
// user session cookie for cred and the session's CSRF header. An empty
// credential sends no cookie.
func backupRequest(t *testing.T, srv *server, store session.Store, cred types.Credential, grainID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://example.com/grain/"+grainID+"/backup", nil)
	req.Host = "example.com"
	if cred.Type != "" {
		cookie := addLiveSession(t, srv, store, cred)
		req.AddCookie(cookie)
		req.Header.Set("X-Tempest-CSRF", csrfFor(t, srv, cookie))
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// backupRequestWithCookie builds a POST backup request with the given cookie
// and CSRF header value (empty string leaves the header out).
func backupRequestWithCookie(t *testing.T, srv *server, cookie *http.Cookie, csrf string, grainID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://example.com/grain/"+grainID+"/backup", nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// backupFormRequest builds a POST backup request carrying no CSRF header; the
// token must travel as a form field in the given body.
func backupFormRequest(t *testing.T, srv *server, cookie *http.Cookie, contentType, body, grainID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://example.com/grain/"+grainID+"/backup", strings.NewReader(body))
	req.Host = "example.com"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func readBackupZip(t *testing.T, body []byte) (*zip.Reader, map[string][]byte) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	files := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(rc)
		require.NoError(t, err)
		require.NoError(t, rc.Close())
		files[f.Name] = data
	}
	return zr, files
}

func parseBackupMetadata(t *testing.T, data []byte) grain.GrainInfo {
	t.Helper()
	// The metadata is a raw canonical capnp message: one segment of struct
	// data with no stream framing, so it is read by wrapping the bytes in a
	// single-segment Message. If it had been packed (as it is in the
	// database) or framed, ReadRootGrainInfo would fail here.
	msg := &capnp.Message{Arena: capnp.SingleSegment(data)}
	info, err := grain.ReadRootGrainInfo(msg)
	require.NoError(t, err)
	return info
}

func TestBackupZipLayout(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")
	sandbox := filepath.Join(grainDir, "sandbox")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "empty"), 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "sub"), 0755))
	require.NoError(t, os.WriteFile(
		filepath.Join(sandbox, "sub", "nested"), []byte("hello"), 0644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(sandbox, "world-writable"), []byte("w"), 0666,
	))
	require.NoError(t, os.Symlink("data", filepath.Join(sandbox, "link")))

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/zip", rec.Header().Get("Content-Type"))
	assert.Equal(t,
		`attachment; filename="Test grain.zip"`,
		rec.Header().Get("Content-Disposition"),
	)

	zr, files := readBackupZip(t, rec.Body.Bytes())

	meta, ok := files["metadata"]
	require.True(t, ok, "the archive must contain a metadata entry at its root")
	info := parseBackupMetadata(t, meta)
	title, err := info.Title()
	require.NoError(t, err)
	assert.Equal(t, "Test grain", title)

	appID, err := info.AppId()
	require.NoError(t, err)
	assert.Equal(t, "app123", appID,
		"appId must come from the stored package row")

	assert.Equal(t, uint32(7), info.AppVersion(),
		"appVersion must come from the stored package manifest")

	owner, err := info.OwnerIdentityId()
	require.NoError(t, err)
	assert.Equal(t, "id_alice", owner)

	original, err := info.OriginalGrainId()
	require.NoError(t, err)
	assert.Equal(t, "", original, "the grain id must not appear in metadata")

	users, err := info.Users()
	require.NoError(t, err)
	require.Equal(t, 1, users.Len())
	user := users.At(0)
	identity, err := user.IdentityId()
	require.NoError(t, err)
	assert.Equal(t, "id_alice", identity)
	credIDs, err := user.CredentialIds()
	require.NoError(t, err)
	require.Equal(t, 1, credIDs.Len())
	credID, err := credIDs.At(0)
	require.NoError(t, err)
	assert.Equal(t, "dev:id_alice", credID)
	_, err = user.Profile()
	require.NoError(t, err)

	// The sandbox contents are under var/, and the sandbox directory itself
	// is not an entry (the launcher mounts sandbox at /var inside the app).
	assert.Equal(t, []byte("precious"), files["var/data"])
	assert.Equal(t, []byte("hello"), files["var/sub/nested"])
	assert.Equal(t, []byte("w"), files["var/world-writable"])
	assert.Contains(t, files, "var/empty/", "empty directories need a zip entry")
	assert.Equal(t, []byte("data"), files["var/link"], "symlinks are stored, not followed")

	for _, f := range zr.File {
		switch f.Name {
		case "var/data":
			assert.Equal(t, fs.FileMode(0600), f.Mode().Perm(),
				"existing permissions are kept")
		case "var/world-writable":
			assert.Equal(t, fs.FileMode(0644), f.Mode().Perm(),
				"group/other write bits must be dropped")
		case "var/link":
			assert.NotZero(t, f.Mode()&fs.ModeSymlink)
		}
	}
}

func TestBackupListsSharedAccounts(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")

	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code)

	_, files := readBackupZip(t, rec.Body.Bytes())
	info := parseBackupMetadata(t, files["metadata"])
	users, err := info.Users()
	require.NoError(t, err)
	require.Equal(t, 2, users.Len(), "owner and grantee must both be recorded")

	byIdentity := make(map[string][]string)
	for i := 0; i < users.Len(); i++ {
		u := users.At(i)
		id, err := u.IdentityId()
		require.NoError(t, err)
		credIDs, err := u.CredentialIds()
		require.NoError(t, err)
		ids := make([]string, credIDs.Len())
		for j := range ids {
			ids[j], err = credIDs.At(j)
			require.NoError(t, err)
		}
		byIdentity[id] = ids
	}
	assert.Equal(t, []string{"dev:id_alice"}, byIdentity["id_alice"])
	assert.Equal(t, []string{string(bobCred.Type) + ":" + bobCred.ScopedID}, byIdentity["id_bob"])
}

func TestBackupStopsContainer(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "backup must stop the grain and forget its container")
	})
}

func TestBackupRequiresOwner(t *testing.T) {
	db := openTestDB(t)
	seedBackupGrain(t, db, "")

	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, bobCred, "grain123")
	assert.Equal(t, http.StatusForbidden, rec.Code,
		"a shared grain's grantee must not export the owner's data")
}

func TestBackupAllowsAdmin(t *testing.T) {
	db := openTestDB(t)
	seedBackupGrain(t, db, "")

	tx := beginTestTx(t, db)
	adminCred := addTestAccountWithCredential(t, tx, "id_admin", types.RoleAdmin)
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, adminCred, "grain123")
	assert.Equal(t, http.StatusOK, rec.Code,
		"an admin may back up a grain they do not own")
}

func TestBackupTrashedIsGone(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")

	tx := beginTestTx(t, db)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "grain123")
	assert.Equal(t, http.StatusGone, rec.Code)
}

func TestBackupUnknownGrainIsNotFound(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "nosuchgrain")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestBackupRequiresPost(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	req := httptest.NewRequest(http.MethodGet, "http://example.com/grain/grain123/backup", nil)
	req.Host = "example.com"
	cookie := addLiveSession(t, srv, store, cred)
	req.AddCookie(cookie)
	req.Header.Set("X-Tempest-CSRF", csrfFor(t, srv, cookie))
	rec := serveHTTP(t, srv, req)

	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code, rec.Body.String())
	assert.Equal(t, "POST", rec.Header().Get("Allow"))
	assert.NotEqual(t, "application/zip", rec.Header().Get("Content-Type"),
		"a rejected method must not start the zip response")
	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.True(t, ok, "a rejected method must not stop the grain")
	})
}

func TestBackupRequiresCSRF(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	cookie := addLiveSession(t, srv, store, cred)
	csrf := csrfFor(t, srv, cookie)

	for _, tc := range []struct {
		name string
		csrf string
	}{
		{"missing header", ""},
		{"wrong header", "not-the-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := backupRequestWithCookie(t, srv, cookie, tc.csrf, "grain123")
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			assert.NotEqual(t, "application/zip", rec.Header().Get("Content-Type"),
				"a rejected backup must not start the zip response")
			srv.state.With(func(st *serverState) {
				_, ok := st.containers.containersByGrainID["grain123"]
				assert.True(t, ok, "a rejected backup must not stop the grain")
			})
		})
	}

	rec := backupRequestWithCookie(t, srv, cookie, csrf, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "the valid request must stop the grain")
	})
}

func TestBackupAcceptsCSRF(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, files := readBackupZip(t, rec.Body.Bytes())
	_, ok := files["metadata"]
	assert.True(t, ok, "a CSRF-bearing POST must return a valid zip")
	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "the grain is stopped once")
	})
}

func TestBackupAcceptsFormCSRF(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	cookie := addLiveSession(t, srv, store, cred)
	csrf := csrfFor(t, srv, cookie)
	body := "csrf=" + url.QueryEscape(csrf)
	rec := backupFormRequest(t, srv, cookie, "application/x-www-form-urlencoded; charset=utf-8", body, "grain123")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/zip", rec.Header().Get("Content-Type"))
	_, files := readBackupZip(t, rec.Body.Bytes())
	_, ok := files["metadata"]
	assert.True(t, ok, "a form-CSRF POST must return a valid zip")
	srv.state.With(func(st *serverState) {
		_, ok := st.containers.containersByGrainID["grain123"]
		assert.False(t, ok, "the grain is stopped once")
	})
}

func TestBackupRejectsFormCSRF(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain123"] = container.NewTestContainer(capnp.Client{})
	})

	cookie := addLiveSession(t, srv, store, cred)
	csrf := csrfFor(t, srv, cookie)

	oversize := "csrf=" + url.QueryEscape(csrf) + "&pad=" + strings.Repeat("a", 5000)
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
	}{
		{"missing field", "application/x-www-form-urlencoded", ""},
		{"wrong field", "application/x-www-form-urlencoded", "csrf=not-the-token"},
		{"wrong content type", "text/plain", "csrf=" + url.QueryEscape(csrf)},
		{"missing content type", "", "csrf=" + url.QueryEscape(csrf)},
		{"oversize body", "application/x-www-form-urlencoded", oversize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := backupFormRequest(t, srv, cookie, tc.contentType, tc.body, "grain123")
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "invalid or missing CSRF token")
			assert.NotEqual(t, "application/zip", rec.Header().Get("Content-Type"),
				"a rejected backup must not start the zip response")
			srv.state.With(func(st *serverState) {
				_, ok := st.containers.containersByGrainID["grain123"]
				assert.True(t, ok, "a rejected backup must not stop the grain")
			})
		})
	}
}

func TestBackupRequiresSession(t *testing.T) {
	db := openTestDB(t)
	seedBackupGrain(t, db, "")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, types.Credential{}, "grain123")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestBackupSanitisesTitle(t *testing.T) {
	db := openTestDB(t)
	const raw = "a\"b\nc/<d> \\ e"
	cred := seedBackupGrain(t, db, raw)
	dir := redirectGrainsDir(t)
	makeGrainDir(t, dir, "grain123")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	rec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, rec.Code)
	disposition := rec.Header().Get("Content-Disposition")
	assert.Equal(t,
		`attachment; filename="a_b_c__d_ _ e.zip"`,
		disposition,
	)
	assert.NotContains(t, disposition, "\n")
	assert.NotContains(t, disposition, "\r")
}

func TestBackupFilename(t *testing.T) {
	assert.Equal(t, "grain.zip", backupFilename(""))
	assert.Equal(t, "grain.zip", backupFilename("  "))
	assert.Equal(t, "a_b.zip", backupFilename("a/b"))
	long := strings.Repeat("x", 100)
	assert.Equal(t, strings.Repeat("x", 80)+".zip", backupFilename(long))
}
