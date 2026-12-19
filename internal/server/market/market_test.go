package market

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"zenhack.net/go/tempest/internal/server/update"
)

type testSettings map[string]string

func (t testSettings) GetString(name string) string { return t[name] }
func (t testSettings) GetUint16(name string) uint16 { return 0 }
func (t testSettings) GetBool(name string) bool {
	v, _ := strconv.ParseBool(t[name])
	return v
}
func (t testSettings) GetInt(name string) int { return 0 }
func (t testSettings) Names() []string {
	names := make([]string, 0, len(t))
	for k := range t {
		names = append(names, k)
	}
	return names
}

func testIndexDoc(iconURL string) map[string]any {
	return map[string]any{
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
	}
}

// testIndexDocWithMeta returns the standard signed fixture with the optional
// M11-02c package metadata fields added when supplied.
func testIndexDocWithMeta(iconURL, packageID string, appVersion any) map[string]any {
	doc := testIndexDoc(iconURL)
	entry := doc["apps"].([]map[string]any)[0]
	if packageID != "" {
		entry["packageId"] = packageID
	}
	if appVersion != nil {
		entry["appVersion"] = appVersion
	}
	return doc
}

func signedIndex(t *testing.T, priv ed25519.PrivateKey, doc any) []byte {
	t.Helper()
	canonical, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	sig := update.SignManifest(priv, canonical)
	out := make([]byte, 0, len(canonical)+len(sig)*2+32)
	out = append(out, canonical[:len(canonical)-1]...)
	out = append(out, `,"signature":"`...)
	out = append(out, base64.StdEncoding.EncodeToString(sig)...)
	out = append(out, '"', '}')
	return out
}

func keyText(pub ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(pub)
}

func serveBytes(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestIndexSignatureVerified(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	srv := serveBytes(t, body)

	t.Run("valid signature", func(t *testing.T) {
		svc := New(testSettings{
			"APP_INDEX_URL":        srv.URL + "/index.json",
			"APP_INDEX_PUBLIC_KEY": keyText(pub),
		}, t.TempDir(), nil)
		apps, err := svc.Refresh(context.Background())
		if err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if len(apps) != 1 {
			t.Fatalf("apps = %d, want 1", len(apps))
		}
		app := apps[0]
		if app.AppID != "app1" || app.Name != "App One" || app.Version != "1.0.0" ||
			app.PackageURL != "https://example.test/app1.spk" {
			t.Fatalf("unexpected app: %+v", app)
		}
	})

	t.Run("unsigned refused", func(t *testing.T) {
		unsigned, err := json.Marshal(testIndexDoc("https://example.test/icon.png"))
		if err != nil {
			t.Fatal(err)
		}
		s := serveBytes(t, unsigned)
		svc := New(testSettings{
			"APP_INDEX_URL":        s.URL + "/index.json",
			"APP_INDEX_PUBLIC_KEY": keyText(pub),
		}, t.TempDir(), nil)
		if _, err := svc.Refresh(context.Background()); err == nil {
			t.Fatal("unsigned index was accepted")
		}
	})

	t.Run("wrong key refused", func(t *testing.T) {
		svc := New(testSettings{
			"APP_INDEX_URL":        srv.URL + "/index.json",
			"APP_INDEX_PUBLIC_KEY": keyText(otherPub),
		}, t.TempDir(), nil)
		_, err := svc.Refresh(context.Background())
		if !errors.Is(err, update.ErrBadSignature) {
			t.Fatalf("err = %v, want ErrBadSignature", err)
		}
	})
}

func TestIndexBadSignatureKeepsCache(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var body atomic.Value
	good := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	body.Store(good)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	if _, err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}
	cachedBefore, err := os.ReadFile(svc.cachePath())
	if err != nil {
		t.Fatal(err)
	}

	// Tamper with the signed body: the signature no longer matches.
	tampered := bytes.Replace(good, []byte("App One"), []byte("Evil One"), 1)
	body.Store(tampered)
	if _, err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("tampered index was accepted")
	}

	cachedAfter, err := os.ReadFile(svc.cachePath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cachedBefore, cachedAfter) {
		t.Fatal("a failed verification replaced the cached index")
	}
	apps, err := svc.Index(context.Background())
	if err != nil {
		t.Fatalf("Index after failed refresh: %v", err)
	}
	if len(apps) != 1 || apps[0].Name != "App One" {
		t.Fatalf("cached list changed: %+v", apps)
	}
}

func TestIndexCachedWithETag(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	var requests int32
	var sawConditional int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			atomic.StoreInt32(&sawConditional, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	first, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("first Refresh: %v", err)
	}
	second, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if len(first) != 1 || len(second) != 1 || second[0].AppID != "app1" {
		t.Fatalf("index changed across 304: first=%+v second=%+v", first, second)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d, want 2 (initial + revalidation)", got)
	}
	if atomic.LoadInt32(&sawConditional) != 1 {
		t.Fatal("second request did not send If-None-Match")
	}
	m, ok := svc.readMeta()
	if !ok || m.ETag != `"v1"` {
		t.Fatalf("cached metadata = %+v, ok=%v; want ETag v1", m, ok)
	}
	if m.FetchedAt.IsZero() || time.Since(m.FetchedAt) > time.Minute {
		t.Fatalf("FetchedAt not updated: %v", m.FetchedAt)
	}
}

func TestIndexRejectsOversize(t *testing.T) {
	pub, _, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	srv := serveBytes(t, bytes.Repeat([]byte("a"), MaxIndexBytes+1))
	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	_, err = svc.Refresh(context.Background())
	if err == nil {
		t.Fatal("oversize index was accepted")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("err = %v, want size-limit error", err)
	}
	if _, statErr := os.Stat(svc.cachePath()); !os.IsNotExist(statErr) {
		t.Fatal("an oversize index was cached")
	}
}

func TestOfflineModeBlocksIndexFetch(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		_, _ = w.Write(signedIndex(t, priv, testIndexDoc("")))
	}))
	t.Cleanup(srv.Close)

	svc := New(testSettings{
		"OFFLINE_MODE":         "true",
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, t.TempDir(), nil)
	if _, err := svc.Refresh(context.Background()); !errors.Is(err, ErrOffline) {
		t.Fatalf("err = %v, want ErrOffline", err)
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("offline mode still made an HTTP request")
	}
}

func TestOfflineModeUsesMirror(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	mirror := t.TempDir()
	index := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	if err := os.MkdirAll(filepath.Join(mirror, IconsDirName), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mirror, IndexFileName), index, 0600); err != nil {
		t.Fatal(err)
	}
	icon := []byte("\x89PNG\r\n\x1a\nmirrored")
	if err := os.WriteFile(filepath.Join(mirror, IconsDirName, "app1.png"), icon, 0600); err != nil {
		t.Fatal(err)
	}

	svc := New(testSettings{
		"OFFLINE_MODE":         "true",
		"APP_INDEX_MIRROR_DIR": mirror,
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
		"APP_INDEX_URL":        "https://unreachable.invalid/index.json",
	}, t.TempDir(), nil)
	apps, err := svc.Index(context.Background())
	if err != nil {
		t.Fatalf("Index from mirror: %v", err)
	}
	if len(apps) != 1 || apps[0].AppID != "app1" {
		t.Fatalf("apps = %+v", apps)
	}
	got, contentType, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("Icon from mirror: %v", err)
	}
	if !bytes.Equal(got, icon) {
		t.Fatalf("icon = %q, want %q", got, icon)
	}
	if contentType != "image/png" {
		t.Fatalf("contentType = %q, want image/png", contentType)
	}
}

func TestOfflineModeWithoutMirrorFails(t *testing.T) {
	pub, _, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	svc := New(testSettings{
		"OFFLINE_MODE":         "true",
		"APP_INDEX_URL":        "https://example.test/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, t.TempDir(), nil)
	if _, err := svc.Index(context.Background()); !errors.Is(err, ErrOffline) {
		t.Fatalf("Index err = %v, want ErrOffline", err)
	}
	if _, _, err := svc.Icon(context.Background(), "app1"); !errors.Is(err, ErrOffline) {
		t.Fatalf("Icon err = %v, want ErrOffline", err)
	}
}

func TestIconProxyCaches(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	icon := []byte("\x89PNG\r\n\x1a\nfetched")
	var iconRequests int32
	iconSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&iconRequests, 1)
		_, _ = w.Write(icon)
	}))
	t.Cleanup(iconSrv.Close)

	index := signedIndex(t, priv, testIndexDoc(iconSrv.URL+"/icon.png"))
	indexSrv := serveBytes(t, index)
	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        indexSrv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	if _, err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	first, firstType, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("first Icon: %v", err)
	}
	second, secondType, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("second Icon: %v", err)
	}
	if firstType != "image/png" || secondType != "image/png" {
		t.Fatalf("contentTypes = %q / %q, want image/png", firstType, secondType)
	}
	if !bytes.Equal(first, icon) || !bytes.Equal(second, icon) {
		t.Fatalf("icon bytes differ: %q / %q", first, second)
	}
	if got := atomic.LoadInt32(&iconRequests); got != 1 {
		t.Fatalf("icon requests = %d, want 1 (second call must use the cache)", got)
	}
	if _, err := os.Stat(filepath.Join(dir, IconsDirName, "app1.png")); err != nil {
		t.Fatalf("icon not cached at the expected path: %v", err)
	}
}

// legacyMarketApp builds one entry of the legacy Sandstorm App Market index.
func legacyMarketApp(appID, packageID, imageID string) map[string]any {
	return map[string]any{
		"appId":            appID,
		"name":             "App One",
		"version":          "13.59~2026-12-15",
		"packageId":        packageID,
		"imageId":          imageID,
		"shortDescription": "A short tagline",
		"categories":       []string{"Productivity", "Office"},
		"webUrl":           "https://example.test/web",
		"codeLink":         "https://example.test/code",
		"isOpenSource":     true,
		"versionNumber":    1359,
	}
}

func legacyMarketBody(t *testing.T, apps ...map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"apps": apps})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestSandstormMarketIndexNormalized(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apps/index.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "img1.svg")))
	}))
	t.Cleanup(srv.Close)

	svc := New(testSettings{
		"APP_INDEX_URL":    srv.URL + "/apps/index.json",
		"APP_INDEX_FORMAT": "sandstorm-market",
	}, t.TempDir(), srv.Client())
	apps, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("apps = %+v, want 1 entry", apps)
	}
	app := apps[0]
	if app.AppID != "app1" || app.Name != "App One" || app.Tagline != "A short tagline" ||
		app.Description != "" || app.Version != "13.59~2026-12-15" {
		t.Fatalf("unexpected app: %+v", app)
	}
	if len(app.Categories) != 2 || app.Categories[0] != "Productivity" {
		t.Fatalf("categories = %+v", app.Categories)
	}
	if app.PackageURL != srv.URL+"/packages/pkg1" {
		t.Fatalf("PackageURL = %q, want %q", app.PackageURL, srv.URL+"/packages/pkg1")
	}
	if app.IconURL != srv.URL+"/images/img1.svg" {
		t.Fatalf("IconURL = %q, want %q", app.IconURL, srv.URL+"/images/img1.svg")
	}
	if app.PackageID != "pkg1" {
		t.Fatalf("PackageID = %q, want pkg1", app.PackageID)
	}
	if app.AppVersion == nil || *app.AppVersion != 1359 {
		t.Fatalf("AppVersion = %v, want 1359", app.AppVersion)
	}
}

func TestSandstormMarketOptionalVersionNumber(t *testing.T) {
	const origin = "https://market.example.test"

	t.Run("missing stays nil", func(t *testing.T) {
		app := legacyMarketApp("app1", "pkg1", "img1.svg")
		delete(app, "versionNumber")
		apps, err := parseSandstormIndex(legacyMarketBody(t, app), origin)
		if err != nil {
			t.Fatalf("parseSandstormIndex: %v", err)
		}
		if len(apps) != 1 || apps[0].AppVersion != nil {
			t.Fatalf("apps = %+v, want one entry with nil AppVersion", apps)
		}
		if apps[0].PackageID != "pkg1" {
			t.Fatalf("PackageID = %q, want pkg1", apps[0].PackageID)
		}
	})

	t.Run("zero is preserved", func(t *testing.T) {
		app := legacyMarketApp("app1", "pkg1", "img1.svg")
		app["versionNumber"] = 0
		apps, err := parseSandstormIndex(legacyMarketBody(t, app), origin)
		if err != nil {
			t.Fatalf("parseSandstormIndex: %v", err)
		}
		if len(apps) != 1 || apps[0].AppVersion == nil || *apps[0].AppVersion != 0 {
			t.Fatalf("apps = %+v, want one entry with AppVersion 0", apps)
		}
	})
}

func TestSandstormMarketRejectsBadVersionNumber(t *testing.T) {
	const origin = "https://market.example.test"
	cases := []struct {
		name  string
		value any
	}{
		{"negative", -1},
		{"string", "1359"},
		{"fractional", json.RawMessage("1359.5")},
		{"integral float", json.RawMessage("1359.0")},
		{"uint32 overflow", int64(1) << 32},
		{"int64 overflow", json.RawMessage("99999999999999999999999")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := legacyMarketApp("app1", "pkg1", "img1.svg")
			app["versionNumber"] = tc.value
			_, err := parseSandstormIndex(legacyMarketBody(t, app), origin)
			if err == nil {
				t.Fatalf("invalid versionNumber %v was accepted", tc.value)
			}
			if !strings.Contains(err.Error(), "parsing app index") {
				t.Fatalf("err = %v, want a parsing app index error", err)
			}
		})
	}

	// One bad entry rejects the whole document, even after a valid one.
	valid := legacyMarketApp("good", "pkg1", "img1.svg")
	bad := legacyMarketApp("bad", "pkg2", "img1.svg")
	bad["versionNumber"] = -3
	if _, err := parseSandstormIndex(legacyMarketBody(t, valid, bad), origin); err == nil {
		t.Fatal("a document with one bad versionNumber was accepted")
	}
}

func TestBuildListingCarriesMarketMetadata(t *testing.T) {
	version := uint32(1359)
	listing := BuildListing(IndexApp{
		AppID:      "app1",
		Name:       "App One",
		Version:    "13.59~2026-12-15",
		PackageURL: "https://market.example.test/packages/pkg1",
		PackageID:  "pkg1",
		AppVersion: &version,
	})
	if listing.PackageID != "pkg1" {
		t.Fatalf("PackageID = %q, want pkg1", listing.PackageID)
	}
	if listing.LatestAppVersion == nil || *listing.LatestAppVersion != 1359 {
		t.Fatalf("LatestAppVersion = %v, want 1359", listing.LatestAppVersion)
	}
	if listing.UpToDate {
		t.Fatal("BuildListing must not invent UpToDate; the server sets it")
	}

	// A non-nil pointer to zero must still be emitted (omitempty only drops
	// nil pointers), while absent metadata must be omitted entirely.
	zero := uint32(0)
	raw, err := json.Marshal(BuildListing(IndexApp{AppID: "app1", PackageID: "pkg1", AppVersion: &zero}))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"latestAppVersion":0`) || !strings.Contains(string(raw), `"packageId":"pkg1"`) {
		t.Fatalf("listing JSON = %s, want packageId and latestAppVersion:0", raw)
	}
	raw, err = json.Marshal(BuildListing(IndexApp{AppID: "app1"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"packageId", "latestAppVersion", "upToDate"} {
		if strings.Contains(string(raw), `"`+field+`"`) {
			t.Fatalf("listing JSON = %s, want no %s when metadata is absent", raw, field)
		}
	}
}

func TestSandstormMarketRequiresHTTPS(t *testing.T) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "img1.svg")))
	}))
	t.Cleanup(srv.Close)

	svc := New(testSettings{
		"APP_INDEX_URL":    srv.URL + "/apps/index.json",
		"APP_INDEX_FORMAT": "sandstorm-market",
	}, t.TempDir(), srv.Client())
	if _, err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("an http APP_INDEX_URL was accepted in sandstorm-market format")
	} else if !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v, want an https requirement message", err)
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("sandstorm-market mode fetched over http before validating the URL")
	}
}

func TestSandstormMarketRejectsUnsafeIDs(t *testing.T) {
	const origin = "https://market.example.test"
	cases := []struct {
		name      string
		app       map[string]any
		wantError string
	}{
		{"missing packageId", legacyMarketApp("app1", "", "img.svg"), "packageId"},
		{"dot-dot packageId", legacyMarketApp("app1", "../evil", "img.svg"), "packageId"},
		{"slash packageId", legacyMarketApp("app1", "a/b", "img.svg"), "packageId"},
		{"query packageId", legacyMarketApp("app1", "pkg?x=1", "img.svg"), "packageId"},
		{"dot packageId", legacyMarketApp("app1", "pkg.png", "img.svg"), "packageId"},
		{"missing imageId", legacyMarketApp("app1", "pkg1", ""), "imageId"},
		{"dot-dot imageId", legacyMarketApp("app1", "pkg1", "../icon.svg"), "imageId"},
		{"slash imageId", legacyMarketApp("app1", "pkg1", "dir/icon.svg"), "imageId"},
		{"escape imageId", legacyMarketApp("app1", "pkg1", "icon%2fsvg"), "imageId"},
		{"unsupported extension", legacyMarketApp("app1", "pkg1", "icon.gif"), "imageId"},
		{"bad appId", legacyMarketApp("../app", "pkg1", "icon.svg"), "appId"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSandstormIndex(legacyMarketBody(t, tc.app), origin)
			if err == nil {
				t.Fatalf("unsafe entry was accepted: %+v", tc.app)
			}
			if !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("err = %v, want a message mentioning %q", err, tc.wantError)
			}
		})
	}

	// One bad entry rejects the whole document, even after a valid one.
	body := legacyMarketBody(t,
		legacyMarketApp("good", "pkg1", "icon.svg"),
		legacyMarketApp("bad", "", "icon.svg"))
	if _, err := parseSandstormIndex(body, origin); err == nil {
		t.Fatal("a document with one bad entry was accepted")
	}
}

func TestSandstormMarketIgnoresSignature(t *testing.T) {
	// A document carrying a bogus "signature" member must parse in
	// sandstorm-market mode (no signature check exists there) ...
	signedLooking := map[string]any{
		"apps":      []map[string]any{legacyMarketApp("app1", "pkg1", "img1.svg")},
		"signature": "bogus-looking-signature",
	}
	raw, err := json.Marshal(signedLooking)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseSandstormIndex(raw, "https://market.example.test"); err != nil {
		t.Fatalf("sandstorm-market mode rejected a signed-looking document: %v", err)
	}

	// ... and the same document must still be refused in the default signed
	// format, proving sandstorm-market is never a fallback for a bad signature.
	srv := serveBytes(t, raw)
	svc := New(testSettings{
		"APP_INDEX_URL": srv.URL + "/index.json",
	}, t.TempDir(), nil)
	if _, err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("signed mode accepted an unsigned legacy document")
	}
}

func TestUnsupportedIndexFormatRefused(t *testing.T) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "img1.svg")))
	}))
	t.Cleanup(srv.Close)

	svc := New(testSettings{
		"APP_INDEX_URL":    srv.URL + "/apps/index.json",
		"APP_INDEX_FORMAT": "legacy",
	}, t.TempDir(), srv.Client())
	for name, fn := range map[string]func(context.Context) ([]IndexApp, error){
		"Refresh": svc.Refresh,
		"Index":   svc.Index,
	} {
		_, err := fn(context.Background())
		if !errors.Is(err, ErrBadIndexFormat) {
			t.Fatalf("%s err = %v, want ErrBadIndexFormat", name, err)
		}
	}
	if atomic.LoadInt32(&requests) != 0 {
		t.Fatal("an unknown APP_INDEX_FORMAT still made an HTTP request")
	}
}

func TestSandstormMarketCacheAndRefresh(t *testing.T) {
	var body atomic.Value
	body.Store(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "img1.svg")))
	var requests int32
	var sawConditional int32
	var fail atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&requests, 1)
		if fail.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			atomic.StoreInt32(&sawConditional, 1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(srv.Close)

	svc := New(testSettings{
		"APP_INDEX_URL":    srv.URL + "/apps/index.json",
		"APP_INDEX_FORMAT": "sandstorm-market",
	}, t.TempDir(), srv.Client())
	first, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("first Refresh: %v", err)
	}
	second, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("second Refresh: %v", err)
	}
	if len(first) != 1 || len(second) != 1 || second[0].AppID != "app1" ||
		second[0].PackageURL != srv.URL+"/packages/pkg1" {
		t.Fatalf("index changed across 304: first=%+v second=%+v", first, second)
	}
	if got := atomic.LoadInt32(&requests); got != 2 {
		t.Fatalf("requests = %d, want 2 (initial + revalidation)", got)
	}
	if atomic.LoadInt32(&sawConditional) != 1 {
		t.Fatal("second request did not send If-None-Match")
	}

	fail.Store(true)
	if _, err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("failed refresh was reported as success")
	}
	apps, err := svc.Index(context.Background())
	if err != nil {
		t.Fatalf("Index after failed refresh: %v", err)
	}
	if len(apps) != 1 || apps[0].AppID != "app1" {
		t.Fatalf("cached list changed after failed refresh: %+v", apps)
	}
}

func TestIconContentTypeFromUpstream(t *testing.T) {
	pngData := []byte("\x89PNG\r\n\x1a\nfetched-png")
	svgData := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)

	t.Run("png from header", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/apps/index.json":
				_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "icon.png")))
			case "/images/icon.png":
				w.Header().Set("Content-Type", "image/png")
				_, _ = w.Write(pngData)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		dir := t.TempDir()
		svc := New(testSettings{
			"APP_INDEX_URL":    srv.URL + "/apps/index.json",
			"APP_INDEX_FORMAT": "sandstorm-market",
		}, dir, srv.Client())
		if _, err := svc.Refresh(context.Background()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		data, contentType, err := svc.Icon(context.Background(), "app1")
		if err != nil {
			t.Fatalf("Icon: %v", err)
		}
		if contentType != "image/png" || !bytes.Equal(data, pngData) {
			t.Fatalf("Icon = %q, %q; want image/png", data, contentType)
		}
		if _, err := os.Stat(filepath.Join(dir, IconsDirName, "app1.png")); err != nil {
			t.Fatalf("png icon not cached with .png extension: %v", err)
		}
	})

	t.Run("svg from header", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/apps/index.json":
				_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "icon.svg")))
			case "/images/icon.svg":
				w.Header().Set("Content-Type", "image/svg+xml")
				_, _ = w.Write(svgData)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		dir := t.TempDir()
		svc := New(testSettings{
			"APP_INDEX_URL":    srv.URL + "/apps/index.json",
			"APP_INDEX_FORMAT": "sandstorm-market",
		}, dir, srv.Client())
		if _, err := svc.Refresh(context.Background()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		data, contentType, err := svc.Icon(context.Background(), "app1")
		if err != nil {
			t.Fatalf("Icon: %v", err)
		}
		if contentType != "image/svg+xml" || !bytes.Equal(data, svgData) {
			t.Fatalf("Icon = %q, %q; want image/svg+xml", data, contentType)
		}
		if _, err := os.Stat(filepath.Join(dir, IconsDirName, "app1.svg")); err != nil {
			t.Fatalf("svg icon not cached with .svg extension: %v", err)
		}
	})

	t.Run("svg sniffed when header is octet-stream", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/apps/index.json":
				_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "icon.svg")))
			case "/images/icon.svg":
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(svgData)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		svc := New(testSettings{
			"APP_INDEX_URL":    srv.URL + "/apps/index.json",
			"APP_INDEX_FORMAT": "sandstorm-market",
		}, t.TempDir(), srv.Client())
		if _, err := svc.Refresh(context.Background()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		_, contentType, err := svc.Icon(context.Background(), "app1")
		if err != nil {
			t.Fatalf("Icon: %v", err)
		}
		if contentType != "image/svg+xml" {
			t.Fatalf("contentType = %q, want image/svg+xml", contentType)
		}
	})

	t.Run("unsupported type refused", func(t *testing.T) {
		// Use a safe imageId (no extension) so this exercises the upstream
		// content-type limit rather than indexID's extension allowlist.
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/apps/index.json":
				_, _ = w.Write(legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "icongif")))
			case "/images/icongif":
				w.Header().Set("Content-Type", "image/gif")
				_, _ = w.Write([]byte("GIF89a"))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		svc := New(testSettings{
			"APP_INDEX_URL":    srv.URL + "/apps/index.json",
			"APP_INDEX_FORMAT": "sandstorm-market",
		}, t.TempDir(), srv.Client())
		if _, err := svc.Refresh(context.Background()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
		if _, _, err := svc.Icon(context.Background(), "app1"); err == nil {
			t.Fatal("image/gif icon was accepted")
		}
	})

	t.Run("mirror svg", func(t *testing.T) {
		mirror := t.TempDir()
		if err := os.MkdirAll(filepath.Join(mirror, IconsDirName), 0700); err != nil {
			t.Fatal(err)
		}
		index := legacyMarketBody(t, legacyMarketApp("app1", "pkg1", "icon.svg"))
		if err := os.WriteFile(filepath.Join(mirror, IndexFileName), index, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mirror, IconsDirName, "app1.svg"), svgData, 0600); err != nil {
			t.Fatal(err)
		}
		svc := New(testSettings{
			"APP_INDEX_URL":        "https://market.example.test/apps/index.json",
			"APP_INDEX_FORMAT":     "sandstorm-market",
			"APP_INDEX_MIRROR_DIR": mirror,
		}, t.TempDir(), nil)
		data, contentType, err := svc.Icon(context.Background(), "app1")
		if err != nil {
			t.Fatalf("Icon from mirror: %v", err)
		}
		if contentType != "image/svg+xml" || !bytes.Equal(data, svgData) {
			t.Fatalf("Icon = %q, %q; want mirrored svg", data, contentType)
		}
	})
}

// TestSignedIndexOptionalMetadataParsed covers M11-02c R1/R2: a signed index
// may carry packageId and numeric appVersion, and both populate IndexApp.
func TestSignedIndexOptionalMetadataParsed(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	u32 := func(v uint32) *uint32 { return &v }
	cases := []struct {
		name       string
		packageID  string
		appVersion any
		wantID     string
		wantVer    *uint32
	}{
		{"packageId and appVersion", "pkg1", 1359, "pkg1", u32(1359)},
		{"appVersion zero is preserved", "", 0, "", u32(0)},
		{"appVersion only", "", 42, "", u32(42)},
		{"packageId only", "pkg2", nil, "pkg2", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := signedIndex(t, priv, testIndexDocWithMeta("https://example.test/icon.png", tc.packageID, tc.appVersion))
			srv := serveBytes(t, body)
			svc := New(testSettings{
				"APP_INDEX_URL":        srv.URL + "/index.json",
				"APP_INDEX_PUBLIC_KEY": keyText(pub),
			}, t.TempDir(), nil)
			apps, err := svc.Refresh(context.Background())
			if err != nil {
				t.Fatalf("Refresh: %v", err)
			}
			if len(apps) != 1 {
				t.Fatalf("apps = %d, want 1", len(apps))
			}
			if apps[0].PackageID != tc.wantID {
				t.Fatalf("PackageID = %q, want %q", apps[0].PackageID, tc.wantID)
			}
			if tc.wantVer == nil {
				if apps[0].AppVersion != nil {
					t.Fatalf("AppVersion = %v, want nil", *apps[0].AppVersion)
				}
				return
			}
			if apps[0].AppVersion == nil || *apps[0].AppVersion != *tc.wantVer {
				t.Fatalf("AppVersion = %v, want %d", apps[0].AppVersion, *tc.wantVer)
			}
		})
	}
}

// TestSignedIndexOptionalMetadataAbsent covers M11-02c R4: existing signed
// indexes without packageId/appVersion stay valid and leave both unknown.
func TestSignedIndexOptionalMetadataAbsent(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	body := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	srv := serveBytes(t, body)
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, t.TempDir(), nil)
	apps, err := svc.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if len(apps) != 1 {
		t.Fatalf("apps = %d, want 1", len(apps))
	}
	if apps[0].PackageID != "" || apps[0].AppVersion != nil {
		t.Fatalf("metadata = (%q, %v), want absent", apps[0].PackageID, apps[0].AppVersion)
	}
}

// TestSignedIndexRejectsBadOptionalMetadata covers M11-02c R2: malformed
// packageId/appVersion rejects the whole document with a clear field-naming
// error and leaves a previously cached good index in place.
func TestSignedIndexRejectsBadOptionalMetadata(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	good := signedIndex(t, priv, testIndexDoc("https://example.test/icon.png"))
	var body atomic.Value
	body.Store(good)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	if _, err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}
	cachedBefore, err := os.ReadFile(svc.cachePath())
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		packageID  string
		appVersion any
		wantField  string
	}{
		{"dotdot packageId", "../x", nil, "packageId"},
		{"slash packageId", "a/b", nil, "packageId"},
		{"query packageId", "pkg?x=1", nil, "packageId"},
		{"whitespace packageId", " ", nil, "packageId"},
		{"negative appVersion", "", -1, "appVersion"},
		{"fractional appVersion", "", json.RawMessage("1359.5"), "appVersion"},
		{"string appVersion", "", "1359", "appVersion"},
		{"uint32 overflow appVersion", "", int64(1) << 32, "appVersion"},
		{"int64 overflow appVersion", "", json.RawMessage("99999999999999999999999"), "appVersion"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body.Store(signedIndex(t, priv, testIndexDocWithMeta(
				"https://example.test/icon.png", tc.packageID, tc.appVersion)))
			_, err := svc.Refresh(context.Background())
			if err == nil {
				t.Fatalf("malformed metadata was accepted: %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("err = %v, want a message naming %q", err, tc.wantField)
			}
			cachedAfter, err := os.ReadFile(svc.cachePath())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(cachedBefore, cachedAfter) {
				t.Fatal("a rejected refresh replaced the cached index")
			}
		})
	}

	apps, err := svc.Index(context.Background())
	if err != nil {
		t.Fatalf("Index after rejected refreshes: %v", err)
	}
	if len(apps) != 1 || apps[0].AppID != "app1" {
		t.Fatalf("cached list changed: %+v", apps)
	}
}

// TestSignedIndexSignatureCoversOptionalMetadata covers M11-02c R1: the
// inline signature protects the optional fields like every other entry field;
// tampering with either byte range fails verification and keeps the cache.
func TestSignedIndexSignatureCoversOptionalMetadata(t *testing.T) {
	pub, priv, err := update.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	good := signedIndex(t, priv, testIndexDocWithMeta("https://example.test/icon.png", "pkg1", 1359))
	var body atomic.Value
	body.Store(good)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	svc := New(testSettings{
		"APP_INDEX_URL":        srv.URL + "/index.json",
		"APP_INDEX_PUBLIC_KEY": keyText(pub),
	}, dir, nil)
	if _, err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("initial Refresh: %v", err)
	}
	cachedBefore, err := os.ReadFile(svc.cachePath())
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		oldText string
		newText string
	}{
		{"packageId tampered", `"packageId":"pkg1"`, `"packageId":"pkg2"`},
		{"appVersion tampered", `"appVersion":1359`, `"appVersion":1360`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tampered := bytes.Replace(good, []byte(tc.oldText), []byte(tc.newText), 1)
			if bytes.Equal(tampered, good) {
				t.Fatalf("fixture did not contain %s", tc.oldText)
			}
			body.Store(tampered)
			_, err := svc.Refresh(context.Background())
			if !errors.Is(err, update.ErrBadSignature) {
				t.Fatalf("err = %v, want ErrBadSignature", err)
			}
			cachedAfter, err := os.ReadFile(svc.cachePath())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(cachedBefore, cachedAfter) {
				t.Fatal("a failed signature check replaced the cached index")
			}
		})
	}
}
