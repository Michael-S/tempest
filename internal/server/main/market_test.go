package servermain

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/update"
)

// signedAppIndex builds a signed index with one app (app1) whose iconUrl is
// iconURL.
func signedAppIndex(t *testing.T, priv ed25519.PrivateKey, iconURL string) []byte {
	t.Helper()
	canonical, err := json.Marshal(map[string]any{
		"apps": []map[string]any{{
			"appId":       "app1",
			"name":        "App One",
			"tagline":     "A tagline",
			"description": "A longer description",
			"categories":  []string{"Tools"},
			"version":     "1.0.0",
			"packageUrl":  "https://example.test/app1.spk",
			"iconUrl":     iconURL,
		}},
	})
	require.NoError(t, err)
	sig := update.SignManifest(priv, canonical)
	out := make([]byte, 0, len(canonical)+len(sig)*2+32)
	out = append(out, canonical[:len(canonical)-1]...)
	out = append(out, `,"signature":"`...)
	out = append(out, base64.StdEncoding.EncodeToString(sig)...)
	out = append(out, '"', '}')
	return out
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
