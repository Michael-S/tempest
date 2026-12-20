package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// shellEmailLoginError carries the HTTP status and user-facing message the
// shell bridge maps a send-login-email failure to (M12-03 R2). Its Error text
// is also what the capnp Authenticator method reports.
type shellEmailLoginError struct {
	status  int
	message string
	err     error
}

func (e *shellEmailLoginError) Error() string { return e.message }
func (e *shellEmailLoginError) Unwrap() error { return e.err }

// sendEmailAuthToken is the shared implementation of
// Authenticator.sendEmailAuthToken and POST /shell/api/login/email (M12-03
// R2): refuse in demo mode, validate the address, store a single-use login
// token sturdyRef, and mail the link. The smtpSend seam is honoured so tests
// can capture the message without a relay.
func (s *server) sendEmailAuthToken(ctx context.Context, rawAddress string) error {
	if s.demoModeEnabled() {
		// R5 (M5-07): demo mode disables all email sending.
		return &shellEmailLoginError{
			status:  http.StatusForbidden,
			message: "email sending is disabled in demo mode",
		}
	}
	addr, err := sanitizeEmailLoginAddress(rawAddress)
	if err != nil {
		return &shellEmailLoginError{
			status:  http.StatusBadRequest,
			message: err.Error(),
			err:     err,
		}
	}

	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return &shellEmailLoginError{
			status:  http.StatusInternalServerError,
			message: "could not send login email",
			err:     err,
		}
	}
	defer tx.Rollback()

	_, seg := capnp.NewSingleSegmentMessage(nil)
	oid, err := system.NewRootSystemObjectId(seg)
	if err != nil {
		return &shellEmailLoginError{
			status:  http.StatusInternalServerError,
			message: "could not send login email",
			err:     err,
		}
	}
	if err := oid.SetEmailLoginToken(addr); err != nil {
		return &shellEmailLoginError{
			status:  http.StatusInternalServerError,
			message: "could not send login email",
			err:     err,
		}
	}

	token := tokenutil.Gen128Base64()
	if _, err := tx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     []byte(token),
			OwnerType: "external",
			Owner:     "",
		},
		database.SturdyRefValue{
			Expires:  time.Now().Add(10 * time.Minute),
			ObjectID: capnp.Struct(oid),
		},
	); err != nil {
		return &shellEmailLoginError{
			status:  http.StatusInternalServerError,
			message: "could not send login email",
			err:     err,
		}
	}
	if err := tx.Commit(); err != nil {
		return &shellEmailLoginError{
			status:  http.StatusInternalServerError,
			message: "could not send login email",
			err:     err,
		}
	}

	cfg := s.cfg
	send := s.smtpSend
	if send == nil {
		send = func(c SMTPConfig, to []string, b []byte) error {
			return c.SendMail(to, b)
		}
	}
	if err := send(
		cfg.SMTP,
		[]string{addr},
		[]byte(strings.Join([]string{
			"To: " + addr,
			"From: " + cfg.SMTP.Username,
			"Subject: Email Login Token",
			"",
			"Login in as " + addr + " by visiting:",
			"",
			cfg.HTTP.BaseURL() + "/login/email/" + token,
			"",
			"Or entering " + token + " at the login prompt.",
		}, "\r\n")),
	); err != nil {
		return &shellEmailLoginError{
			status:  http.StatusBadGateway,
			message: err.Error(),
			err:     err,
		}
	}
	return nil
}

type shellLoginEmailRequest struct {
	Address string `json:"address"`
}

// handleShellLoginEmail implements POST /shell/api/login/email (M12-03 R2):
// session-gated, CSRF required, accepts {"address":"..."} and sends the same
// login token email the capnp Authenticator capability sends.
func (s *server) handleShellLoginEmail(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	var payload shellLoginEmailRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := s.sendEmailAuthToken(req.Context(), payload.Address); err != nil {
		var loginErr *shellEmailLoginError
		if errors.As(err, &loginErr) {
			if loginErr.status >= http.StatusInternalServerError {
				s.log.Error("shell login email: sending token",
					"error", loginErr.err, "status", loginErr.status)
			}
			s.writeJSONError(w, loginErr.status, loginErr.message)
			return
		}
		s.log.Error("shell login email: sending token", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not send login email")
		return
	}
	s.writeJSON(w, http.StatusOK, struct{}{})
}
