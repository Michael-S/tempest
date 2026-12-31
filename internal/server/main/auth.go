package servermain

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// providerCallbackBodyLimit bounds a POST provider callback body (SAML's
// base64 SAMLResponse can be large with several certificates and attributes).
const providerCallbackBodyLimit int64 = 4 << 20

// installAuthRoutes installs /login/{type} and /login/{type}/callback for
// every registered provider. Registration happens once at startup, so adding
// a provider adds routes and nothing else.
func installAuthRoutes(r *mux.Router, root string, reg *auth.Registry, s *server) {
	for _, p := range reg.All() {
		t := p.Type()
		if mp, ok := p.(auth.MetadataProvider); ok {
			// Metadata is public, but only on the root host: an app
			// subdomain must not answer for the platform's SP metadata.
			r.Host(root).Path(mp.MetadataPath()).Methods(http.MethodGet).
				HandlerFunc(mp.ServeMetadata)
		}
		if fp, ok := p.(auth.FormProvider); ok {
			// A form provider owns GET (render) and POST (submit) on its
			// form path; there is no redirect callback.
			r.Host(root).Path("/login/" + t).Methods("GET").
				HandlerFunc(s.beginFormAuth(fp))
			r.Host(root).Path(fp.FormAction()).Methods("POST").
				HandlerFunc(s.finishFormAuth(fp))
			continue
		}
		callbackMethod := http.MethodGet
		if cmp, ok := p.(auth.CallbackMethodProvider); ok && cmp.CallbackMethod() != "" {
			callbackMethod = cmp.CallbackMethod()
		}
		r.Host(root).Path("/login/" + t).Methods("GET").
			HandlerFunc(s.beginAuth(p))
		r.Host(root).Path("/login/" + t + "/callback").Methods(callbackMethod).
			HandlerFunc(s.finishAuth(p))
	}
}

// beginFormAuth renders a form provider's login page and sets its sealed
// state cookie (carrying any invite token), the same way beginAuth does for a
// redirect provider.
func (s *server) beginFormAuth(p auth.FormProvider) http.HandlerFunc {
	t := p.Type()
	return func(w http.ResponseWriter, req *http.Request) {
		l10n := requestL10N(req)
		inviteToken := req.URL.Query().Get("invite")
		st, err := auth.NewState(inviteToken)
		if err != nil {
			s.log.Error("auth: generating login state", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.start_failed"))
			return
		}
		st.GuestAccountID = s.guestForAuthStart(req)
		if err := auth.WriteStateCookie(
			s.sessionStore, w, t, st, time.Now(), s.cfg.HTTP.isHTTPS(req),
		); err != nil {
			s.log.Error("auth: writing state cookie", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.start_failed"))
			return
		}
		banner, notice := s.demoPageBanner()
		s.renderHTML(req, w, http.StatusOK, loginLDAPTmpl, loginLDAPData{
			Action:     p.FormAction(),
			State:      st.Value,
			DemoBanner: banner,
			DemoNotice: notice,
		})
	}
}

// finishFormAuth validates a submitted form-provider login and starts the
// session. It checks the sealed state cookie before doing any directory I/O
// and rate limits attempts per source and per submitted name.
func (s *server) finishFormAuth(p auth.FormProvider) http.HandlerFunc {
	t := p.Type()
	return func(w http.ResponseWriter, req *http.Request) {
		l10n := requestL10N(req)
		now := time.Now()
		isHTTPS := s.cfg.HTTP.isHTTPS(req)

		req.Body = http.MaxBytesReader(w, req.Body, formAuthBodyLimit)
		if err := req.ParseForm(); err != nil {
			s.authErrorPage(req, w, http.StatusBadRequest, l10n.T("login_error.failed"))
			return
		}
		st, issuedAt, err := auth.ReadStateCookie(s.sessionStore, req, t)
		if err != nil {
			s.log.Debug("auth: form login without state cookie", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusBadRequest, err.Error())
			return
		}
		auth.ClearStateCookie(w, t, isHTTPS)
		if err := auth.CheckState(st, issuedAt, req.FormValue("state"), now); err != nil {
			s.log.Debug("auth: form login state check failed", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusBadRequest, err.Error())
			return
		}
		// Key the account limiter by the submitted name only (lowercased), so
		// spraying many names from one IP is caught by the source limiter and
		// hammering one account from many IPs is caught by this one.
		username := strings.TrimSpace(req.FormValue("username"))
		if !s.ldapSourceLimiter.Allow(remoteIP(req)) ||
			!s.ldapAccountLimiter.Allow(strings.ToLower(username)) {
			s.log.Debug("auth: form login rate limited", "provider", t, "remoteAddr", req.RemoteAddr)
			s.authErrorPage(req, w, http.StatusTooManyRequests, l10n.T("login_error.too_many"))
			return
		}

		res, err := p.HandleForm(req, st)
		if err != nil {
			s.log.Debug("auth: form provider rejected login", "provider", t, "error", err)
			var pe *auth.ProviderError
			if errors.As(err, &pe) && pe.Cause != nil {
				s.log.Debug("auth: form provider detail", "provider", t, "cause", pe.Cause)
			}
			s.authErrorPage(req, w, http.StatusUnauthorized, l10n.T("login_error.failed_detail", err.Error()))
			return
		}
		if string(res.Credential.Type) != t || res.Credential.ScopedID == "" {
			s.log.Error("auth: form provider returned a malformed credential",
				"provider", t,
				"hasScopedId", res.Credential.ScopedID != "",
			)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.failed"))
			return
		}

		sess, targetAccountID, targetCreated, err := s.completeLogin(req, res, st.InviteToken)
		if err != nil {
			var le *loginError
			if errors.As(err, &le) {
				s.log.Debug("auth: login refused", "provider", t, "error", le.msg)
				s.authErrorPage(req, w, le.status, le.msg)
				return
			}
			if errors.Is(err, errAccountDisabled) {
				s.log.Debug("auth: login refused, account disabled", "provider", t)
				s.authErrorPage(req, w, http.StatusForbidden, err.Error())
				return
			}
			s.log.Error("auth: recording login", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.complete_failed"))
			return
		}
		if err := session.WriteCookie(s.sessionStore, w, sess, isHTTPS); err != nil {
			s.log.Error("auth: writing session cookie", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.complete_failed"))
			return
		}
		s.finishLoginRedirect(w, req, targetAccountID, targetCreated, st.GuestAccountID)
	}
}

// loginLDAPData is the form-provider login page's template data.
type loginLDAPData struct {
	Action     string
	State      string
	DemoBanner string
	DemoNotice string
}

// beginAuth starts a login: it mints state, stores it in the provider's
// short-lived cookie, and redirects to the provider.
func (s *server) beginAuth(p auth.Provider) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		l10n := requestL10N(req)
		// An invite link may start a provider flow (/login/google?invite=...).
		// The token rides in the sealed state cookie, never in an
		// attacker-readable query parameter on the callback.
		inviteToken := req.URL.Query().Get("invite")

		st, err := auth.NewState(inviteToken)
		if err != nil {
			s.log.Error("auth: generating login state", "provider", p.Type(), "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.start_failed"))
			return
		}
		st.GuestAccountID = s.guestForAuthStart(req)
		target, err := p.LoginURL(st)
		if err != nil {
			s.log.Error("auth: building provider URL", "provider", p.Type(), "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.start_failed"))
			return
		}
		if err := auth.WriteStateCookie(
			s.sessionStore, w, p.Type(), st, time.Now(), s.cfg.HTTP.isHTTPS(req),
		); err != nil {
			s.log.Error("auth: writing state cookie", "provider", p.Type(), "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.start_failed"))
			return
		}
		http.Redirect(w, req, target, http.StatusFound)
	}
}

// finishAuth completes a login: it verifies state, asks the provider to
// validate the callback, resolves the account, and starts a session.
func (s *server) finishAuth(p auth.Provider) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		l10n := requestL10N(req)
		t := p.Type()
		now := time.Now()
		isHTTPS := s.cfg.HTTP.isHTTPS(req)

		st, issuedAt, err := auth.ReadStateCookie(s.sessionStore, req, t)
		if err != nil {
			s.log.Debug("auth: callback without state cookie", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusBadRequest, err.Error())
			return
		}
		auth.ClearStateCookie(w, t, isHTTPS)
		callbackState := req.URL.Query().Get("state")
		if csp, ok := p.(auth.CallbackStateProvider); ok {
			if req.Method == http.MethodPost {
				req.Body = http.MaxBytesReader(w, req.Body, providerCallbackBodyLimit)
			}
			callbackState = csp.CallbackState(req)
		}
		if err := auth.CheckState(st, issuedAt, callbackState, now); err != nil {
			s.log.Debug("auth: state check failed", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusBadRequest, err.Error())
			return
		}

		res, err := p.HandleCallback(req, st)
		if err != nil {
			// The provider's error text is user-facing (denied consent,
			// bad code); log the detail at debug and show a plain page.
			s.log.Debug("auth: provider rejected callback", "provider", t, "error", err)
			var pe *auth.ProviderError
			if errors.As(err, &pe) && pe.Cause != nil {
				s.log.Debug("auth: provider callback detail", "provider", t, "cause", pe.Cause)
			}
			s.authErrorPage(req, w, http.StatusUnauthorized, l10n.T("login_error.failed_detail", err.Error()))
			return
		}
		if string(res.Credential.Type) != t || res.Credential.ScopedID == "" {
			s.log.Error("auth: provider returned a malformed credential",
				"provider", t,
				"credentialType", res.Credential.Type,
				"hasScopedId", res.Credential.ScopedID != "",
			)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.failed"))
			return
		}

		sess, targetAccountID, targetCreated, err := s.completeLogin(req, res, st.InviteToken)
		if err != nil {
			var le *loginError
			if errors.As(err, &le) {
				s.log.Debug("auth: login refused", "provider", t, "error", le.msg)
				s.authErrorPage(req, w, le.status, le.msg)
				return
			}
			if errors.Is(err, errAccountDisabled) {
				s.log.Debug("auth: login refused, account disabled", "provider", t)
				s.authErrorPage(req, w, http.StatusForbidden, err.Error())
				return
			}
			s.log.Error("auth: recording login", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.complete_failed"))
			return
		}
		if err := session.WriteCookie(s.sessionStore, w, sess, isHTTPS); err != nil {
			s.log.Error("auth: writing session cookie", "provider", t, "error", err)
			s.authErrorPage(req, w, http.StatusInternalServerError, l10n.T("login_error.complete_failed"))
			return
		}
		s.finishLoginRedirect(w, req, targetAccountID, targetCreated, st.GuestAccountID)
	}
}

// loginError is a refusal that maps to a specific HTTP status and a
// user-facing message (an expired invite, an ambiguous email match).
type loginError struct {
	status int
	msg    string
}

func (e *loginError) Error() string { return e.msg }

// finishLogin records the session for a completed provider login and, first,
// applies the provider's verified email to organization membership (M3-08 R2).
// A provider such as Google may report an address that is not stored as an
// email credential, so this is the only place that address is available; the
// email-credential path is also synced inside startSession.
//
// Membership is derived state: a sync failure is logged and does not fail the
// login, because the next login or the startup backfill recomputes it.
func (s *server) finishLogin(req *http.Request, res auth.Result) (session.UserSession, types.AccountID, error) {
	if res.Email != "" {
		if err := s.recordOrgMembership(res.Credential, res.Email); err != nil {
			s.log.Warn("login: syncing organization membership", "error", err)
		}
	}
	return s.startSession(req, res.Credential)
}

// finishLoginOutcome wraps finishLogin with the created flag completeLogin and
// loginWithInvite report to the caller.
func (s *server) finishLoginOutcome(
	req *http.Request,
	res auth.Result,
	created bool,
) (session.UserSession, types.AccountID, bool, error) {
	sess, accountID, err := s.finishLogin(req, res)
	return sess, accountID, created, err
}

// recordOrgMembership adds the account behind cred to every organization whose
// domain matches email, if it is not already a member (and was never removed).
func (s *server) recordOrgMembership(cred types.Credential, email string) error {
	tx, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	if err != nil || accountID == "" {
		return err
	}
	if _, err := tx.SyncOrgMembership(accountID, email, time.Now()); err != nil {
		return err
	}
	return tx.Commit()
}

// completeLogin resolves the account for a validated provider result, reports
// the target account id and whether this login created the account, and starts
// its session:
//
//   - an existing (type, scopedId) credential logs in to its account;
//   - an invite creates a new account with the invite's role and redeems it;
//   - a verified email matching exactly one account links the credential to
//     that account (login = true);
//   - otherwise a visitor account is created, as CredentialAccount always did.
//
// A user-role account is never created from a bare provider login: that would
// bypass invites. The account-creating transaction commits before
// startSession, because startSession's credential lookup cannot see an
// uncommitted row and would create a second account.
func (s *server) completeLogin(
	req *http.Request,
	res auth.Result,
	inviteToken string,
) (session.UserSession, types.AccountID, bool, error) {
	now := time.Now()

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	defer tx.Rollback()

	existing, err := tx.CredentialAccountID(res.Credential)
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	if existing == "" && res.Credential.Type == types.SAMLCredential {
		// Legacy import (M7-05a) stored Sandstorm's bare services.saml.id,
		// which has no issuer prefix. Accept that credential once the
		// issuer-scoped lookup misses so a migrated SAML account still logs
		// in on its IdP.
		if legacy := samlLegacyScopedID(res.Credential.ScopedID); legacy != "" {
			existing, err = tx.CredentialAccountID(types.Credential{
				Type:     types.SAMLCredential,
				ScopedID: legacy,
			})
			if err != nil {
				return session.UserSession{}, "", false, err
			}
		}
	}
	if existing != "" {
		if groupMappedCredentialType(res.Credential.Type) {
			// Refresh the directory/IdP-managed role before the session
			// opens, in this transaction so the audit row and the change
			// commit together.
			if err := s.applyMappedRole(tx, existing, res); err != nil {
				return session.UserSession{}, "", false, err
			}
			if err := tx.Commit(); err != nil {
				return session.UserSession{}, "", false, err
			}
		} else if err := tx.Rollback(); err != nil {
			// Read-only so far; release the transaction before startSession
			// writes.
			return session.UserSession{}, "", false, err
		}
		return s.finishLoginOutcome(req, res, false)
	}

	if inviteToken != "" {
		return s.loginWithInvite(tx, req, res, inviteToken, now)
	}

	if res.Email != "" {
		accountIDs, err := tx.AccountIDsForEmail(res.Email)
		if err != nil {
			return session.UserSession{}, "", false, err
		}
		switch len(accountIDs) {
		case 0:
			// fall through to the visitor path
		case 1:
			err := tx.AddCredential(database.NewCredential{
				AccountID:  accountIDs[0],
				Login:      true,
				Credential: res.Credential,
			})
			if isUniqueCredentialError(err) {
				// A concurrent callback linked it first; log in to
				// that account instead.
				if err := tx.Rollback(); err != nil {
					return session.UserSession{}, "", false, err
				}
				return s.finishLoginOutcome(req, res, false)
			}
			if err != nil {
				return session.UserSession{}, "", false, err
			}
			// R6: linking never overwrites the existing profile; it only
			// fills fields the account left empty.
			if err := fillEmptyProfile(tx, accountIDs[0], res); err != nil {
				return session.UserSession{}, "", false, err
			}
			if groupMappedCredentialType(res.Credential.Type) {
				if err := s.applyMappedRole(tx, accountIDs[0], res); err != nil {
					return session.UserSession{}, "", false, err
				}
			}
			if err := tx.Commit(); err != nil {
				return session.UserSession{}, "", false, err
			}
			return s.finishLoginOutcome(req, res, false)
		default:
			return session.UserSession{}, "", false, &loginError{
				status: http.StatusConflict,
				msg:    requestL10N(req).T("login_error.provider_exists"),
			}
		}
	}

	// No credential, no invite, no unique email match: create a visitor
	// account with the provider's profile (display name and a handle derived
	// from the email). The account-creating transaction must commit before
	// startSession: its credential lookup cannot see an uncommitted row and
	// would create a second account.
	profile, err := profileForLogin(res.DisplayName, res.Email)
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	role, _, err := creationRole(tx, res, types.RoleVisitor)
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	accountID, err := createAccount(tx, role, profile, res.Credential)
	if errors.Is(err, errCredentialTaken) {
		if err := tx.Rollback(); err != nil {
			return session.UserSession{}, "", false, err
		}
		return s.finishLoginOutcome(req, res, false)
	}
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	if role != types.RoleVisitor {
		if err := s.writeAudit(tx, "", roleAuditAction(res.Credential.Type), string(accountID),
			"from=none to="+string(role)+" group-mapping"); err != nil {
			return session.UserSession{}, "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return session.UserSession{}, "", false, err
	}
	return s.finishLoginOutcome(req, res, true)
}

// loginWithInvite creates the account described by an invite, links the
// provider credential to it, and redeems the invite in one transaction. The
// caller's transaction has already established that the credential is new.
func (s *server) loginWithInvite(
	tx database.Tx,
	req *http.Request,
	res auth.Result,
	inviteToken string,
	now time.Time,
) (session.UserSession, types.AccountID, bool, error) {
	tokenHash := inviteTokenHash(inviteToken)
	inv, status, msg := lookupInvite(requestL10N(req), tx, tokenHash, now)
	if status != http.StatusOK {
		return session.UserSession{}, "", false, &loginError{status: status, msg: msg}
	}

	profile, err := profileForLogin(res.DisplayName, res.Email)
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	role, _, err := creationRole(tx, res, inv.Role)
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	accountID, err := createAccount(tx, role, profile, res.Credential)
	if errors.Is(err, errCredentialTaken) {
		// Another request linked this credential between our check and
		// insert; its account wins and the invite stays unused.
		if err := tx.Rollback(); err != nil {
			return session.UserSession{}, "", false, err
		}
		return s.finishLoginOutcome(req, res, false)
	}
	if err != nil {
		return session.UserSession{}, "", false, err
	}
	if role != inv.Role {
		if err := s.writeAudit(tx, "", roleAuditAction(res.Credential.Type), string(accountID),
			"from="+string(inv.Role)+" to="+string(role)+" group-mapping"); err != nil {
			return session.UserSession{}, "", false, err
		}
	}
	if _, err := tx.RedeemInvite(tokenHash, accountID, now); err != nil {
		switch {
		case errors.Is(err, database.ErrInviteUsed):
			return session.UserSession{}, "", false, &loginError{
				status: http.StatusGone,
				msg:    requestL10N(req).T("invites.used_msg"),
			}
		case errors.Is(err, database.ErrInviteExpired):
			return session.UserSession{}, "", false, &loginError{
				status: http.StatusGone,
				msg:    requestL10N(req).T("invites.expired_msg"),
			}
		default:
			return session.UserSession{}, "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return session.UserSession{}, "", false, err
	}
	return s.finishLoginOutcome(req, res, true)
}

// isUniqueCredentialError reports the race where a credential was inserted
// between the pre-check and the insert. It is the same string test the signup
// handler uses; the driver does not expose a portable constraint type.
func isUniqueCredentialError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// authErrorPage renders the plain-HTML failure page for a login. It carries a
// link back to / and never a stack trace. As with renderHTML, the status is
// committed before the template runs, so clone/execute failures are logged.
func (s *server) authErrorPage(req *http.Request, w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	tmpl, err := loginErrorTmpl.Clone()
	if err != nil {
		if s.log != nil {
			s.log.Error("rendering login error: cloning template", "template", loginErrorTmpl.Name(), "error", err)
		}
		return
	}
	if err := tmpl.Funcs(templateFuncMap(requestL10N(req))).Execute(w, msg); err != nil {
		if s.log != nil {
			s.log.Error("rendering login error", "template", loginErrorTmpl.Name(), "status", status, "error", err)
		}
	}
}

var loginErrorTmpl = parsePage("login-error", templateSource("login-error"))

var loginLDAPTmpl = parsePage("login-ldap", templateSource("login-ldap"))

// devLoginEnabled reports the live DEV_LOGIN_ENABLED setting. It defaults
// to false: /login/dev is a passwordless login and must be turned on
// explicitly for development or testing.
func (s *server) devLoginEnabled() bool {
	return s.settings != nil && s.settings.GetBool("DEV_LOGIN_ENABLED")
}

// loginWithCredential records a session for cred and sets the cookie. It is
// the shared tail of the dev and email login handlers, which have no provider
// redirect but must still go through startSession (M3-01). It reports the
// resolved account id and whether this login created the account (M17-21).
func (s *server) loginWithCredential(
	w http.ResponseWriter,
	req *http.Request,
	cred types.Credential,
) (types.AccountID, bool, bool) {
	created, err := func() (bool, error) {
		tx, err := s.db.BeginTx(req.Context())
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
		existing, err := tx.CredentialAccountID(cred)
		if err != nil {
			return false, err
		}
		return existing == "", nil
	}()
	if err != nil {
		s.log.Error("login: checking existing credential", "error", err, "type", cred.Type)
		http.Error(w, "could not log you in", http.StatusInternalServerError)
		return "", false, false
	}
	sess, accountID, err := s.startSession(req, cred)
	if err != nil {
		if errors.Is(err, errAccountDisabled) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return "", false, false
		}
		s.log.Error("login: recording session", "error", err, "type", cred.Type)
		http.Error(w, "could not log you in", http.StatusInternalServerError)
		return "", false, false
	}
	if err := session.WriteCookie(s.sessionStore, w, sess, s.cfg.HTTP.isHTTPS(req)); err != nil {
		s.log.Error("login: writing session cookie", "error", err, "type", cred.Type)
		http.Error(w, "could not log you in", http.StatusInternalServerError)
		return "", false, false
	}
	return accountID, created, true
}
