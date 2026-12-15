package servermain

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/market"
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
	installed, err := s.installedAppVersions(accountID)
	if err != nil {
		s.log.Error("app index: reading installed packages", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read installed apps")
		return
	}
	entries := make([]market.Listing, 0, len(apps))
	for _, app := range apps {
		listing := market.BuildListing(app)
		if version, ok := installed[app.AppID]; ok {
			listing.InstalledVersion = strconv.FormatUint(uint64(version), 10)
		}
		entries = append(entries, listing)
	}
	s.writeJSON(w, http.StatusOK, appIndexResponse{Apps: entries})
}

// installedAppVersions returns the highest installed appVersion per appId
// among the packages visible to accountID (its own plus global packages).
func (s *server) installedAppVersions(accountID types.AccountID) (map[string]uint32, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pkgs, err := tx.AccountPackages(accountID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]uint32, len(pkgs))
	for _, pkg := range pkgs {
		if pkg.AppID == "" {
			continue
		}
		if current, ok := out[pkg.AppID]; !ok || pkg.AppVersion > current {
			out[pkg.AppID] = pkg.AppVersion
		}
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
	data, err := s.market.Icon(req.Context(), appID)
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
	w.Header().Set("Content-Type", "image/png")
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
	case errors.Is(err, market.ErrNotConfigured), errors.Is(err, market.ErrKeyNotConfigured):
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
					errors.Is(err, market.ErrKeyNotConfigured) {
					continue
				}
				s.log.Warn("refreshing app index", "error", err)
			}
		}
	}
}
