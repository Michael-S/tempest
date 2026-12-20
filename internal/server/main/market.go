package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/appids"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/session"
)

// indexDir is the app-index cache root. It is a variable so tests can point
// the server at a temporary directory; production uses the configured data
// directory.
var indexDir = config.IndexDir

// appIndexResponse is the body of GET /account/apps/index (R4).
type appIndexResponse struct {
	Apps []market.Listing `json:"apps"`
}

// handleAppIndex implements GET /account/apps/index (M6-01a R4): the
// normalized, verified app list with the caller's installed versions filled
// in. Icons are referenced through the local proxy route, never from the
// index host.
func (s *server) handleAppIndex(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	apps, err := s.market.Index(req.Context())
	if err != nil {
		s.writeAppIndexError(w, err)
		return
	}
	s.serveAppIndex(w, accountID, apps)
}

// handleAppIndexRefresh implements POST /account/apps/index/refresh: the
// manual refresh entry point for M6-01b's button (R2). A failed refresh
// returns the error and leaves the cached index in place; the next GET still
// serves the cached list.
func (s *server) handleAppIndexRefresh(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	apps, err := s.market.Refresh(req.Context())
	if err != nil {
		s.writeAppIndexError(w, err)
		return
	}
	s.serveAppIndex(w, accountID, apps)
}

// serveAppIndex builds the normalized listing for accountID.
func (s *server) serveAppIndex(w http.ResponseWriter, accountID types.AccountID, apps []market.IndexApp) {
	installed, err := s.installedAppsScoped(accountID, false)
	if err != nil {
		s.log.Error("app index: reading installed packages", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read installed apps")
		return
	}
	entries := make([]market.Listing, 0, len(apps))
	for _, app := range apps {
		listing := market.BuildListing(app)
		if info, ok := installed[appids.Resolve(app.AppID)]; ok {
			listing.InstalledVersion = strconv.FormatUint(uint64(info.MaxVersion), 10)
			listing.UpToDate = marketEntryUpToDate(app, info)
		}
		entries = append(entries, listing)
	}
	s.writeJSON(w, http.StatusOK, appIndexResponse{Apps: entries})
}

// installedAppInfo summarises the installed packages for one appId as seen
// by the caller: the highest appVersion, the package ID that supplied it and
// every visible package ID. An app is present in the summary map only when it
// is installed at least once.
type installedAppInfo struct {
	Installed        bool
	MaxVersion       uint32
	HighestPackageID types.ID[database.Package]
	PackageIDs       map[string]bool
}

// marketEntryUpToDate is the single up-to-date rule shared by the listing
// (M11-02a) and the server-side install guard (M11-02b). An installed entry
// is up to date when the index names the exact visible package ID, or when
// the index's numeric version is not newer than the highest installed
// version. Missing metadata (nil AppVersion, empty PackageID) never marks an
// entry up to date.
func marketEntryUpToDate(entry market.IndexApp, installed installedAppInfo) bool {
	if entry.PackageID != "" && installed.PackageIDs[entry.PackageID] {
		return true
	}
	if entry.AppVersion != nil && installed.Installed && installed.MaxVersion >= *entry.AppVersion {
		return true
	}
	return false
}

// installedAppsScoped returns, per canonical appId, the highest installed
// appVersion, the package ID that supplied it and the visible installed
// package IDs. App IDs are folded through the replacement table so a package
// signed with a replacement key matches the app index entry that still
// advertises the original ID (and vice versa).
// global selects the global-install scope (only ownerAccountId IS NULL rows);
// otherwise the scope is global rows plus the caller's own private rows.
func (s *server) installedAppsScoped(accountID types.AccountID, global bool) (map[string]installedAppInfo, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var pkgs []database.Package
	if global {
		pkgs, err = tx.GlobalPackages()
	} else {
		pkgs, err = tx.AccountPackages(accountID)
	}
	if err != nil {
		return nil, err
	}
	out := make(map[string]installedAppInfo, len(pkgs))
	for _, pkg := range pkgs {
		if pkg.AppID == "" {
			continue
		}
		key := appids.Resolve(pkg.AppID)
		info, ok := out[key]
		if !ok {
			info = installedAppInfo{Installed: true, PackageIDs: make(map[string]bool)}
		}
		if pkg.AppVersion > info.MaxVersion || !ok {
			info.MaxVersion = pkg.AppVersion
			info.HighestPackageID = pkg.ID
		}
		info.PackageIDs[string(pkg.ID)] = true
		out[key] = info
	}
	return out, nil
}

// handleAppIndexIcon implements GET /account/apps/index/icon/{appId}: the
// proxy route that fetches, caches and returns an app's icon (R4). Icons are
// never fetched by the browser directly from the index host.
func (s *server) handleAppIndexIcon(w http.ResponseWriter, req *http.Request) {
	_, _, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	appID := mux.Vars(req)["appId"]
	data, contentType, err := s.market.Icon(req.Context(), appID)
	switch {
	case errors.Is(err, market.ErrNoIcon):
		http.Error(w, "no icon for this app", http.StatusNotFound)
		return
	case errors.Is(err, market.ErrOffline):
		http.Error(w, "offline mode is enabled; app icons are unavailable", http.StatusServiceUnavailable)
		return
	case err != nil:
		s.log.Error("app index icon", "appId", appID, "error", err)
		http.Error(w, "could not load the app icon", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// writeAppIndexError maps market errors to clear JSON responses. A bad or
// missing index is an upstream problem (502/503), never a silent empty list.
func (s *server) writeAppIndexError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, market.ErrOffline):
		s.writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, market.ErrNotConfigured), errors.Is(err, market.ErrKeyNotConfigured),
		errors.Is(err, market.ErrBadIndexFormat):
		s.writeJSONError(w, http.StatusServiceUnavailable, err.Error())
	default:
		s.log.Warn("app index unavailable", "error", err)
		s.writeJSONError(w, http.StatusBadGateway, "could not load the app index: "+err.Error())
	}
}

// marketLoop refreshes the app index every market.RefreshInterval (R2) until
// ctx is canceled. "Not configured" and offline are normal states, not
// warnings; every other failure keeps the previous cache and logs.
func (s *server) marketLoop(ctx context.Context) {
	defer close(s.marketDone)
	ticker := time.NewTicker(market.RefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.market.Refresh(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				if errors.Is(err, market.ErrOffline) ||
					errors.Is(err, market.ErrNotConfigured) ||
					errors.Is(err, market.ErrKeyNotConfigured) ||
					errors.Is(err, market.ErrBadIndexFormat) {
					continue
				}
				s.log.Warn("refreshing app index", "error", err)
			}
		}
	}
}

// Install-by-URL (M6-01b R1). These are variables rather than constants so
// tests can shrink the size limit or supply a transport that trusts an
// httptest TLS server; production never reassigns them.
var (
	installURLMaxSize   int64             = 200 << 20 // 200 MiB
	installURLTransport http.RoundTripper             // nil means http.DefaultTransport
)

const installURLMaxRedirects = 3

// errTooManyInstallRedirects is returned by the redirect policy so a refused
// redirect chain is distinguishable from a transport error. It never contains
// the upstream URL (which may carry query parameters).
var errTooManyInstallRedirects = errors.New("too many redirects (limit 3)")

// installURLError carries the HTTP status a caller should report for a failed
// URL install. Anything else is a server-side failure.
type installURLError struct {
	status int
	msg    string
}

func (e *installURLError) Error() string { return e.msg }

func installURLErr(status int, format string, args ...any) error {
	return &installURLError{status: status, msg: fmt.Sprintf(format, args...)}
}

type installURLRequest struct {
	URL    string `json:"url"`
	Global bool   `json:"global"`
	AppID  string `json:"appId,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

type installURLResponse struct {
	PackageID  string `json:"packageId"`
	AppID      string `json:"appId"`
	AppVersion uint32 `json:"appVersion"`
	Global     bool   `json:"global"`
	Unchanged  bool   `json:"unchanged,omitempty"`
}

// handleAccountInstallURL implements POST /account/apps/install-url: the
// shell's install/update button and any user's own URL install. The caller
// must hold the user role; a global install additionally requires admin.
func (s *server) handleAccountInstallURL(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if s.offlineModeEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "offline mode is enabled; installing packages from a URL is disabled")
		return
	}
	var body installURLRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	if err := dec.Decode(&body); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	resp, err := s.installFromURL(req.Context(), sess, accountID, body.URL, body.Global, body.AppID, body.Force)
	if err != nil {
		s.writeInstallURLError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// handleAdminInstallURL implements POST /admin/apps/install-url: the
// server-rendered admin form. It is CSRF-protected like every other admin
// mutation and always installs for everyone (global=true).
func (s *server) handleAdminInstallURL(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	if s.offlineModeEnabled() {
		http.Error(w, "offline mode is enabled; installing packages from a URL is disabled", http.StatusForbidden)
		return
	}
	if err := req.ParseForm(); err != nil {
		http.Error(w, "could not read the form", http.StatusBadRequest)
		return
	}
	resp, err := s.installFromURL(req.Context(), sess, actor, req.PostFormValue("url"), true, "", true)
	if err != nil {
		status, msg := s.installURLErrorStatus(err)
		http.Error(w, msg, status)
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err == nil {
		detail := fmt.Sprintf("appId=%s version=%d source=url", resp.AppID, resp.AppVersion)
		if auditErr := s.writeAudit(tx, actor, auditActionAppInstall, resp.PackageID, detail); auditErr != nil {
			s.log.Error("admin install by url: audit", "error", auditErr)
			tx.Rollback()
		} else if err := tx.Commit(); err != nil {
			s.log.Error("admin install by url: audit commit", "error", err)
		}
	} else {
		s.log.Error("admin install by url: audit transaction", "error", err)
	}
	http.Redirect(w, req, "/admin/apps", http.StatusSeeOther)
}

// installFromURL validates, downloads and installs an .spk from rawURL. The
// package bytes are streamed to a temp file and then handed to the existing
// installStream, so signature verification, API-version checks, the global
// role check and cleanup are the same as an uploaded package.
//
// appID is the optional market entry the client names; when it and the
// verified index entry's packageUrl match rawURL exactly, an already-current
// install returns Unchanged without downloading. force skips both duplicate
// guards and always fetches/installs (the explicit Reinstall path).
func (s *server) installFromURL(
	ctx context.Context,
	sess session.UserSession,
	accountID types.AccountID,
	rawURL string,
	global bool,
	appID string,
	force bool,
) (installURLResponse, error) {
	var resp installURLResponse
	if s.offlineModeEnabled() {
		return resp, installURLErr(http.StatusForbidden,
			"offline mode is enabled; installing packages from a URL is disabled")
	}

	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return resp, err
	}
	role, err := tx.AccountRole(accountID)
	tx.Rollback()
	if err != nil {
		return resp, err
	}
	if !role.Encompasses(types.RoleUser) {
		return resp, installURLErr(http.StatusForbidden,
			"installing an app requires the user role")
	}
	if global && !role.Encompasses(types.RoleAdmin) {
		return resp, installURLErr(http.StatusForbidden,
			"installing an app for everyone requires the admin role")
	}

	if !force && appID != "" {
		if upToDate, ok := s.upToDateInstallResponse(ctx, accountID, rawURL, appID, global); ok {
			return upToDate, nil
		}
	}

	path, cleanup, err := s.fetchInstallPackage(ctx, rawURL)
	if err != nil {
		return resp, err
	}
	defer cleanup()

	f, err := os.Open(path)
	if err != nil {
		return resp, err
	}
	defer func() { _ = f.Close() }()

	us := userSessionImpl{visitor: visitorSessionImpl{externalApiImpl: externalApiImpl{
		server:       s,
		userSession:  sess,
		sessionStore: s.sessionStore,
	}}}
	stream := startInstallStream(us, nil, f, global, force)
	<-stream.ready
	if stream.installErr != nil {
		if errors.Is(stream.installErr, ErrInsufficientRole) {
			return resp, installURLErr(http.StatusForbidden, "%s", stream.installErr.Error())
		}
		return resp, installURLErr(http.StatusBadRequest,
			"could not install package: %s", stream.installErr.Error())
	}

	appVersion := uint32(0)
	if manifest, err := stream.pkg.Manifest(); err == nil {
		appVersion = manifest.AppVersion()
	}
	respAppID, _ := stream.pkg.AppId()
	resp = installURLResponse{
		PackageID:  string(stream.pkgID),
		AppID:      respAppID,
		AppVersion: appVersion,
		Global:     global,
		Unchanged:  stream.unchanged,
	}
	// The handler does not return the capability, so release the controller
	// client installStream attached to keep it from leaking.
	if ctrl := stream.pkg.Controller(); ctrl.IsValid() {
		ctrl.Release()
	}
	return resp, nil
}

// upToDateInstallResponse is the pre-download duplicate guard (M11-02b R3):
// when the verified index has an entry whose appId matches appID and whose
// packageUrl equals rawURL exactly, and the caller's installed packages in
// the requested scope satisfy the shared up-to-date rule, it returns the
// installed package's summary with Unchanged set and ok=true. Any index
// lookup problem returns ok=false so the normal download path runs; the
// post-unpack guard remains authoritative.
func (s *server) upToDateInstallResponse(
	ctx context.Context,
	accountID types.AccountID,
	rawURL string,
	appID string,
	global bool,
) (installURLResponse, bool) {
	var resp installURLResponse
	if s.market == nil {
		return resp, false
	}
	apps, err := s.market.Index(ctx)
	if err != nil {
		return resp, false
	}
	canonicalAppID := appids.Resolve(appID)
	var entry *market.IndexApp
	for i := range apps {
		if appids.Resolve(apps[i].AppID) == canonicalAppID && apps[i].PackageURL == rawURL {
			entry = &apps[i]
			break
		}
	}
	if entry == nil {
		return resp, false
	}
	installed, err := s.installedAppsScoped(accountID, global)
	if err != nil {
		return resp, false
	}
	info, ok := installed[canonicalAppID]
	if !ok || !marketEntryUpToDate(*entry, info) {
		return resp, false
	}
	return installURLResponse{
		PackageID:  string(info.HighestPackageID),
		AppID:      appID,
		AppVersion: info.MaxVersion,
		Global:     global,
		Unchanged:  true,
	}, true
}

// fetchInstallPackage validates rawURL, downloads it to a temp file under
// tempDir and returns the file path plus a cleanup func. Size is enforced
// while streaming, never by buffering the package in memory.
func (s *server) fetchInstallPackage(ctx context.Context, rawURL string) (string, func(), error) {
	u, err := validateInstallURL(rawURL)
	if err != nil {
		return "", nil, installURLErr(http.StatusBadRequest, "%s", err.Error())
	}

	tr := installURLTransport
	if tr == nil {
		tr = http.DefaultTransport
	}
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > installURLMaxRedirects {
				return errTooManyInstallRedirects
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("redirect to a non-https URL refused")
			}
			if req.URL.User != nil {
				return errors.New("redirect with credentials in the URL refused")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", nil, installURLErr(http.StatusBadRequest, "invalid package URL")
	}
	req.Header.Set("User-Agent", "tempest-install-by-url/1")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, errTooManyInstallRedirects) {
			return "", nil, installURLErr(http.StatusBadRequest,
				"too many redirects (limit %d)", installURLMaxRedirects)
		}
		return "", nil, installURLErr(http.StatusBadGateway,
			"could not fetch package URL: %s", err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, installURLErr(http.StatusBadGateway,
			"package URL answered %s", resp.Status)
	}
	if resp.ContentLength > installURLMaxSize {
		return "", nil, installURLErr(http.StatusRequestEntityTooLarge,
			"package is too large (limit %d bytes)", installURLMaxSize)
	}
	if err := os.MkdirAll(s.tempDir(), 0700); err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp(s.tempDir(), "install-url-*.spk")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, installURLMaxSize+1))
	closeErr := f.Close()
	if copyErr != nil {
		cleanup()
		return "", nil, installURLErr(http.StatusBadGateway,
			"could not download package: %s", copyErr.Error())
	}
	if closeErr != nil {
		cleanup()
		return "", nil, closeErr
	}
	if n > installURLMaxSize {
		cleanup()
		return "", nil, installURLErr(http.StatusRequestEntityTooLarge,
			"package is too large (limit %d bytes)", installURLMaxSize)
	}
	return path, cleanup, nil
}

// validateInstallURL enforces the URL rules of R1: HTTPS only, a host, and no
// embedded credentials.
func validateInstallURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("a package URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid package URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, errors.New("package URL must use https")
	}
	if u.User != nil {
		return nil, errors.New("package URL must not contain credentials")
	}
	if u.Host == "" {
		return nil, errors.New("package URL must include a host")
	}
	return u, nil
}

// installURLErrorStatus maps an error to the HTTP status and user-facing
// message shared by both install-by-URL handlers.
func (s *server) installURLErrorStatus(err error) (int, string) {
	var iue *installURLError
	if errors.As(err, &iue) {
		return iue.status, iue.msg
	}
	s.log.Error("install by url", "error", err)
	return http.StatusInternalServerError, "could not install the package"
}

func (s *server) writeInstallURLError(w http.ResponseWriter, err error) {
	status, msg := s.installURLErrorStatus(err)
	s.writeJSONError(w, status, msg)
}
