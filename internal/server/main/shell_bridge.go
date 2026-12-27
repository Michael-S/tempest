package servermain

import (
	"context"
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
	CSRF              string           `json:"csrf"`
	HasUser           bool             `json:"hasUser"`
	IsAdmin           bool             `json:"isAdmin"`
	IsAnonymous       bool             `json:"isAnonymous"`
	Locale            string           `json:"locale"`
	DemoBannerText    string           `json:"demoBannerText"`
	DemoResetInterval string           `json:"demoResetInterval"`
	Offline           bool             `json:"offline"`
	DevLoginEnabled   bool             `json:"devLoginEnabled"`
	Providers         []signupProvider `json:"providers"`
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
	devLoginEnabled := s.devLoginEnabled()
	providers := s.signupProviders()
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
		DevLoginEnabled:   devLoginEnabled,
		Providers:         providers,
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

// shellDefaultBodyLimit bounds the JSON bodies accepted by shell bridge
// endpoints. Endpoints that decodes a larger request (powerbox queries) pass
// a bigger limit; package upload streams its body through its own
// installURLMaxSize reader.
const shellDefaultBodyLimit int64 = 64 << 10

// shellSessionCtxKey holds the authenticated session a shellEndpoint guard
// placed on the request context.
type shellSessionCtxKey struct{}

type shellRequestSession struct {
	session   session.UserSession
	accountID types.AccountID
}

// shellSession returns the live session injected by shellHandler. Calling it
// from an unwrapped route is a wiring bug, so fail loudly rather than
// authorizing with a zero-value credential.
func shellSession(req *http.Request) (session.UserSession, types.AccountID) {
	v, ok := req.Context().Value(shellSessionCtxKey{}).(shellRequestSession)
	if !ok {
		panic("shell bridge handler called outside shellHandler")
	}
	return v.session, v.accountID
}

type shellOptions struct {
	// bodyLimit overrides shellDefaultBodyLimit. A negative value disables
	// the wrapper's limit (the handler enforces its own, e.g. package
	// upload).
	bodyLimit int64
}

// shellHandler wraps a shell bridge handler with the session, CSRF and body
// size guards every endpoint needs. Unsafe methods require the per-session
// X-Tempest-CSRF header; requests that carry a body get a MaxBytesReader with
// the route's limit. The resolved session is passed to the handler through
// the request context (see shellSession).
func (s *server) shellHandler(h http.HandlerFunc, opts shellOptions) http.HandlerFunc {
	limit := opts.bodyLimit
	if limit == 0 {
		limit = shellDefaultBodyLimit
	}
	return func(w http.ResponseWriter, req *http.Request) {
		sess, accountID, ok := s.requireShellSession(w, req)
		if !ok {
			return
		}
		if !s.requireShellCSRF(w, req, sess) {
			return
		}
		if limit > 0 && req.Method != http.MethodGet && req.Method != http.MethodHead &&
			req.Method != http.MethodOptions && req.Body != nil && req.Body != http.NoBody {
			req.Body = http.MaxBytesReader(w, req.Body, limit)
		}
		ctx := context.WithValue(req.Context(), shellSessionCtxKey{}, shellRequestSession{
			session:   sess,
			accountID: accountID,
		})
		h(w, req.WithContext(ctx))
	}
}

// shellRoute registers a guarded shell bridge endpoint on the root host.
func (s *server) shellRoute(r *mux.Router, method, path string, h http.HandlerFunc) {
	s.shellRouteOpts(r, method, path, h, shellOptions{})
}

// shellRouteOpts is shellRoute with non-default body handling.
func (s *server) shellRouteOpts(r *mux.Router, method, path string, h http.HandlerFunc, opts shellOptions) {
	r.Host(s.cfg.HTTP.RootDomain).Path(path).Methods(method).
		HandlerFunc(s.shellHandler(h, opts))
}

// registerShellBridge installs the /shell/api/ routes on the root host. Later
// bridge steps add more endpoints here.
func (s *server) registerShellBridge(r *mux.Router) {
	// Bootstrap is the one public route: it mints a guest identity and does
	// not require an existing session. It checks Origin itself.
	r.Host(s.cfg.HTTP.RootDomain).Path("/shell/api/bootstrap").Methods(http.MethodGet).
		HandlerFunc(s.handleShellBootstrap)
	// M12-03: locale catalog and the email login-token request.
	s.shellRoute(r, http.MethodGet, "/shell/api/locale/{locale}", s.handleShellLocale)
	s.shellRoute(r, http.MethodPost, "/shell/api/login/email", s.handleShellLoginEmail)
	// M12-04: grain snapshot and lifecycle endpoints.
	s.shellRoute(r, http.MethodGet, "/shell/api/grains", s.handleShellGrains)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains", s.handleShellCreateGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/rename", s.handleShellRenameGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/trash", s.handleShellTrashGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/restore", s.handleShellRestoreGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/delete", s.handleShellDeleteGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/restart", s.handleShellRestartGrain)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/update-app", s.handleShellUpdateGrainApp)
	// M17-18: saved-view rename and drop (the caller's keyring rows only).
	s.shellRoute(r, http.MethodPost, "/shell/api/views/{id}/rename", s.handleShellRenameView)
	s.shellRoute(r, http.MethodPost, "/shell/api/views/{id}/drop", s.handleShellDropView)
	// M12-07: grouped apps list, upload install and uninstall.
	s.shellRoute(r, http.MethodGet, "/shell/api/apps", s.handleShellApps)
	// Package upload streams its body through its own installURLMaxSize
	// MaxBytesReader, so the wrapper's JSON cap is disabled.
	s.shellRouteOpts(r, http.MethodPost, "/shell/api/packages/install",
		s.handleShellInstallPackage, shellOptions{bodyLimit: -1})
	s.shellRoute(r, http.MethodPost, "/shell/api/packages/{id}/uninstall", s.handleShellUninstallPackage)
	// M12-09: grain debug log, usage, capabilities and capability revoke.
	s.shellRoute(r, http.MethodGet, "/shell/api/grains/{id}/debug-log", s.handleShellDebugLog)
	s.shellRoute(r, http.MethodGet, "/shell/api/grains/{id}/usage", s.handleShellUsage)
	s.shellRoute(r, http.MethodGet, "/shell/api/grains/{id}/capabilities", s.handleShellCapabilities)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/capabilities/revoke", s.handleShellRevokeCapability)
	// M17-11: runtime sleeping/running state for the caller's visible grains.
	s.shellRoute(r, http.MethodGet, "/shell/api/standby", s.handleShellStandby)
	// M12-11: sharing tokens, grants, account lookup and share-link redeem.
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/sharing-tokens", s.handleShellMakeSharingToken)
	s.shellRoute(r, http.MethodGet, "/shell/api/grains/{id}/sharing-tokens", s.handleShellListSharingTokens)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/sharing-tokens/revoke", s.handleShellRevokeSharingToken)
	s.shellRoute(r, http.MethodGet, "/shell/api/sharing-links", s.handleShellSharingLinks)
	s.shellRoute(r, http.MethodGet, "/shell/api/grains/{id}/grants", s.handleShellListGrants)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/grants", s.handleShellAddGrant)
	s.shellRoute(r, http.MethodPost, "/shell/api/grains/{id}/grants/remove", s.handleShellRemoveGrant)
	s.shellRoute(r, http.MethodGet, "/shell/api/accounts", s.handleShellAccountsLookup)
	s.shellRoute(r, http.MethodPost, "/shell/api/share-links/redeem", s.handleShellRedeemShareLink)
	// M12-14: activity feed and ongoing notifications.
	s.shellRoute(r, http.MethodGet, "/shell/api/activity", s.handleShellActivity)
	s.shellRoute(r, http.MethodPost, "/shell/api/activity/read", s.handleShellMarkActivityRead)
	s.shellRoute(r, http.MethodGet, "/shell/api/notifications", s.handleShellNotifications)
	s.shellRoute(r, http.MethodPost, "/shell/api/notifications/{id}/dismiss", s.handleShellDismissNotification)
	// M12-16: powerbox offer events, pending offers, accept, match and request.
	s.shellRoute(r, http.MethodGet, "/shell/api/events", s.handleShellEvents)
	s.shellRoute(r, http.MethodGet, "/shell/api/powerbox/offers", s.handleShellPendingOffers)
	s.shellRoute(r, http.MethodPost, "/shell/api/powerbox/offers/{token}/accept", s.handleShellAcceptOffer)
	s.shellRoute(r, http.MethodGet, "/shell/api/powerbox/offers/{token}/choices", s.handleShellPowerboxOfferChoices)
	// M17-12: provider UI sessions (powerbox provider iframe).
	s.shellRouteOpts(r, http.MethodPost, "/shell/api/powerbox/providers/session",
		s.handleShellPowerboxProviderSession, shellOptions{bodyLimit: 1 << 20})
	s.shellRoute(r, http.MethodPost, "/shell/api/powerbox/providers/{sessionId}/close",
		s.handleShellPowerboxProviderClose)
	// Powerbox queries carry capnp descriptor bytes, so they get a larger
	// body limit than ordinary JSON.
	s.shellRouteOpts(r, http.MethodPost, "/shell/api/powerbox/requests/match",
		s.handleShellPowerboxMatch, shellOptions{bodyLimit: 1 << 20})
	s.shellRouteOpts(r, http.MethodPost, "/shell/api/powerbox/requests/begin",
		s.handleShellPowerboxBeginRequest, shellOptions{bodyLimit: 1 << 20})
	s.shellRoute(r, http.MethodPost, "/shell/api/powerbox/requests/network", s.handleShellPowerboxNetworkRequest)
}
