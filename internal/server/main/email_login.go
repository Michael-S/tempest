package servermain

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// M13-06: an emailed login link is a GET that only renders a confirmation
// page; the browser is logged in by a same-origin POST carrying an intent
// cookie sealed for that exact token. This stops a link to an attacker's
// token from silently swapping the victim's session.

const (
	emailLoginIntentCookie = "tempest-email-login-intent"
	emailLoginCookiePath   = "/login/email"
	emailLoginCookieMaxAge = 600
)

var (
	// errEmailLoginNoSuchToken maps to the existing 400 response text.
	errEmailLoginNoSuchToken = errors.New("No such token (maybe expired?)")
	errEmailLoginWrongType   = errors.New("token has the wrong type")
	// errEmailLoginNoIntent is the generic refusal for a POST without a
	// matching confirmation cookie.
	errEmailLoginNoIntent = errors.New("login confirmation expired or invalid")
)

type loginEmailData struct {
	Action string
}

var loginEmailTmpl = parsePage("login-email", templateSource("login-email"))

// emailLoginTokenAddress reads the sturdy ref and validates that its object
// is an emailLoginToken without deleting the ref. It runs inside the caller's
// transaction; the caller rolls back (GET) or deletes and commits (POST).
func (s *server) emailLoginTokenAddress(tx database.Tx, token string) (string, error) {
	key := database.SturdyRefKey{
		Token:     []byte(token),
		OwnerType: "external",
		Owner:     "",
	}
	ref, err := tx.RestoreSturdyRef(key)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errEmailLoginNoSuchToken, err)
	}
	oid := system.SystemObjectId(ref.ObjectID)
	if oid.Which() != system.SystemObjectId_Which_emailLoginToken {
		return "", errEmailLoginWrongType
	}
	addr, err := oid.EmailLoginToken()
	if err != nil {
		return "", err
	}
	return addr, nil
}

// emailLoginTokenErrorResponse writes the error response for a failed token
// lookup, preserving the statuses and messages the original handler used.
func (s *server) emailLoginTokenErrorResponse(w http.ResponseWriter, tokenErr error) {
	switch {
	case errors.Is(tokenErr, errEmailLoginNoSuchToken):
		w.WriteHeader(http.StatusBadRequest)
		if _, err := w.Write([]byte(errEmailLoginNoSuchToken.Error())); err != nil {
			s.log.Debug("writing response body", "error", err)
		}
		s.log.Debug("failed to restore token", "error", tokenErr)
	case errors.Is(tokenErr, errEmailLoginWrongType):
		w.WriteHeader(http.StatusBadRequest)
		if _, err := w.Write([]byte(errEmailLoginWrongType.Error())); err != nil {
			s.log.Debug("writing response body", "error", err)
		}
	default:
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("reading email login token", "error", tokenErr)
	}
}

func (s *server) encodeEmailLoginIntent(token string) (string, error) {
	sealed, err := s.sessionStore.SealToken([]byte(token))
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (s *server) setEmailLoginIntentCookie(w http.ResponseWriter, req *http.Request, token string) error {
	value, err := s.encodeEmailLoginIntent(token)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from the request scheme, SameSite is Lax for the cross-site link navigation
		Name:     emailLoginIntentCookie,
		Value:    value,
		Path:     emailLoginCookiePath,
		MaxAge:   emailLoginCookieMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.HTTP.isHTTPS(req),
	})
	return nil
}

// clearEmailLoginIntentCookie expires the intent cookie. It must carry the
// same Path as the cookie it replaces.
func (s *server) clearEmailLoginIntentCookie(w http.ResponseWriter, req *http.Request) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from the request scheme, SameSite is Lax to match the set cookie
		Name:     emailLoginIntentCookie,
		Value:    "",
		Path:     emailLoginCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cfg.HTTP.isHTTPS(req),
	})
}

// verifyEmailLoginIntent reports whether req carries an intent cookie sealed
// for exactly token.
func (s *server) verifyEmailLoginIntent(req *http.Request, token string) bool {
	c, err := req.Cookie(emailLoginIntentCookie)
	if err != nil {
		return false
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return false
	}
	plain, err := s.sessionStore.UnsealToken(sealed)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(plain, []byte(token)) == 1
}

// handleEmailLoginGet renders the confirmation page for a valid token and
// sets the intent cookie. It does not consume the token, create an account or
// start a session.
func (s *server) handleEmailLoginGet(w http.ResponseWriter, req *http.Request) {
	token := mux.Vars(req)["token"]
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("failed to open database transaction", "error", err)
		return
	}
	defer tx.Rollback()
	if _, err := s.emailLoginTokenAddress(tx, token); err != nil {
		s.emailLoginTokenErrorResponse(w, err)
		return
	}
	if err := s.setEmailLoginIntentCookie(w, req, token); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("setting email login intent cookie", "error", err)
		return
	}
	s.renderHTML(req, w, http.StatusOK, loginEmailTmpl, loginEmailData{
		Action: emailLoginCookiePath + "/" + url.PathEscape(token),
	})
}

// handleEmailLoginPost consumes the token and logs in, but only when the
// request carries the intent cookie matching the path token on the same host
// (the root Origin gate additionally rejects cross-origin form posts).
func (s *server) handleEmailLoginPost(w http.ResponseWriter, req *http.Request) {
	token := mux.Vars(req)["token"]
	s.clearEmailLoginIntentCookie(w, req)
	if !s.verifyEmailLoginIntent(req, token) {
		s.log.Debug("email login: rejecting post without matching intent cookie")
		s.authErrorPage(req, w, http.StatusBadRequest, requestL10N(req).T("login_email.invalid"))
		return
	}

	addr, ok := s.consumeEmailLoginToken(w, req, token)
	if !ok {
		return
	}
	accountID, created, ok := s.loginWithCredential(w, req, types.Credential{
		Type:     types.EmailCredential,
		ScopedID: addr,
	})
	if !ok {
		return
	}
	s.finishLoginRedirect(w, req, accountID, created, s.guestConversionIntent(req))
}

// consumeEmailLoginToken deletes the single-use sturdy ref and returns the
// email address it names. On failure it writes the error response and
// returns ok=false. None of its log lines include the token or the address.
func (s *server) consumeEmailLoginToken(w http.ResponseWriter, req *http.Request, token string) (string, bool) {
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("failed to open database transaction", "error", err)
		return "", false
	}
	defer tx.Rollback()
	addr, err := s.emailLoginTokenAddress(tx, token)
	if err != nil {
		s.emailLoginTokenErrorResponse(w, err)
		return "", false
	}
	key := database.SturdyRefKey{
		Token:     []byte(token),
		OwnerType: "external",
		Owner:     "",
	}
	if err := tx.DeleteSturdyRef(key); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("deleting sturdyref", "error", err)
		return "", false
	}
	if err := tx.Commit(); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		s.log.Error("restoring email token: commit", "error", err)
		return "", false
	}
	return addr, true
}
