package servermain

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	grainagent "zenhack.net/go/tempest/internal/capnp/grain-agent"
	"zenhack.net/go/tempest/internal/common/appinfo"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/util/exn"
)

// Shell bridge grain endpoints (M12-04).
//
// GET /shell/api/grains is the authenticated replacement for the wasm
// shell's keyring capability sync: one snapshot of the caller's live and
// trashed grains with fresh grain session tokens. The lifecycle endpoints
// below run the same authorization and state transitions as the capnp
// UiView.Controller methods by sharing their helpers, not by copying them.

// shellViewInfoPermissionDTO is one app permission definition in the shell
// snapshot. The text fields are the app's default text, as the wasm shell's
// viewInfoToModel resolves them.
type shellViewInfoPermissionDTO struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Obsolete    bool   `json:"obsolete"`
}

// shellViewInfoRoleDTO is one app role definition in the shell snapshot.
type shellViewInfoRoleDTO struct {
	Title       string `json:"title"`
	VerbPhrase  string `json:"verbPhrase"`
	Description string `json:"description"`
	Permissions []bool `json:"permissions"`
	Default     bool   `json:"default"`
	Obsolete    bool   `json:"obsolete"`
}

// shellViewInfoDTO is the plain copy of a grain's cached ViewInfo.
type shellViewInfoDTO struct {
	Permissions []shellViewInfoPermissionDTO `json:"permissions"`
	Roles       []shellViewInfoRoleDTO       `json:"roles"`
}

// shellGrainDTO is one grain in the shell snapshot (and the response of the
// create endpoint). SessionToken is a bearer credential for the grain iframe:
// never log it and never return it from any other endpoint.
type shellGrainDTO struct {
	ID               string           `json:"id"`
	Title            string           `json:"title"`
	SessionToken     string           `json:"sessionToken"`
	Subdomain        string           `json:"subdomain"`
	ViewInfoKnown    bool             `json:"viewInfoKnown"`
	ViewInfo         shellViewInfoDTO `json:"viewInfo"`
	AppVersion       uint32           `json:"appVersion"`
	UpdateAvailable  bool             `json:"updateAvailable"`
	UpdateAppVersion uint32           `json:"updateAppVersion"`
	UpdateUpgradable bool             `json:"updateUpgradable"`
	Sleeping         bool             `json:"sleeping"`
	Running          bool             `json:"running"`
	// Owned is true when the requesting account owns the grain (not just a
	// shared grant). The offer modal uses it to list valid target grains
	// for a cross-grain attachment (M17-13). Never exposes the owner id.
	Owned bool `json:"owned"`
}

type shellGrainsResponse struct {
	Grains  []shellGrainDTO `json:"grains"`
	Trashed []shellGrainDTO `json:"trashed"`
	Views   []shellViewDTO  `json:"views"`
}

// shellViewDTO is one live view entry in the shell snapshot (M17-18 R1):
// either a grain's root view (viewId == grainId, empty session ViewID) or a
// saved non-root view (viewId is the caller's keyring entry id). SessionToken
// is a bearer credential for the view iframe: never log it. SharingScope is
// always "grain" because sharing remains grain-level (M17-18 R3).
type shellViewDTO struct {
	ViewID       string `json:"viewId"`
	GrainID      string `json:"grainId"`
	Title        string `json:"title"`
	IsRoot       bool   `json:"isRoot"`
	AppID        string `json:"appId"`
	IconURL      string `json:"iconUrl"`
	Permissions  []bool `json:"permissions"`
	SharingScope string `json:"sharingScope"`
	SessionToken string `json:"sessionToken"`
}

// shellIconURL builds the grain icon URL from an app id (preferred) or a
// package id (legacy packages have an empty appId). Empty when neither is
// known.
func shellIconURL(appID string, packageID types.ID[database.Package]) string {
	key := appID
	if key == "" {
		key = string(packageID)
	}
	if key == "" {
		return ""
	}
	return "/app-icon/" + url.PathEscape(key) + "/" + appinfo.IconGrain
}

// shellViewDTOs builds the per-view snapshot entries (M17-18 R1) from the
// caller's live grains (liveDTOs, already sorted by grain title then id) and
// the account's keyring rows (ViewsForAccount). Each grain emits its root view
// first, then its non-root saved views sorted by title then view id. A grain
// visible only through a named grant (no keyring row) gets a synthetic root.
func (s *server) shellViewDTOs(
	tx database.Tx,
	sess session.UserSession,
	accountID types.AccountID,
	liveDTOs []shellGrainDTO,
	viewRows []database.KeyringView,
) ([]shellViewDTO, error) {
	byGrain := make(map[types.GrainID][]database.KeyringView)
	for _, view := range viewRows {
		byGrain[view.GrainID] = append(byGrain[view.GrainID], view)
	}
	out := make([]shellViewDTO, 0, len(liveDTOs))
	for _, dto := range liveDTOs {
		grainID := types.GrainID(dto.ID)
		appID, _, packageID, appErr := tx.GrainAppInfo(grainID)
		if appErr != nil {
			s.log.Warn("shell views: reading grain app info",
				"grain", grainID, "error", appErr)
			appID = ""
			packageID = ""
		}
		iconURL := shellIconURL(appID, packageID)

		rows := byGrain[grainID]
		var root *database.KeyringView
		var nonRoot []database.KeyringView
		for i := range rows {
			if rows[i].IsRoot {
				if root == nil {
					root = &rows[i]
				}
			} else {
				nonRoot = append(nonRoot, rows[i])
			}
		}
		slices.SortFunc(nonRoot, func(a, b database.KeyringView) int {
			if c := strings.Compare(a.Title, b.Title); c != 0 {
				return c
			}
			return strings.Compare(string(a.ID), string(b.ID))
		})

		emit := func(viewID, title, tokenViewID string, isRoot bool, perms []bool) error {
			token, err := session.GrainSession{
				GrainID:   grainID,
				ViewID:    tokenViewID,
				SessionID: sess.SessionID,
				AccountID: string(accountID),
			}.Seal(s.sessionStore)
			if err != nil {
				return err
			}
			copied := make([]bool, len(perms))
			copy(copied, perms)
			out = append(out, shellViewDTO{
				ViewID:       viewID,
				GrainID:      string(grainID),
				Title:        title,
				IsRoot:       isRoot,
				AppID:        appID,
				IconURL:      iconURL,
				Permissions:  copied,
				SharingScope: "grain",
				SessionToken: token,
			})
			return nil
		}

		if root != nil {
			if err := emit(string(grainID), root.Title, "", true, root.Permissions); err != nil {
				return nil, err
			}
		} else {
			// Grant-only grain (or a grain with only saved views): synthesize
			// the root row and use the account's live grant permissions sized
			// to the cached ViewInfo permission count.
			n := len(dto.ViewInfo.Permissions)
			if !dto.ViewInfoKnown {
				if viewInfo, ok, err := tx.GrainViewInfo(grainID); err == nil && ok {
					if defs, err := viewInfo.Permissions(); err == nil {
						n = defs.Len()
					}
				}
			}
			perms, err := resolvePermissions(tx, accountID, grainID, n)
			if err != nil {
				s.log.Warn("shell views: resolving grant permissions",
					"grain", grainID, "error", err)
				perms = []bool{}
			}
			if err := emit(dto.ID, dto.Title, "", true, perms); err != nil {
				return nil, err
			}
		}
		for _, view := range nonRoot {
			if err := emit(string(view.ID), view.Title, string(view.ID), false, view.Permissions); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// emptyShellViewInfo returns the DTO for a grain whose ViewInfo is not
// cached. The lists are non-nil so the JSON shape is always arrays.
func emptyShellViewInfo() shellViewInfoDTO {
	return shellViewInfoDTO{
		Permissions: []shellViewInfoPermissionDTO{},
		Roles:       []shellViewInfoRoleDTO{},
	}
}

// shellViewInfoFromCapnp copies a capnp ViewInfo into plain Go values while
// the message that carries it is still alive. matchRequests are omitted: the
// JS shell does not match powerbox descriptors (matching is server-side).
func shellViewInfoFromCapnp(viewInfo grain.UiView_ViewInfo) (shellViewInfoDTO, error) {
	ret := emptyShellViewInfo()

	perms, err := viewInfo.Permissions()
	if err != nil {
		return shellViewInfoDTO{}, err
	}
	ret.Permissions = make([]shellViewInfoPermissionDTO, perms.Len())
	for i := 0; i < perms.Len(); i++ {
		def := perms.At(i)
		perm := shellViewInfoPermissionDTO{Obsolete: def.Obsolete()}
		if perm.Name, err = def.Name(); err != nil {
			return shellViewInfoDTO{}, err
		}
		if perm.Title, err = localizedDefaultText(def.Title); err != nil {
			return shellViewInfoDTO{}, err
		}
		if perm.Description, err = localizedDefaultText(def.Description); err != nil {
			return shellViewInfoDTO{}, err
		}
		ret.Permissions[i] = perm
	}

	roles, err := viewInfo.Roles()
	if err != nil {
		return shellViewInfoDTO{}, err
	}
	ret.Roles = make([]shellViewInfoRoleDTO, roles.Len())
	for i := 0; i < roles.Len(); i++ {
		def := roles.At(i)
		role := shellViewInfoRoleDTO{
			Default:  def.Default(),
			Obsolete: def.Obsolete(),
		}
		if role.Title, err = localizedDefaultText(def.Title); err != nil {
			return shellViewInfoDTO{}, err
		}
		if role.VerbPhrase, err = localizedDefaultText(def.VerbPhrase); err != nil {
			return shellViewInfoDTO{}, err
		}
		if role.Description, err = localizedDefaultText(def.Description); err != nil {
			return shellViewInfoDTO{}, err
		}
		permList, err := def.Permissions()
		if err != nil {
			return shellViewInfoDTO{}, err
		}
		role.Permissions = make([]bool, permList.Len())
		for j := range role.Permissions {
			role.Permissions[j] = permList.At(j)
		}
		ret.Roles[i] = role
	}

	return ret, nil
}

// shellGrainDTOs builds the snapshot entries for one keyring list. It must run
// inside the read transaction that produced info (reading each grain's cached
// ViewInfo uses the same transaction).
func (s *server) shellGrainDTOs(
	tx database.Tx,
	sess session.UserSession,
	accountID types.AccountID,
	info []database.UiViewInfo,
	updates map[types.GrainID]database.GrainUpdate,
) ([]shellGrainDTO, error) {
	out := make([]shellGrainDTO, 0, len(info))
	for _, uiViewInfo := range info {
		id := uiViewInfo.Grain.ID
		token, err := session.GrainSession{
			GrainID:   id,
			SessionID: sess.SessionID,
			AccountID: string(accountID),
		}.Seal(s.sessionStore)
		if err != nil {
			return nil, err
		}
		dto := shellGrainDTO{
			ID:           string(id),
			Title:        uiViewInfo.Grain.Title,
			SessionToken: token,
			Subdomain:    string(id),
			ViewInfo:     emptyShellViewInfo(),
		}
		if owner, ownerErr := tx.GrainOwner(id); ownerErr == nil && owner == accountID {
			dto.Owned = true
		}
		dto.Sleeping, dto.Running = s.grainRuntimeState(id)
		viewInfo, ok, err := tx.GrainViewInfo(id)
		switch {
		case err != nil:
			// Do not fail the whole snapshot: a grain with an unreadable
			// cache is still listed, just without ViewInfo, matching the
			// capnp path's viewInfoKnown=false outcome.
			s.log.Warn("shell grains: reading cached ViewInfo",
				"grain", id, "error", err)
		case ok:
			converted, err := shellViewInfoFromCapnp(viewInfo)
			if err != nil {
				s.log.Warn("shell grains: decoding cached ViewInfo",
					"grain", id, "error", err)
			} else {
				dto.ViewInfoKnown = true
				dto.ViewInfo = converted
			}
		}
		if update, ok := updates[id]; ok {
			dto.AppVersion = update.FromVersion
			dto.UpdateAvailable = true
			dto.UpdateAppVersion = update.ToVersion
			dto.UpdateUpgradable = update.Upgradable
		}
		out = append(out, dto)
	}
	slices.SortFunc(out, func(a, b shellGrainDTO) int {
		if c := strings.Compare(a.Title, b.Title); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

// handleShellGrains implements GET /shell/api/grains (M12-04 R1): the
// caller's live and trashed grain lists as plain DTOs, with update state from
// one bulk UpdatableGrains query and a fresh grain session token per grain.
func (s *server) handleShellGrains(w http.ResponseWriter, req *http.Request) {
	sess, accountID := shellSession(req)
	ctx := req.Context()
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		s.log.Error("shell grains: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	defer tx.Rollback()

	keyring := tx.AccountKeyring(accountID)
	live, err := keyring.AllUiViews()
	if err != nil {
		s.log.Error("shell grains: listing keyring", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	trashed, err := keyring.AllTrashedViews()
	if err != nil {
		s.log.Error("shell grains: listing trash", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	updates, err := tx.UpdatableGrains(accountID)
	if err != nil {
		s.log.Error("shell grains: listing updates", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	updatesByGrain := make(map[types.GrainID]database.GrainUpdate, len(updates))
	for _, update := range updates {
		updatesByGrain[update.GrainID] = update
	}

	liveDTOs, err := s.shellGrainDTOs(tx, sess, accountID, live, updatesByGrain)
	if err != nil {
		s.log.Error("shell grains: building snapshot", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	viewRows, err := keyring.ViewsForAccount()
	if err != nil {
		s.log.Error("shell grains: listing views", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	viewDTOs, err := s.shellViewDTOs(tx, sess, accountID, liveDTOs, viewRows)
	if err != nil {
		s.log.Error("shell grains: building view snapshot", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	trashedDTOs, err := s.shellGrainDTOs(tx, sess, accountID, trashed, updatesByGrain)
	if err != nil {
		s.log.Error("shell grains: building trash snapshot", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	s.writeJSON(w, http.StatusOK, shellGrainsResponse{
		Grains:  liveDTOs,
		Trashed: trashedDTOs,
		Views:   viewDTOs,
	})
}

// errInvalidActionIndex is the shared refusal for a package action index that
// does not exist in the manifest.
var errInvalidActionIndex = errors.New("actionIndex out of bounds")

// createGrainFromPackage is the shared implementation of pkgController.Create
// and POST /shell/api/grains (M12-04 R1). It runs the caller's role and
// package-visibility checks, creates the sandbox directory and database row,
// allocates the filesystem project quota, starts the container and caches the
// app's ViewInfo. into, when valid, is the capnp result view to fill.
func (s *server) createGrainFromPackage(
	ctx context.Context,
	sess session.UserSession,
	pkg database.Package,
	actionIndex uint32,
	title string,
	into external.UiView,
) (shellGrainDTO, error) {
	var dto shellGrainDTO
	err := exn.Try0(func(th exn.Thrower) {
		actions, err := pkg.Manifest.Actions()
		exn.WrapThrow(th, "getting actions", err)
		if actionIndex >= uint32(actions.Len()) {
			th(errInvalidActionIndex)
		}
		grainID := newGrainID()

		// Read the disk-quota default before opening the transaction: the
		// layered settings source queries the database itself (M6-05b).
		diskQuotaDefault := diskQuotaSetting(s.settings, s.log)
		diskQuotaAvailable := projectQuotaAvailable(s.grainsDir())
		var projectID int64

		tx, err := s.db.BeginWriteTx(ctx)
		exn.WrapThrow(th, "creating database transaction", err)
		defer tx.Rollback()

		accountID, err := tx.CredentialAccount(sess.Credential)
		exn.WrapThrow(th, "getting account id", err)
		role, err := tx.CredentialRole(sess.Credential)
		exn.WrapThrow(th, "getting role", err)
		if !role.Encompasses(types.RoleUser) {
			th(ErrInsufficientRole)
		}
		// The package capability may be held from an earlier session, or
		// copied by a caller, so list filtering alone is not an access check.
		// Admit only the owner's package, a global package, or an admin.
		if !packageAccessibleTo(role, accountID, pkg) {
			th(ErrInsufficientRole)
		}

		err = os.MkdirAll(
			filepath.Join(s.grainsDir(), string(grainID), "sandbox"),
			0770,
		)
		exn.WrapThrow(th, "creating grain sandbox directory", err)
		err = tx.AddGrain(database.NewGrain{
			GrainID: grainID,
			PkgID:   pkg.ID,
			Title:   title,
			OwnerID: accountID,
		})
		exn.WrapThrow(th, "creating grain in database", err)
		if diskQuotaAvailable {
			projectID, err = tx.AllocateGrainProjectID(grainID)
			exn.WrapThrow(th, "allocating grain project id", err)
		}

		startArg, err := exn.Try(func(throw exn.Thrower) string {
			_, seg := capnp.NewSingleSegmentMessage(nil)
			launchCmd, err := grainagent.NewRootLaunchCommand(seg)
			throw(err)
			launchCmd.SetInitGrain(actionIndex)
			return base64.StdEncoding.EncodeToString(seg.Data())
		})
		exn.WrapThrow(th, "encoding LaunchCommand", err)

		sessionToken, err := session.GrainSession{
			GrainID:   grainID,
			SessionID: sess.SessionID,
			AccountID: string(accountID),
		}.Seal(s.sessionStore)
		exn.WrapThrow(th, "creating grain session token", err)

		if into.IsValid() {
			th(into.SetTitle(title))
			th(into.SetSubdomain(string(grainID)))
			th(into.SetSessionToken(sessionToken))
			th(into.SetController(external.UiView_Controller_ServerToClient(uiViewControllerImpl{
				GrainID: grainID,
				Session: sess,
				DB:      s.db,
				Server:  s,
			})))
		}

		exn.WrapThrow(th, "committing database transaction", tx.Commit())

		// Assign the filesystem project quota to the new directory (M6-05b
		// R1). Non-fatal: without it the periodic size check still enforces
		// the quota, and the next pass retries the assignment.
		if projectID != 0 {
			if err := applyProjectQuota(s.grainSandboxDir(grainID), uint32(projectID), diskQuotaDefault, true); err != nil {
				s.log.Warn("grain created but its project quota could not be assigned",
					"grain", grainID, "projectId", projectID, "error", err)
			}
		}

		// TODO: maybe change container.Command so it can take tx instead of a DB?
		// But probably we shouldn't do the actual spawning in a tx anyway.
		var start containerStarter
		s.state.With(func(state *serverState) {
			start = state.startContainer
			if start == nil {
				start = state.containers.Start
			}
		})
		c, err := start(context.TODO(), s.log, s.db, grainID, []string{startArg})
		exn.WrapThrow(th, "starting container", err)
		// Track the container so lifecycle operations (restart, trash,
		// purge) can stop it; ContainerSet.Start already records its
		// own, this covers an injected test factory.
		s.state.With(func(st *serverState) {
			if _, ok := st.containers.containersByGrainID[grainID]; !ok {
				st.containers.containersByGrainID[grainID] = c
			}
		})
		s.markGrainRunning(grainID)

		dto = shellGrainDTO{
			ID:           string(grainID),
			Title:        title,
			SessionToken: sessionToken,
			Subdomain:    string(grainID),
			ViewInfo:     emptyShellViewInfo(),
			Running:      true,
			Owned:        true,
		}

		// Cache the app's ViewInfo now, so the share dialog can show the
		// app's permissions before the grain has been opened once. This is
		// deliberately not fatal: the grain exists and its container is
		// running, and getWebSession retries the write on the first web
		// request. Failing here would report an error for a grain that was
		// in fact created.
		mainView := grain.MainView(c.Bootstrap.AddRef())
		defer mainView.Release()
		viewInfo, known, err := cacheGrainViewInfo(ctx, s.db, grainID, mainView, into)
		if err != nil {
			s.log.Warn(
				"grain created but its ViewInfo could not be cached",
				"grain", grainID,
				"error", err,
			)
		} else {
			dto.ViewInfoKnown = known
			dto.ViewInfo = viewInfo
		}
	})
	if err != nil {
		return shellGrainDTO{}, err
	}
	return dto, nil
}

type shellCreateGrainRequest struct {
	PkgID       string `json:"pkgId"`
	ActionIndex uint32 `json:"actionIndex"`
}

// handleShellCreateGrain implements POST /shell/api/grains (M12-04 R1): create
// a grain from an installed package action. The title is computed server-side
// from the manifest and the request locale, the same text the wasm shell used.
func (s *server) handleShellCreateGrain(w http.ResponseWriter, req *http.Request) {
	sess, accountID := shellSession(req)

	var payload shellCreateGrainRequest
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if payload.PkgID == "" {
		s.writeJSONError(w, http.StatusBadRequest, "pkgId is required")
		return
	}

	ctx := req.Context()
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		s.log.Error("shell create grain: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	defer tx.Rollback()

	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell create grain: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}

	pkg, ready, err := tx.PackageByID(types.ID[database.Package](payload.PkgID))
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, database.ErrNoSuchPackage) {
		s.writeJSONError(w, http.StatusNotFound, "no such package")
		return
	}
	if err != nil {
		s.log.Error("shell create grain: reading package",
			"pkg", payload.PkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	if !packageAccessibleTo(role, accountID, pkg) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	if !ready {
		s.writeJSONError(w, http.StatusConflict, "package is not ready")
		return
	}

	actions, err := pkg.Manifest.Actions()
	if err != nil {
		s.log.Error("shell create grain: reading manifest actions",
			"pkg", payload.PkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	if uint64(payload.ActionIndex) >= uint64(actions.Len()) {
		s.writeJSONError(w, http.StatusBadRequest, errInvalidActionIndex.Error())
		return
	}
	appTitle, err := localizedDefaultText(pkg.Manifest.AppTitle)
	if err != nil {
		s.log.Error("shell create grain: reading app title",
			"pkg", payload.PkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	nounPhrase, err := localizedDefaultText(actions.At(int(payload.ActionIndex)).NounPhrase)
	if err != nil {
		s.log.Error("shell create grain: reading action noun phrase",
			"pkg", payload.PkgID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create grain")
		return
	}
	title := requestL10N(req).T("grains.untitled", appTitle, nounPhrase)
	// Release the read transaction before the shared helper opens its own.
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		s.log.Error("shell create grain: rolling back read", "error", err)
	}

	dto, err := s.createGrainFromPackage(ctx, sess, pkg, payload.ActionIndex, title, external.UiView{})
	if err != nil {
		status, message := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell create grain: creating grain", "error", err)
		}
		s.writeJSONError(w, status, message)
		return
	}
	s.writeJSON(w, http.StatusOK, dto)
}

// shellErrorStatus maps the shared grain sentinel errors to the bridge's
// status contract (M12-04 Design). Unexpected errors are logged by the caller
// and reported generically, never echoed.
func shellErrorStatus(err error) (int, string) {
	var outside *OutsideCollaborationError
	if errors.As(err, &outside) {
		return http.StatusForbidden, outside.Error()
	}
	switch {
	case errors.Is(err, ErrInvalidTitle):
		return http.StatusBadRequest, ErrInvalidTitle.Error()
	case errors.Is(err, ErrInsufficientRole):
		return http.StatusForbidden, ErrInsufficientRole.Error()
	case errors.Is(err, ErrNoAccess):
		return http.StatusForbidden, ErrNoAccess.Error()
	case errors.Is(err, ErrNotGrainOwner):
		return http.StatusForbidden, ErrNotGrainOwner.Error()
	case errors.Is(err, ErrEmptySharingTokenPermissions):
		return http.StatusBadRequest, ErrEmptySharingTokenPermissions.Error()
	case errors.Is(err, ErrVisitorCannotShare):
		return http.StatusForbidden, ErrVisitorCannotShare.Error()
	case errors.Is(err, ErrSharingLinkInvalid):
		return http.StatusNotFound, ErrSharingLinkInvalid.Error()
	case errors.Is(err, ErrNotLoggedIn):
		return http.StatusUnauthorized, ErrNotLoggedIn.Error()
	case errors.Is(err, database.ErrNoSuchAccount):
		return http.StatusNotFound, err.Error()
	case errors.Is(err, database.ErrNoSuchGrain):
		return http.StatusNotFound, "no such grain"
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "no such grain"
	case errors.Is(err, database.ErrNoSuchPackage):
		return http.StatusNotFound, "no such package"
	case errors.Is(err, database.ErrNoSuchView):
		return http.StatusNotFound, "no such view"
	case errors.Is(err, database.ErrCannotRenameRootView):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, database.ErrCannotRemoveRootView):
		return http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrGrainTrashed):
		return http.StatusConflict, ErrGrainTrashed.Error()
	default:
		return http.StatusInternalServerError, "internal error"
	}
}

type shellRenameGrainRequest struct {
	Title string `json:"title"`
}

// handleShellRenameGrain implements POST /shell/api/grains/{id}/rename
// (M12-04 R1). It shares renameGrain with the capnp controller: the title is
// trimmed and validated, the caller must own the grain or be an admin, and no
// session token or container state is touched (a rename must not reload the
// iframe).
func (s *server) handleShellRenameGrain(w http.ResponseWriter, req *http.Request) {
	sess, _ := shellSession(req)
	id := types.GrainID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	}

	var payload shellRenameGrainRequest
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("shell rename: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not rename grain")
		return
	}
	defer tx.Rollback()
	if err := renameGrain(tx, sess.Credential, id, payload.Title); err != nil {
		status, message := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell rename: renaming grain", "grain", id, "error", err)
		}
		s.writeJSONError(w, status, message)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell rename: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not rename grain")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{
		"id":    string(id),
		"title": strings.TrimSpace(payload.Title),
	})
}

// shellLifecycleAction reads the guarded session and grain id for the grain
// lifecycle POST handlers. action runs the same controller code as the capnp
// method and returns its error; success answers {"ok":true}.
func (s *server) shellLifecycleAction(
	w http.ResponseWriter,
	req *http.Request,
	action func(sess session.UserSession, id types.GrainID) error,
) {
	sess, _ := shellSession(req)
	id := types.GrainID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	}
	if err := action(sess, id); err != nil {
		status, message := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell grain lifecycle action", "grain", id, "error", err)
		}
		s.writeJSONError(w, status, message)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// shellGrainController builds the controller the bridge lifecycle handlers
// use: it carries the caller's session and the running server, so the
// post-commit side effects (container stop, purge, backup) match the capnp
// methods.
func (s *server) shellGrainController(sess session.UserSession, id types.GrainID) uiViewControllerImpl {
	return uiViewControllerImpl{
		GrainID: id,
		Session: sess,
		DB:      s.db,
		Server:  s,
	}
}

// handleShellTrashGrain implements POST /shell/api/grains/{id}/trash.
func (s *server) handleShellTrashGrain(w http.ResponseWriter, req *http.Request) {
	s.shellLifecycleAction(w, req, func(sess session.UserSession, id types.GrainID) error {
		return s.shellGrainController(sess, id).Trash(req.Context(), external.UiView_Controller_trash{})
	})
}

// handleShellRestoreGrain implements POST /shell/api/grains/{id}/restore.
func (s *server) handleShellRestoreGrain(w http.ResponseWriter, req *http.Request) {
	s.shellLifecycleAction(w, req, func(sess session.UserSession, id types.GrainID) error {
		return s.shellGrainController(sess, id).Restore(req.Context(), external.UiView_Controller_restore{})
	})
}

// handleShellDeleteGrain implements POST /shell/api/grains/{id}/delete: the
// controller's DeletePermanently path (authorize, then purgeGrain outside any
// transaction).
func (s *server) handleShellDeleteGrain(w http.ResponseWriter, req *http.Request) {
	s.shellLifecycleAction(w, req, func(sess session.UserSession, id types.GrainID) error {
		return s.shellGrainController(sess, id).DeletePermanently(
			req.Context(), external.UiView_Controller_deletePermanently{},
		)
	})
}

// handleShellRestartGrain implements POST /shell/api/grains/{id}/restart. A
// trashed grain is refused with ErrGrainTrashed (409).
func (s *server) handleShellRestartGrain(w http.ResponseWriter, req *http.Request) {
	s.shellLifecycleAction(w, req, func(sess session.UserSession, id types.GrainID) error {
		return s.shellGrainController(sess, id).Restart(req.Context(), external.UiView_Controller_restart{})
	})
}

type shellUpdateGrainAppResponse struct {
	Ok      bool   `json:"ok"`
	Message string `json:"message"`
}

// handleShellUpdateGrainApp implements POST /shell/api/grains/{id}/update-app.
// Intentional refusals ("already up to date", no app identity, min-upgradable)
// are 200 with ok=false and a user-facing message; authorization and IO
// failures are JSON errors.
func (s *server) handleShellUpdateGrainApp(w http.ResponseWriter, req *http.Request) {
	sess, _ := shellSession(req)
	id := types.GrainID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	}
	updated, message, err := s.shellGrainController(sess, id).updateApp(req.Context())
	if err != nil {
		status, msg := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell update-app", "grain", id, "error", err)
		}
		s.writeJSONError(w, status, msg)
		return
	}
	s.writeJSON(w, http.StatusOK, shellUpdateGrainAppResponse{Ok: updated, Message: message})
}
