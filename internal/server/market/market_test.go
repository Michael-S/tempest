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
	got, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("Icon from mirror: %v", err)
	}
	if !bytes.Equal(got, icon) {
		t.Fatalf("icon = %q, want %q", got, icon)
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
	if _, err := svc.Icon(context.Background(), "app1"); !errors.Is(err, ErrOffline) {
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
	first, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("first Icon: %v", err)
	}
	second, err := svc.Icon(context.Background(), "app1")
	if err != nil {
		t.Fatalf("second Icon: %v", err)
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
