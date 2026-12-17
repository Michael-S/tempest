// Package market implements the app-index backend (M6-01a): fetch a signed
// JSON index, verify its Ed25519 signature, cache it on disk with
// ETag/Last-Modified revalidation, read a local mirror for offline use, and
// proxy app icons so the browser never fetches the index host directly.
//
// It is host-buildable and has no dependency on the server package; the HTTP
// routes live in internal/server/main/market.go.
package market

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/update"
)

const (
	// RefreshInterval is how often the server refreshes the index (R2).
	RefreshInterval = 6 * time.Hour
	// MaxIndexBytes is the largest index document accepted (R2).
	MaxIndexBytes = 10 << 20
	// MaxIconBytes is the largest proxied icon accepted.
	MaxIconBytes = 4 << 20
	// FetchTimeout bounds one index or icon fetch (R2).
	FetchTimeout = 30 * time.Second

	// IndexFileName is the cached (and mirrored) index document.
	IndexFileName = "index.json"
	// MetaFileName holds the cache's ETag/Last-Modified/FetchedAt metadata.
	MetaFileName = "index.meta.json"
	// IconsDirName holds cached (and mirrored) icons as <appId>.png.
	IconsDirName = "icons"
)

var (
	// ErrOffline is returned when OFFLINE_MODE is on and no mirror is set.
	ErrOffline = errors.New("offline mode is enabled; app index fetching is disabled")
	// ErrNotConfigured is returned when APP_INDEX_URL is empty.
	ErrNotConfigured = errors.New("app index is not configured (set APP_INDEX_URL)")
	// ErrKeyNotConfigured is returned when APP_INDEX_PUBLIC_KEY is empty.
	ErrKeyNotConfigured = errors.New("app index signing key is not configured (set APP_INDEX_PUBLIC_KEY)")
	// ErrNoIcon means the app has no icon in the index or mirror.
	ErrNoIcon = errors.New("no icon for this app")
)

// IndexApp is one entry of the signed index document (the step's Design
// shape, M6-01a). Version is the index's human version string.
type IndexApp struct {
	AppID       string   `json:"appId"`
	Name        string   `json:"name"`
	Tagline     string   `json:"tagline"`
	Description string   `json:"description"`
	Categories  []string `json:"categories"`
	Version     string   `json:"version"`
	PackageURL  string   `json:"packageUrl"`
	IconURL     string   `json:"iconUrl"`
}

type indexDoc struct {
	Apps []IndexApp `json:"apps"`
}

// Listing is the normalised entry served by GET /account/apps/index (R4).
type Listing struct {
	AppID            string   `json:"appId"`
	Name             string   `json:"name"`
	Tagline          string   `json:"tagline"`
	Description      string   `json:"description"`
	Categories       []string `json:"categories"`
	IconURL          string   `json:"iconUrl"`
	LatestVersion    string   `json:"latestVersion"`
	InstalledVersion string   `json:"installedVersion,omitempty"`
	PackageURL       string   `json:"packageUrl"`
}

// IconPath is the proxied icon URL returned in Listing.IconURL. The browser
// fetches this local path, never the index host (R4/Pitfalls).
func IconPath(appID string) string {
	return "/account/apps/index/icon/" + url.PathEscape(appID)
}

// cacheMeta is persisted next to the cached index for conditional requests.
type cacheMeta struct {
	ETag         string    `json:"etag,omitempty"`
	LastModified string    `json:"lastModified,omitempty"`
	FetchedAt    time.Time `json:"fetchedAt"`
}

// Service fetches, verifies, caches and serves the app index. The zero value
// is not usable; construct it with New.
type Service struct {
	settings settings.Source
	dir      string
	client   *http.Client
	now      func() time.Time

	refreshMu sync.Mutex
	iconMu    sync.Mutex
}

// New returns a Service reading its settings from src and caching under dir
// (<localstatedir>/sandstorm/index in production). client may be nil for the
// default 30-second-timeout client.
func New(src settings.Source, dir string, client *http.Client) *Service {
	if client == nil {
		client = &http.Client{Timeout: FetchTimeout}
	}
	return &Service{
		settings: src,
		dir:      dir,
		client:   client,
		now:      time.Now,
	}
}

func (s *Service) indexURL() string {
	return strings.TrimSpace(s.settings.GetString("APP_INDEX_URL"))
}

func (s *Service) mirrorDir() string {
	return strings.TrimSpace(s.settings.GetString("APP_INDEX_MIRROR_DIR"))
}

func (s *Service) offline() bool {
	return s.settings.GetBool("OFFLINE_MODE")
}

func (s *Service) publicKey() (ed25519.PublicKey, error) {
	raw := strings.TrimSpace(s.settings.GetString("APP_INDEX_PUBLIC_KEY"))
	if raw == "" {
		return nil, ErrKeyNotConfigured
	}
	key, err := update.ParsePublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("APP_INDEX_PUBLIC_KEY: %w", err)
	}
	return key, nil
}

// KeyFingerprint returns a short, non-secret identifier for a key value, used
// in audit rows so a key change records old and new without dumping the key.
func KeyFingerprint(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "none"
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

func (s *Service) cachePath() string {
	return filepath.Join(s.dir, IndexFileName)
}

func (s *Service) metaPath() string {
	return filepath.Join(s.dir, MetaFileName)
}

func (s *Service) iconPath(appID string) string {
	return filepath.Join(s.dir, IconsDirName, appID+".png")
}

// Index returns the current verified index. A cached copy is served without
// touching the network (so an already-cached list keeps working when the
// network is down); a missing or unverifiable cache is refreshed. In mirror
// mode the mirror is read instead of the cache (R5).
func (s *Service) Index(ctx context.Context) ([]IndexApp, error) {
	if s.mirrorDir() != "" {
		return s.Refresh(ctx)
	}
	apps, err := s.cached()
	if err == nil {
		return apps, nil
	}
	return s.Refresh(ctx)
}

func (s *Service) cached() ([]IndexApp, error) {
	key, err := s.publicKey()
	if err != nil {
		return nil, err
	}
	body, err := readLimitedFile(s.cachePath(), MaxIndexBytes)
	if err != nil {
		return nil, err
	}
	if err := verifyIndex(body, key); err != nil {
		return nil, fmt.Errorf("verifying cached app index: %w", err)
	}
	return parseIndex(body)
}

// Refresh fetches (or, in mirror mode, reads) and verifies the index and
// replaces the cache only after verification succeeds. On any failure the
// previous cache is left untouched (R3).
func (s *Service) Refresh(ctx context.Context) ([]IndexApp, error) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	return s.refreshLocked(ctx)
}

func (s *Service) refreshLocked(ctx context.Context) ([]IndexApp, error) {
	key, err := s.publicKey()
	if err != nil {
		return nil, err
	}
	if mirror := s.mirrorDir(); mirror != "" {
		body, err := readLimitedFile(filepath.Join(mirror, IndexFileName), MaxIndexBytes)
		if err != nil {
			return nil, fmt.Errorf("reading mirrored app index: %w", err)
		}
		if err := verifyIndex(body, key); err != nil {
			return nil, fmt.Errorf("verifying app index: %w", err)
		}
		apps, err := parseIndex(body)
		if err != nil {
			return nil, err
		}
		if err := s.writeCache(body, cacheMeta{FetchedAt: s.now()}); err != nil {
			return nil, fmt.Errorf("caching app index: %w", err)
		}
		return apps, nil
	}
	if s.offline() {
		return nil, ErrOffline
	}
	indexURL := s.indexURL()
	if indexURL == "" {
		return nil, ErrNotConfigured
	}
	parsed, err := url.Parse(indexURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("APP_INDEX_URL must be an http(s) URL, got %q", indexURL)
	}

	oldMeta, hasMeta := s.readMeta()
	_, cacheErr := os.Stat(s.cachePath())
	hasCache := cacheErr == nil

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, indexURL, nil)
	if err != nil {
		return nil, fmt.Errorf("building app index request: %w", err)
	}
	if hasMeta && hasCache {
		if oldMeta.ETag != "" {
			req.Header.Set("If-None-Match", oldMeta.ETag)
		}
		if oldMeta.LastModified != "" {
			req.Header.Set("If-Modified-Since", oldMeta.LastModified)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching app index: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusNotModified:
		if !hasCache {
			return nil, errors.New("app index server returned 304 but no cached copy exists")
		}
		body, err := readLimitedFile(s.cachePath(), MaxIndexBytes)
		if err != nil {
			return nil, fmt.Errorf("reading cached app index: %w", err)
		}
		if err := verifyIndex(body, key); err != nil {
			return nil, fmt.Errorf("verifying cached app index: %w", err)
		}
		apps, err := parseIndex(body)
		if err != nil {
			return nil, err
		}
		m := oldMeta
		m.FetchedAt = s.now()
		if etag := resp.Header.Get("ETag"); etag != "" {
			m.ETag = etag
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			m.LastModified = lm
		}
		if err := s.writeMeta(m); err != nil {
			return nil, fmt.Errorf("updating app index cache metadata: %w", err)
		}
		return apps, nil

	case http.StatusOK:
		body, err := readLimited(resp.Body, MaxIndexBytes)
		if err != nil {
			return nil, fmt.Errorf("reading app index: %w", err)
		}
		if err := verifyIndex(body, key); err != nil {
			return nil, fmt.Errorf("verifying app index: %w", err)
		}
		apps, err := parseIndex(body)
		if err != nil {
			return nil, err
		}
		m := cacheMeta{
			ETag:         resp.Header.Get("ETag"),
			LastModified: resp.Header.Get("Last-Modified"),
			FetchedAt:    s.now(),
		}
		if err := s.writeCache(body, m); err != nil {
			return nil, fmt.Errorf("caching app index: %w", err)
		}
		return apps, nil

	default:
		return nil, fmt.Errorf("fetching app index: unexpected HTTP status %s", resp.Status)
	}
}

// Icon returns an app's icon bytes, reading the local mirror when configured
// or the proxy cache first, and fetching from the index's iconUrl only on a
// cache miss (R4/R5).
func (s *Service) Icon(ctx context.Context, appID string) ([]byte, error) {
	if !validAppID(appID) {
		return nil, ErrNoIcon
	}
	s.iconMu.Lock()
	defer s.iconMu.Unlock()

	if mirror := s.mirrorDir(); mirror != "" {
		data, err := readLimitedFile(filepath.Join(mirror, IconsDirName, appID+".png"), MaxIconBytes)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, ErrNoIcon
			}
			return nil, fmt.Errorf("reading mirrored icon: %w", err)
		}
		return data, nil
	}

	cachePath := s.iconPath(appID)
	if data, err := readLimitedFile(cachePath, MaxIconBytes); err == nil {
		return data, nil
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading cached icon: %w", err)
	}
	if s.offline() {
		return nil, ErrOffline
	}
	apps, err := s.Index(ctx)
	if err != nil {
		return nil, err
	}
	iconURL := ""
	for _, app := range apps {
		if app.AppID == appID {
			iconURL = app.IconURL
			break
		}
	}
	if iconURL == "" {
		return nil, ErrNoIcon
	}
	parsed, err := url.Parse(iconURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("app %s has an invalid iconUrl", appID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, iconURL, nil)
	if err != nil {
		return nil, fmt.Errorf("building icon request: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching app icon: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching app icon: unexpected HTTP status %s", resp.Status)
	}
	data, err := readLimited(resp.Body, MaxIconBytes)
	if err != nil {
		return nil, fmt.Errorf("reading app icon: %w", err)
	}
	if err := writeFileAtomic(cachePath, data, 0600); err != nil {
		return nil, fmt.Errorf("caching app icon: %w", err)
	}
	return data, nil
}

func (s *Service) readMeta() (cacheMeta, bool) {
	data, err := os.ReadFile(s.metaPath())
	if err != nil {
		return cacheMeta{}, false
	}
	var m cacheMeta
	if err := json.Unmarshal(data, &m); err != nil {
		return cacheMeta{}, false
	}
	return m, true
}

func (s *Service) writeCache(body []byte, m cacheMeta) error {
	if err := writeFileAtomic(s.cachePath(), body, 0600); err != nil {
		return err
	}
	return s.writeMeta(m)
}

func (s *Service) writeMeta(m cacheMeta) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.metaPath(), data, 0600)
}

// verifyIndex checks the inline Ed25519 signature over the exact signed bytes
// (the document without the trailing "signature" member, using the same
// convention as release manifests). An unsigned document is refused.
func verifyIndex(body []byte, key ed25519.PublicKey) error {
	signed, sig, ok, err := update.SplitInlineSignature(body)
	if err != nil {
		return fmt.Errorf("parsing index signature: %w", err)
	}
	if !ok {
		return errors.New("app index is unsigned: no inline \"signature\" member")
	}
	if !ed25519.Verify(key, signed, sig) {
		return update.ErrBadSignature
	}
	return nil
}

func parseIndex(body []byte) ([]IndexApp, error) {
	var doc indexDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parsing app index: %w", err)
	}
	if doc.Apps == nil {
		return nil, errors.New("parsing app index: missing \"apps\" list")
	}
	seen := make(map[string]bool, len(doc.Apps))
	for i := range doc.Apps {
		app := &doc.Apps[i]
		app.AppID = strings.TrimSpace(app.AppID)
		if app.AppID == "" {
			return nil, fmt.Errorf("app index: app %d has no appId", i)
		}
		if !validAppID(app.AppID) {
			return nil, fmt.Errorf("app index: invalid appId %q", app.AppID)
		}
		if seen[app.AppID] {
			return nil, fmt.Errorf("app index: duplicate appId %q", app.AppID)
		}
		seen[app.AppID] = true
		if app.Categories == nil {
			app.Categories = []string{}
		}
		if app.PackageURL == "" {
			return nil, fmt.Errorf("app index: app %s has no packageUrl", app.AppID)
		}
		u, err := url.Parse(app.PackageURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("app index: app %s packageUrl must be an https URL", app.AppID)
		}
	}
	return doc.Apps, nil
}

// validAppID accepts Sandstorm app ids and other safe filename characters: no
// path separators or dots, so an index cannot write an icon outside icons/.
func validAppID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func readLimitedFile(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readLimited(f, limit)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// BuildListing converts an index entry into the normalized API shape. The
// caller fills InstalledVersion from the packages visible to the account.
func BuildListing(app IndexApp) Listing {
	categories := app.Categories
	if categories == nil {
		categories = []string{}
	}
	iconURL := IconPath(app.AppID)
	return Listing{
		AppID:         app.AppID,
		Name:          app.Name,
		Tagline:       app.Tagline,
		Description:   app.Description,
		Categories:    categories,
		IconURL:       iconURL,
		LatestVersion: app.Version,
		PackageURL:    app.PackageURL,
	}
}
