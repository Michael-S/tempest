// Package market implements the app-index backend (M6-01a): fetch a signed
// JSON index, verify its Ed25519 signature, cache it on disk with
// ETag/Last-Modified revalidation, read a local mirror for offline use, and
// proxy app icons so the browser never fetches the index host directly.
//
// It is host-buildable and has no dependency on the server package; the HTTP
// routes live in internal/server/main/market.go.
package market

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zenhack.net/go/tempest/internal/common/atomicfile"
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
	// ErrBadIndexFormat is returned when APP_INDEX_FORMAT is not a known format.
	ErrBadIndexFormat = errors.New("unknown APP_INDEX_FORMAT")
	// ErrNoIcon means the app has no icon in the index or mirror.
	ErrNoIcon = errors.New("no icon for this app")
)

// iconFormats maps the supported icon file extensions to their media type.
// The order is the lookup priority when several files exist for one app.
var iconFormats = []struct {
	ext         string
	contentType string
}{
	{".png", "image/png"},
	{".svg", "image/svg+xml"},
	{".jpg", "image/jpeg"},
	{".jpeg", "image/jpeg"},
	{".webp", "image/webp"},
}

// iconExtensionForContentType returns the preferred file extension for an
// icon media type, or "" when the type is not supported.
func iconExtensionForContentType(contentType string) string {
	for _, f := range iconFormats {
		if f.contentType == contentType {
			return f.ext
		}
	}
	return ""
}

// IndexApp is one entry of the signed index document (the step's Design
// shape, M6-01a). Version is the index's human version string. PackageID and
// AppVersion are the optional package metadata (M11-02a/02c); the legacy
// sandstorm-market parser fills them from the index's packageId and
// versionNumber, and signed entries may carry them as packageId and appVersion.
// A nil AppVersion means the metadata is unavailable (version 0 is a valid
// version).
type IndexApp struct {
	AppID       string   `json:"appId"`
	Name        string   `json:"name"`
	Tagline     string   `json:"tagline"`
	Description string   `json:"description"`
	Categories  []string `json:"categories"`
	Version     string   `json:"version"`
	PackageURL  string   `json:"packageUrl"`
	IconURL     string   `json:"iconUrl"`
	PackageID   string   `json:"packageId,omitempty"`
	AppVersion  *uint32  `json:"appVersion,omitempty"`
}

// Listing is the normalised entry served by GET /account/apps/index (R4).
// PackageID and LatestAppVersion are optional index metadata (M11-02a);
// UpToDate is filled by the server from the caller's visible installed
// packages.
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
	PackageID        string   `json:"packageId,omitempty"`
	LatestAppVersion *uint32  `json:"latestAppVersion,omitempty"`
	UpToDate         bool     `json:"upToDate,omitempty"`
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

// indexFormat returns the configured APP_INDEX_FORMAT. An unset/empty value
// uses the schema default ("signed"); anything other than the two known
// formats is a configuration error and never silently treated as signed.
func (s *Service) indexFormat() (string, error) {
	raw := strings.TrimSpace(s.settings.GetString("APP_INDEX_FORMAT"))
	switch raw {
	case "", settings.AppIndexFormatSigned:
		return settings.AppIndexFormatSigned, nil
	case settings.AppIndexFormatSandstormMarket:
		return settings.AppIndexFormatSandstormMarket, nil
	default:
		return "", fmt.Errorf("%w: got %q (want %q or %q)", ErrBadIndexFormat, raw,
			settings.AppIndexFormatSigned, settings.AppIndexFormatSandstormMarket)
	}
}

// sandstormMarketOrigin derives the scheme+host[:port] origin used to build
// the legacy market's package and icon URLs. The legacy format only accepts
// an https APP_INDEX_URL.
func (s *Service) sandstormMarketOrigin() (string, error) {
	raw := s.indexURL()
	if raw == "" {
		return "", ErrNotConfigured
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return "", fmt.Errorf("APP_INDEX_URL must be an https URL in %s format, got %q",
			settings.AppIndexFormatSandstormMarket, raw)
	}
	return u.Scheme + "://" + u.Host, nil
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

// readIconFromDir looks for an icon for appID under dir, trying each
// supported extension in priority order. The media type is implied by the
// extension, so no sidecar metadata file is needed.
func readIconFromDir(dir, appID string) ([]byte, string, error) {
	for _, f := range iconFormats {
		data, err := readLimitedFile(filepath.Join(dir, appID+f.ext), MaxIconBytes)
		if err == nil {
			return data, f.contentType, nil
		}
		if !os.IsNotExist(err) {
			return nil, "", err
		}
	}
	return nil, "", os.ErrNotExist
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
	format, err := s.indexFormat()
	if err != nil {
		return nil, err
	}
	var key ed25519.PublicKey
	var origin string
	if format == settings.AppIndexFormatSigned {
		if key, err = s.publicKey(); err != nil {
			return nil, err
		}
	} else if origin, err = s.sandstormMarketOrigin(); err != nil {
		return nil, err
	}
	body, err := readLimitedFile(s.cachePath(), MaxIndexBytes)
	if err != nil {
		return nil, err
	}
	return parseIndexForFormat(format, body, origin, key, "verifying cached app index")
}

// parseIndexForFormat dispatches document parsing by APP_INDEX_FORMAT. In
// signed mode it verifies the inline Ed25519 signature first; in
// sandstorm-market mode it parses the legacy unsigned document and derives
// package and icon URLs from origin. verifyPrefix labels verification errors
// for the signed path.
func parseIndexForFormat(format string, body []byte, origin string, key ed25519.PublicKey, verifyPrefix string) ([]IndexApp, error) {
	switch format {
	case settings.AppIndexFormatSigned:
		if err := verifyIndex(body, key); err != nil {
			return nil, fmt.Errorf("%s: %w", verifyPrefix, err)
		}
		return parseIndex(body)
	case settings.AppIndexFormatSandstormMarket:
		return parseSandstormIndex(body, origin)
	default:
		return nil, fmt.Errorf("%w: got %q", ErrBadIndexFormat, format)
	}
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
	format, err := s.indexFormat()
	if err != nil {
		return nil, err
	}
	var key ed25519.PublicKey
	var origin string
	if format == settings.AppIndexFormatSigned {
		if key, err = s.publicKey(); err != nil {
			return nil, err
		}
	} else if origin, err = s.sandstormMarketOrigin(); err != nil {
		return nil, err
	}
	if mirror := s.mirrorDir(); mirror != "" {
		body, err := readLimitedFile(filepath.Join(mirror, IndexFileName), MaxIndexBytes)
		if err != nil {
			return nil, fmt.Errorf("reading mirrored app index: %w", err)
		}
		apps, err := parseIndexForFormat(format, body, origin, key, "verifying app index")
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
		apps, err := parseIndexForFormat(format, body, origin, key, "verifying cached app index")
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
		apps, err := parseIndexForFormat(format, body, origin, key, "verifying app index")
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

// Icon returns an app's icon bytes and media type, reading the local mirror
// when configured or the proxy cache first, and fetching from the index's
// iconUrl only on a cache miss (R4/R5).
func (s *Service) Icon(ctx context.Context, appID string) ([]byte, string, error) {
	if !validAppID(appID) {
		return nil, "", ErrNoIcon
	}
	s.iconMu.Lock()
	defer s.iconMu.Unlock()

	if mirror := s.mirrorDir(); mirror != "" {
		data, contentType, err := readIconFromDir(filepath.Join(mirror, IconsDirName), appID)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, "", ErrNoIcon
			}
			return nil, "", fmt.Errorf("reading mirrored icon: %w", err)
		}
		return data, contentType, nil
	}

	iconsDir := filepath.Join(s.dir, IconsDirName)
	if data, contentType, err := readIconFromDir(iconsDir, appID); err == nil {
		return data, contentType, nil
	} else if !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("reading cached icon: %w", err)
	}
	if s.offline() {
		return nil, "", ErrOffline
	}
	apps, err := s.Index(ctx)
	if err != nil {
		return nil, "", err
	}
	iconURL := ""
	for _, app := range apps {
		if app.AppID == appID {
			iconURL = app.IconURL
			break
		}
	}
	if iconURL == "" {
		return nil, "", ErrNoIcon
	}
	parsed, err := url.Parse(iconURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, "", fmt.Errorf("app %s has an invalid iconUrl", appID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, iconURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("building icon request: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetching app icon: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("fetching app icon: unexpected HTTP status %s", resp.Status)
	}
	data, err := readLimited(resp.Body, MaxIconBytes)
	if err != nil {
		return nil, "", fmt.Errorf("reading app icon: %w", err)
	}
	contentType, ok := iconContentType(resp.Header.Get("Content-Type"), iconURL, data)
	if !ok {
		return nil, "", fmt.Errorf("app %s has an unsupported icon content type %q",
			appID, resp.Header.Get("Content-Type"))
	}
	ext := iconExtensionForContentType(contentType)
	cachePath := filepath.Join(iconsDir, appID+ext)
	if err := atomicfile.WriteFile(cachePath, data, 0600); err != nil {
		return nil, "", fmt.Errorf("caching app icon: %w", err)
	}
	return data, contentType, nil
}

// iconContentType normalizes the upstream Content-Type to one of the
// supported icon media types, falling back to sniffing the bytes (and, for
// SVG served as XML or octet-stream, the file extension of iconURL).
func iconContentType(header, iconURL string, data []byte) (string, bool) {
	allowed := func(ct string) (string, bool) {
		ct = strings.ToLower(strings.TrimSpace(ct))
		if parsed, _, err := mime.ParseMediaType(ct); err == nil {
			ct = parsed
		}
		switch ct {
		case "image/png", "image/svg+xml", "image/jpeg", "image/webp":
			return ct, true
		}
		return "", false
	}
	if ct, ok := allowed(header); ok {
		return ct, true
	}
	if ct, ok := allowed(http.DetectContentType(data)); ok {
		return ct, true
	}
	if strings.HasSuffix(strings.ToLower(iconURL), ".svg") ||
		looksLikeSVG(data) {
		return "image/svg+xml", true
	}
	return "", false
}

func looksLikeSVG(data []byte) bool {
	trimmed := strings.ToLower(strings.TrimSpace(string(data)))
	return strings.HasPrefix(trimmed, "<svg") ||
		(strings.HasPrefix(trimmed, "<?xml") && strings.Contains(trimmed, "<svg"))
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
	if err := atomicfile.WriteFile(s.cachePath(), body, 0600); err != nil {
		return err
	}
	return s.writeMeta(m)
}

func (s *Service) writeMeta(m cacheMeta) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(s.metaPath(), data, 0600)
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

// ParseSignedIndex verifies the inline Ed25519 signature of a signed app-index
// document with key and parses its entries. It is the exported form of the
// signed path used by Service.Refresh, also used by the spk query CLI.
func ParseSignedIndex(body []byte, key ed25519.PublicKey) ([]IndexApp, error) {
	if err := verifyIndex(body, key); err != nil {
		return nil, fmt.Errorf("verifying app index: %w", err)
	}
	return parseIndex(body)
}

// ParseSandstormMarketIndex parses the legacy unsigned Sandstorm App Market
// index document and derives package and icon URLs from origin.
func ParseSandstormMarketIndex(body []byte, origin string) ([]IndexApp, error) {
	return parseSandstormIndex(body, origin)
}

// signedIndexEntry is one app entry of the signed index document. It embeds
// IndexApp so every existing field decodes exactly as before, but keeps
// appVersion raw (M11-02c) so a malformed value can be rejected with an error
// naming the app and field, which json.Unmarshal into *uint32 cannot do.
type signedIndexEntry struct {
	IndexApp
	AppVersion json.RawMessage `json:"appVersion,omitempty"`
}

type signedIndexDoc struct {
	Apps []signedIndexEntry `json:"apps"`
}

func parseIndex(body []byte) ([]IndexApp, error) {
	var doc signedIndexDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parsing app index: %w", err)
	}
	if doc.Apps == nil {
		return nil, errors.New("parsing app index: missing \"apps\" list")
	}
	seen := make(map[string]bool, len(doc.Apps))
	apps := make([]IndexApp, 0, len(doc.Apps))
	for i := range doc.Apps {
		raw := &doc.Apps[i]
		app := raw.IndexApp
		app.AppVersion = nil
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
		if app.PackageID != "" {
			packageID, err := indexID(app.PackageID, false)
			if err != nil {
				return nil, fmt.Errorf("app index: app %s has an invalid packageId: %w", app.AppID, err)
			}
			app.PackageID = packageID
		}
		appVersion, err := parseOptionalAppVersion(raw.AppVersion, app.AppID)
		if err != nil {
			return nil, err
		}
		app.AppVersion = appVersion
		apps = append(apps, app)
	}
	return apps, nil
}

// parseOptionalAppVersion decodes the optional numeric appVersion of a signed
// index entry (M11-02c). Absent or null means unknown (nil); 0 is a valid
// version. Negative, fractional, non-integer, string and overflowing values
// are rejected with an error naming the app and field.
func parseOptionalAppVersion(raw json.RawMessage, appID string) (*uint32, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return nil, fmt.Errorf("parsing app index: app %s has an invalid appVersion: %w", appID, err)
	}
	if n < 0 || n > math.MaxUint32 {
		return nil, fmt.Errorf("parsing app index: app %s has an invalid appVersion %d", appID, n)
	}
	v := uint32(n)
	return &v, nil
}

// sandstormIndexDoc is the legacy Sandstorm App Market index document served
// at https://apps.sandstorm.org/apps/index.json (M11-01). It is unsigned and
// has no packageUrl/iconUrl fields.
type sandstormIndexDoc struct {
	Apps []struct {
		AppID            string   `json:"appId"`
		Name             string   `json:"name"`
		ShortDescription string   `json:"shortDescription"`
		Categories       []string `json:"categories"`
		Version          string   `json:"version"`
		PackageID        string   `json:"packageId"`
		ImageID          string   `json:"imageId"`
		// VersionNumber is the numeric manifest.appVersion. It is a pointer so
		// an absent value stays distinguishable from a legitimate 0, and int64
		// so negative/overflow values can be reported clearly.
		VersionNumber *int64 `json:"versionNumber"`
	} `json:"apps"`
}

// parseSandstormIndex normalizes the legacy unsigned market document. All
// package and icon URLs are derived from origin; URL fields in the document
// are never trusted. Any entry with an invalid appId, packageId or imageId
// rejects the whole document.
func parseSandstormIndex(body []byte, origin string) ([]IndexApp, error) {
	var doc sandstormIndexDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("parsing app index: %w", err)
	}
	if doc.Apps == nil {
		return nil, errors.New("parsing app index: missing \"apps\" list")
	}
	origin = strings.TrimRight(origin, "/")
	seen := make(map[string]bool, len(doc.Apps))
	apps := make([]IndexApp, 0, len(doc.Apps))
	for i := range doc.Apps {
		entry := &doc.Apps[i]
		appID := strings.TrimSpace(entry.AppID)
		if appID == "" {
			return nil, fmt.Errorf("app index: app %d has no appId", i)
		}
		if !validAppID(appID) {
			return nil, fmt.Errorf("app index: invalid appId %q", appID)
		}
		if seen[appID] {
			return nil, fmt.Errorf("app index: duplicate appId %q", appID)
		}
		seen[appID] = true

		packageID, err := indexID(entry.PackageID, false)
		if err != nil {
			return nil, fmt.Errorf("app index: app %s has an invalid packageId: %w", appID, err)
		}
		imageID, err := indexID(entry.ImageID, true)
		if err != nil {
			return nil, fmt.Errorf("app index: app %s has an invalid imageId: %w", appID, err)
		}
		var appVersion *uint32
		if entry.VersionNumber != nil {
			n := *entry.VersionNumber
			if n < 0 || n > int64(1<<32-1) {
				return nil, fmt.Errorf("parsing app index: app %s has an invalid versionNumber %d", appID, n)
			}
			v := uint32(n)
			appVersion = &v
		}
		categories := entry.Categories
		if categories == nil {
			categories = []string{}
		}
		apps = append(apps, IndexApp{
			AppID:       appID,
			Name:        entry.Name,
			Tagline:     entry.ShortDescription,
			Description: "",
			Categories:  categories,
			Version:     entry.Version,
			PackageURL:  origin + "/packages/" + packageID,
			IconURL:     origin + "/images/" + imageID,
			PackageID:   packageID,
			AppVersion:  appVersion,
		})
	}
	return apps, nil
}

// indexID validates a market index path component, shared by the signed
// packageId field (M11-02c) and the legacy format's packageId/imageId. Only
// [A-Za-z0-9_-]+ is allowed; when allowExt is true a single allowed icon
// extension (png, svg, jpg, jpeg, webp) may follow one dot. No separators, dot
// segments, query or escape characters are accepted.
func indexID(raw string, allowExt bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("empty identifier")
	}
	if len(s) > 128 {
		return "", errors.New("identifier is too long")
	}
	base := s
	if allowExt {
		if i := strings.LastIndexByte(s, '.'); i >= 0 {
			base = s[:i]
			switch strings.ToLower(s[i+1:]) {
			case "png", "svg", "jpg", "jpeg", "webp":
			default:
				return "", fmt.Errorf("unsupported file extension %q", s[i+1:])
			}
		}
	}
	if !validAppID(base) {
		return "", fmt.Errorf("unsafe identifier %q", raw)
	}
	return s, nil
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

// BuildListing converts an index entry into the normalized API shape. The
// caller fills InstalledVersion from the packages visible to the account.
func BuildListing(app IndexApp) Listing {
	categories := app.Categories
	if categories == nil {
		categories = []string{}
	}
	iconURL := IconPath(app.AppID)
	return Listing{
		AppID:            app.AppID,
		Name:             app.Name,
		Tagline:          app.Tagline,
		Description:      app.Description,
		Categories:       categories,
		IconURL:          iconURL,
		LatestVersion:    app.Version,
		PackageURL:       app.PackageURL,
		PackageID:        app.PackageID,
		LatestAppVersion: app.AppVersion,
	}
}
