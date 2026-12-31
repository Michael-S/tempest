package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"github.com/gorilla/mux"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Web publishing (M6-02).
//
// The app-facing surface is HackSessionContext.getPublicId (the schema is
// already vendored; upstream Sandstorm has no WebPublishing interface). The
// app writes its site's files to /var/www inside its sandbox, which is
// <grainsDir>/<grainID>/sandbox/www on the host, and the public host
// <publicId>.<root> serves that directory as static files: no app process is
// started, no session or cookie is unsealed, and only GET/HEAD are accepted.
//
// The publicId is allocated on the first getPublicId call, but the site is not
// visible until the grain owner explicitly publishes it (R6) from the shell's
// Published sites page. Unpublishing sets revokedAt; the purge loop deletes
// the row 30 days later.

const (
	// publicIDPattern is the host-label shape of a public id: 128 bits in
	// unpadded base64url, exactly 22 characters.
	publicIDPattern = `[A-Za-z0-9_-]{22}`

	// publicSitePerMinuteLimit and publicIPPerMinuteLimit bound the public
	// host per public id and per client address (R8).
	publicSitePerMinuteLimit = 1000
	publicIPPerMinuteLimit   = 100
	publicSiteRateWindow     = time.Minute
)

// publishedSiteRetention is how long a revoked site row is kept before the
// purge loop deletes it (R6).
const publishedSiteRetention = 30 * 24 * time.Hour

// publicHost returns the host a public site is served at (no ui- prefix).
func (c HTTPConfig) publicHost(publicID string) string {
	return publicID + "." + c.RootDomain
}

// scheme returns the configured external scheme.
func (c HTTPConfig) scheme() string {
	if c.DefaultTLS {
		return "https"
	}
	return "http"
}

// publicSiteURLFor returns scheme://<publicId>.<root>.
func (c HTTPConfig) publicSiteURLFor(publicID string) string {
	return c.scheme() + "://" + c.publicHost(publicID)
}

// publicSiteCSP is the CSP for published sites (R4): scripts are allowed only
// when the owner enabled them for the site. Everything else a static site
// needs is same-origin; forms, frames and plugins are blocked.
func publicSiteCSP(allowScripts bool) string {
	scriptSrc := "'none'"
	if allowScripts {
		scriptSrc = "'self'"
	}
	return "default-src 'none'; " +
		"img-src 'self' data:; " +
		"style-src 'self' 'unsafe-inline'; " +
		"font-src 'self'; " +
		"script-src " + scriptSrc + "; " +
		"object-src 'none'; " +
		"base-uri 'none'; " +
		"form-action 'none'; " +
		"frame-ancestors 'none'"
}

// GetPublicId implements HackSessionContext.getPublicId. It allocates (or
// returns the stable) 128-bit base64url public id for the grain and reports
// the host and URL it will be served at once the owner publishes it. It is
// idempotent.
func (c sessionCtxImpl) GetPublicId(ctx context.Context, p hacksession.HackSessionContext_getPublicId) error {
	if err := c.ensureLive("HackSessionContext.getPublicId"); err != nil {
		return err
	}
	if c.server == nil {
		return exc.New(exc.Failed, "HackSessionContext.getPublicId", "no server")
	}
	if c.grainID == "" {
		return exc.New(exc.Failed, "HackSessionContext.getPublicId", "no grain")
	}
	tx, err := c.server.db.BeginWriteTx(ctx)
	if err != nil {
		return exc.New(exc.Failed, "HackSessionContext.getPublicId", err.Error())
	}
	defer tx.Rollback()
	site, err := tx.EnsurePublicID(c.grainID, "", time.Now())
	if err != nil {
		return exc.New(exc.Failed, "HackSessionContext.getPublicId", err.Error())
	}
	if err := tx.Commit(); err != nil {
		return exc.New(exc.Failed, "HackSessionContext.getPublicId", err.Error())
	}
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	cfg := c.server.cfg.HTTP
	isDemo := c.server.demoModeEnabled()
	if err := res.SetPublicId(site.PublicID); err != nil {
		return err
	}
	if err := res.SetHostname(cfg.publicHost(site.PublicID)); err != nil {
		return err
	}
	if err := res.SetAutoUrl(cfg.publicSiteURLFor(site.PublicID)); err != nil {
		return err
	}
	res.SetIsDemoUser(isDemo)
	return nil
}

// publishedSite reads a site and checks it is currently served. It returns
// (site, true) only for an active, published, non-revoked row of a live grain.
func (s *server) publishedSite(publicID string) (database.PublishedSite, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return database.PublishedSite{}, false, err
	}
	defer tx.Rollback()
	site, err := tx.PublishedSiteByPublicID(publicID)
	if errors.Is(err, database.ErrNoSuchPublishedSite) {
		return database.PublishedSite{}, false, nil
	}
	if err != nil {
		return database.PublishedSite{}, false, err
	}
	if !site.Published || site.RevokedAt != nil {
		return database.PublishedSite{}, false, nil
	}
	return site, true, nil
}

// servePublic is the dedicated handler for <publicId>.<root> (R4). It serves
// files from the grain's sandbox/www directory. No cookie is read or written,
// no app process is started, and only GET and HEAD are routed.
func (s *server) servePublic(w http.ResponseWriter, req *http.Request, publicID string) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.publicSiteLimiter.Allow("site:"+publicID) || !s.publicIPLimiter.Allow(remoteIP(req)) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	site, active, err := s.publishedSite(publicID)
	if err != nil {
		s.log.Error("published site lookup failed", "error", err)
		http.NotFound(w, req)
		return
	}
	if !active {
		http.NotFound(w, req)
		return
	}

	wwwDir := filepath.Join(s.grainsDir(), string(site.GrainID), "sandbox", "www")
	target, ok := resolvePublicFile(wwwDir, req.URL.Path)
	if !ok {
		http.NotFound(w, req)
		return
	}
	f, err := os.Open(target)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, req)
		return
	}

	// Strict headers (R4). Nothing here copies a request header into the
	// response, so Cookie in and Set-Cookie / X-Sandstorm-* out cannot leak.
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", publicSiteCSP(site.AllowScripts))
	ct := mime.TypeByExtension(filepath.Ext(target))
	if ct == "" {
		ct = sniffContentType(f)
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			http.NotFound(w, req)
			return
		}
	}
	w.Header().Set("Content-Type", ct)
	http.ServeContent(w, req, filepath.Base(target), info.ModTime(), f)
}

// sniffContentType reads the first 512 bytes for Content-Type detection.
func sniffContentType(f *os.File) string {
	var buf [512]byte
	n, _ := f.Read(buf[:])
	return http.DetectContentType(buf[:n])
}

// resolvePublicFile maps a request path to a regular file under wwwDir, with
// an index.html fallback for directories. It rejects traversal and symlinks
// that escape wwwDir: a published site must not read the rest of the sandbox
// or the host filesystem.
func resolvePublicFile(wwwDir, reqPath string) (string, bool) {
	if strings.ContainsRune(reqPath, '\x00') {
		return "", false
	}
	rel := strings.TrimPrefix(pathpkg.Clean("/"+reqPath), "/")
	if rel == "." {
		rel = ""
	}
	realRoot, err := filepath.EvalSymlinks(wwwDir)
	if err != nil {
		return "", false
	}
	target := filepath.Join(realRoot, filepath.FromSlash(rel))
	realTarget, ok := resolveContained(realRoot, target)
	if !ok {
		return "", false
	}
	info, err := os.Stat(realTarget)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		index := filepath.Join(realTarget, "index.html")
		realIndex, ok := resolveContained(realRoot, index)
		if !ok {
			return "", false
		}
		info, err = os.Stat(realIndex)
		if err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		return realIndex, true
	}
	if !info.Mode().IsRegular() {
		return "", false
	}
	return realTarget, true
}

// resolveContained resolves symlinks on candidate and reports whether the
// result is an existing path inside root.
func resolveContained(root, candidate string) (string, bool) {
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return resolved, true
}

// --- Owner-facing HTTP surface (shell's Published sites page) ---

type publishedSiteJSON struct {
	PublicID     string `json:"publicId"`
	GrainID      string `json:"grainId"`
	GrainTitle   string `json:"grainTitle"`
	Path         string `json:"path"`
	URL          string `json:"url"`
	Published    bool   `json:"published"`
	AllowScripts bool   `json:"allowScripts"`
	CreatedAt    string `json:"createdAt"`
}

type ownedGrainJSON struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type publishedSitesResponse struct {
	Sites  []publishedSiteJSON `json:"sites"`
	Grains []ownedGrainJSON    `json:"grains"`
}

func (s *server) publishedSiteJSON(site database.PublishedSite) publishedSiteJSON {
	return publishedSiteJSON{
		PublicID:     site.PublicID,
		GrainID:      string(site.GrainID),
		GrainTitle:   site.GrainTitle,
		Path:         site.Path,
		URL:          s.cfg.HTTP.publicSiteURLFor(site.PublicID),
		Published:    site.Published,
		AllowScripts: site.AllowScripts,
		CreatedAt:    site.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// handlePublishedSitesList implements GET /account/published-sites: the
// caller's owned grains and their non-revoked sites.
func (s *server) handlePublishedSitesList(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("listing published sites: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list published sites")
		return
	}
	defer tx.Rollback()
	sites, err := tx.PublishedSitesForAccount(accountID)
	if err != nil {
		s.log.Error("listing published sites", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list published sites")
		return
	}
	grains, err := tx.OwnedGrainsBy(accountID)
	if err != nil {
		s.log.Error("listing owned grains", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list published sites")
		return
	}
	resp := publishedSitesResponse{
		Sites:  make([]publishedSiteJSON, 0, len(sites)),
		Grains: make([]ownedGrainJSON, 0, len(grains)),
	}
	for _, site := range sites {
		resp.Sites = append(resp.Sites, s.publishedSiteJSON(site))
	}
	for _, g := range grains {
		resp.Grains = append(resp.Grains, ownedGrainJSON{ID: string(g.ID), Title: g.Title})
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// handlePublishSite implements POST /account/published-sites/publish with a
// JSON body {"grainId": "...", "allowScripts": false}. Only the grain owner
// may publish.
func (s *server) handlePublishSite(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	var body struct {
		GrainID      string `json:"grainId"`
		AllowScripts bool   `json:"allowScripts"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 8<<10)).Decode(&body); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.GrainID == "" {
		s.writeJSONError(w, http.StatusBadRequest, "grainId is required")
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("publishing site: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not publish site")
		return
	}
	defer tx.Rollback()
	site, err := tx.PublishGrainSite(types.GrainID(body.GrainID), accountID, body.AllowScripts, time.Now())
	switch {
	case errors.Is(err, database.ErrNotPublishedSiteOwner):
		s.writeJSONError(w, http.StatusForbidden, "only the grain owner can publish it")
		return
	case errors.Is(err, database.ErrNoSuchPublishedSite):
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	case err != nil:
		s.log.Error("publishing site", "error", err)
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("publishing site: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not publish site")
		return
	}
	s.writeJSON(w, http.StatusOK, s.publishedSiteJSON(site))
}

// handleUnpublishSite implements POST
// /account/published-sites/{publicId}/unpublish. It revokes the site; the
// public host 404s immediately.
func (s *server) handleUnpublishSite(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	publicID := mux.Vars(req)["publicId"]
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("unpublishing site: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not unpublish site")
		return
	}
	defer tx.Rollback()
	if err := tx.UnpublishPublishedSite(publicID, accountID, time.Now()); err != nil {
		if errors.Is(err, database.ErrNoSuchPublishedSite) {
			s.writeJSONError(w, http.StatusNotFound, "no such published site")
			return
		}
		s.log.Error("unpublishing site", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not unpublish site")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("unpublishing site: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not unpublish site")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// purgePublishedSitesBefore deletes revoked site rows older than cutoff. The
// purge loop calls it with now - 30 days (R6).
func (s *server) purgePublishedSitesBefore(cutoff time.Time) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("purging published sites: begin", "error", err)
		return
	}
	defer tx.Rollback()
	n, err := tx.DeleteRevokedSitesBefore(cutoff)
	if err != nil {
		s.log.Error("purging published sites", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("purging published sites: commit", "error", err)
		return
	}
	if n > 0 {
		s.log.Info("Purged revoked published sites", "count", n)
	}
}
