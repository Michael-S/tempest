package servermain

// Server-to-server grain transfers (M17-08).
//
// Two Tempest servers exchange selected grains with short-lived bearer
// tokens. An owner creates an outgoing authorization (POST /transfers/outgoing)
// and receives a token plus the URL another server posts as its transfer
// source. The peer pulls GET /transfers/list and GET /transfers/backup/{id}
// with `Authorization: Bearer <token>`; the token is stored only as a SHA-256
// hash and never listed or logged. On the receiving side
// (POST /transfers/incoming) the list is fetched over an SSRF-checked,
// pinned HTTP client, the selected grains are downloaded into temporary files
// under the server's temp directory, validated as Sandstorm-format backups
// (M17-07) and restored through the normal restore path, so a missing app is a
// per-grain refusal and a failed restore leaves no partial grain row.
//
// Transfer records are persisted so status survives a restart, but a running
// incoming transfer is aborted by a shutdown and is not resumed: the sealed
// remote token is only ever used by the worker that created it.

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

const (
	// Setting names. They are owned by the transfer policy (M17-08) and the
	// shell/admin surfaces are built in M17-09.
	transferEnabledSetting      = "TRANSFERS_ENABLED"
	transferAllowPrivateSetting = "TRANSFERS_ALLOW_PRIVATE"
	transferMaxBytesSetting     = "TRANSFERS_MAX_BYTES"
	transferMaxActiveSetting    = "TRANSFERS_MAX_ACTIVE"
	transferAllowedHostsSetting = "TRANSFERS_ALLOWED_HOSTS"

	// Defaults matching capnp/settings.capnp.
	defaultTransferMaxBytes  uint64 = 2 << 30 // 2 GiB
	defaultTransferMaxActive        = 1

	// transferListTimeout bounds one list fetch; transferGrainTimeout is a
	// variable so tests can shorten the per-grain download/restore budget.
	transferListTimeout = 30 * time.Second

	// transferListMaxBytes bounds the JSON list fetch; a remote server cannot
	// make this server buffer more than 1 MiB of metadata.
	transferListMaxBytes int64 = 1 << 20

	// transferMaxRemoteGrains bounds how many grain entries a list may carry.
	transferMaxRemoteGrains = 2000

	// transferMaxBodyBytes bounds the JSON request bodies for outgoing and
	// incoming creation.
	transferMaxBodyBytes int64 = 64 << 10

	// transferTokenLen is the hex length of a transfer token (32 random bytes,
	// matching Sandstorm's token shape).
	transferTokenLen = 64

	// transferLogPrefixLen is the hash prefix used in log/audit lines. An
	// identifier, never the plaintext token.
	transferLogPrefixLen = 12
)

var (
	// transferHTTPTransport is the test seam for outbound transfer HTTP
	// (list fetch and backup download). nil means the production SSRF-policy
	// transport, built from the live settings. Tests inject a server's client
	// transport (which bypasses the policy, exactly like installURLTransport).
	transferHTTPTransport http.RoundTripper

	// transferTokenTTL is how long an outgoing token stays usable and how
	// long an incoming transfer's row is kept as a token holder. Variable so
	// tests can make tokens expire without sleeping.
	transferTokenTTL = 24 * time.Hour

	// transferGrainTimeout bounds one grain download + restore.
	transferGrainTimeout = 10 * time.Minute

	// transferCompletedRetention is how long finished transfers stay in the
	// history before the purge deletes them.
	transferCompletedRetention = 7 * 24 * time.Hour
)

// ---------------------------------------------------------------------------
// Policy and settings

func (s *server) transfersEnabled() bool {
	if s.settings == nil {
		return true
	}
	return s.settings.GetBool(transferEnabledSetting)
}

// transferPolicy returns the SSRF policy for platform-initiated transfer
// fetches. Like install-by-URL it has its own opt-in setting
// (TRANSFERS_ALLOW_PRIVATE) and never consults ALLOW_PRIVATE_NETWORK; loopback,
// link-local, multicast, unspecified, broadcast and the server's own addresses
// are always refused.
func (s *server) transferPolicy() networkPolicy {
	var src settings.Source
	if s != nil {
		src = s.settings
	}
	return networkPolicy{
		settings:       src,
		privateSetting: transferAllowPrivateSetting,
		resolver:       net.DefaultResolver,
		selfAddrs:      localAddresses(),
	}
}

// transferMaxBytes reads TRANSFERS_MAX_BYTES, falling back to the default on
// an empty or malformed value (with a warning rather than a panic).
func (s *server) transferMaxBytes() uint64 {
	if s.settings == nil {
		return defaultTransferMaxBytes
	}
	raw := strings.TrimSpace(s.settings.GetString(transferMaxBytesSetting))
	if raw == "" {
		return defaultTransferMaxBytes
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || n == 0 {
		if s.log != nil {
			s.log.Warn("invalid transfer size limit; using default",
				"setting", transferMaxBytesSetting, "value", raw)
		}
		return defaultTransferMaxBytes
	}
	return n
}

// transferMaxActive reads TRANSFERS_MAX_ACTIVE (concurrent incoming transfers
// per account), falling back to the default on a bad value.
func (s *server) transferMaxActive() int {
	if s.settings == nil {
		return defaultTransferMaxActive
	}
	raw := strings.TrimSpace(s.settings.GetString(transferMaxActiveSetting))
	if raw == "" {
		return defaultTransferMaxActive
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		if s.log != nil {
			s.log.Warn("invalid transfer concurrency limit; using default",
				"setting", transferMaxActiveSetting, "value", raw)
		}
		return defaultTransferMaxActive
	}
	return n
}

// transferAllowedHosts parses TRANSFERS_ALLOWED_HOSTS: a comma-separated list
// of host or host:port entries compared case-insensitively. Empty means any
// host the SSRF policy permits.
func (s *server) transferAllowedHosts() []string {
	if s.settings == nil {
		return nil
	}
	raw := s.settings.GetString(transferAllowedHostsSetting)
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var ret []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry != "" {
			ret = append(ret, entry)
		}
	}
	return ret
}

// transferHostAllowed reports whether the peer host (hostname and host:port)
// passes the optional allowlist.
func (s *server) transferHostAllowed(hostname, hostport string) bool {
	allowed := s.transferAllowedHosts()
	if len(allowed) == 0 {
		return true
	}
	hn := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(hostname), "."))
	hp := strings.ToLower(strings.TrimSpace(hostport))
	for _, entry := range allowed {
		if entry == hn || entry == hp {
			return true
		}
	}
	return false
}

// isLocalhostName reports whether host is localhost or a loopback IP literal.
// Plain HTTP transfers are permitted only for such hosts (R3); the SSRF policy
// still refuses loopback hosts in production.
func isLocalhostName(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateTransferServerURL enforces the server-URL shape R2/R3 require:
// http or https, a host, no userinfo, no path (a lone "/" is tolerated) and
// no query/fragment, and https outside localhost.
func validateTransferServerURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("a server URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid server URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("server URL must use http or https")
	}
	if u.User != nil {
		return nil, errors.New("server URL must not contain credentials")
	}
	if u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("server URL must include a host")
	}
	if u.Opaque != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("server URL must not include a path or query")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("server URL must not include a path or query")
	}
	if scheme == "http" && !isLocalhostName(u.Hostname()) {
		return nil, errors.New("server URL must use https outside localhost")
	}
	return &url.URL{Scheme: scheme, Host: u.Host}, nil
}

// validateTransferDestination validates an outgoing destination (informational,
// so it is not DNS-resolved here) against the URL shape and allowlist.
func (s *server) validateTransferDestination(raw string) (*url.URL, error) {
	u, err := validateTransferServerURL(raw)
	if err != nil {
		return nil, err
	}
	if !s.transferHostAllowed(u.Hostname(), u.Host) {
		return nil, fmt.Errorf("destination host %q is not in %s",
			u.Hostname(), transferAllowedHostsSetting)
	}
	return u, nil
}

// defaultTransferTransport returns the server's cached policy transport for
// transfer fetches when no test transport is injected, so connections are
// reused instead of leaking a transport per request.
func (s *server) defaultTransferTransport() *http.Transport {
	s.transferHTTPOnce.Do(func() {
		s.transferHTTP = installURLTransportFor(newPolicyDialer(s.transferPolicy()))
	})
	return s.transferHTTP
}

// transferHTTPClient builds the client used for list and backup fetches. With
// no test transport injected it dials only addresses the SSRF policy checked
// (installURLTransportFor's pinned policyDialer, shared with install-by-URL),
// sends no cookies (no Jar) and refuses redirects.
func (s *server) transferHTTPClient() *http.Client {
	tr := transferHTTPTransport
	if tr == nil {
		tr = s.defaultTransferTransport()
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("transfer peer redirects are not allowed")
		},
	}
}

// ---------------------------------------------------------------------------
// Token helpers

func newTransferID() string {
	return tokenutil.Gen128Base64()
}

// generateTransferToken returns a new 64-hex-character token and its sha256
// hash (the only form stored for an outgoing transfer).
func generateTransferToken() (plain string, hash []byte) {
	plain = hex.EncodeToString(tokenutil.GenToken())
	return plain, tokenutil.HashToken(plain)
}

// validTransferToken checks the token shape: exactly 64 lowercase hex
// characters, the same shape Sandstorm uses.
func validTransferToken(token string) bool {
	if len(token) != transferTokenLen {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// transferTokenPrefix is the short hash prefix used in logs and audits.
func transferTokenPrefix(hash []byte) string {
	id := hex.EncodeToString(hash)
	if len(id) > transferLogPrefixLen {
		return id[:transferLogPrefixLen]
	}
	return id
}

// transferForbidden writes the single opaque 403 every bearer-token failure
// uses, so an invalid, expired, cancelled or unknown token cannot be told
// apart. A cookie alone never authenticates these routes (R5).
func (s *server) transferForbidden(w http.ResponseWriter) {
	w.Header().Set("Vary", "Authorization")
	s.writeJSONError(w, http.StatusForbidden, "forbidden")
}

// authenticateOutgoingTransfer resolves the bearer token presented to a
// transfer pull route. It reads only the Authorization header (no cookie),
// looks the token up by hash, compares the hash in constant time, and refuses
// anything that is not an active, unexpired outgoing transfer of an enabled
// account.
func (s *server) authenticateOutgoingTransfer(
	w http.ResponseWriter,
	req *http.Request,
) (database.Transfer, bool) {
	token, ok := bearerTokenFromRequest(req)
	if !ok || token == "" {
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	hash := tokenutil.HashToken(token)
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("transfer auth: begin", "error", err,
			"hashPrefix", transferTokenPrefix(hash))
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	defer tx.Rollback()

	tr, err := tx.TransferByTokenHash(hash)
	if err != nil {
		if !errors.Is(err, database.ErrNoSuchTransfer) {
			s.log.Error("transfer auth: lookup", "error", err,
				"hashPrefix", transferTokenPrefix(hash))
		}
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	if subtle.ConstantTimeCompare(hash, tr.TokenHash) != 1 {
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	if tr.Direction != database.TransferDirectionOutgoing ||
		tr.Status != database.TransferStatusActive ||
		tr.Expired(time.Now()) {
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	disabled, err := tx.AccountDisabled(tr.AccountID)
	if err != nil || disabled {
		if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
			s.log.Error("transfer auth: account", "error", err,
				"hashPrefix", transferTokenPrefix(hash))
		}
		s.transferForbidden(w)
		return database.Transfer{}, false
	}
	return tr, true
}

// ---------------------------------------------------------------------------
// JSON shapes

type transferOutgoingRequest struct {
	Destination string   `json:"destination"`
	GrainIDs    []string `json:"grainIds"`
}

type transferOutgoingResponse struct {
	ID        string `json:"id"`
	Token     string `json:"token"`
	ListURL   string `json:"listUrl"`
	BackupURL string `json:"backupUrl"`
	ExpiresAt string `json:"expiresAt"`
}

type transferIncomingRequest struct {
	Source string   `json:"source"`
	Token  string   `json:"token"`
	Grains []string `json:"grains"`
}

// transferRetryRequest optionally narrows POST /transfers/incoming/{id}/retry
// to specific failed grains; an empty list retries every failed grain.
type transferRetryRequest struct {
	GrainIDs []string `json:"grainIds"`
}

// transferRemoteGrain is one grain entry of the remote list response, also
// used for the incoming preview (before anything is persisted).
type transferRemoteGrain struct {
	ID         string `json:"id"`
	AppID      string `json:"appId"`
	AppVersion uint32 `json:"appVersion"`
	PackageID  string `json:"packageId"`
	Title      string `json:"title"`
	Size       uint64 `json:"size"`
	LastUsed   int64  `json:"lastUsed"`
}

type transferListGrainJSON struct {
	ID         string `json:"id"`
	AppID      string `json:"appId"`
	AppVersion uint32 `json:"appVersion"`
	PackageID  string `json:"packageId"`
	Title      string `json:"title"`
	Size       uint64 `json:"size"`
	LastUsed   int64  `json:"lastUsed"`
}

type transferGrainJSON struct {
	GrainID      string `json:"grainId"`
	Title        string `json:"title"`
	AppID        string `json:"appId"`
	AppVersion   uint32 `json:"appVersion"`
	PackageID    string `json:"packageId"`
	Size         uint64 `json:"size"`
	LastUsed     int64  `json:"lastUsed"`
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	LocalGrainID string `json:"localGrainId,omitempty"`
}

type transferJSON struct {
	ID          string              `json:"id"`
	Direction   string              `json:"direction"`
	Status      string              `json:"status"`
	Source      string              `json:"source,omitempty"`
	Destination string              `json:"destination,omitempty"`
	CreatedAt   string              `json:"createdAt"`
	ExpiresAt   string              `json:"expiresAt"`
	CompletedAt *string             `json:"completedAt,omitempty"`
	CancelledAt *string             `json:"cancelledAt,omitempty"`
	Error       string              `json:"error,omitempty"`
	Grains      []transferGrainJSON `json:"grains"`
}

// transferPolicyFields is the live transfer policy the shell reads to disable
// controls the server would refuse (M17-09). It is embedded at the top level of
// the list, detail and retry responses, never per transfer.
type transferPolicyFields struct {
	Enabled      bool `json:"enabled"`
	Offline      bool `json:"offline"`
	MaxActive    int  `json:"maxActive"`
	AllowPrivate bool `json:"allowPrivate"`
}

type transfersListResponse struct {
	Transfers []transferJSON `json:"transfers"`
	transferPolicyFields
}

type transferDetailResponse struct {
	transferJSON
	transferPolicyFields
}

// transferPolicyFieldsSnapshot reads the live transfer policy from settings.
func (s *server) transferPolicyFieldsSnapshot() transferPolicyFields {
	allowPrivate := false
	if s.settings != nil {
		allowPrivate = s.settings.GetBool(transferAllowPrivateSetting)
	}
	return transferPolicyFields{
		Enabled:      s.transfersEnabled(),
		Offline:      s.offlineModeEnabled(),
		MaxActive:    s.transferMaxActive(),
		AllowPrivate: allowPrivate,
	}
}

// transferOwnedGrainJSON is one selectable owned live grain on the outgoing
// picker (GET /transfers/outgoing/grains).
type transferOwnedGrainJSON struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	AppID      string `json:"appId"`
	AppVersion uint32 `json:"appVersion"`
	PackageID  string `json:"packageId"`
	Size       uint64 `json:"size"`
}

func formatTransferTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func formatTransferTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTransferTime(*t)
	return &s
}

func transferJSONFrom(tr database.Transfer, rows []database.TransferGrain) transferJSON {
	out := transferJSON{
		ID:          tr.ID,
		Direction:   tr.Direction,
		Status:      tr.Status,
		CreatedAt:   formatTransferTime(tr.CreatedAt),
		ExpiresAt:   formatTransferTime(tr.ExpiresAt),
		CompletedAt: formatTransferTimePtr(tr.CompletedAt),
		CancelledAt: formatTransferTimePtr(tr.CancelledAt),
		Error:       tr.Error,
		Grains:      make([]transferGrainJSON, 0, len(rows)),
	}
	if tr.Direction == database.TransferDirectionIncoming {
		out.Source = tr.RemoteURL
	} else {
		out.Destination = tr.RemoteURL
	}
	for _, g := range rows {
		out.Grains = append(out.Grains, transferGrainJSON{
			GrainID:      string(g.GrainID),
			Title:        g.Title,
			AppID:        g.AppID,
			AppVersion:   g.AppVersion,
			PackageID:    g.PackageID,
			Size:         g.Size,
			LastUsed:     g.LastUsed,
			Status:       g.Status,
			Reason:       g.Reason,
			LocalGrainID: string(g.LocalGrainID),
		})
	}
	return out
}

func (s *server) loadTransferDTO(id string) (transferJSON, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return transferJSON{}, err
	}
	defer tx.Rollback()
	tr, err := tx.TransferByID(id)
	if err != nil {
		return transferJSON{}, err
	}
	rows, err := tx.TransferGrainRows(id)
	if err != nil {
		return transferJSON{}, err
	}
	return transferJSONFrom(tr, rows), nil
}

// ---------------------------------------------------------------------------
// User-facing routes (session + CSRF)

// handleTransferOutgoingCreate implements POST /transfers/outgoing: it
// authorizes the caller's selected grains (or all owned live grains when
// grainIds is omitted) for transfer, returns a bearer token once, and records
// only its sha256 hash.
func (s *server) handleTransferOutgoingCreate(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}

	var body transferOutgoingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, transferMaxBodyBytes))
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	var destURL *url.URL
	if strings.TrimSpace(body.Destination) != "" {
		var err error
		destURL, err = s.validateTransferDestination(body.Destination)
		if err != nil {
			s.writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("creating outgoing transfer: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	defer tx.Rollback()

	role, err := tx.AccountRole(accountID)
	if err != nil {
		s.log.Error("creating outgoing transfer: role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}

	live, err := tx.OwnedLiveGrains(accountID)
	if err != nil {
		s.log.Error("creating outgoing transfer: listing grains", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	liveByID := make(map[types.GrainID]database.LiveGrain, len(live))
	for _, g := range live {
		liveByID[g.ID] = g
	}
	var selected []database.LiveGrain
	if len(body.GrainIDs) > 0 {
		seen := make(map[types.GrainID]bool, len(body.GrainIDs))
		for _, raw := range body.GrainIDs {
			id := types.GrainID(strings.TrimSpace(raw))
			if id == "" {
				s.writeJSONError(w, http.StatusBadRequest, "grain id is required")
				return
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			g, ok := liveByID[id]
			if !ok {
				// Unknown, another account's or trashed: the same answer, so
				// the endpoint cannot probe grains.
				s.writeJSONError(w, http.StatusNotFound, "no such grain")
				return
			}
			selected = append(selected, g)
		}
	} else {
		selected = live
	}
	if len(selected) == 0 {
		s.writeJSONError(w, http.StatusConflict, "no grains are available to transfer")
		return
	}

	now := time.Now()
	plainToken, hash := generateTransferToken()
	tr := database.Transfer{
		ID:        newTransferID(),
		Direction: database.TransferDirectionOutgoing,
		AccountID: accountID,
		TokenHash: hash,
		Status:    database.TransferStatusActive,
		CreatedAt: now,
		ExpiresAt: now.Add(transferTokenTTL),
	}
	if destURL != nil {
		tr.RemoteURL = destURL.String()
	}
	if err := tx.AddTransfer(tr); err != nil {
		s.log.Error("creating outgoing transfer: insert", "error", err,
			"hashPrefix", transferTokenPrefix(hash))
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	for _, g := range selected {
		if err := tx.AddTransferGrain(database.TransferGrain{
			TransferID: tr.ID,
			GrainID:    g.ID,
			Title:      g.Title,
			AppID:      g.AppID,
			AppVersion: g.AppVersion,
			PackageID:  g.PackageID,
			Size:       g.Size,
			Status:     database.TransferGrainAvailable,
		}); err != nil {
			s.log.Error("creating outgoing transfer: insert grain", "error", err,
				"hashPrefix", transferTokenPrefix(hash))
			s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
			return
		}
	}
	detail := fmt.Sprintf("grains=%d destination=%s expiresAt=%s",
		len(selected), transferDestinationLabel(destURL),
		formatTransferTime(tr.ExpiresAt))
	if err := s.writeAudit(tx, accountID, auditActionTransferOutgoingCreate,
		tr.ID, detail); err != nil {
		s.log.Error("creating outgoing transfer: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("creating outgoing transfer: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not create transfer")
		return
	}
	s.log.Info("Created outgoing transfer token",
		"transfer", tr.ID, "account", accountID, "grains", len(selected),
		"hashPrefix", transferTokenPrefix(hash))
	base := strings.TrimRight(s.cfg.HTTP.BaseURL(), "/")
	s.writeJSON(w, http.StatusOK, transferOutgoingResponse{
		ID:        tr.ID,
		Token:     plainToken,
		ListURL:   base + "/transfers/list",
		BackupURL: base + "/transfers/backup/{grainId}",
		ExpiresAt: formatTransferTime(tr.ExpiresAt),
	})
}

func transferDestinationLabel(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Host
}

// handleTransferList implements GET /transfers/list (Bearer token): the
// selected grains that are still owned and live, with their current package
// identity and stored size.
func (s *server) handleTransferList(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Vary", "Authorization")
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}
	tr, ok := s.authenticateOutgoingTransfer(w, req)
	if !ok {
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("transfer list: begin", "error", err, "transfer", tr.ID)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	defer tx.Rollback()
	rows, err := tx.TransferGrainRows(tr.ID)
	if err != nil {
		s.log.Error("transfer list: grains", "error", err, "transfer", tr.ID)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	live, err := tx.OwnedLiveGrains(tr.AccountID)
	if err != nil {
		s.log.Error("transfer list: owned grains", "error", err, "transfer", tr.ID)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	selected := make(map[types.GrainID]bool, len(rows))
	for _, g := range rows {
		selected[g.GrainID] = true
	}
	out := make([]transferListGrainJSON, 0, len(live))
	for _, g := range live {
		if !selected[g.ID] {
			continue
		}
		out = append(out, transferListGrainJSON{
			ID:         string(g.ID),
			AppID:      g.AppID,
			AppVersion: g.AppVersion,
			PackageID:  g.PackageID,
			Title:      g.Title,
			Size:       g.Size,
			LastUsed:   s.grainLastUsed(g.ID),
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"grains": out})
}

// grainLastUsed approximates a grain's last-used timestamp from its sandbox
// directory mtime (Tempest has no lastUsed column); 0 when the grain has never
// started.
func (s *server) grainLastUsed(id types.GrainID) int64 {
	info, err := os.Stat(filepath.Join(s.grainsDir(), string(id), "sandbox"))
	if err != nil {
		return 0
	}
	return info.ModTime().Unix()
}

// handleTransferBackup implements GET /transfers/backup/{grainId} (Bearer
// token): streams a Sandstorm-format backup (M17-07) for a selected grain the
// transfer's owner still owns and has not trashed.
func (s *server) handleTransferBackup(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Vary", "Authorization")
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}
	tr, ok := s.authenticateOutgoingTransfer(w, req)
	if !ok {
		return
	}
	grainID := types.GrainID(mux.Vars(req)["grainId"])
	if grainID == "" {
		http.Error(w, "no such grain", http.StatusNotFound)
		return
	}
	title, metaBytes, ok := s.authorizeTransferBackup(w, tr, grainID)
	if !ok {
		return
	}
	// The transaction is rolled back; stop the grain before walking its
	// sandbox, exactly like the owner's own backup download.
	if killed, found := s.dropGrainRuntime(grainID); found {
		killed.Wait()
	}
	s.auditTransfer(tr.AccountID, auditActionTransferBackup, string(grainID),
		"transfer="+tr.ID)

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backupFilename(title)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	sandboxDir := filepath.Join(s.grainsDir(), string(grainID), "sandbox")
	if err := writeGrainBackupWithFormat(w, metaBytes, sandboxDir, grainBackupFormatSandstorm); err != nil {
		s.log.Debug("streaming transfer backup failed", "error", err,
			"transfer", tr.ID, "grain", grainID)
	}
}

// authorizeTransferBackup checks the grain is selected by tr, owned by the
// transfer's account and not trashed, and encodes its Sandstorm-format
// metadata.
func (s *server) authorizeTransferBackup(
	w http.ResponseWriter,
	tr database.Transfer,
	grainID types.GrainID,
) (title string, metaBytes []byte, ok bool) {
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("transfer backup: begin", "error", err, "transfer", tr.ID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	defer tx.Rollback()

	rows, err := tx.TransferGrainRows(tr.ID)
	if err != nil {
		s.log.Error("transfer backup: grains", "error", err, "transfer", tr.ID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	selected := false
	for _, g := range rows {
		if g.GrainID == grainID {
			selected = true
			break
		}
	}
	if !selected {
		http.Error(w, "no such grain", http.StatusNotFound)
		return "", nil, false
	}
	trashed, err := tx.GrainTrashed(grainID)
	if errors.Is(err, database.ErrNoSuchGrain) {
		http.Error(w, "no such grain", http.StatusNotFound)
		return "", nil, false
	}
	if err != nil {
		s.log.Error("transfer backup: checking grain", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	if trashed {
		http.Error(w, "no such grain", http.StatusNotFound)
		return "", nil, false
	}
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		s.log.Error("transfer backup: owner", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	if owner != tr.AccountID {
		// A shared grain's grant does not allow exporting the owner's data.
		http.Error(w, "no such grain", http.StatusNotFound)
		return "", nil, false
	}
	info, err := tx.GrainInfo(grainID)
	if err != nil {
		s.log.Error("transfer backup: info", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	metaBytes, err = encodeGrainBackupMetadataForFormat(tx, info, grainBackupFormatSandstorm)
	if err != nil {
		s.log.Error("transfer backup: encoding metadata", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	return info.Title, metaBytes, true
}

// handleTransferIncoming implements POST /transfers/incoming. Without
// `grains` it fetches and returns the remote grain list (a preview, nothing
// stored); with `grains` it creates an incoming transfer for those grains,
// persists per-grain status rows and starts the background pull.
func (s *server) handleTransferIncoming(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}
	if s.offlineModeEnabled() {
		s.writeJSONError(w, http.StatusForbidden,
			"offline mode is enabled; incoming transfers are disabled")
		return
	}

	var body transferIncomingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, transferMaxBodyBytes))
	if err := dec.Decode(&body); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	source, err := validateTransferServerURL(body.Source)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.transferHostAllowed(source.Hostname(), source.Host) {
		s.writeJSONError(w, http.StatusForbidden, fmt.Sprintf(
			"source host %q is not in %s", source.Hostname(), transferAllowedHostsSetting))
		return
	}
	// The production client enforces the SSRF policy twice: this preflight
	// gives the user a clear refusal, and the pinned dialer re-checks every
	// resolved address at connect time. A test transport bypasses both, like
	// install-by-URL's test seam.
	if transferHTTPTransport == nil {
		if err := s.transferPolicy().Check(source.Hostname()); err != nil {
			s.writeJSONError(w, http.StatusForbidden,
				"source server is not permitted by the network policy: "+err.Error())
			return
		}
	}
	token := strings.TrimSpace(body.Token)
	if !validTransferToken(token) {
		s.writeJSONError(w, http.StatusBadRequest, "invalid transfer token")
		return
	}

	// Role check before any network fetch: a visitor cannot pull grains.
	role, err := s.accountRole(req.Context(), accountID)
	if err != nil {
		s.log.Error("incoming transfer: role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}

	remoteGrains, err := s.fetchTransferList(req.Context(), source, token)
	if err != nil {
		s.log.Debug("incoming transfer: list fetch failed",
			"error", err, "sourceHost", source.Host)
		s.writeJSONError(w, http.StatusBadGateway,
			"could not fetch the remote grain list: "+err.Error())
		return
	}

	// Preview: no selection given yet.
	if len(body.Grains) == 0 {
		out := make([]transferRemoteGrain, 0, len(remoteGrains))
		out = append(out, remoteGrains...)
		s.writeJSON(w, http.StatusOK, map[string]any{"grains": out})
		return
	}

	remoteByID := make(map[string]transferRemoteGrain, len(remoteGrains))
	for _, g := range remoteGrains {
		remoteByID[g.ID] = g
	}
	var selected []transferRemoteGrain
	seen := make(map[string]bool, len(body.Grains))
	for _, raw := range body.Grains {
		id := strings.TrimSpace(raw)
		if id == "" {
			s.writeJSONError(w, http.StatusBadRequest, "grain id is required")
			return
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		g, ok := remoteByID[id]
		if !ok {
			s.writeJSONError(w, http.StatusBadRequest,
				fmt.Sprintf("grain %q is not in the remote list", id))
			return
		}
		selected = append(selected, g)
	}

	sealedToken, err := s.sessionStore.SealToken([]byte(token))
	if err != nil {
		s.log.Error("incoming transfer: sealing token", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}

	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("incoming transfer: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	defer tx.Rollback()

	active, err := tx.ActiveIncomingTransfers(accountID)
	if err != nil {
		s.log.Error("incoming transfer: counting active", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	if active >= s.transferMaxActive() {
		s.writeJSONError(w, http.StatusTooManyRequests,
			fmt.Sprintf("too many incoming transfers in progress (limit %d)",
				s.transferMaxActive()))
		return
	}

	now := time.Now()
	tr := database.Transfer{
		ID:          newTransferID(),
		Direction:   database.TransferDirectionIncoming,
		AccountID:   accountID,
		TokenSealed: sealedToken,
		RemoteURL:   source.String(),
		Status:      database.TransferStatusPending,
		CreatedAt:   now,
		ExpiresAt:   now.Add(transferTokenTTL),
	}
	if err := tx.AddTransfer(tr); err != nil {
		s.log.Error("incoming transfer: insert", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	for _, g := range selected {
		if err := tx.AddTransferGrain(database.TransferGrain{
			TransferID: tr.ID,
			GrainID:    types.GrainID(g.ID),
			Title:      g.Title,
			AppID:      g.AppID,
			AppVersion: g.AppVersion,
			PackageID:  g.PackageID,
			Size:       g.Size,
			LastUsed:   g.LastUsed,
			Status:     database.TransferGrainPending,
		}); err != nil {
			s.log.Error("incoming transfer: insert grain", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
			return
		}
	}
	detail := fmt.Sprintf("source=%s grains=%d", source.Host, len(selected))
	if err := s.writeAudit(tx, accountID, auditActionTransferIncomingCreate,
		tr.ID, detail); err != nil {
		s.log.Error("incoming transfer: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("incoming transfer: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	s.log.Info("Started incoming transfer",
		"transfer", tr.ID, "account", accountID, "grains", len(selected),
		"sourceHost", source.Host)

	s.launchIncomingTransfer(tr, source, token)
	dto, err := s.loadTransferDTO(tr.ID)
	if err != nil {
		s.log.Error("incoming transfer: reload", "error", err, "transfer", tr.ID)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start transfer")
		return
	}
	s.writeJSON(w, http.StatusAccepted, dto)
}

// handleTransfersList implements GET /transfers: the caller's incoming and
// outgoing transfers, newest first, with per-grain statuses. Tokens and
// hashes are never included.
func (s *server) handleTransfersList(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	// Read the live policy before the transaction: a settings read opens its
	// own query and would lock the database on a file-backed SQLite store.
	policy := s.transferPolicyFieldsSnapshot()
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("listing transfers: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list transfers")
		return
	}
	defer tx.Rollback()
	transfers, err := tx.TransfersForAccount(accountID)
	if err != nil {
		s.log.Error("listing transfers", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list transfers")
		return
	}
	out := make([]transferJSON, 0, len(transfers))
	for _, tr := range transfers {
		rows, err := tx.TransferGrainRows(tr.ID)
		if err != nil {
			s.log.Error("listing transfers: grains", "error", err, "transfer", tr.ID)
			s.writeJSONError(w, http.StatusInternalServerError, "could not list transfers")
			return
		}
		out = append(out, transferJSONFrom(tr, rows))
	}
	s.writeJSON(w, http.StatusOK, transfersListResponse{
		Transfers:            out,
		transferPolicyFields: policy,
	})
}

// handleTransferGet implements GET /transfers/{id}: one transfer of the
// caller's, 404 for another account's or an unknown id.
func (s *server) handleTransferGet(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	// Snapshot the live policy before the read transaction (see the list
	// handler: a settings read mid-transaction would lock the database).
	policy := s.transferPolicyFieldsSnapshot()
	id := mux.Vars(req)["id"]
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("reading transfer: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read transfer")
		return
	}
	defer tx.Rollback()
	tr, err := tx.TransferByID(id)
	if errors.Is(err, database.ErrNoSuchTransfer) || (err == nil && tr.AccountID != accountID) {
		s.writeJSONError(w, http.StatusNotFound, "no such transfer")
		return
	}
	if err != nil {
		s.log.Error("reading transfer", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read transfer")
		return
	}
	rows, err := tx.TransferGrainRows(id)
	if err != nil {
		s.log.Error("reading transfer: grains", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read transfer")
		return
	}
	s.writeJSON(w, http.StatusOK, transferDetailResponse{
		transferJSON:         transferJSONFrom(tr, rows),
		transferPolicyFields: policy,
	})
}

// handleTransferOutgoingGrains implements GET /transfers/outgoing/grains: the
// caller's owned, live (not trashed) grains that POST /transfers/outgoing can
// authorize. Shared grains are excluded: a grant never allows exporting the
// owner's data.
func (s *server) handleTransferOutgoingGrains(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("outgoing transfer grains: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	defer tx.Rollback()
	role, err := tx.AccountRole(accountID)
	if err != nil {
		s.log.Error("outgoing transfer grains: role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	live, err := tx.OwnedLiveGrains(accountID)
	if err != nil {
		s.log.Error("outgoing transfer grains: owned grains", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not list grains")
		return
	}
	out := make([]transferOwnedGrainJSON, 0, len(live))
	for _, g := range live {
		out = append(out, transferOwnedGrainJSON{
			ID:         string(g.ID),
			Title:      g.Title,
			AppID:      g.AppID,
			AppVersion: g.AppVersion,
			PackageID:  g.PackageID,
			Size:       g.Size,
		})
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"grains": out})
}

// handleTransferRetry implements POST /transfers/incoming/{id}/retry: it
// resets the failed grain rows of a finished incoming transfer (all failed
// grains when grainIds is omitted) back to pending, reopens the transfer and
// relaunches the worker with the sealed remote token, so the user does not
// have to paste the token again. Cancelled and still-active transfers cannot
// be retried; the owner, role, policy, allowlist, SSRF and concurrency checks
// all apply just like a new incoming transfer.
//
// The handler reads the transfer in a short read transaction, performs every
// settings/database-backed policy check outside a transaction (a settings read
// opens its own query on a file-backed SQLite store), then re-validates and
// updates inside one write transaction.
func (s *server) handleTransferRetry(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	if !s.transfersEnabled() {
		s.writeJSONError(w, http.StatusForbidden, "transfers are disabled")
		return
	}
	if s.offlineModeEnabled() {
		s.writeJSONError(w, http.StatusForbidden,
			"offline mode is enabled; incoming transfers are disabled")
		return
	}
	var body transferRetryRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, transferMaxBodyBytes))
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var wanted []types.GrainID
	seen := make(map[types.GrainID]bool, len(body.GrainIDs))
	for _, raw := range body.GrainIDs {
		id := types.GrainID(strings.TrimSpace(raw))
		if id == "" {
			s.writeJSONError(w, http.StatusBadRequest, "grain id is required")
			return
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		wanted = append(wanted, id)
	}
	id := mux.Vars(req)["id"]

	// Phase 1: read the transfer and its grains, then close the transaction.
	tr, targets, status, msg, ok := s.transferRetryTargets(req, accountID, id, wanted)
	if !ok {
		if msg != "" {
			s.writeJSONError(w, status, msg)
		}
		return
	}

	// Phase 2: policy, role, network, token and concurrency checks, all
	// outside any transaction so settings and role reads never overlap it.
	role, err := s.accountRole(req.Context(), accountID)
	if err != nil {
		s.log.Error("retrying transfer: role", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.writeJSONError(w, http.StatusForbidden, ErrInsufficientRole.Error())
		return
	}
	source, err := validateTransferServerURL(tr.RemoteURL)
	if err != nil {
		s.writeJSONError(w, http.StatusConflict,
			"the transfer source URL is no longer valid; start a new transfer")
		return
	}
	if !s.transferHostAllowed(source.Hostname(), source.Host) {
		s.writeJSONError(w, http.StatusForbidden, fmt.Sprintf(
			"source host %q is not in %s", source.Hostname(), transferAllowedHostsSetting))
		return
	}
	if transferHTTPTransport == nil {
		if err := s.transferPolicy().Check(source.Hostname()); err != nil {
			s.writeJSONError(w, http.StatusForbidden,
				"source server is not permitted by the network policy: "+err.Error())
			return
		}
	}
	plainToken, err := s.sessionStore.UnsealToken(tr.TokenSealed)
	if err != nil || !validTransferToken(string(plainToken)) {
		if err != nil {
			s.log.Warn("retrying transfer: could not unseal token",
				"error", err, "transfer", tr.ID)
		}
		s.writeJSONError(w, http.StatusConflict,
			"the stored transfer token cannot be used; start a new transfer")
		return
	}
	token := string(plainToken)
	maxActive := s.transferMaxActive()
	policy := s.transferPolicyFieldsSnapshot()

	// Phase 3: re-validate and update in one write transaction.
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("retrying transfer: begin", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	defer tx.Rollback()
	_, _, status, msg, ok = s.transferRetryTargetsTx(tx, accountID, id, wanted)
	if !ok {
		if msg != "" {
			s.writeJSONError(w, status, msg)
		}
		return
	}
	active, err := tx.ActiveIncomingTransfers(accountID)
	if err != nil {
		s.log.Error("retrying transfer: counting active", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	if active >= maxActive {
		s.writeJSONError(w, http.StatusTooManyRequests,
			fmt.Sprintf("too many incoming transfers in progress (limit %d)", maxActive))
		return
	}
	reopened, err := tx.ReopenTransferForRetry(id)
	if err != nil {
		s.log.Error("retrying transfer: reopen", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	if !reopened {
		s.writeJSONError(w, http.StatusConflict, "transfer cannot be retried")
		return
	}
	for _, grainID := range targets {
		reset, err := tx.ResetFailedTransferGrainForRetry(id, grainID)
		if err != nil {
			s.log.Error("retrying transfer: reset grain", "error", err,
				"transfer", id, "grain", grainID)
			s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
			return
		}
		if !reset {
			s.writeJSONError(w, http.StatusConflict,
				fmt.Sprintf("grain %q has not failed", grainID))
			return
		}
	}
	detail := fmt.Sprintf("source=%s grains=%d", source.Host, len(targets))
	if err := s.writeAudit(tx, accountID, auditActionTransferRetry, id, detail); err != nil {
		s.log.Error("retrying transfer: audit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("retrying transfer: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	s.log.Info("Retried incoming transfer",
		"transfer", tr.ID, "account", accountID, "grains", len(targets),
		"sourceHost", source.Host)

	s.launchIncomingTransfer(tr, source, token)
	dto, err := s.loadTransferDTO(tr.ID)
	if err != nil {
		s.log.Error("retrying transfer: reload", "error", err, "transfer", tr.ID)
		s.writeJSONError(w, http.StatusInternalServerError, "could not retry transfer")
		return
	}
	s.writeJSON(w, http.StatusAccepted, transferDetailResponse{
		transferJSON:         dto,
		transferPolicyFields: policy,
	})
}

// transferRetryTargets loads the transfer in a short read transaction and
// resolves the failed grain rows to retry. On failure it returns ok=false
// with an HTTP status and user-facing message (empty message = response
// already written).
func (s *server) transferRetryTargets(
	req *http.Request,
	accountID types.AccountID,
	id string,
	wanted []types.GrainID,
) (tr database.Transfer, targets []types.GrainID, status int, msg string, ok bool) {
	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("retrying transfer: begin", "error", err)
		return database.Transfer{}, nil, http.StatusInternalServerError,
			"could not retry transfer", false
	}
	defer tx.Rollback()
	return s.transferRetryTargetsTx(tx, accountID, id, wanted)
}

// transferRetryTargetsTx is transferRetryTargets inside a caller-owned
// transaction.
func (s *server) transferRetryTargetsTx(
	tx database.Tx,
	accountID types.AccountID,
	id string,
	wanted []types.GrainID,
) (tr database.Transfer, targets []types.GrainID, status int, msg string, ok bool) {
	tr, err := tx.TransferByID(id)
	if errors.Is(err, database.ErrNoSuchTransfer) ||
		(err == nil && (tr.AccountID != accountID || tr.Direction != database.TransferDirectionIncoming)) {
		return database.Transfer{}, nil, http.StatusNotFound, "no such transfer", false
	}
	if err != nil {
		s.log.Error("retrying transfer: read", "error", err)
		return database.Transfer{}, nil, http.StatusInternalServerError,
			"could not retry transfer", false
	}
	switch tr.Status {
	case database.TransferStatusCompleted, database.TransferStatusFailed:
	case database.TransferStatusCancelled:
		return database.Transfer{}, nil, http.StatusConflict,
			"cancelled transfers cannot be retried", false
	default:
		return database.Transfer{}, nil, http.StatusConflict,
			"transfer is still in progress", false
	}
	rows, err := tx.TransferGrainRows(id)
	if err != nil {
		s.log.Error("retrying transfer: grains", "error", err)
		return database.Transfer{}, nil, http.StatusInternalServerError,
			"could not retry transfer", false
	}
	rowsByID := make(map[types.GrainID]database.TransferGrain, len(rows))
	for _, g := range rows {
		rowsByID[g.GrainID] = g
	}
	if len(wanted) > 0 {
		for _, grainID := range wanted {
			g, found := rowsByID[grainID]
			if !found {
				return database.Transfer{}, nil, http.StatusBadRequest,
					fmt.Sprintf("grain %q is not part of the transfer", grainID), false
			}
			if g.Status != database.TransferGrainFailed {
				return database.Transfer{}, nil, http.StatusConflict,
					fmt.Sprintf("grain %q has not failed", grainID), false
			}
			targets = append(targets, grainID)
		}
	} else {
		for _, g := range rows {
			if g.Status == database.TransferGrainFailed {
				targets = append(targets, g.GrainID)
			}
		}
	}
	if len(targets) == 0 {
		return database.Transfer{}, nil, http.StatusConflict,
			"no failed grains to retry", false
	}
	return tr, targets, 0, "", true
}

// handleTransferCancel returns the handler for POST
// /transfers/{incoming|outgoing}/{id}/cancel. It is owner-only, idempotent,
// and stops an in-flight incoming download through its context.
func (s *server) handleTransferCancel(direction string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		sess, accountID, ok := s.requireSession(w, req)
		if !ok {
			return
		}
		if !s.requireShellCSRF(w, req, sess) {
			return
		}
		id := mux.Vars(req)["id"]
		tx, err := s.db.BeginWriteTx(req.Context())
		if err != nil {
			s.log.Error("cancelling transfer: begin", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
			return
		}
		defer tx.Rollback()
		tr, err := tx.TransferByID(id)
		if errors.Is(err, database.ErrNoSuchTransfer) ||
			(err == nil && (tr.AccountID != accountID || tr.Direction != direction)) {
			s.writeJSONError(w, http.StatusNotFound, "no such transfer")
			return
		}
		if err != nil {
			s.log.Error("cancelling transfer", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
			return
		}
		if tr.Active() {
			changed, err := tx.CancelTransfer(id, time.Now())
			if err != nil {
				s.log.Error("cancelling transfer", "error", err)
				s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
				return
			}
			if changed {
				if direction == database.TransferDirectionIncoming {
					if err := tx.CancelPendingTransferGrains(id); err != nil {
						s.log.Error("cancelling transfer: grains", "error", err)
						s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
						return
					}
				}
				if err := s.writeAudit(tx, accountID, auditActionTransferCancel,
					id, "direction="+direction); err != nil {
					s.log.Error("cancelling transfer: audit", "error", err)
					s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
					return
				}
				if err := tx.Commit(); err != nil {
					s.log.Error("cancelling transfer: commit", "error", err)
					s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
					return
				}
				if direction == database.TransferDirectionIncoming {
					s.cancelTransferRun(id)
				}
			}
		}
		dto, err := s.loadTransferDTO(id)
		if err != nil {
			s.log.Error("cancelling transfer: reload", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not cancel transfer")
			return
		}
		s.writeJSON(w, http.StatusOK, dto)
	}
}

// ---------------------------------------------------------------------------
// Remote protocol fetch helpers

func (s *server) fetchTransferList(
	ctx context.Context,
	source *url.URL,
	token string,
) ([]transferRemoteGrain, error) {
	ctx, cancel := context.WithTimeout(ctx, transferListTimeout)
	defer cancel()
	u := *source
	u.Path = "/transfers/list"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("could not build the list request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tempest-transfer/1")

	resp, err := s.transferHTTPClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errors.New("list request timed out")
		}
		return nil, fmt.Errorf("list request failed: %s", foldLine(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("source server answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, transferListMaxBytes+1))
	if err != nil {
		return nil, errors.New("could not read the remote grain list")
	}
	if int64(len(data)) > transferListMaxBytes {
		return nil, errors.New("remote grain list is too large")
	}
	var payload struct {
		Grains []transferRemoteGrain `json:"grains"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, errors.New("source server did not return a transfer list")
	}
	if len(payload.Grains) > transferMaxRemoteGrains {
		return nil, fmt.Errorf("remote grain list has more than %d entries", transferMaxRemoteGrains)
	}
	out := make([]transferRemoteGrain, 0, len(payload.Grains))
	seen := make(map[string]bool, len(payload.Grains))
	for _, g := range payload.Grains {
		if !validTransferGrainID(g.ID) {
			return nil, errors.New("source server returned an invalid grain id")
		}
		if seen[g.ID] {
			continue
		}
		seen[g.ID] = true
		if len(g.AppID) > 256 || len(g.PackageID) > 64 {
			return nil, errors.New("source server returned oversized grain metadata")
		}
		g.Title = truncateString(foldLine(g.Title), maxGrainTitleLen)
		out = append(out, g)
	}
	return out, nil
}

// validTransferGrainID accepts the shapes a Tempest or Sandstorm grain id can
// take (base64url or alphanumeric, bounded length) before it is placed in a
// URL path or DB key.
func validTransferGrainID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// fetchTransferBackup downloads one grain backup into a temp file under the
// server's temp directory, bounded by maxBytes, and returns the path plus a
// cleanup func. The caller owns the file and must call cleanup.
func (s *server) fetchTransferBackup(
	ctx context.Context,
	source *url.URL,
	token string,
	grainID types.GrainID,
	maxBytes uint64,
) (string, func(), error) {
	u := *source
	u.Path = "/transfers/backup/" + url.PathEscape(string(grainID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", nil, errors.New("could not build the backup request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/zip")
	req.Header.Set("User-Agent", "tempest-transfer/1")

	resp, err := s.transferHTTPClient().Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", nil, context.DeadlineExceeded
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", nil, context.Canceled
		}
		return "", nil, fmt.Errorf("backup request failed: %s", foldLine(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("source server answered %s", resp.Status)
	}
	if resp.ContentLength > 0 && uint64(resp.ContentLength) > maxBytes {
		return "", nil, fmt.Errorf("grain backup is larger than the %d byte limit", maxBytes)
	}
	if err := os.MkdirAll(s.tempDir(), 0700); err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp(s.tempDir(), "transfer-download-*.zip")
	if err != nil {
		return "", nil, err
	}
	path := f.Name()
	cleanup := func() { _ = os.Remove(path) }

	limit := int64(math.MaxInt64)
	if maxBytes < uint64(math.MaxInt64) {
		limit = int64(maxBytes)
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	closeErr := f.Close()
	if copyErr != nil {
		cleanup()
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", nil, context.Canceled
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", nil, context.DeadlineExceeded
		}
		return "", nil, errors.New("could not download the grain backup")
	}
	if closeErr != nil {
		cleanup()
		return "", nil, closeErr
	}
	if uint64(n) > maxBytes {
		cleanup()
		return "", nil, fmt.Errorf("grain backup is larger than the %d byte limit", maxBytes)
	}
	return path, cleanup, nil
}

// ---------------------------------------------------------------------------
// Background incoming transfer worker

func (s *server) accountRole(ctx context.Context, accountID types.AccountID) (types.Role, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	return tx.AccountRole(accountID)
}

// launchIncomingTransfer starts the worker goroutine for tr. The run is
// cancelled by its own cancel func (the cancel route) or by the server's
// transfer context (Release).
func (s *server) launchIncomingTransfer(tr database.Transfer, source *url.URL, token string) {
	s.transferMu.Lock()
	if s.transferCancels == nil {
		s.transferCancels = make(map[string]context.CancelFunc)
	}
	ctx, cancel := context.WithCancel(s.transferCtx)
	s.transferCancels[tr.ID] = cancel
	s.transferWG.Add(1)
	s.transferMu.Unlock()

	go func() {
		defer func() {
			cancel()
			s.transferMu.Lock()
			delete(s.transferCancels, tr.ID)
			s.transferMu.Unlock()
			s.transferWG.Done()
		}()
		s.runIncomingTransfer(ctx, tr, source, token)
	}()
}

// cancelTransferRun cancels one transfer's worker context, if it is running.
func (s *server) cancelTransferRun(id string) {
	s.transferMu.Lock()
	cancel := s.transferCancels[id]
	s.transferMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// runIncomingTransfer downloads and restores each pending grain in order,
// recording per-grain status. One grain's failure never stops the others; a
// cancellation stops before the next grain and marks the rest cancelled.
func (s *server) runIncomingTransfer(
	ctx context.Context,
	tr database.Transfer,
	source *url.URL,
	token string,
) {
	// Mark running unless a cancel beat us to it.
	if s.transferIsCancelled(tr.ID) {
		s.markPendingGrainsCancelled(tr.ID)
		s.finalizeIncomingTransfer(tr.ID)
		return
	}
	if err := s.markTransferRunning(tr.ID); err != nil {
		s.log.Error("incoming transfer: marking running", "error", err, "transfer", tr.ID)
	}
	role, err := s.accountRole(ctx, tr.AccountID)
	if err != nil {
		s.failIncomingTransfer(tr.ID, "could not resolve the destination account")
		return
	}
	if !role.Encompasses(types.RoleUser) {
		s.failIncomingTransfer(tr.ID, "the destination account cannot restore grains")
		return
	}
	rows, err := s.transferGrainRows(tr.ID)
	if err != nil {
		s.log.Error("incoming transfer: listing grains", "error", err, "transfer", tr.ID)
		s.failIncomingTransfer(tr.ID, "could not read the transfer")
		return
	}
	for _, g := range rows {
		if g.Status != database.TransferGrainPending {
			continue
		}
		if ctx.Err() != nil || s.transferIsCancelled(tr.ID) {
			s.setGrainStatus(tr.ID, g.GrainID, database.TransferGrainCancelled,
				"transfer cancelled", "")
			continue
		}
		s.setGrainStatus(tr.ID, g.GrainID, database.TransferGrainDownloading, "", "")
		localID, err := s.transferOneGrain(ctx, tr.ID, tr.AccountID, role, source, token, g)
		if err != nil {
			if ctx.Err() != nil || s.transferIsCancelled(tr.ID) {
				s.setGrainStatus(tr.ID, g.GrainID, database.TransferGrainCancelled,
					"transfer cancelled", "")
				continue
			}
			reason := transferFailureReason(err)
			s.setGrainStatus(tr.ID, g.GrainID, database.TransferGrainFailed, reason, "")
			s.log.Warn("incoming transfer: grain failed",
				"transfer", tr.ID, "grain", g.GrainID, "reason", reason)
			continue
		}
		s.setGrainStatus(tr.ID, g.GrainID, database.TransferGrainDone, "", localID)
	}
	s.finalizeIncomingTransfer(tr.ID)
}

func (s *server) transferIsCancelled(id string) bool {
	tx, err := s.db.Begin()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	tr, err := tx.TransferByID(id)
	if err != nil {
		return false
	}
	return tr.CancelledAt != nil || tr.Status == database.TransferStatusCancelled
}

func (s *server) markTransferRunning(id string) error {
	tx, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.MarkTransferRunning(id); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *server) transferGrainRows(id string) ([]database.TransferGrain, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.TransferGrainRows(id)
}

func (s *server) setGrainStatus(
	transferID string,
	grainID types.GrainID,
	status, reason string,
	localGrainID types.GrainID,
) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("incoming transfer: updating grain status: begin",
			"error", err, "transfer", transferID, "grain", grainID)
		return
	}
	defer tx.Rollback()
	if err := tx.SetTransferGrainStatus(transferID, grainID, status, reason, localGrainID); err != nil {
		s.log.Error("incoming transfer: updating grain status",
			"error", err, "transfer", transferID, "grain", grainID)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("incoming transfer: updating grain status: commit",
			"error", err, "transfer", transferID, "grain", grainID)
	}
}

func (s *server) markPendingGrainsCancelled(transferID string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("incoming transfer: cancelling grains: begin",
			"error", err, "transfer", transferID)
		return
	}
	defer tx.Rollback()
	if err := tx.CancelPendingTransferGrains(transferID); err != nil {
		s.log.Error("incoming transfer: cancelling grains",
			"error", err, "transfer", transferID)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("incoming transfer: cancelling grains: commit",
			"error", err, "transfer", transferID)
	}
}

// failIncomingTransfer marks every pending grain failed with reason and
// finishes the transfer as failed.
func (s *server) failIncomingTransfer(id, reason string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("incoming transfer: failing: begin", "error", err, "transfer", id)
		return
	}
	defer tx.Rollback()
	rows, err := tx.TransferGrainRows(id)
	if err != nil {
		s.log.Error("incoming transfer: failing: grains", "error", err, "transfer", id)
		return
	}
	for _, g := range rows {
		if g.Status == database.TransferGrainPending || g.Status == database.TransferGrainDownloading {
			if err := tx.SetTransferGrainStatus(id, g.GrainID,
				database.TransferGrainFailed, reason, ""); err != nil {
				s.log.Error("incoming transfer: failing grain", "error", err, "transfer", id)
				return
			}
		}
	}
	now := time.Now()
	if err := tx.FinishTransfer(id, database.TransferStatusFailed, reason, now); err != nil {
		s.log.Error("incoming transfer: finishing failed", "error", err, "transfer", id)
		return
	}
	if err := s.writeAudit(tx, "", auditActionTransferComplete, id,
		"status=failed reason="+truncateString(foldLine(reason), 200)); err != nil {
		s.log.Error("incoming transfer: failing: audit", "error", err, "transfer", id)
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("incoming transfer: failing: commit", "error", err, "transfer", id)
	}
}

// finalizeIncomingTransfer writes the terminal transfer status from its
// per-grain rows: cancelled stays cancelled, any restored grain completes the
// transfer (per-grain failures are reported in the rows), otherwise it failed.
func (s *server) finalizeIncomingTransfer(id string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("incoming transfer: finalize: begin", "error", err, "transfer", id)
		return
	}
	defer tx.Rollback()
	tr, err := tx.TransferByID(id)
	if err != nil {
		s.log.Error("incoming transfer: finalize: read", "error", err, "transfer", id)
		return
	}
	rows, err := tx.TransferGrainRows(id)
	if err != nil {
		s.log.Error("incoming transfer: finalize: grains", "error", err, "transfer", id)
		return
	}
	now := time.Now()
	cancelled := tr.CancelledAt != nil || tr.Status == database.TransferStatusCancelled
	status := database.TransferStatusFailed
	errMsg := "all grains failed"
	if cancelled {
		status = database.TransferStatusCancelled
		errMsg = ""
		for _, g := range rows {
			if g.Status == database.TransferGrainPending ||
				g.Status == database.TransferGrainDownloading ||
				g.Status == database.TransferGrainRestoring {
				if err := tx.SetTransferGrainStatus(id, g.GrainID,
					database.TransferGrainCancelled, "transfer cancelled", ""); err != nil {
					s.log.Error("incoming transfer: finalize: cancel grain", "error", err)
					return
				}
			}
		}
	} else {
		done := 0
		for _, g := range rows {
			if g.Status == database.TransferGrainDone {
				done++
			}
		}
		if done > 0 {
			status = database.TransferStatusCompleted
			errMsg = ""
		}
	}
	if err := tx.FinishTransfer(id, status, errMsg, now); err != nil {
		s.log.Error("incoming transfer: finalize: finish", "error", err, "transfer", id)
		return
	}
	// Re-read so the audit counts are the final ones.
	if rows, err = tx.TransferGrainRows(id); err == nil {
		done, failed, cancelledGrains := 0, 0, 0
		for _, g := range rows {
			switch g.Status {
			case database.TransferGrainDone:
				done++
			case database.TransferGrainFailed:
				failed++
			case database.TransferGrainCancelled:
				cancelledGrains++
			}
		}
		detail := fmt.Sprintf("status=%s done=%d failed=%d cancelled=%d",
			status, done, failed, cancelledGrains)
		if err := s.writeAudit(tx, tr.AccountID, auditActionTransferComplete, id, detail); err != nil {
			s.log.Error("incoming transfer: finalize: audit", "error", err, "transfer", id)
		}
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("incoming transfer: finalize: commit", "error", err, "transfer", id)
	}
}

// transferOneGrain downloads one selected grain's backup, validates it as a
// Sandstorm-format backup (M17-07), checks the app is installed and restores
// it for accountID. Any failure leaves no grain row and no staging/temp file.
func (s *server) transferOneGrain(
	ctx context.Context,
	transferID string,
	accountID types.AccountID,
	role types.Role,
	source *url.URL,
	token string,
	g database.TransferGrain,
) (types.GrainID, error) {
	if !validTransferGrainID(string(g.GrainID)) {
		return "", errors.New("invalid grain id")
	}
	gctx, cancel := context.WithTimeout(ctx, transferGrainTimeout)
	defer cancel()
	path, cleanup, err := s.fetchTransferBackup(gctx, source, token, g.GrainID, s.transferMaxBytes())
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return "", err
		}
		return "", fmt.Errorf("downloading backup: %w", err)
	}
	defer cleanup()

	meta, format, err := readGrainBackupMetadata(path)
	if err != nil {
		return "", err
	}
	if format != grainBackupFormatSandstorm {
		return "", restoreErr(http.StatusBadRequest,
			"remote backup is not in Sandstorm format")
	}
	pkg, err := s.packageForRestore(accountID, role, meta)
	if err != nil {
		return "", err
	}
	title, err := s.uniqueRestoreTitle(accountID, meta.Title)
	if err != nil {
		return "", err
	}
	s.setGrainStatus(transferID, g.GrainID, database.TransferGrainRestoring, "", "")
	newID, err := s.restoreGrainData(accountID, pkg, title, path, format)
	if err != nil {
		return "", err
	}
	s.log.Debug("restored transferred grain",
		"grain", newID, "sourceGrain", g.GrainID, "app", pkg.AppID,
		"owner", accountID)
	return newID, nil
}

// transferFailureReason folds an error into a single-line, bounded reason safe
// to store and show. Tokens never appear in these errors (they travel in a
// header, and no error formatting includes headers).
func transferFailureReason(err error) string {
	var re *restoreError
	if errors.As(err, &re) {
		return truncateString(foldLine(re.msg), 300)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "transfer timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "transfer cancelled"
	}
	return truncateString(foldLine(err.Error()), 300)
}

// auditTransfer writes one standalone audit row (no caller transaction).
func (s *server) auditTransfer(actor types.AccountID, action, target, detail string) {
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("transfer audit: begin", "error", err)
		return
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, actor, action, target, detail); err != nil {
		s.log.Error("transfer audit: write", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("transfer audit: commit", "error", err)
	}
}

// expireAndCleanupTransfers runs from the purge loop: it marks outgoing tokens
// past their expiry expired and deletes old finished transfer rows (with their
// grain rows) in bounded batches (M18-02). Errors are logged and the loop
// continues.
func (s *server) expireAndCleanupTransfers(now time.Time) {
	// Expiring is a single status UPDATE over active outgoing tokens (the
	// active working set), not an unbounded history delete, so it stays one
	// transaction.
	tx, err := s.db.BeginWrite()
	if err != nil {
		s.log.Error("purging transfers: begin", "error", err)
		return
	}
	defer tx.Rollback()
	expired, err := tx.ExpireOutgoingTransfers(now)
	if err != nil {
		s.log.Error("expiring transfers", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("purging transfers: commit", "error", err)
		return
	}
	if expired > 0 {
		s.log.Info("Expired outgoing transfer tokens", "count", expired)
	}

	cutoff := now.Add(-transferCompletedRetention)
	deleted := s.purgeInBatches("transfers", func(tx database.Tx) (int64, error) {
		return tx.DeleteFinishedTransfersBeforeBatch(cutoff, purgeDeleteBatchSize)
	})
	if deleted > 0 {
		s.log.Info("Purged finished transfers", "count", deleted)
	}
}
