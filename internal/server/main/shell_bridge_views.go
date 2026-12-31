package servermain

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Shell bridge per-view mutation endpoints (M17-18 R2).
//
// A saved view belongs to the caller's keyring: renaming changes only this
// account's viewTitle and dropping removes only this account's keyring entry
// and its userkeyring sturdyRef. Neither touches the grain row, its container
// or another account's rows. Root views are refused: their lifecycle is the
// grain's own rename/trash/delete path.

// authorizeShellView resolves id in the caller's keyring and re-checks live
// grain access. It writes the error response and returns ok=false when the
// view is unknown/foreign/dropped (404), is the root view (400 with rootErr),
// or the account no longer has live access to the grain (403). The returned
// view is only valid while tx is open.
func (s *server) authorizeShellView(
	w http.ResponseWriter,
	tx database.Tx,
	accountID types.AccountID,
	id types.ViewID,
	rootErr error,
) (database.KeyringView, bool) {
	view, found, err := tx.AccountKeyring(accountID).View(id)
	if err != nil {
		s.log.Error("shell view: reading keyring view", "view", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "internal error")
		return database.KeyringView{}, false
	}
	if !found {
		s.writeJSONError(w, http.StatusNotFound, "no such view")
		return database.KeyringView{}, false
	}
	if view.IsRoot {
		s.writeJSONError(w, http.StatusBadRequest, rootErr.Error())
		return database.KeyringView{}, false
	}
	n := len(view.Permissions)
	if viewInfo, ok, err := tx.GrainViewInfo(view.GrainID); err == nil && ok {
		if defs, err := viewInfo.Permissions(); err == nil && defs.Len() > n {
			n = defs.Len()
		}
	}
	if n < 1 {
		n = 1
	}
	if _, err := resolvePermissions(tx, accountID, view.GrainID, n); err != nil {
		if errors.Is(err, ErrNoAccess) {
			s.writeJSONError(w, http.StatusForbidden, ErrNoAccess.Error())
			return database.KeyringView{}, false
		}
		s.log.Error("shell view: re-checking grain access",
			"view", id, "grain", view.GrainID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "internal error")
		return database.KeyringView{}, false
	}
	return view, true
}

// handleShellRenameView implements POST /shell/api/views/{id}/rename with a
// JSON body {"title": "..."}. It answers {"viewId", "title"} with the trimmed
// title, matching the grain rename endpoint.
func (s *server) handleShellRenameView(w http.ResponseWriter, req *http.Request) {
	_, accountID := shellSession(req)
	id := types.ViewID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such view")
		return
	}

	var payload shellRenameGrainRequest
	if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("shell rename view: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not rename view")
		return
	}
	defer tx.Rollback()

	if _, ok := s.authorizeShellView(w, tx, accountID, id, database.ErrCannotRenameRootView); !ok {
		return
	}
	title, err := validateGrainTitle(payload.Title)
	if err != nil {
		status, message := shellErrorStatus(err)
		s.writeJSONError(w, status, message)
		return
	}
	if err := tx.AccountKeyring(accountID).RenameView(id, title); err != nil {
		status, message := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell rename view: renaming view", "view", id, "error", err)
		}
		s.writeJSONError(w, status, message)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell rename view: committing", "view", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not rename view")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{
		"viewId": string(id),
		"title":  title,
	})
}

// handleShellDropView implements POST /shell/api/views/{id}/drop. It removes
// only the caller's keyring entry (Keyring.RemoveView) and its userkeyring
// sturdyRef, revokes capabilities tracked for the saved object (M17-16), and
// tells the app MainView.drop only when no reference to the object remains.
func (s *server) handleShellDropView(w http.ResponseWriter, req *http.Request) {
	_, accountID := shellSession(req)
	id := types.ViewID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such view")
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("shell drop view: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not drop view")
		return
	}
	defer tx.Rollback()

	view, ok := s.authorizeShellView(w, tx, accountID, id, database.ErrCannotRemoveRootView)
	if !ok {
		return
	}
	if err := tx.AccountKeyring(accountID).RemoveView(id); err != nil {
		status, message := shellErrorStatus(err)
		if status == http.StatusInternalServerError {
			s.log.Error("shell drop view: removing view", "view", id, "error", err)
		}
		s.writeJSONError(w, status, message)
		return
	}
	remaining, err := tx.CountRefsToObject(view.GrainID, view.ObjectID)
	if err != nil {
		s.log.Error("shell drop view: counting references",
			"view", id, "grain", view.GrainID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not drop view")
		return
	}
	last := remaining == 0
	if err := tx.Commit(); err != nil {
		s.log.Error("shell drop view: committing", "view", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not drop view")
		return
	}

	if key := objectIDKey(view.ObjectID); key != "" {
		s.revokeCapabilities(capFilter{grainID: view.GrainID, objectID: key})
	}
	if last {
		if err := s.notifyDroppedObject(req.Context(), view.GrainID, view.ObjectID); err != nil {
			s.log.Warn("shell drop view: notifying MainView.drop",
				"grain", view.GrainID, "error", err)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
