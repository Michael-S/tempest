package servermain

import (
	"errors"
	"net/http"
	"strconv"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Shell bridge apps/packages endpoints (M12-07).
//
// GET /shell/api/apps returns the grouped Apps-page data the wasm shell built
// from UserSession.listPackages + appinfo.Group; POST
// /shell/api/packages/install streams an uploaded .spk through the same
// install pipeline as the capnp InstallStream; POST
// /shell/api/packages/{id}/uninstall shares the uninstallPackage rules with
// UserSession.uninstallPackage.

type shellAppPackageDTO struct {
	ID      string `json:"id"`
	Version uint32 `json:"version"`
}

type shellAppActionDTO struct {
	Index       int    `json:"index"`
	Title       string `json:"title"`
	NounPhrase  string `json:"nounPhrase"`
	Description string `json:"description"`
}

type shellAppDTO struct {
	Key              string               `json:"key"`
	Unknown          bool                 `json:"unknown"`
	Title            string               `json:"title"`
	Description      string               `json:"description"`
	MarketingVersion string               `json:"marketingVersion"`
	Website          string               `json:"website"`
	Packages         []shellAppPackageDTO `json:"packages"`
	Actions          []shellAppActionDTO  `json:"actions"`
}

type shellAppsResponse struct {
	Apps     []shellAppDTO `json:"apps"`
	Warnings []string      `json:"warnings"`
}

// handleShellApps implements GET /shell/api/apps (M12-07 R1): the caller's
// visible packages (CredentialPackages, the same query as ListPackages)
// grouped by appinfo.Group, with the group warnings preserved.
func (s *server) handleShellApps(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell apps: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list apps")
		return
	}
	defer tx.Rollback()

	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell apps: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list apps")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}

	dbPkgs, err := tx.CredentialPackages(sess.Credential)
	if err != nil {
		s.log.Error("shell apps: listing packages", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list apps")
		return
	}

	pkgs := make([]appinfo.Package, 0, len(dbPkgs))
	for _, dbPkg := range dbPkgs {
		version := uint32(0)
		if capnp.Struct(dbPkg.Manifest).IsValid() {
			version = dbPkg.Manifest.AppVersion()
		}
		pkgs = append(pkgs, appinfo.Package{
			ID:       string(dbPkg.ID),
			AppID:    dbPkg.AppID,
			Version:  version,
			Manifest: dbPkg.Manifest,
		})
	}
	apps, warnings := appinfo.Group(pkgs)

	dtos := make([]shellAppDTO, 0, len(apps))
	for _, app := range apps {
		dto := shellAppDTO{
			Key:              app.Key,
			Unknown:          app.Unknown,
			Title:            app.Title,
			Description:      app.Description,
			MarketingVersion: app.MarketingVersion,
			Website:          app.Website,
			Packages:         make([]shellAppPackageDTO, 0, len(app.Packages)),
			Actions:          make([]shellAppActionDTO, 0, len(app.Actions)),
		}
		for _, pkg := range app.Packages {
			dto.Packages = append(dto.Packages, shellAppPackageDTO{
				ID:      pkg.ID,
				Version: pkg.Version,
			})
		}
		for _, action := range app.Actions {
			dto.Actions = append(dto.Actions, shellAppActionDTO{
				Index:       action.Index,
				Title:       action.Title,
				NounPhrase:  action.NounPhrase,
				Description: action.Description,
			})
		}
		dtos = append(dtos, dto)
	}
	if warnings == nil {
		warnings = []string{}
	}
	s.writeJSON(w, http.StatusOK, shellAppsResponse{Apps: dtos, Warnings: warnings})
}

// shellInstallPackageResponse is the body of POST /shell/api/packages/install.
type shellInstallPackageResponse struct {
	PackageID  string `json:"packageId"`
	AppID      string `json:"appId"`
	AppVersion uint32 `json:"appVersion"`
	Unchanged  bool   `json:"unchanged"`
}

// parseShellBoolQuery reads an optional boolean query parameter. A missing
// parameter is false; anything strconv.ParseBool rejects is invalid.
func parseShellBoolQuery(req *http.Request, name string) (bool, error) {
	raw := req.URL.Query().Get(name)
	if raw == "" {
		return false, nil
	}
	return strconv.ParseBool(raw)
}

// handleShellInstallPackage implements POST /shell/api/packages/install
// (M12-07 R1): upload an .spk as the raw request body with `global` and
// `force` as query parameters, run the shared install pipeline and return the
// installed package summary. The response never carries an unpack temp path.
func (s *server) handleShellInstallPackage(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	global, err := parseShellBoolQuery(req, "global")
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid global flag")
		return
	}
	force, err := parseShellBoolQuery(req, "force")
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid force flag")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell install package: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not install package")
		return
	}
	role, err := tx.CredentialRole(sess.Credential)
	_ = tx.Rollback()
	if err != nil {
		s.log.Error("shell install package: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not install package")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	if global && !role.Encompasses(types.RoleAdmin) {
		s.writeJSONError(w, http.StatusForbidden,
			"installing an app for everyone requires the admin role")
		return
	}

	// The upload can take far longer than the middleware's ordinary body
	// deadline; grant the package-upload budget once the request is allowed.
	clearDeadline := s.setBodyReadDeadline(w, packageUploadBodyReadTimeout)
	defer clearDeadline()

	// Bound the upload to the same 200 MiB cap as install-by-URL.
	req.Body = http.MaxBytesReader(w, req.Body, installURLMaxSize)
	res, err := s.installPackageFromReader(req.Context(), sess, req.Body, global, force)
	if err != nil {
		var maxErr *http.MaxBytesError
		switch {
		case errors.As(err, &maxErr):
			s.writeJSONError(w, http.StatusRequestEntityTooLarge,
				"package is too large (limit "+strconv.FormatInt(installURLMaxSize, 10)+" bytes)")
		case errors.Is(err, ErrInsufficientRole):
			s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		case errors.Is(err, errInvalidPackage):
			s.log.Warn("shell install package: invalid package", "error", err)
			s.writeJSONError(w, http.StatusBadRequest, errInvalidPackage.Error())
		case errors.Is(err, errUnsupportedAPIVersion):
			s.writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			s.log.Error("shell install package: install failed", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not install package")
		}
		return
	}

	appVersion := uint32(0)
	if capnp.Struct(res.dbPkg.Manifest).IsValid() {
		appVersion = res.dbPkg.Manifest.AppVersion()
	}
	s.writeJSON(w, http.StatusOK, shellInstallPackageResponse{
		PackageID:  string(res.pkgID),
		AppID:      res.dbPkg.AppID,
		AppVersion: appVersion,
		Unchanged:  res.unchanged,
	})
}

// shellUninstallPackageResponse is the body of
// POST /shell/api/packages/{id}/uninstall. Intentional refusals are 200 with
// ok=false and a user-facing reason, matching the capnp UninstallPackage
// result, so the Apps page can show the message inline.
type shellUninstallPackageResponse struct {
	Ok     bool   `json:"ok"`
	Reason string `json:"reason"`
}

// handleShellUninstallPackage implements POST /shell/api/packages/{id}/uninstall
// (M12-07 R1): run the same role/account resolution and uninstallPackage rules
// as UserSession.uninstallPackage, commit, then remove the package directory.
func (s *server) handleShellUninstallPackage(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	pkgID := types.ID[database.Package](mux.Vars(req)["id"])

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell uninstall package: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not uninstall package")
		return
	}
	defer tx.Rollback()

	accountID, err := tx.CredentialAccount(sess.Credential)
	if err != nil {
		s.log.Error("shell uninstall package: reading account id", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not uninstall package")
		return
	}
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell uninstall package: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not uninstall package")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSON(w, http.StatusOK, shellUninstallPackageResponse{
			Ok:     false,
			Reason: ErrInsufficientRole.Error(),
		})
		return
	}

	pkg, reason, err := s.uninstallPackage(tx, role, accountID, pkgID)
	if err != nil {
		s.log.Error("shell uninstall package: uninstalling package",
			"pkg", pkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not uninstall package")
		return
	}
	if reason != "" {
		s.writeJSON(w, http.StatusOK, shellUninstallPackageResponse{
			Ok:     false,
			Reason: reason,
		})
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell uninstall package: committing", "pkg", pkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not uninstall package")
		return
	}
	s.removePackageDir(pkg.ID)
	s.writeJSON(w, http.StatusOK, shellUninstallPackageResponse{
		Ok:     true,
		Reason: "",
	})
}
