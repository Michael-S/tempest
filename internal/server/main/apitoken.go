package servermain

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// API token management (M6-03a).
//
// A user creates an API token scoped to one grain or to their whole account.
// Only the raw sha256 of the token is stored (apiTokens.tokenHash); the
// plaintext token is returned once in the create response and is never
// logged, listed, or reconstructible. Serving requests with the token is
// M6-03b.
//
// The created token's permission set is clamped to both the app's current
// permission list (the grain's cached ViewInfo, which is populated when the
// app boots; a grain whose list is unknown refuses creation until it has been
// opened once) and the creator's live permissions on the grain (M0-02's
// resolution). An account-wide token stores no fixed permission set: M6-03b
// re-resolves the account's live permissions for the grain named at request
// time.
//
// Every token accepts exactly one delivery form, chosen at creation ("host":
// <token>.<root>; "bearer": Authorization: Bearer). M6-03b routes them.

const (
	// apiTokenMaxLabelLen bounds a token label (bytes, after folding).
	apiTokenMaxLabelLen = 80

	// apiTokenMaxExpiryDays bounds expiresInDays; 0 means never.
	apiTokenMaxExpiryDays = 3650

	// apiTokenIDPrefixLen is the hash prefix shown in listings and logs.
	// It is an identifier, never the plaintext token.
	apiTokenIDPrefixLen = 12

	// apiTokenMaxBodyBytes bounds the create request body.
	apiTokenMaxBodyBytes = 32 << 10
)

// API token serving (M6-03b).
const (
	// apiTokenLabelPattern is the host-label shape of a host-delivered token:
	// unpadded base64url, 22-64 characters (generated tokens are 43). The
	// token host route is registered after the public-site host route, which
	// matches exactly 22 characters, so a public id is never read as a token.
	apiTokenLabelPattern = `[A-Za-z0-9_-]{22,64}` //nolint:gosec // regular expression, not a credential

	// apiTokenPerMinuteLimit and apiTokenRateWindow are R7's per-token limit.
	apiTokenPerMinuteLimit = 600
	apiTokenRateWindow     = time.Minute

	// apiTokenLastUsedInterval is R8: lastUsedAt is written at most once per
	// minute, not on every request.
	apiTokenLastUsedInterval = time.Minute

	// apiTokenAuditEvery is R6: one audit row per this many requests per token.
	apiTokenAuditEvery = 100

	// apiTokenGrainHeader names the grain for an account-wide token (R3),
	// since such a token has no grain of its own. It works for both delivery
	// forms; a grain-scoped token refuses a header naming another grain.
	apiTokenGrainHeader = "X-Tempest-Grain"

	// CORS values for token hosts (R4). Token hosts are bearer-credential
	// origins with no cookies, so a wildcard origin cannot leak a session.
	// X-Tempest-Grain is included with the two headers R4 names so an
	// account-wide token is usable from a browser preflight.
	apiTokenCORSHeaders = "Authorization, Content-Type, " + apiTokenGrainHeader
	apiTokenCORSMaxAge  = "600"
	apiTokenCORSMethods = "GET, HEAD, POST, PUT, PATCH, DELETE, PROPFIND, " +
		"PROPPATCH, MKCOL, COPY, MOVE, REPORT, LOCK, UNLOCK, ACL, OPTIONS"
)

// bearerTokenFromRequest extracts the token from an `Authorization: Bearer`
// header. ok is true when the header uses the Bearer scheme (even with an
// empty token, which is then refused by the normal auth path); a header with
// another scheme or no Authorization header is not a bearer request.
func bearerTokenFromRequest(req *http.Request) (token string, ok bool) {
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	if auth == "" {
		return "", false
	}
	scheme, rest, _ := strings.Cut(auth, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// apiTokenRequest is the result of authenticating one API token request.
type authenticatedAPIToken struct {
	token   database.APIToken
	grainID types.GrainID
	hashHex string
}

// authenticateAPIToken resolves the presented token and the grain it may
// serve. It fails closed: a missing, revoked, expired, wrong-delivery,
// disabled-account or unknown-grain token all yield ok == false with no
// distinction, so the caller answers a bare 403 (Pitfall). A grain-scoped
// token serves its own grain; an account-wide token requires the
// X-Tempest-Grain header (R3). A token in the wrong delivery form is refused
// here, never retried in the other form (R2).
func (s *server) authenticateAPIToken(
	req *http.Request,
	tokenPlain, delivery string,
) (authenticatedAPIToken, bool) {
	if tokenPlain == "" {
		return authenticatedAPIToken{}, false
	}
	hash := tokenutil.HashToken(tokenPlain)
	now := time.Now()
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("authenticating API token: begin", "error", err,
			"hashPrefix", apiTokenIDPrefix(hash))
		return authenticatedAPIToken{}, false
	}
	defer tx.Rollback()

	tok, err := tx.APITokenByHash(hash)
	if err != nil {
		if !errors.Is(err, database.ErrNoSuchAPIToken) {
			s.log.Error("authenticating API token", "error", err,
				"hashPrefix", apiTokenIDPrefix(hash))
		}
		return authenticatedAPIToken{}, false
	}
	if tok.Delivery != delivery || tok.Revoked() || tok.Expired(now) {
		return authenticatedAPIToken{}, false
	}
	disabled, err := tx.AccountDisabled(tok.AccountID)
	if err != nil || disabled {
		if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
			s.log.Error("authenticating API token: account", "error", err,
				"hashPrefix", apiTokenIDPrefix(hash))
		}
		return authenticatedAPIToken{}, false
	}

	grainID := tok.GrainID
	requestedGrain := types.GrainID(strings.TrimSpace(req.Header.Get(apiTokenGrainHeader)))
	switch {
	case grainID == "":
		if requestedGrain == "" {
			return authenticatedAPIToken{}, false
		}
		grainID = requestedGrain
	case requestedGrain != "" && requestedGrain != grainID:
		return authenticatedAPIToken{}, false
	}
	trashed, err := tx.GrainTrashed(grainID)
	if err != nil || trashed {
		if err != nil && !errors.Is(err, database.ErrNoSuchGrain) {
			s.log.Error("authenticating API token: grain", "error", err,
				"hashPrefix", apiTokenIDPrefix(hash))
		}
		return authenticatedAPIToken{}, false
	}
	return authenticatedAPIToken{token: tok, grainID: grainID, hashHex: apiTokenID(hash)}, true
}

// serveAPITokenHost is the handler for <token>.<root> (R1). Token hosts are
// bearer-credential origins: no cookie is read or written, CORS is open for
// browser callers (R4), and only the grain's WebSession is reachable.
func (s *server) serveAPITokenHost(w http.ResponseWriter, req *http.Request, tokenLabel string) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if req.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Headers", apiTokenCORSHeaders)
		w.Header().Set("Access-Control-Max-Age", apiTokenCORSMaxAge)
		w.Header().Set("Access-Control-Allow-Methods", apiTokenCORSMethods)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.serveAPIToken(w, req, tokenLabel, database.APITokenDeliveryHost)
}

// serveAPIToken validates the token, applies the rate limit, audit sample and
// last-used throttle, and serves the request through the grain's WebSession
// with the token's permissions (M6-03b R1-R8). Both delivery forms end here;
// the root-host capnp API and the shell routes are never reachable through a
// token.
func (s *server) serveAPIToken(
	w http.ResponseWriter,
	req *http.Request,
	tokenPlain, delivery string,
) {
	if req.URL.Path == "/_capnp-api" {
		http.NotFound(w, req)
		return
	}
	auth, ok := s.authenticateAPIToken(req, tokenPlain, delivery)
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	key := "apitoken:" + auth.hashHex
	if !s.apiTokenLimiter.Allow(key) {
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	s.touchAPIToken(auth.token.TokenHash, key)
	s.recordAPITokenUse(auth, req)

	// M6-05b R5: an over-quota grain refuses writes through the app from
	// token requests too, while reads stay available; a new session is
	// refused below by getWebSessionWithOptions.
	overQuota, qerr := s.grainOverQuota(auth.grainID)
	if qerr != nil && !errors.Is(qerr, ErrNoAccess) {
		s.log.Error("API token: checking grain disk quota", "error", qerr,
			"hashPrefix", apiTokenIDPrefix(auth.token.TokenHash))
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if overQuota && !isReadOnlyMethod(req.Method) {
		http.Error(w, overQuotaMessage, http.StatusInsufficientStorage)
		return
	}

	var wsp webSessionParams
	wsp.FromRequest(s.cfg.HTTP, req)
	sess := session.GrainSession{
		GrainID:   auth.grainID,
		SessionID: []byte("apitoken:" + auth.hashHex),
		AccountID: string(auth.token.AccountID),
		TabID:     "apitoken-" + apiTokenIDPrefix(auth.token.TokenHash),
	}
	opts := webSessionOptions{}
	if auth.token.GrainID != "" {
		// A grain-scoped token's stored set is the authority (R1); an
		// account-wide token has no fixed set and uses the live grant (R3).
		opts.fixed = true
		opts.permissions = auth.token.Permissions
	}
	// The request is in flight for the grain until it finishes; the standby
	// sweep must not suspend the container mid-request (M17-10 R2).
	endStandby := s.beginGrainActivity(auth.grainID)
	defer endStandby()
	ws, err := s.getWebSessionWithOptions(req.Context(), wsp, sess, opts)
	if errors.Is(err, ErrGrainTrashed) || errors.Is(err, ErrNoAccess) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if errors.Is(err, ErrGrainOverQuota) {
		http.Error(w, overQuotaMessage, http.StatusInsufficientStorage)
		return
	}
	if err != nil {
		s.log.Error("API token: opening web session", "error", err,
			"hashPrefix", apiTokenIDPrefix(auth.token.TokenHash))
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer ws.Release()

	// Strip the browser's cookies and the bearer credential before the app
	// sees the request (R1/R5); the response writer strips any Set-Cookie
	// the app tries to set.
	appReq := req.Clone(req.Context())
	appReq.Header.Del("Cookie")
	appReq.Header.Del("Authorization")
	ServeApp(ws, &stripSetCookieWriter{ResponseWriter: w}, appReq,
		s.cfg.HTTP.RootDomain)
}

// touchAPIToken records the token's last use at most once per minute (R8).
func (s *server) touchAPIToken(hash []byte, key string) {
	if !s.apiTokenTouchLimiter.Allow(key) {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("updating API token last-used time: begin", "error", err,
			"hashPrefix", apiTokenIDPrefix(hash))
		return
	}
	defer tx.Rollback()
	if err := tx.TouchAPIToken(hash, time.Now()); err != nil {
		s.log.Error("updating API token last-used time", "error", err,
			"hashPrefix", apiTokenIDPrefix(hash))
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("updating API token last-used time: commit", "error", err,
			"hashPrefix", apiTokenIDPrefix(hash))
	}
}

// recordAPITokenUse writes one audit row per apiTokenAuditEvery requests for
// a token (R6), bounding log volume. The row names the token's hash, never
// the token, and the folded method and path, never a header.
func (s *server) recordAPITokenUse(auth authenticatedAPIToken, req *http.Request) {
	key := "apitoken:" + auth.hashHex
	s.apiTokenUseMu.Lock()
	s.apiTokenUses[key]++
	n := s.apiTokenUses[key]
	s.apiTokenUseMu.Unlock()
	if n%apiTokenAuditEvery != 0 {
		return
	}
	detail := truncateString(foldLine(req.Method+" "+req.URL.Path), 200)
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("auditing API token use: begin", "error", err,
			"hashPrefix", apiTokenIDPrefix(auth.token.TokenHash))
		return
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, auth.token.AccountID,
		auditActionAPITokenUse, auth.hashHex, detail); err != nil {
		s.log.Error("auditing API token use", "error", err,
			"hashPrefix", apiTokenIDPrefix(auth.token.TokenHash))
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("auditing API token use: commit", "error", err,
			"hashPrefix", apiTokenIDPrefix(auth.token.TokenHash))
	}
}

// stripSetCookieWriter removes Set-Cookie from the response just before the
// headers are committed, so an app WebSession cannot set a cookie on a token
// request (R5). Flush and Hijack are forwarded so streaming responses and
// websockets keep working.
type stripSetCookieWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *stripSetCookieWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.Header().Del("Set-Cookie")
	w.ResponseWriter.WriteHeader(status)
}

func (w *stripSetCookieWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.Header().Del("Set-Cookie")
	}
	return w.ResponseWriter.Write(p)
}

func (w *stripSetCookieWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *stripSetCookieWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	return h.Hijack()
}

func (w *stripSetCookieWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// apiTokenID returns the full hash hex, used as the token's id in routes and
// audit rows. It is the sha256 of the token, not the token.
func apiTokenID(hash []byte) string {
	return hex.EncodeToString(hash)
}

// apiTokenIDPrefix is the short form shown in listings and log lines.
func apiTokenIDPrefix(hash []byte) string {
	id := apiTokenID(hash)
	if len(id) > apiTokenIDPrefixLen {
		return id[:apiTokenIDPrefixLen]
	}
	return id
}

// apiTokenJSON is the listing/create row shape. It never carries the
// plaintext token (only the create response adds that field).
type apiTokenJSON struct {
	ID          string  `json:"id"`
	HashPrefix  string  `json:"hashPrefix"`
	Label       string  `json:"label"`
	GrainID     string  `json:"grainId"`
	GrainTitle  string  `json:"grainTitle"`
	AccountWide bool    `json:"accountWide"`
	Delivery    string  `json:"delivery"`
	Permissions []bool  `json:"permissions"`
	CreatedAt   string  `json:"createdAt"`
	ExpiresAt   *string `json:"expiresAt"`
	LastUsedAt  *string `json:"lastUsedAt"`
}

type apiTokenCreateResponse struct {
	apiTokenJSON
	Token string `json:"token"`
}

func formatAPITokenTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func formatAPITokenTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatAPITokenTime(*t)
	return &s
}

func apiTokenJSONFrom(tok database.APIToken) apiTokenJSON {
	perms := tok.Permissions
	if perms == nil {
		perms = []bool{}
	}
	return apiTokenJSON{
		ID:          apiTokenID(tok.TokenHash),
		HashPrefix:  apiTokenIDPrefix(tok.TokenHash),
		Label:       tok.Label,
		GrainID:     string(tok.GrainID),
		GrainTitle:  tok.GrainTitle,
		AccountWide: tok.GrainID == "",
		Delivery:    tok.Delivery,
		Permissions: perms,
		CreatedAt:   formatAPITokenTime(tok.CreatedAt),
		ExpiresAt:   formatAPITokenTimePtr(tok.ExpiresAt),
		LastUsedAt:  formatAPITokenTimePtr(tok.LastUsedAt),
	}
}

// apiTokenAuditDetail describes a created token without its secret.
func apiTokenAuditDetail(label, delivery string, grainID types.GrainID, expiresInDays int) string {
	scope := "account"
	if grainID != "" {
		scope = "grain:" + string(grainID)
	}
	expires := "never"
	if expiresInDays > 0 {
		expires = fmt.Sprintf("%dd", expiresInDays)
	}
	return "label=" + label + " delivery=" + delivery + " scope=" + scope + " expires=" + expires
}

// handleAPITokenList implements GET /account/api-tokens: the caller's
// non-revoked tokens, newest first. The plaintext token is never listed.
func (s *server) handleAPITokenList(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("listing API tokens: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list API tokens")
		return
	}
	defer tx.Rollback()
	tokens, err := tx.APITokensForAccount(accountID)
	if err != nil {
		s.log.Error("listing API tokens", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list API tokens")
		return
	}
	out := make([]apiTokenJSON, 0, len(tokens))
	for _, tok := range tokens {
		out = append(out, apiTokenJSONFrom(tok))
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// handleAPITokenCreate implements POST /account/api-tokens with JSON
// {label, grainId?, expiresInDays?, permissions?, delivery?}. It returns the
// plaintext token once, in this response only.
func (s *server) handleAPITokenCreate(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	var body struct {
		Label         string `json:"label"`
		GrainID       string `json:"grainId"`
		ExpiresInDays int    `json:"expiresInDays"`
		Permissions   []bool `json:"permissions"`
		Delivery      string `json:"delivery"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, apiTokenMaxBodyBytes)).Decode(&body); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	label := strings.TrimSpace(foldLine(body.Label))
	if label == "" {
		s.writeJSONError(w, http.StatusBadRequest, "label is required")
		return
	}
	if len(label) > apiTokenMaxLabelLen {
		s.writeJSONError(w, http.StatusBadRequest, "label is too long")
		return
	}
	delivery := strings.TrimSpace(body.Delivery)
	if delivery == "" {
		delivery = database.APITokenDeliveryHost
	}
	if !database.ValidAPITokenDelivery(delivery) {
		s.writeJSONError(w, http.StatusBadRequest, `delivery must be "host" or "bearer"`)
		return
	}
	if body.ExpiresInDays < 0 || body.ExpiresInDays > apiTokenMaxExpiryDays {
		s.writeJSONError(w, http.StatusBadRequest,
			fmt.Sprintf("expiresInDays must be between 0 (never) and %d", apiTokenMaxExpiryDays))
		return
	}
	grainID := types.GrainID(strings.TrimSpace(body.GrainID))

	now := time.Now()
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("creating API token: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
		return
	}
	defer tx.Rollback()

	// Tokens are share-like credentials; visitors and guests cannot mint
	// them (the same rule as sharing links, M2-05 R6).
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("creating API token: resolving role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}

	var granted []bool
	if grainID == "" {
		// Account-wide (R3 of M6-03b): the effective permissions are the
		// account's live permissions on whichever grain the request names,
		// re-checked at request time, so the stored set must stay empty.
		if len(body.Permissions) > 0 {
			s.writeJSONError(w, http.StatusBadRequest,
				"account-wide tokens carry no fixed permissions; omit permissions")
			return
		}
		granted = nil
	} else {
		trashed, err := tx.GrainTrashed(grainID)
		if errors.Is(err, database.ErrNoSuchGrain) {
			s.writeJSONError(w, http.StatusNotFound, "no such grain")
			return
		}
		if err != nil {
			s.log.Error("creating API token: checking grain", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
			return
		}
		if trashed {
			s.writeJSONError(w, http.StatusNotFound, "no such grain")
			return
		}
		viewInfo, haveViewInfo, err := tx.GrainViewInfo(grainID)
		if err != nil {
			s.log.Error("creating API token: reading view info", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
			return
		}
		if !haveViewInfo {
			s.writeJSONError(w, http.StatusConflict,
				"open the grain once so Tempest learns the app's permissions, then try again")
			return
		}
		defs, err := viewInfo.Permissions()
		if err != nil {
			s.log.Error("creating API token: reading permissions", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
			return
		}
		n := defs.Len()
		// R6: the creator's live permissions sized to the app's current
		// permission list, exactly as a web session resolves them.
		held, err := resolvePermissions(tx, accountID, grainID, n)
		if errors.Is(err, ErrNoAccess) {
			s.writeJSONError(w, http.StatusForbidden, "you do not have access to this grain")
			return
		}
		if err != nil {
			s.log.Error("creating API token: resolving permissions", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
			return
		}
		granted = make([]bool, n)
		for i := 0; i < n && i < len(body.Permissions); i++ {
			granted[i] = body.Permissions[i] && held[i]
		}
	}

	rawToken := tokenutil.GenToken()
	token := base64.RawURLEncoding.EncodeToString(rawToken)
	hash := tokenutil.HashToken(token)
	tok := database.APIToken{
		TokenHash:   hash,
		AccountID:   accountID,
		GrainID:     grainID,
		Label:       label,
		Permissions: granted,
		Delivery:    delivery,
		CreatedAt:   now,
	}
	if body.ExpiresInDays > 0 {
		exp := now.Add(time.Duration(body.ExpiresInDays) * 24 * time.Hour)
		tok.ExpiresAt = &exp
	}
	if grainID != "" {
		info, err := tx.GrainInfo(grainID)
		if err != nil {
			s.log.Error("creating API token: reading grain title", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
			return
		}
		tok.GrainTitle = info.Title
	}
	if err := tx.AddAPIToken(tok); err != nil {
		s.log.Error("creating API token: inserting", "error", err, "hashPrefix", apiTokenIDPrefix(hash))
		s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
		return
	}
	if err := s.writeAudit(tx, accountID, auditActionAPITokenCreate, apiTokenID(hash),
		apiTokenAuditDetail(label, delivery, grainID, body.ExpiresInDays)); err != nil {
		s.log.Error("creating API token: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("creating API token: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create API token")
		return
	}
	s.log.Info("Created API token", "hashPrefix", apiTokenIDPrefix(hash),
		"account", accountID, "grain", grainID, "delivery", delivery)
	s.writeJSON(w, http.StatusOK, apiTokenCreateResponse{
		apiTokenJSON: apiTokenJSONFrom(tok),
		Token:        token,
	})
}

// handleAPITokenRevoke implements POST /account/api-tokens/{id}/revoke,
// where {id} is the token's full hash hex (the listing's id). Another
// account's token, an unknown id and an already-revoked token all answer 404
// so the route cannot be used to probe other accounts.
func (s *server) handleAPITokenRevoke(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	hash, err := hex.DecodeString(mux.Vars(req)["id"])
	if err != nil || len(hash) != 32 {
		s.writeJSONError(w, http.StatusBadRequest, "invalid API token id")
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("revoking API token: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke API token")
		return
	}
	defer tx.Rollback()
	revoked, err := tx.RevokeAPIToken(hash, accountID, time.Now())
	if err != nil {
		s.log.Error("revoking API token", "error", err, "hashPrefix", apiTokenIDPrefix(hash))
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke API token")
		return
	}
	if !revoked {
		s.writeJSONError(w, http.StatusNotFound, "no such API token")
		return
	}
	if err := s.writeAudit(tx, accountID, auditActionAPITokenRevoke, apiTokenID(hash), ""); err != nil {
		s.log.Error("revoking API token: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke API token")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("revoking API token: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke API token")
		return
	}
	s.log.Info("Revoked API token", "hashPrefix", apiTokenIDPrefix(hash), "account", accountID)
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
