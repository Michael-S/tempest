package servermain

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/mail"
	"zenhack.net/go/tempest/internal/server/settings"
)

// mailDir is a variable so tests can point it at a temp directory.
var mailDir = config.MailDir

func (s *server) mailStore() *mail.Store {
	return mail.NewStore(s.db, s.mailDir())
}

// inboundEmailEnabledFlag resolves INBOUND_EMAIL_ENABLED against its schema
// default: left unset it means "enabled iff a domain is configured", while an
// explicit stored or env false keeps inbound mail off even with a domain.
func (s *server) inboundEmailEnabledFlag(domain string) bool {
	enabled := s.settings.GetBool("INBOUND_EMAIL_ENABLED")
	if s.settings.Origin("INBOUND_EMAIL_ENABLED") == settings.OriginDefault {
		enabled = domain != ""
	}
	return enabled
}

// inboundMailConfig reads the live inbound-mail settings.
//
// INBOUND_EMAIL_ENABLED defaults to false unless INBOUND_MAIL_DOMAIN is set:
// an unset flag with a configured domain means enabled, while an explicit
// false keeps inbound mail off even when the domain is configured. An empty
// domain always disables all inbound mail (R1, R6).
func (s *server) inboundMailConfig() mail.Config {
	domain := strings.TrimSpace(s.settings.GetString("INBOUND_MAIL_DOMAIN"))
	enabled := s.inboundEmailEnabledFlag(domain)
	maxMessages := mail.DefaultMaxMessages
	if n := s.settings.GetInt("INBOUND_EMAIL_MAX_MESSAGES"); n > 0 {
		maxMessages = n
	}
	maxBytes := mail.DefaultMaxBytes
	if v := strings.TrimSpace(s.settings.GetString("INBOUND_EMAIL_MAX_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			maxBytes = n
		}
	}
	return mail.Config{
		Domain:      domain,
		MaxMessages: maxMessages,
		MaxBytes:    maxBytes,
		Enabled:     enabled && domain != "",
	}
}

// mailboxAddressJSON is one address-history row in the mailbox API.
type mailboxAddressJSON struct {
	ID          string `json:"id"`
	Address     string `json:"address"`
	CreatedAt   string `json:"createdAt"`
	RevokedAt   string `json:"revokedAt,omitempty"`
	RotatedFrom string `json:"rotatedFrom,omitempty"`
}

// mailboxResponse is the owner-facing mailbox state (M17-04 R6). The shell
// controls are completed in M17-06.
type mailboxResponse struct {
	Enabled   bool                 `json:"enabled"`
	Domain    string               `json:"domain"`
	Active    bool                 `json:"active"`
	Address   string               `json:"address"`
	Addresses []mailboxAddressJSON `json:"addresses"`
}

func (s *server) mailboxStateJSON(mailboxes []database.Mailbox, cfg mail.Config) mailboxResponse {
	resp := mailboxResponse{
		Enabled:   cfg.Active(),
		Domain:    cfg.Domain,
		Addresses: make([]mailboxAddressJSON, 0, len(mailboxes)),
	}
	for _, mb := range mailboxes {
		row := mailboxAddressJSON{
			ID:          mb.ID,
			Address:     cfg.Address(mb.ID),
			CreatedAt:   mb.CreatedAt.UTC().Format(time.RFC3339),
			RotatedFrom: mb.RotatedFrom,
		}
		if mb.RevokedAt != nil {
			row.RevokedAt = mb.RevokedAt.UTC().Format(time.RFC3339)
		}
		if mb.Active() && cfg.Active() {
			resp.Active = true
			resp.Address = row.Address
		}
		resp.Addresses = append(resp.Addresses, row)
	}
	return resp
}

// loadGrainMailboxes begins a transaction, verifies the caller owns the grain,
// and returns all address rows (including revoked history).
func (s *server) loadGrainMailboxes(w http.ResponseWriter, req *http.Request, grainID types.GrainID, accountID types.AccountID) ([]database.Mailbox, bool) {
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("mailbox: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mailbox")
		return nil, false
	}
	defer tx.Rollback()
	switch err := requireGrainOwner(tx, accountID, grainID); {
	case errors.Is(err, database.ErrNoSuchGrain):
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return nil, false
	case errors.Is(err, ErrNotGrainOwner):
		s.writeJSONError(w, http.StatusForbidden, "only the grain owner can manage its mailbox")
		return nil, false
	case err != nil:
		s.log.Error("mailbox: checking grain owner", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mailbox")
		return nil, false
	}
	mailboxes, err := tx.MailboxesForGrain(grainID)
	if err != nil {
		s.log.Error("mailbox: listing addresses", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not load mailbox")
		return nil, false
	}
	return mailboxes, true
}

func (s *server) writeMailboxResponse(w http.ResponseWriter, req *http.Request, grainID types.GrainID, accountID types.AccountID, status int) {
	mailboxes, ok := s.loadGrainMailboxes(w, req, grainID, accountID)
	if !ok {
		return
	}
	s.writeJSON(w, status, s.mailboxStateJSON(mailboxes, s.inboundMailConfig()))
}

// handleGrainMailboxGet implements GET /grain/{id}/mailbox: the grain owner's
// current address and history. Owner-only; shared viewers do not see it.
func (s *server) handleGrainMailboxGet(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	mailboxes, ok := s.loadGrainMailboxes(w, req, grainID, accountID)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, s.mailboxStateJSON(mailboxes, s.inboundMailConfig()))
}

// handleGrainMailboxRotate implements POST /grain/{id}/mailbox/rotate: creates
// the first address or replaces the active one. The old address stops
// resolving immediately.
func (s *server) handleGrainMailboxRotate(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	cfg := s.inboundMailConfig()
	if !cfg.Active() {
		s.writeJSONError(w, http.StatusConflict, "inbound email is disabled")
		return
	}
	if !s.authorizeMailboxGrain(w, req, grainID, accountID) {
		return
	}
	if _, err := s.mailStore().RotateMailbox(req.Context(), grainID, time.Now()); err != nil {
		s.log.Error("mailbox: rotating address", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not rotate address")
		return
	}
	s.writeMailboxResponse(w, req, grainID, accountID, http.StatusOK)
}

// handleGrainMailboxEnable implements POST /grain/{id}/mailbox/enable: creates
// an address when the grain has no active one; otherwise returns the active
// address unchanged.
func (s *server) handleGrainMailboxEnable(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	cfg := s.inboundMailConfig()
	if !cfg.Active() {
		s.writeJSONError(w, http.StatusConflict, "inbound email is disabled")
		return
	}
	if !s.authorizeMailboxGrain(w, req, grainID, accountID) {
		return
	}
	store := s.mailStore()
	if _, err := store.ActiveMailboxForGrain(req.Context(), grainID); errors.Is(err, database.ErrNoSuchMailbox) {
		if _, err := store.CreateMailbox(req.Context(), grainID, time.Now()); err != nil && !errors.Is(err, database.ErrMailboxExists) {
			s.log.Error("mailbox: creating address", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create address")
			return
		}
	} else if err != nil {
		s.log.Error("mailbox: checking active address", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create address")
		return
	}
	s.writeMailboxResponse(w, req, grainID, accountID, http.StatusOK)
}

// handleGrainMailboxDisable implements POST /grain/{id}/mailbox/disable: the
// active address is revoked immediately. Disabling an already-disabled grain
// is a no-op.
func (s *server) handleGrainMailboxDisable(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["id"])
	if !s.authorizeMailboxGrain(w, req, grainID, accountID) {
		return
	}
	if err := s.mailStore().RevokeMailbox(req.Context(), grainID, time.Now()); err != nil && !errors.Is(err, database.ErrNoSuchMailbox) {
		s.log.Error("mailbox: disabling address", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not disable address")
		return
	}
	s.writeMailboxResponse(w, req, grainID, accountID, http.StatusOK)
}

// authorizeMailboxGrain checks ownership in a short transaction and writes the
// error response on failure.
func (s *server) authorizeMailboxGrain(w http.ResponseWriter, req *http.Request, grainID types.GrainID, accountID types.AccountID) bool {
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("mailbox: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not update mailbox")
		return false
	}
	defer tx.Rollback()
	err = requireGrainOwner(tx, accountID, grainID)
	switch {
	case errors.Is(err, database.ErrNoSuchGrain):
		s.writeJSONError(w, http.StatusNotFound, "no such grain")
		return false
	case errors.Is(err, ErrNotGrainOwner):
		s.writeJSONError(w, http.StatusForbidden, "only the grain owner can manage its mailbox")
		return false
	case err != nil:
		s.log.Error("mailbox: checking grain owner", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not update mailbox")
		return false
	}
	return true
}
