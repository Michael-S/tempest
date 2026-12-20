package servermain

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// Shell bridge sharing endpoints (M12-11).
//
// These handlers are a thin adapter over the existing server operations:
// sharing tokens use makeSharingToken/requireGrainOwner, grants use the
// addNamedGrant/listNamedGrants/removeNamedGrant helpers extracted from the
// capnp UiView.Controller methods, the cross-grain link list uses
// listSharingLinkGroups from UserSession.listSharingTokens, account lookup
// uses lookupAccounts from UserSession.findAccounts, and redemption uses
// redeemShareLink from ExternalApi.Restore. No SQL lives here.

type shellSharingTokenDTO struct {
	ID          string `json:"id"`
	Note        string `json:"note"`
	Permissions []bool `json:"permissions"`
	Created     uint64 `json:"created"`
}

type shellSharingTokensResponse struct {
	Tokens []shellSharingTokenDTO `json:"tokens"`
}

type shellMakeSharingTokenRequest struct {
	Permissions      []bool `json:"permissions"`
	Note             string `json:"note"`
	ExpiresInSeconds uint32 `json:"expiresInSeconds"`
}

type shellMakeSharingTokenResponse struct {
	Token string `json:"token"`
}

type shellRevokeSharingTokenRequest struct {
	ID string `json:"id"`
}

type shellSharingLinkGrainDTO struct {
	GrainID    string                 `json:"grainId"`
	GrainTitle string                 `json:"grainTitle"`
	Tokens     []shellSharingTokenDTO `json:"tokens"`
}

type shellSharingLinksResponse struct {
	Grains []shellSharingLinkGrainDTO `json:"grains"`
}

type shellGrantDTO struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
	Handle      string `json:"handle"`
	Permissions []bool `json:"permissions"`
	Note        string `json:"note"`
	Created     uint64 `json:"created"`
	GrantorID   string `json:"grantorId"`
}

type shellGrantsResponse struct {
	Grants []shellGrantDTO `json:"grants"`
}

type shellAddGrantRequest struct {
	Grantee     string `json:"grantee"`
	Permissions []bool `json:"permissions"`
	Note        string `json:"note"`
}

type shellRemoveGrantRequest struct {
	Grantee string `json:"grantee"`
}

type shellAccountLookupDTO struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Handle      string `json:"handle"`
	Email       string `json:"email"`
}

type shellAccountsResponse struct {
	Accounts []shellAccountLookupDTO `json:"accounts"`
}

type shellRedeemShareLinkRequest struct {
	SturdyRef string `json:"sturdyRef"`
}

type shellRedeemShareLinkResponse struct {
	Grain shellGrainDTO `json:"grain"`
}

// shellSharingTokenDTOFromInfo copies one listed token into its JSON DTO. The
// id is the sha256 hash of the token as unpadded base64url, permissions are
// always an array (never null) and a zero creation time stays 0.
func shellSharingTokenDTOFromInfo(token database.SharingTokenInfo) shellSharingTokenDTO {
	perms := make([]bool, len(token.Permissions))
	copy(perms, token.Permissions)
	var created uint64
	if !token.CreatedAt.IsZero() {
		created = uint64(token.CreatedAt.Unix())
	}
	return shellSharingTokenDTO{
		ID:          base64.RawURLEncoding.EncodeToString(token.ID),
		Note:        token.Note,
		Permissions: perms,
		Created:     created,
	}
}

// decodeShellSharingTokenID decodes a listing's token id strictly: unpadded
// base64url naming exactly the 32-byte sha256 hash. Anything else is a 400.
func decodeShellSharingTokenID(s string) ([]byte, error) {
	if s == "" {
		return nil, errors.New("id is required")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z',
			c >= 'a' && c <= 'z',
			c >= '0' && c <= '9',
			c == '-', c == '_':
		default:
			return nil, errors.New("id is not unpadded base64url")
		}
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(raw) != sha256.Size {
		return nil, errors.New("invalid sharing token id")
	}
	return raw, nil
}

// handleShellMakeSharingToken implements
// POST /shell/api/grains/{id}/sharing-tokens. It runs makeSharingToken (owner
// or admin rules, role check, org policy, permission clamping and the empty
// request guard) exactly as the capnp method does. The note is stored as sent:
// the 255-rune cap is client-side (maxShareNoteLen in the wasm shell) and the
// capnp method never truncated it either.
func (s *server) handleShellMakeSharingToken(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])
	if id == "" {
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return
	}

	var payload shellMakeSharingTokenRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell make sharing token: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create sharing link")
		return
	}
	defer tx.Rollback()
	token, err := makeSharingToken(
		tx, accountID, id, payload.Permissions, payload.Note, payload.ExpiresInSeconds,
	)
	if err != nil {
		s.writeShellPanelError(w, id, "make sharing token", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell make sharing token: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create sharing link")
		return
	}
	s.writeJSON(w, http.StatusOK, shellMakeSharingTokenResponse{Token: token})
}

// handleShellListSharingTokens implements
// GET /shell/api/grains/{id}/sharing-tokens: the grain's live links, owner
// only (requireGrainOwner, as UiView.Controller.listSharingTokens).
func (s *server) handleShellListSharingTokens(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell list sharing tokens: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	defer tx.Rollback()
	if err := requireGrainOwner(tx, accountID, id); err != nil {
		s.writeShellPanelError(w, id, "list sharing tokens", err)
		return
	}
	tokens, err := tx.SharingTokensForGrain(id)
	if err != nil {
		s.writeShellPanelError(w, id, "list sharing tokens", err)
		return
	}
	out := make([]shellSharingTokenDTO, 0, len(tokens))
	for _, token := range tokens {
		out = append(out, shellSharingTokenDTOFromInfo(token))
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell list sharing tokens: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	s.writeJSON(w, http.StatusOK, shellSharingTokensResponse{Tokens: out})
}

// handleShellRevokeSharingToken implements
// POST /shell/api/grains/{id}/sharing-tokens/revoke: owner only, the id is an
// unpadded base64url sha256 decoded strictly, and the delete is the same
// Tx.RevokeSharingToken the capnp method uses.
func (s *server) handleShellRevokeSharingToken(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	var payload shellRevokeSharingTokenRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	tokenID, err := decodeShellSharingTokenID(payload.ID)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell revoke sharing token: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sharing link")
		return
	}
	defer tx.Rollback()
	if err := requireGrainOwner(tx, accountID, id); err != nil {
		s.writeShellPanelError(w, id, "revoke sharing token", err)
		return
	}
	if err := tx.RevokeSharingToken(tokenID); err != nil {
		s.writeShellPanelError(w, id, "revoke sharing token", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell revoke sharing token: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not revoke sharing link")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{})
}

// handleShellSharingLinks implements GET /shell/api/sharing-links: the
// cross-grain grouped snapshot UserSession.listSharingTokens returns, user
// role only.
func (s *server) handleShellSharingLinks(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell sharing links: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	defer tx.Rollback()
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell sharing links: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	groups, err := listSharingLinkGroups(tx, accountID)
	if err != nil {
		s.log.Error("shell sharing links: listing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	out := make([]shellSharingLinkGrainDTO, 0, len(groups))
	for _, group := range groups {
		tokens := make([]shellSharingTokenDTO, 0, len(group.Tokens))
		for _, token := range group.Tokens {
			tokens = append(tokens, shellSharingTokenDTOFromInfo(token))
		}
		out = append(out, shellSharingLinkGrainDTO{
			GrainID:    string(group.Grain.ID),
			GrainTitle: group.Grain.Title,
			Tokens:     tokens,
		})
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell sharing links: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list sharing links")
		return
	}
	s.writeJSON(w, http.StatusOK, shellSharingLinksResponse{Grains: out})
}

// handleShellListGrants implements GET /shell/api/grains/{id}/grants. It uses
// listNamedGrants, so the owner/admin authorization matches ListGrants.
func (s *server) handleShellListGrants(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell list grants: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grants")
		return
	}
	defer tx.Rollback()
	entries, err := listNamedGrants(tx, sess.Credential, id)
	if err != nil {
		s.writeShellPanelError(w, id, "list grants", err)
		return
	}
	out := make([]shellGrantDTO, 0, len(entries))
	for _, entry := range entries {
		g := entry.Grant
		perms := make([]bool, len(g.Permissions))
		copy(perms, g.Permissions)
		var created uint64
		if !g.CreatedAt.IsZero() {
			created = uint64(g.CreatedAt.Unix())
		}
		out = append(out, shellGrantDTO{
			AccountID:   string(g.GranteeID),
			DisplayName: entry.Account.DisplayName,
			Handle:      entry.Account.Handle,
			Permissions: perms,
			Note:        g.Note,
			Created:     created,
			GrantorID:   string(g.GrantorID),
		})
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell list grants: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grants")
		return
	}
	s.writeJSON(w, http.StatusOK, shellGrantsResponse{Grants: out})
}

// handleShellAddGrant implements POST /shell/api/grains/{id}/grants through the
// shared addNamedGrant helper (permission bits stored exactly as given per
// M2-04 decision 4, grantee-exists check, org policy, owner/admin rule).
func (s *server) handleShellAddGrant(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	var payload shellAddGrantRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if payload.Grantee == "" {
		s.writeJSONError(w, http.StatusBadRequest, "grantee is required")
		return
	}
	perms := payload.Permissions
	if perms == nil {
		perms = []bool{}
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell add grant: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not add grant")
		return
	}
	defer tx.Rollback()
	if err := addNamedGrant(tx, sess.Credential, id, payload.Grantee, perms, payload.Note); err != nil {
		s.writeShellPanelError(w, id, "add grant", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell add grant: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not add grant")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{})
}

// handleShellRemoveGrant implements POST /shell/api/grains/{id}/grants/remove
// through removeNamedGrant: it deletes only the caller's own grant row.
func (s *server) handleShellRemoveGrant(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	id := types.GrainID(mux.Vars(req)["id"])

	var payload shellRemoveGrantRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if payload.Grantee == "" {
		s.writeJSONError(w, http.StatusBadRequest, "grantee is required")
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell remove grant: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not remove grant")
		return
	}
	defer tx.Rollback()
	if err := removeNamedGrant(tx, sess.Credential, id, payload.Grantee); err != nil {
		s.writeShellPanelError(w, id, "remove grant", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell remove grant: committing", "grain", id, "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not remove grant")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{})
}

// handleShellAccountsLookup implements GET /shell/api/accounts?query=<text>:
// user role only, using lookupAccounts (same matching and email privacy as
// UserSession.findAccounts). An empty query returns an empty list without
// querying.
func (s *server) handleShellAccountsLookup(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell accounts lookup: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not look up accounts")
		return
	}
	defer tx.Rollback()
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		s.log.Error("shell accounts lookup: reading role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not look up accounts")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	query := strings.TrimSpace(req.URL.Query().Get("query"))
	accounts := []shellAccountLookupDTO{}
	if query != "" {
		accounts, err = lookupAccounts(tx, role, query)
		if err != nil {
			s.log.Error("shell accounts lookup: querying", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not look up accounts")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell accounts lookup: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not look up accounts")
		return
	}
	s.writeJSON(w, http.StatusOK, shellAccountsResponse{Accounts: accounts})
}

// handleShellRedeemShareLink implements POST /shell/api/share-links/redeem.
// It runs redeemShareLink (the sharing-token branch of ExternalApi.Restore):
// the keyring grant is attached and committed before the grain DTO is
// returned. A guest session is accepted, as Restore accepts a guest credential.
func (s *server) handleShellRedeemShareLink(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	var payload shellRedeemShareLinkRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if payload.SturdyRef == "" {
		s.writeJSONError(w, http.StatusBadRequest, "sturdyRef is required")
		return
	}
	if sess.Credential.Type == "" {
		s.writeJSONError(w, http.StatusUnauthorized, ErrNotLoggedIn.Error())
		return
	}

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell redeem share link: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not redeem share link")
		return
	}
	defer tx.Rollback()
	redeemed, err := s.redeemShareLink(
		req.Context(), tx, sess, accountID, []byte(payload.SturdyRef),
	)
	if err != nil {
		s.writeShellPanelError(w, "", "redeem share link", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("shell redeem share link: committing", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not redeem share link")
		return
	}
	s.log.Info("share link redeemed",
		"grain", string(redeemed.Grain.ID),
		"account", string(accountID),
		"permissions", len(redeemed.Permissions),
	)
	s.writeJSON(w, http.StatusOK, shellRedeemShareLinkResponse{Grain: redeemed.DTO})
}
