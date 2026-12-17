package servermain

import (
	"errors"
	"net/http"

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
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	// The bytes are attacker-supplied (an app author controls the manifest)
	// but the content type is chosen by us from the manifest union, never
	// from a filename. nosniff stops a browser from second-guessing it.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if _, err := w.Write(data); err != nil {
		s.log.Debug("writing response body", "error", err)
	}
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
