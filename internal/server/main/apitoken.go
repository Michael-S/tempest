package servermain

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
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
	tx, err := s.db.Begin()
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
	tx, err := s.db.Begin()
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
		n := int(defs.Len())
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
	tx, err := s.db.Begin()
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
