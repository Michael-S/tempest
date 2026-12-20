package servermain

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// Shell bridge activity and ongoing-notification endpoints (M12-14).
//
// These handlers adapt the capnp UserSession activity/notification methods to
// JSON: listActivityPage is shared with UserSession.activity, the unread count
// and mark-read calls use the same database methods, and dismissal delegates
// to dismissOngoingNotification (the helper ExternalApi.dismissNotification
// uses). Account ids come from the live session credential, never from the
// request. Only a user-role session has a capnp UserSession, so visitors and
// guests get 403 here too.

type shellActivityEventDTO struct {
	ID         uint64 `json:"id"`
	GrainID    string `json:"grainId"`
	GrainTitle string `json:"grainTitle"`
	Path       string `json:"path"`
	ThreadPath string `json:"threadPath"`
	TypeID     uint16 `json:"typeId"`
	Title      string `json:"title"`
	Body       string `json:"body"`
	Created    uint64 `json:"created"`
	Read       bool   `json:"read"`
}

type shellActivityResponse struct {
	Events []shellActivityEventDTO `json:"events"`
	Next   uint64                  `json:"next"`
	Unread int                     `json:"unread"`
}

type shellMarkActivityReadRequest struct {
	IDs []int64 `json:"ids"`
}

type shellMarkActivityReadResponse struct {
	Unread int `json:"unread"`
}

type shellNotificationDTO struct {
	ID         string `json:"id"`
	GrainID    string `json:"grainId"`
	GrainTitle string `json:"grainTitle"`
	Caption    string `json:"caption"`
	Created    uint64 `json:"created"`
}

type shellNotificationsResponse struct {
	Notifications []shellNotificationDTO `json:"notifications"`
}

// requireShellUserRole checks the session credential's role on tx and writes
// the bridge's 403 JSON for a visitor/guest, mirroring the capnp rule that
// only a user-role session gets a UserSession.
func (s *server) requireShellUserRole(
	w http.ResponseWriter,
	sess session.UserSession,
	tx database.Tx,
	action, failureMessage string,
) bool {
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell "+action+": reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, failureMessage)
		return false
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return false
	}
	return true
}

// handleShellActivity implements GET /shell/api/activity?since=<uint64>.
func (s *server) handleShellActivity(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	var since uint64
	if raw := req.URL.Query().Get("since"); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || v > uint64(1<<63-1) {
			s.writeJSONError(w, http.StatusBadRequest, "since must be a non-negative integer")
			return
		}
		since = v
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell activity: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list activity")
		return
	}
	defer tx.Rollback()
	if !s.requireShellUserRole(w, sess, tx, "activity", "could not list activity") {
		return
	}
	entries, next, err := listActivityPage(tx, accountID, int64(since))
	if err != nil {
		s.log.Error("shell activity: listing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list activity")
		return
	}
	unread, err := tx.UnreadActivityCount(accountID)
	if err != nil {
		s.log.Error("shell activity: unread count", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list activity")
		return
	}
	out := make([]shellActivityEventDTO, 0, len(entries))
	for _, e := range entries {
		out = append(out, shellActivityEventDTO{
			ID:         uint64(e.ID),
			GrainID:    string(e.GrainID),
			GrainTitle: e.GrainTitle,
			Path:       e.Path,
			ThreadPath: e.ThreadPath,
			TypeID:     e.TypeID,
			Title:      e.Title,
			Body:       e.Body,
			Created:    uint64(e.CreatedAt.Unix()),
			Read:       !e.ReadAt.IsZero(),
		})
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell activity: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list activity")
		return
	}
	s.writeJSON(w, http.StatusOK, shellActivityResponse{
		Events: out,
		Next:   next,
		Unread: unread,
	})
}

// handleShellMarkActivityRead implements POST /shell/api/activity/read with
// body {"ids":[0,1]}. It marks only the caller's rows and returns the
// recomputed unread count.
func (s *server) handleShellMarkActivityRead(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	var payload shellMarkActivityReadRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell mark activity read: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not mark activity read")
		return
	}
	defer tx.Rollback()
	if !s.requireShellUserRole(w, sess, tx, "mark activity read", "could not mark activity read") {
		return
	}
	if _, err := tx.MarkActivityRead(accountID, payload.IDs, time.Now()); err != nil {
		s.log.Error("shell mark activity read: marking", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not mark activity read")
		return
	}
	unread, err := tx.UnreadActivityCount(accountID)
	if err != nil {
		s.log.Error("shell mark activity read: unread count", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not mark activity read")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell mark activity read: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not mark activity read")
		return
	}
	s.writeJSON(w, http.StatusOK, shellMarkActivityReadResponse{Unread: unread})
}

// handleShellNotifications implements GET /shell/api/notifications.
func (s *server) handleShellNotifications(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell notifications: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list notifications")
		return
	}
	defer tx.Rollback()
	if !s.requireShellUserRole(w, sess, tx, "notifications", "could not list notifications") {
		return
	}
	rows, err := tx.OngoingNotificationsForAccount(accountID)
	if err != nil {
		s.log.Error("shell notifications: listing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list notifications")
		return
	}
	out := make([]shellNotificationDTO, 0, len(rows))
	for _, n := range rows {
		var created uint64
		if !n.CreatedAt.IsZero() {
			created = uint64(n.CreatedAt.Unix())
		}
		out = append(out, shellNotificationDTO{
			ID:         n.ID,
			GrainID:    string(n.GrainID),
			GrainTitle: n.GrainTitle,
			Caption:    n.Caption,
			Created:    created,
		})
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell notifications: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list notifications")
		return
	}
	s.writeJSON(w, http.StatusOK, shellNotificationsResponse{Notifications: out})
}

// handleShellDismissNotification implements
// POST /shell/api/notifications/{id}/dismiss. It runs the shared dismissal
// helper, so the result is 200 {} for owned, unknown, foreign and
// already-ended ids alike, and only an owned row releases the stay-awake
// handle.
func (s *server) handleShellDismissNotification(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := mux.Vars(req)["id"]
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such notification")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell dismiss notification: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not dismiss notification")
		return
	}
	roleOK := s.requireShellUserRole(w, sess, tx, "dismiss notification", "could not dismiss notification")
	_ = tx.Rollback()
	if !roleOK {
		return
	}

	if err := dismissOngoingNotification(req.Context(), s, sess.Credential, id); err != nil {
		s.log.Error("shell dismiss notification", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not dismiss notification")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{})
}
