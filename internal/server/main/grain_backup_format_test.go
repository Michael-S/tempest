package servermain

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// sandstormMetadata encodes a stream-framed GrainInfo the way Sandstorm's
// capnp::writeMessage does.
func sandstormMetadata(t *testing.T, title, appID string, appVersion uint32) []byte {
	t.Helper()
	data, err := frameGrainBackupMetadata(restoreMetadata(t, title, appID, appVersion))
	require.NoError(t, err)
	return data
}

// buildSandstormZip builds a Sandstorm-format backup zip from entries. A zero
// mode means 0644.
func buildSandstormZip(t *testing.T, title, appID string, appVersion uint32, entries ...zipEntry) []byte {
	t.Helper()
	all := []zipEntry{{
		name: "metadata",
		body: sandstormMetadata(t, title, appID, appVersion),
	}}
	all = append(all, entries...)
	return buildRestoreZip(t, all...)
}

// backupRequestFormat posts a backup download with an explicit format query
// parameter.
func backupRequestFormat(t *testing.T, srv *server, store session.Store, cred types.Credential, grainID, format string) *httptest.ResponseRecorder {
	t.Helper()
	url := "http://example.com/grain/" + grainID + "/backup"
	if format != "" {
		url += "?format=" + format
	}
	req := httptest.NewRequest(http.MethodPost, url, nil)
	req.Host = "example.com"
	cookie := addLiveSession(t, srv, store, cred)
	req.AddCookie(cookie)
	req.Header.Set("X-Tempest-CSRF", csrfFor(t, srv, cookie))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestDetectGrainBackupFormat(t *testing.T) {
	openZip := func(data []byte) *zip.Reader {
		t.Helper()
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		require.NoError(t, err)
		return zr
	}

	t.Run("legacy", func(t *testing.T) {
		archive := validBackupZip(t, "Test grain", 4, map[string]string{"data": "x"})
		format, err := detectGrainBackupFormat(openZip(archive))
		require.NoError(t, err)
		assert.Equal(t, grainBackupFormatTempest, format)
	})

	t.Run("sandstorm", func(t *testing.T) {
		archive := buildSandstormZip(t, "Test grain", "app123", 4,
			zipEntry{name: "data/", mode: fs.ModeDir | 0755},
			zipEntry{name: "data/data", body: []byte("x")},
		)
		format, err := detectGrainBackupFormat(openZip(archive))
		require.NoError(t, err)
		assert.Equal(t, grainBackupFormatSandstorm, format)
	})

	t.Run("both trees", func(t *testing.T) {
		archive := buildRestoreZip(t,
			zipEntry{name: "metadata", body: restoreMetadata(t, "Test grain", "app123", 4)},
			zipEntry{name: "var/data", body: []byte("x")},
			zipEntry{name: "data/data", body: []byte("x")},
		)
		_, err := detectGrainBackupFormat(openZip(archive))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ambiguous")
	})

	t.Run("no tree", func(t *testing.T) {
		archive := buildRestoreZip(t,
			zipEntry{name: "metadata", body: restoreMetadata(t, "Test grain", "app123", 4)},
		)
		_, err := detectGrainBackupFormat(openZip(archive))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ambiguous")
	})

	t.Run("data tree with unframed metadata", func(t *testing.T) {
		archive := buildRestoreZip(t,
			zipEntry{name: "metadata", body: restoreMetadata(t, "Test grain", "app123", 4)},
			zipEntry{name: "data/data", body: []byte("x")},
		)
		_, err := detectGrainBackupFormat(openZip(archive))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ambiguous")
	})

	t.Run("var tree with framed metadata", func(t *testing.T) {
		archive := buildRestoreZip(t,
			zipEntry{name: "metadata", body: sandstormMetadata(t, "Test grain", "app123", 4)},
			zipEntry{name: "var/data", body: []byte("x")},
		)
		_, err := detectGrainBackupFormat(openZip(archive))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "ambiguous")
	})
}

func TestSandstormBackupRoundTrip(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	// Record a shared grant: restore must not recreate sharing.
	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_bob")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	dir := redirectGrainsDir(t)
	redirectTempDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")
	sandbox := filepath.Join(grainDir, "sandbox")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "empty"), 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "sub"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "sub", "nested"), []byte("hello"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "world-writable"), []byte("w"), 0666))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "data"), []byte("precious"), 0600))
	require.NoError(t, os.Symlink("data", filepath.Join(sandbox, "link")))

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	legacyRec := backupRequest(t, srv, store, cred, "grain123")
	require.Equal(t, http.StatusOK, legacyRec.Code, legacyRec.Body.String())
	_, legacyFiles := readBackupZip(t, legacyRec.Body.Bytes())

	rec := backupRequestFormat(t, srv, store, cred, "grain123", "sandstorm")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	archive := rec.Body.Bytes()
	zr, files := readBackupZip(t, archive)

	meta, ok := files["metadata"]
	require.True(t, ok)
	// Byte-level check of the stream framing: one segment, whose word count
	// matches the remaining bytes, followed by the canonical GrainInfo.
	require.GreaterOrEqual(t, len(meta), 8)
	assert.Equal(t, uint32(0), binary.LittleEndian.Uint32(meta[0:4]),
		"segment count minus one")
	words := binary.LittleEndian.Uint32(meta[4:8])
	assert.Equal(t, uint64(words)*8, uint64(len(meta)-8),
		"segment word count must cover the rest of the message")
	// The framed payload is the exact unframed canonical metadata, which
	// proves the framing helper only wraps the existing encoder.
	assert.Equal(t, legacyFiles["metadata"], meta[8:])

	info, err := decodeGrainBackupMetadata(grainBackupFormatSandstorm, meta)
	require.NoError(t, err)
	title, err := info.Title()
	require.NoError(t, err)
	assert.Equal(t, "Test grain", title)
	appID, err := info.AppId()
	require.NoError(t, err)
	assert.Equal(t, "app123", appID)
	assert.Equal(t, uint32(7), info.AppVersion())

	// The sandbox tree lives under data/, not var/.
	assert.Equal(t, []byte("precious"), files["data/data"])
	assert.Equal(t, []byte("hello"), files["data/sub/nested"])
	assert.Equal(t, []byte("w"), files["data/world-writable"])
	assert.Contains(t, files, "data/empty/")
	assert.Equal(t, []byte("data"), files["data/link"])
	for _, f := range zr.File {
		assert.NotRegexp(t, `^var(/|$)`, f.Name)
	}
	for _, f := range zr.File {
		switch f.Name {
		case "metadata", "data/data":
			assert.Equal(t, uint16(zip.Deflate), f.Method,
				"Sandstorm's zip tool uses deflate")
		}
	}

	// Delete the original grain and restore the Sandstorm archive.
	tx = beginTestTx(t, db)
	require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
	require.NoError(t, tx.Commit())
	require.NoError(t, os.RemoveAll(grainDir))

	restoreRec := restoreRequest(t, srv, store, cred, archive)
	newID := restoredGrainID(t, restoreRec)
	assert.NotEqual(t, types.GrainID("grain123"), newID)

	tx = beginTestTx(t, db)
	txInfo, err := tx.GrainInfo(newID)
	require.NoError(t, err)
	assert.Equal(t, "Test grain", txInfo.Title)
	assert.Equal(t, "id_alice", txInfo.Owner)
	accounts, err := tx.GrainKeyringAccountIDs(newID)
	require.NoError(t, err)
	assert.Equal(t, []types.AccountID{"id_alice"}, accounts,
		"sharing is not recreated from the backup")
	require.NoError(t, tx.Rollback())

	newSandbox := filepath.Join(dir, string(newID), "sandbox")
	data, err := os.ReadFile(filepath.Join(newSandbox, "data"))
	require.NoError(t, err)
	assert.Equal(t, "precious", string(data))
	fi, err := os.Lstat(filepath.Join(newSandbox, "data"))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0600), fi.Mode().Perm())
	nested, err := os.ReadFile(filepath.Join(newSandbox, "sub", "nested"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(nested))
	link, err := os.Readlink(filepath.Join(newSandbox, "link"))
	require.NoError(t, err)
	assert.Equal(t, "data", link)
}

func TestSandstormBackupRejectsTraversalAndUnsupportedEntries(t *testing.T) {
	newServer := func(t *testing.T) (*server, session.Store, types.Credential, string) {
		t.Helper()
		db := openTestDB(t)
		cred := seedRestoreApp(t, db, 4)
		dir := redirectGrainsDir(t)
		redirectTempDir(t)
		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		return srv, store, cred, dir
	}

	t.Run("traversal", func(t *testing.T) {
		srv, store, cred, dir := newServer(t)
		archive := buildSandstormZip(t, "Sneaky", "app123", 4,
			zipEntry{name: "data/../../etc/passwd", body: []byte("pwned")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		_, err := os.Stat(filepath.Join(filepath.Dir(dir), "etc", "passwd"))
		assert.True(t, os.IsNotExist(err))
		assert.Empty(t, dirEntries(t, dir))
	})

	t.Run("absolute path", func(t *testing.T) {
		srv, store, cred, _ := newServer(t)
		archive := buildSandstormZip(t, "Sneaky", "app123", 4,
			zipEntry{name: "/etc/passwd", body: []byte("pwned")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("symlink escape", func(t *testing.T) {
		srv, store, cred, _ := newServer(t)
		archive := buildSandstormZip(t, "Sneaky", "app123", 4,
			zipEntry{name: "data/link", body: []byte("/etc/passwd"), mode: fs.ModeSymlink | 0777},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("device entry ignored on restore", func(t *testing.T) {
		srv, store, cred, dir := newServer(t)
		archive := buildSandstormZip(t, "Devices", "app123", 4,
			zipEntry{name: "data/data", body: []byte("ok")},
			zipEntry{name: "data/devnull", body: []byte("x"), mode: fs.ModeDevice | 0600},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
		newID := restoredGrainID(t, rec)
		restored := filepath.Join(dir, string(newID), "sandbox")
		data, err := os.ReadFile(filepath.Join(restored, "data"))
		require.NoError(t, err)
		assert.Equal(t, "ok", string(data))
		_, err = os.Lstat(filepath.Join(restored, "devnull"))
		assert.True(t, os.IsNotExist(err), "special entries are not extracted")
	})

	t.Run("fifo skipped on backup", func(t *testing.T) {
		db := openTestDB(t)
		cred := seedBackupGrain(t, db, "")
		dir := redirectGrainsDir(t)
		grainDir := makeGrainDir(t, dir, "grain123")
		sandbox := filepath.Join(grainDir, "sandbox")
		require.NoError(t, os.MkdirAll(sandbox, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(sandbox, "data"), []byte("ok"), 0644))
		require.NoError(t, unix.Mkfifo(filepath.Join(sandbox, "pipe"), 0600))

		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		rec := backupRequestFormat(t, srv, store, cred, "grain123", "sandstorm")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		_, files := readBackupZip(t, rec.Body.Bytes())
		assert.Equal(t, []byte("ok"), files["data/data"])
		for name := range files {
			assert.NotContains(t, name, "pipe")
		}
	})

	t.Run("missing metadata", func(t *testing.T) {
		srv, store, cred, _ := newServer(t)
		archive := buildRestoreZip(t,
			zipEntry{name: "data/data", body: []byte("x")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "metadata")
	})

	t.Run("unframed metadata with data tree", func(t *testing.T) {
		srv, store, cred, _ := newServer(t)
		archive := buildRestoreZip(t,
			zipEntry{name: "metadata", body: restoreMetadata(t, "Unframed", "app123", 4)},
			zipEntry{name: "data/data", body: []byte("x")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "ambiguous")
	})
}

func TestSandstormBackupPreservesSymlinkAndPermissions(t *testing.T) {
	db := openTestDB(t)
	cred := seedBackupGrain(t, db, "")
	dir := redirectGrainsDir(t)
	grainDir := makeGrainDir(t, dir, "grain123")
	sandbox := filepath.Join(grainDir, "sandbox")
	require.NoError(t, os.MkdirAll(sandbox, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "secret"), []byte("s"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "world-writable"), []byte("w"), 0666))
	require.NoError(t, os.Symlink("secret", filepath.Join(sandbox, "link")))

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	rec := backupRequestFormat(t, srv, store, cred, "grain123", "sandstorm")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	zr, files := readBackupZip(t, rec.Body.Bytes())
	assert.Equal(t, []byte("secret"), files["data/link"])

	found := map[string]fs.FileMode{}
	for _, f := range zr.File {
		found[f.Name] = f.Mode()
	}
	assert.Equal(t, fs.FileMode(0600), found["data/secret"].Perm())
	assert.Equal(t, fs.FileMode(0644), found["data/world-writable"].Perm(),
		"group/other write bits must be dropped")
	assert.NotZero(t, found["data/link"]&fs.ModeSymlink)
}

func TestRestoreSandstormZipRequiresAppInstalled(t *testing.T) {
	newServer := func(t *testing.T) (*server, session.Store, types.Credential) {
		t.Helper()
		db := openTestDB(t)
		cred := seedRestoreApp(t, db, 4)
		redirectGrainsDir(t)
		redirectTempDir(t)
		srv, store := newTestServer(t, db)
		t.Cleanup(srv.Release)
		return srv, store, cred
	}

	t.Run("unknown app", func(t *testing.T) {
		srv, store, cred := newServer(t)
		archive := buildSandstormZip(t, "Test grain", "no-such-app", 4,
			zipEntry{name: "data/data", body: []byte("x")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusConflict, rec.Code)
		assert.Contains(t, rec.Body.String(), "no-such-app")
	})

	t.Run("missing app id", func(t *testing.T) {
		srv, store, cred := newServer(t)
		archive := buildSandstormZip(t, "Old backup", "", 4,
			zipEntry{name: "data/data", body: []byte("x")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "app id")
	})

	t.Run("newer app version", func(t *testing.T) {
		srv, store, cred := newServer(t)
		archive := buildSandstormZip(t, "Test grain", "app123", 9,
			zipEntry{name: "data/data", body: []byte("x")},
		)
		rec := restoreRequest(t, srv, store, cred, archive)
		assert.Equal(t, http.StatusConflict, rec.Code)
		assert.Contains(t, rec.Body.String(), "upgrade the app")
	})
}
