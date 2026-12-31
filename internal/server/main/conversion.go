package servermain

// Guest account conversion and explicit merge (M17-21).
//
// The flow is: a guest clicks "Save your progress" (POST /account/convert-intent)
// which seals a 15-minute intent cookie naming the live guest account. The
// login path carries that guest id (same-site login handlers read the intent
// cookie, redirect providers carry it in the sealed AuthState cookie), and
// after a successful login finishLoginRedirect writes a 15-minute pending
// conversion cookie bound to the target account and redirects to
// /#/account/convert. The shell previews the move with GET /account/conversion
// and confirms or cancels with the matching POSTs. All SQL lives in
// internal/server/database/convert.go.

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// guestSessionAccountID returns the account id behind the request's live
// anonymous session, confirmed against the database, or "" otherwise. It never
// creates an account and never writes to the response.
func (s *server) guestSessionAccountID(req *http.Request) string {
	sess, accountID, err := s.readUserSession(req)
	if err != nil || !sess.IsAnonymous() {
		return ""
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		return ""
	}
	defer tx.Rollback()
	anonymous, err := tx.AccountIsAnonymous(accountID)
	if err != nil || !anonymous {
		return ""
	}
	return string(accountID)
}

// guestConversionIntent returns the guest account id recorded by a valid
// conversion-intent cookie, but only when it matches the request's live guest
// session. A stale, expired or foreign cookie yields "".
func (s *server) guestConversionIntent(req *http.Request) string {
	var intent session.ConvertIntent
	if err := session.ReadCookie(s.sessionStore, req, &intent); err != nil {
		return ""
	}
	if intent.GuestAccountID == "" || intent.IssuedAt <= 0 {
		return ""
	}
	age := time.Since(time.Unix(intent.IssuedAt, 0))
	if age > session.ConversionIntentTTL || age < -time.Minute {
		return ""
	}
	guestID := s.guestSessionAccountID(req)
	if guestID == "" || intent.GuestAccountID != guestID {
		return ""
	}
	return guestID
}

// guestForAuthStart resolves the guest id to carry into a provider state cookie
// at beginAuth/beginFormAuth: a valid conversion intent wins, and ?convert=1 is
// only a hint when the request itself carries a live guest session.
func (s *server) guestForAuthStart(req *http.Request) string {
	if guestID := s.guestConversionIntent(req); guestID != "" {
		return guestID
	}
	if req.URL.Query().Get("convert") == "1" {
		return s.guestSessionAccountID(req)
	}
	return ""
}

// finishLoginRedirect is the single redirect tail of every login handler. It
// clears the conversion-intent cookie, writes a pending conversion cookie when
// a different, still-anonymous guest account exists and the target is enabled,
// and redirects to the shell's confirmation route; otherwise it redirects
// home.
func (s *server) finishLoginRedirect(
	w http.ResponseWriter,
	req *http.Request,
	targetAccountID types.AccountID,
	targetCreated bool,
	guestAccountID string,
) {
	isHTTPS := s.cfg.HTTP.isHTTPS(req)
	session.ClearCookie(w, session.ConvertIntent{}.CookieName(), isHTTPS)

	guestID := types.AccountID(guestAccountID)
	if guestID != "" && guestID != targetAccountID && s.pendingConversionTargetsValid(req, guestID, targetAccountID) {
		pending := session.PendingConversion{
			GuestAccountID:  string(guestID),
			TargetAccountID: string(targetAccountID),
			TargetCreated:   targetCreated,
			IssuedAt:        time.Now().Unix(),
		}
		if err := session.WriteCookieMaxAge(
			s.sessionStore, w, pending, isHTTPS,
			int(session.PendingConversionTTL.Seconds()),
		); err != nil {
			s.log.Error("login: writing pending conversion cookie", "error", err)
		} else {
			http.Redirect(w, req, "/#/account/convert", http.StatusSeeOther)
			return
		}
	}
	http.Redirect(w, req, "/", http.StatusSeeOther)
}

// pendingConversionTargetsValid reports whether the guest is still anonymous
// and the target account still exists and is enabled.
func (s *server) pendingConversionTargetsValid(
	req *http.Request,
	guestID, targetID types.AccountID,
) bool {
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		return false
	}
	defer tx.Rollback()
	anonymous, err := tx.AccountIsAnonymous(guestID)
	if err != nil || !anonymous {
		return false
	}
	disabled, err := tx.AccountDisabled(targetID)
	if err != nil {
		return false
	}
	return !disabled
}

// pendingConversionFromRequest validates the pending conversion cookie against
// the live session account and the 15-minute window.
func (s *server) pendingConversionFromRequest(
	req *http.Request,
	accountID types.AccountID,
) (session.PendingConversion, bool) {
	var pending session.PendingConversion
	if err := session.ReadCookie(s.sessionStore, req, &pending); err != nil {
		return pending, false
	}
	if pending.IssuedAt <= 0 || pending.GuestAccountID == "" || pending.TargetAccountID == "" {
		return pending, false
	}
	age := time.Since(time.Unix(pending.IssuedAt, 0))
	if age > session.PendingConversionTTL || age < -time.Minute {
		return pending, false
	}
	if types.AccountID(pending.TargetAccountID) != accountID {
		return pending, false
	}
	if types.AccountID(pending.GuestAccountID) == accountID {
		return pending, false
	}
	return pending, true
}

// conversionCounts is the counts object of the conversion JSON payload; its
// field names match MergeSummary's JSON names.
type conversionCounts struct {
	Grains               int `json:"grains"`
	KeyringEntries       int `json:"keyringEntries"`
	Grants               int `json:"grants"`
	OrgMembers           int `json:"orgMembers"`
	Packages             int `json:"packages"`
	APITokens            int `json:"apiTokens"`
	Activity             int `json:"activity"`
	OngoingNotifications int `json:"ongoingNotifications"`
	PublishedSites       int `json:"publishedSites"`
	Transfers            int `json:"transfers"`
}

func conversionCountsOf(summary database.MergeSummary) conversionCounts {
	return conversionCounts{
		Grains:               summary.Grains,
		KeyringEntries:       summary.KeyringEntries,
		Grants:               summary.Grants,
		OrgMembers:           summary.OrgMembers,
		Packages:             summary.Packages,
		APITokens:            summary.APITokens,
		Activity:             summary.Activity,
		OngoingNotifications: summary.OngoingNotifications,
		PublishedSites:       summary.PublishedSites,
		Transfers:            summary.Transfers,
	}
}

func conversionMode(targetCreated bool) string {
	if targetCreated {
		return "convert"
	}
	return "merge"
}

// handleConvertIntent implements POST /account/convert-intent: a live guest
// session records its own account id in a sealed 15-minute intent cookie.
func (s *server) handleConvertIntent(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	isGuest := sess.IsAnonymous()
	if isGuest {
		tx, err := s.db.BeginTx(req.Context())
		if err != nil {
			s.log.Error("convert intent: beginning transaction", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not record conversion intent")
			return
		}
		anonymous, err := tx.AccountIsAnonymous(accountID)
		_ = tx.Rollback()
		if err != nil {
			s.log.Error("convert intent: checking guest account", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not record conversion intent")
			return
		}
		isGuest = anonymous
	}
	if !isGuest {
		s.writeJSONError(w, http.StatusForbidden, "only guest sessions can be converted")
		return
	}

	intent := session.ConvertIntent{
		GuestAccountID: string(accountID),
		IssuedAt:       time.Now().Unix(),
	}
	if err := session.WriteCookieMaxAge(
		s.sessionStore, w, intent, s.cfg.HTTP.isHTTPS(req),
		int(session.ConversionIntentTTL.Seconds()),
	); err != nil {
		s.log.Error("convert intent: writing cookie", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not record conversion intent")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleConversionGet implements GET /account/conversion: the pending
// conversion preview for the live target session.
func (s *server) handleConversionGet(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	pending, ok := s.pendingConversionFromRequest(req, accountID)
	if !ok {
		s.writeJSONError(w, http.StatusNotFound, "no pending conversion")
		return
	}
	guestID := types.AccountID(pending.GuestAccountID)

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("conversion preview: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load the pending conversion")
		return
	}
	defer tx.Rollback()
	preview, err := tx.PreviewAccountMerge(guestID, accountID)
	if err != nil {
		switch {
		case errors.Is(err, database.ErrTargetDisabled):
			s.writeJSONError(w, http.StatusForbidden, "target account is disabled")
		case errors.Is(err, database.ErrGuestDisabled):
			s.writeJSONError(w, http.StatusForbidden, "guest account is disabled")
		case errors.Is(err, database.ErrNotAnonymousAccount),
			errors.Is(err, database.ErrNoSuchAccount),
			errors.Is(err, database.ErrSelfConversion),
			errors.Is(err, database.ErrNamedTargetRequired):
			s.writeJSONError(w, http.StatusNotFound, "no pending conversion")
		default:
			s.log.Error("conversion preview", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not load the pending conversion")
		}
		return
	}
	conflicts := preview.Conflicts
	if conflicts == nil {
		conflicts = []database.MergeConflict{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"mode":      conversionMode(pending.TargetCreated),
		"counts":    conversionCountsOf(preview),
		"conflicts": conflicts,
	})
}

// handleConversionConfirm implements POST /account/conversion/confirm: the
// moves, the guest deletion and the audit row commit together.
func (s *server) handleConversionConfirm(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	pending, ok := s.pendingConversionFromRequest(req, accountID)
	if !ok {
		s.writeJSONError(w, http.StatusNotFound, "no pending conversion")
		return
	}
	guestID := types.AccountID(pending.GuestAccountID)
	mode := conversionMode(pending.TargetCreated)

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("conversion confirm: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not convert your guest account")
		return
	}
	defer tx.Rollback()

	summary, err := tx.ConvertAnonymousAccount(guestID, accountID)
	if err != nil {
		switch {
		case errors.Is(err, database.ErrTargetDisabled):
			s.writeJSONError(w, http.StatusForbidden, "target account is disabled")
		case errors.Is(err, database.ErrGuestDisabled):
			s.writeJSONError(w, http.StatusForbidden, "guest account is disabled")
		case errors.Is(err, database.ErrNotAnonymousAccount),
			errors.Is(err, database.ErrNoSuchAccount),
			errors.Is(err, database.ErrSelfConversion),
			errors.Is(err, database.ErrNamedTargetRequired):
			s.writeJSONError(w, http.StatusConflict, "guest account can no longer be converted")
		default:
			s.log.Error("conversion confirm", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not convert your guest account")
		}
		return
	}

	action := "account.merge"
	if pending.TargetCreated {
		action = "account.convert"
	}
	detail := fmt.Sprintf(
		"grains=%d keyring=%d grants=%d orgs=%d packages=%d conflicts=%d",
		summary.Grains, summary.KeyringEntries, summary.Grants,
		summary.OrgMembers, summary.Packages, len(summary.Conflicts),
	)
	if err := s.writeAudit(tx, accountID, action, string(guestID), detail); err != nil {
		s.log.Error("conversion confirm: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not convert your guest account")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("conversion confirm: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not convert your guest account")
		return
	}

	for _, id := range summary.GuestSessionIDs {
		s.sessionValidator.MarkRevoked(id)
		s.revokeCapabilities(capFilter{sessionID: id})
	}
	session.ClearCookie(w, session.PendingConversion{}.CookieName(), s.cfg.HTTP.isHTTPS(req))
	s.writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"mode":   mode,
		"counts": conversionCountsOf(summary),
	})
}

// handleConversionCancel implements POST /account/conversion/cancel: clear the
// pending conversion and keep the user signed in to the target account.
func (s *server) handleConversionCancel(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	session.ClearCookie(w, session.PendingConversion{}.CookieName(), s.cfg.HTTP.isHTTPS(req))
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
