package servermain

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
)

// Grain standby settings endpoints (M17-11 R1).
//
// GET /grain/{id}/standby reports the grain's per-grain override together with
// the live server-wide defaults and the grain's runtime state. POST stores the
// override (an empty timeout and a null disabled clear that part) and returns
// the same document. Owners and admins may use both; the handlers never start
// or stop a container, so reading the state cannot wake a grain.

// grainStandbyResponse is the owner-facing standby document.
type grainStandbyResponse struct {
	TimeoutSeconds *int64 `json:"timeoutSeconds"`
	Timeout        string `json:"timeout"`
	Disabled       *bool  `json:"disabled"`

	ServerEnabled        bool   `json:"serverEnabled"`
	ServerTimeout        string `json:"serverTimeout"`
	ServerTimeoutSeconds int64  `json:"serverTimeoutSeconds"`

	IsAdmin  bool `json:"isAdmin"`
	Sleeping bool `json:"sleeping"`
}

// grainStandbyUpdateRequest carries the complete override state the grain
// settings panel submits. An empty Timeout clears the timeout override; a nil
// Disabled clears the disabled override.
type grainStandbyUpdateRequest struct {
	Timeout  string `json:"timeout"`
	Disabled *bool  `json:"disabled"`
}

func grainStandbyResponseFor(
	o database.GrainStandbyOverride,
	serverEnabled bool,
	serverTimeout time.Duration,
	isAdmin, sleeping bool,
) grainStandbyResponse {
	resp := grainStandbyResponse{
		TimeoutSeconds:       o.TimeoutSeconds,
		Disabled:             o.Disabled,
		ServerEnabled:        serverEnabled,
		ServerTimeout:        settings.FormatStandbyTimeout(serverTimeout),
		ServerTimeoutSeconds: int64(serverTimeout / time.Second),
		IsAdmin:              isAdmin,
		Sleeping:             sleeping,
	}
	if o.TimeoutSeconds != nil {
		resp.Timeout = settings.FormatStandbyTimeout(time.Duration(*o.TimeoutSeconds) * time.Second)
	}
	return resp
}

// authorizeGrainStandbyTx admits the grain's owner or any admin and reports
// whether the caller is an admin. It returns ErrNoSuchGrain or
// ErrNotGrainOwner when the caller may not touch the grain's standby settings.
func authorizeGrainStandbyTx(tx database.Tx, accountID types.AccountID, grainID types.GrainID) (bool, error) {
	err := requireGrainOwner(tx, accountID, grainID)
	if err == nil {
		return authorizeAdmin(tx, accountID) == nil, nil
	}
	if errors.Is(err, ErrNotGrainOwner) {
		if authorizeAdmin(tx, accountID) == nil {
			return true, nil
		}
		return false, ErrNotGrainOwner
	}
	return false, err
}

func (s *server) writeGrainStandbyError(w http.ResponseWriter, grainID types.GrainID, err error) {
	switch {
	case errors.Is(err, database.ErrNoSuchGrain):
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
	case errors.Is(err, ErrNotGrainOwner):
		s.writeJSONError(w, http.StatusForbidden, "only the grain owner can manage standby settings")
	default:
		s.log.Error("grain standby", "grain", grainID, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load standby settings")
	}
}

func (s *server) loadGrainStandby(
	w http.ResponseWriter,
	req *http.Request,
	grainID types.GrainID,
	accountID types.AccountID,
) (grainStandbyResponse, bool) {
	// Read the live settings before opening the transaction: the layered
	// settings source queries the database itself.
	serverEnabled, serverTimeout := s.standbyServerDefaults()

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("grain standby: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load standby settings")
		return grainStandbyResponse{}, false
	}
	defer tx.Rollback()
	isAdmin, err := authorizeGrainStandbyTx(tx, accountID, grainID)
	if err != nil {
		s.writeGrainStandbyError(w, grainID, err)
		return grainStandbyResponse{}, false
	}
	override, err := tx.GrainStandby(grainID)
	if err != nil {
		s.writeGrainStandbyError(w, grainID, err)
		return grainStandbyResponse{}, false
	}
	sleeping, _ := s.grainRuntimeState(grainID)
	resp := grainStandbyResponseFor(override, serverEnabled, serverTimeout, isAdmin, sleeping)
	tx.Rollback()
	return resp, true
}

// handleGrainStandbyGet implements GET /grain/{id}/standby.
func (s *server) handleGrainStandbyGet(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	resp, ok := s.loadGrainStandby(w, req, grainID, accountID)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, resp)
}

// handleGrainStandbyUpdate implements POST /grain/{id}/standby.
func (s *server) handleGrainStandbyUpdate(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])

	var payload grainStandbyUpdateRequest
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var override database.GrainStandbyOverride
	timeout := payload.Timeout
	if timeout != "" {
		d, err := settings.ParseStandbyOverride(timeout)
		if err != nil {
			s.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		secs := int64(d / time.Second)
		override.TimeoutSeconds = &secs
	}
	override.Disabled = payload.Disabled

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("grain standby: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save standby settings")
		return
	}
	defer tx.Rollback()
	if _, err := authorizeGrainStandbyTx(tx, accountID, grainID); err != nil {
		s.writeGrainStandbyError(w, grainID, err)
		return
	}
	if err := tx.SetGrainStandby(grainID, override); err != nil {
		s.writeGrainStandbyError(w, grainID, err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("grain standby: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save standby settings")
		return
	}

	resp, ok := s.loadGrainStandby(w, req, grainID, accountID)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, resp)
}
