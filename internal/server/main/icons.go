package servermain

import (
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// handleAppIcon serves an installed app's icon from the manifest's embedded
// image data. The route is /app-icon/{appId}/{context}; context is one of
// appinfo's Icon* constants.
//
// The shell requests this endpoint for the highest installed version of each
// app. Icons are per-user like the packages themselves: the caller's session
// decides which package may be read, and an unauthenticated request gets 404.
func (s *server) handleAppIcon(w http.ResponseWriter, req *http.Request) {
	vars := mux.Vars(req)
	data, contentType, ok := s.appIcon(req, vars["appId"], vars["size"])
	if !ok {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	writeIconBytes(w, data, contentType)
}

// iconSVGCSP sandboxes an SVG icon served on the root origin. A standalone
// SVG document executes its scripts in the document's origin (the Tempest
// root host), so default-src 'none' blocks script/fetch/frame loads and
// sandbox forces a unique opaque origin, even though the icon bytes are
// attacker-supplied (an app author or the app index controls them).
// style-src 'unsafe-inline' keeps icon styling working.
const iconSVGCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

// isSVGIconType reports whether contentType is the image/svg+xml media type,
// ignoring parameters such as "; charset=utf-8" and case.
func isSVGIconType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "image/svg+xml")
	}
	return strings.EqualFold(mediaType, "image/svg+xml")
}

// writeIconBytes writes icon bytes with nosniff and, for SVG icons, a
// script-forbidding sandboxed CSP. All headers are set before the body is
// written.
func writeIconBytes(w http.ResponseWriter, data []byte, contentType string) {
	// The content type is chosen by the platform from the manifest union or
	// the index; nosniff stops a browser from second-guessing it.
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if isSVGIconType(contentType) {
		w.Header().Set("Content-Security-Policy", iconSVGCSP)
	}
	_, _ = w.Write(data)
}

// appIcon resolves key to a package the caller may see and returns its icon.
//
// key is an appId for packages installed after M1-06, or a package id for a
// legacy (empty appId) package. Both are opaque database keys; neither is
// used as a filesystem path.
func (s *server) appIcon(req *http.Request, key, context string) ([]byte, string, bool) {
	if key == "" {
		return nil, "", false
	}
	// An icon request must never be an account-creation path, so a missing
	// or revoked session is simply "not found".
	sess, _, err := s.readUserSession(req)
	if err != nil {
		return nil, "", false
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("app icon: beginning transaction", "error", err)
		return nil, "", false
	}
	defer tx.Rollback()

	// Do not use CredentialAccount here: it creates an account on first
	// sight, and an icon request must never be an account-creation path.
	accountID, err := tx.CredentialAccountID(sess.Credential)
	if err != nil {
		s.log.Error("app icon: looking up account", "error", err)
		return nil, "", false
	}
	if accountID == "" {
		return nil, "", false
	}
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("app icon: reading role", "error", err)
		return nil, "", false
	}

	pkg, err := newestVisiblePackage(tx, role, accountID, key)
	if errors.Is(err, database.ErrNoSuchPackage) {
		// Legacy rows have no appId to match; the shell groups them by
		// package id and asks with that instead.
		var ready bool
		pkg, ready, err = tx.PackageByID(types.ID[database.Package](key))
		if err != nil || !ready || !packageAccessibleTo(role, accountID, pkg) {
			return nil, "", false
		}
	} else if err != nil {
		s.log.Error("app icon: looking up package", "error", err, "app", key)
		return nil, "", false
	}

	return appinfo.Icon(pkg.Manifest, context)
}
