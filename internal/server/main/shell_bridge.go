package servermain

import (
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// Shell bridge foundation (M12-02).
//
// The JavaScript shell under internal/server/embed/shell talks to the server
// through session-authenticated JSON under /shell/api/. Only bootstrap may
// mint a guest identity, mirroring /_capnp-api; every other endpoint requires
// a live session and every mutation carries the per-session CSRF token in the
// X-Tempest-CSRF header.

// shellSession is the caller identity every bridge endpoint works with: the
// sealed session cookie payload plus the account id behind its credential.
type shellSession struct {
	sess      session.UserSession
	accountID types.AccountID
}

// shellSessionForRequest is the shared session decision for /_capnp-api and
// the shell bridge: a live session wins, a rejected cookie is cleared, and
// when mintGuest is set a missing or dead session gets a guest identity. It
// owns cookie clearing and the guest rate limit so the two entry points cannot
// drift; callers map the returned error to their own response shape.
func (s *server) shellSessionForRequest(
	w http.ResponseWriter,
	req *http.Request,
	mintGuest bool,
) (session.UserSession, error) {
	sess, _, err := s.readUserSession(req)
	if err == nil {
		return sess, nil
	}
	if errors.Is(err, errSessionRejected) {
		// A cookie whose session was revoked or deleted must stop being
		// presented, so the shell sees a guest identity (and its banner)
		// after a reload rather than replaying a dead cookie forever.
		session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
	}
	if !mintGuest {
		return sess, err
	}
	// No live login: mint a guest identity so a share link opened in a
	// private window works without a login prompt (M2-05). This is the only
	// place guest accounts are created; asset requests never mint.
	return s.mintAnonymousSession(w, req)
}

type shellBootstrapResponse struct {
	CSRF              string `json:"csrf"`
	HasUser           bool   `json:"hasUser"`
	IsAdmin           bool   `json:"isAdmin"`
	IsAnonymous       bool   `json:"isAnonymous"`
	Locale            string `json:"locale"`
	DemoBannerText    string `json:"demoBannerText"`
	DemoResetInterval string `json:"demoResetInterval"`
	Offline           bool   `json:"offline"`
}

// handleShellBootstrap implements GET /shell/api/bootstrap. It mirrors the
// /_capnp-api session setup (live session, cleared rejected cookie, or a
// minted guest), then returns the session facts and the CSRF token the shell
// must echo on mutations.
func (s *server) handleShellBootstrap(w http.ResponseWriter, req *http.Request) {
	if !s.cfg.HTTP.allowedCapnpOrigin(req) {
		s.log.Debug("Rejecting shell bootstrap with unexpected Origin",
			"origin", req.Header.Get("Origin"),
			"host", req.Host,
		)
		s.writeJSONError(w, http.StatusForbidden, "unexpected Origin")
		return
	}

	// Read the layered settings before opening a transaction: the settings
	// source queries the database, and an in-memory SQLite test database
	// gives a second connection its own empty schema (see the M5-07 note in
	// external-api.go).
	bannerText, resetInterval := demoBannerInfo(s.settings)
	offline := s.offlineModeEnabled()
	locale := requestLocale(req)

	sess, err := s.shellSessionForRequest(w, req, true)
	if errors.Is(err, errAnonymousRateLimited) {
		s.writeJSONError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	if err != nil {
		s.log.Error("shell bootstrap: could not establish a session", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start a guest session")
		return
	}

	csrf, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("shell bootstrap: reading CSRF token", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not initialize shell session")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell bootstrap: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not initialize shell session")
		return
	}
	defer tx.Rollback()
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell bootstrap: reading credential role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not initialize shell session")
		return
	}

	s.writeJSON(w, http.StatusOK, shellBootstrapResponse{
		CSRF:              csrf,
		HasUser:           role.Encompasses(types.RoleUser),
		IsAdmin:           role.Encompasses(types.RoleAdmin),
		IsAnonymous:       sess.IsAnonymous(),
		Locale:            locale,
		DemoBannerText:    bannerText,
		DemoResetInterval: resetInterval,
		Offline:           offline,
	})
}

// requireShellSession reads the live user session for a bridge endpoint. A
// rejected cookie is cleared; any failure is a 401 JSON error. It never mints
// a guest (only bootstrap does). A guest session is live and is accepted.
func (s *server) requireShellSession(
	w http.ResponseWriter,
	req *http.Request,
) (session.UserSession, types.AccountID, bool) {
	sess, accountID, err := s.readUserSession(req)
	switch {
	case err == nil:
		return sess, accountID, true
	case errors.Is(err, errSessionRejected):
		session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
		s.log.Debug("shell bridge: rejected dead session cookie", "path", shellBridgeLogPath(req.URL.Path))
	default:
		s.log.Debug("shell bridge: no live user session", "error", err, "path", shellBridgeLogPath(req.URL.Path))
	}
	s.writeJSONError(w, http.StatusUnauthorized, "authentication required")
	return sess, "", false
}

// requireShellCSRF verifies the X-Tempest-CSRF header against the session's
// per-session token for every mutating method. GET, HEAD and OPTIONS are
// read-only and pass without a header.
func (s *server) requireShellCSRF(
	w http.ResponseWriter,
	req *http.Request,
	sess session.UserSession,
) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	want, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("shell bridge: reading CSRF token", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not verify CSRF token")
		return false
	}
	got := req.Header.Get("X-Tempest-CSRF")
	if got == "" || want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		s.log.Debug("shell bridge: rejected a request with a bad CSRF token", "url", req.URL)
		s.writeJSONError(w, http.StatusForbidden, "invalid or missing CSRF token")
		return false
	}
	return true
}

// registerShellBridge installs the /shell/api/ routes on the root host. Later
// bridge steps add their endpoints here.
func (s *server) registerShellBridge(r *mux.Router) {
	// Each chain starts from r: gorilla/mux mutates a Route in place, so a
	// shared host route would accumulate every path matcher.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/bootstrap").Methods(http.MethodGet).
		HandlerFunc(s.handleShellBootstrap)
	// M12-03: locale catalog and the email login-token request.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/locale/{locale}").Methods(http.MethodGet).
		HandlerFunc(s.handleShellLocale)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/login/email").Methods(http.MethodPost).
		HandlerFunc(s.handleShellLoginEmail)
	// M12-04: grain snapshot and lifecycle endpoints.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains").Methods(http.MethodGet).
		HandlerFunc(s.handleShellGrains)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains").Methods(http.MethodPost).
		HandlerFunc(s.handleShellCreateGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/rename").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRenameGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/trash").Methods(http.MethodPost).
		HandlerFunc(s.handleShellTrashGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/restore").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRestoreGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/delete").Methods(http.MethodPost).
		HandlerFunc(s.handleShellDeleteGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/restart").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRestartGrain)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/update-app").Methods(http.MethodPost).
		HandlerFunc(s.handleShellUpdateGrainApp)
	// M12-07: grouped apps list, upload install and uninstall.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/apps").Methods(http.MethodGet).
		HandlerFunc(s.handleShellApps)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/packages/install").Methods(http.MethodPost).
		HandlerFunc(s.handleShellInstallPackage)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/packages/{id}/uninstall").Methods(http.MethodPost).
		HandlerFunc(s.handleShellUninstallPackage)
	// M12-09: grain debug log, usage, capabilities and capability revoke.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/debug-log").Methods(http.MethodGet).
		HandlerFunc(s.handleShellDebugLog)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/usage").Methods(http.MethodGet).
		HandlerFunc(s.handleShellUsage)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/capabilities").Methods(http.MethodGet).
		HandlerFunc(s.handleShellCapabilities)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/capabilities/revoke").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRevokeCapability)
	// M12-11: sharing tokens, grants, account lookup and share-link redeem.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/sharing-tokens").Methods(http.MethodPost).
		HandlerFunc(s.handleShellMakeSharingToken)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/sharing-tokens").Methods(http.MethodGet).
		HandlerFunc(s.handleShellListSharingTokens)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/sharing-tokens/revoke").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRevokeSharingToken)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/sharing-links").Methods(http.MethodGet).
		HandlerFunc(s.handleShellSharingLinks)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/grants").Methods(http.MethodGet).
		HandlerFunc(s.handleShellListGrants)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/grants").Methods(http.MethodPost).
		HandlerFunc(s.handleShellAddGrant)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/grains/{id}/grants/remove").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRemoveGrant)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/accounts").Methods(http.MethodGet).
		HandlerFunc(s.handleShellAccountsLookup)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/share-links/redeem").Methods(http.MethodPost).
		HandlerFunc(s.handleShellRedeemShareLink)
	// M12-14: activity feed and ongoing notifications.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/activity").Methods(http.MethodGet).
		HandlerFunc(s.handleShellActivity)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/activity/read").Methods(http.MethodPost).
		HandlerFunc(s.handleShellMarkActivityRead)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/notifications").Methods(http.MethodGet).
		HandlerFunc(s.handleShellNotifications)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/notifications/{id}/dismiss").Methods(http.MethodPost).
		HandlerFunc(s.handleShellDismissNotification)
	// M12-16: powerbox offer events, pending offers, accept, match and request.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/events").Methods(http.MethodGet).
		HandlerFunc(s.handleShellEvents)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/powerbox/offers").Methods(http.MethodGet).
		HandlerFunc(s.handleShellPendingOffers)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/powerbox/offers/{token}/accept").Methods(http.MethodPost).
		HandlerFunc(s.handleShellAcceptOffer)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/powerbox/requests/match").Methods(http.MethodPost).
		HandlerFunc(s.handleShellPowerboxMatch)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/powerbox/requests/begin").Methods(http.MethodPost).
		HandlerFunc(s.handleShellPowerboxBeginRequest)
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/powerbox/requests/network").Methods(http.MethodPost).
		HandlerFunc(s.handleShellPowerboxNetworkRequest)
}
