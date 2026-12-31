package servermain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// M17-24: admin system-log download with single-use tokens.
//
// The admin requests a token from a CSRF-protected form; the token is an
// unguessable 128-bit value stored hashed in memory with a short TTL, bound to
// the admin account and session that minted it, and consumed on first use. The
// download URL therefore never contains a reusable secret and a copied link is
// dead after one request (or five minutes).
const (
	// maxSystemLogBytes and maxSystemLogLines bound both what a log source
	// keeps in memory and what the download handler ever sends.
	maxSystemLogBytes = logging.DefaultMaxBytes // 256 KiB
	maxSystemLogLines = logging.DefaultMaxLines // 1000 lines

	// systemLogTokenTTL is how long a minted download token stays valid.
	systemLogTokenTTL = 5 * time.Minute

	// maxSystemLogTokens bounds the in-memory token registry.
	maxSystemLogTokens = 32

	// maxConcurrentSystemLogDownloads caps simultaneous log streams.
	maxConcurrentSystemLogDownloads = 4

	// systemLogMintLimit and systemLogMintWindow rate-limit minting per admin.
	systemLogMintLimit  = 10
	systemLogMintWindow = time.Minute

	// systemLogJournalTimeout bounds one journalctl invocation.
	systemLogJournalTimeout = 10 * time.Second

	// systemLogUnit is the systemd unit whose journal the download reads.
	systemLogUnit = "tempest"
)

// auditActionLogToken and auditActionLogDownload are M17-24's audit actions.
// Neither row ever carries the token value: the target is the admin account
// and the detail is empty (or the byte count on download).
const (
	auditActionLogToken    = "log.token"
	auditActionLogDownload = "log.download"
)

var errSystemLogUnavailable = errors.New("no system log source is available")

// systemLogSource returns the current system log. The download handler bounds
// the result again with boundSystemLog, so a source that ignores the limits
// still cannot stream an unbounded response. Implementations themselves bound
// their reads so a huge journal cannot be loaded into memory first.
type systemLogSource interface {
	Read(ctx context.Context) ([]byte, error)
}

// journalRunner runs journalctl and returns its stdout. It is a function type
// so tests can substitute a failing or fixed runner without a journald host.
type journalRunner func(ctx context.Context) ([]byte, error)

// tailBuffer keeps only the last max bytes written to it. Journal output is a
// tail (the most recent lines), so dropping the oldest bytes keeps the newest
// content while bounding memory.
type tailBuffer struct {
	buf []byte
	max int
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.max <= 0 {
		return n, nil
	}
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		return n, nil
	}
	if len(b.buf)+len(p) > b.max {
		drop := len(b.buf) + len(p) - b.max
		b.buf = append(b.buf[:0], b.buf[drop:]...)
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

// runJournalTempestLog reads the recent journal for the tempest unit. It is
// the preferred source under systemd; any failure (no journalctl, not running
// under systemd, empty journal) lets the caller fall back to the ring.
func runJournalTempestLog(ctx context.Context) ([]byte, error) {
	if _, err := exec.LookPath("journalctl"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, systemLogJournalTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "journalctl",
		"-u", systemLogUnit,
		"-n", strconv.Itoa(maxSystemLogLines),
		"--no-pager",
		"--output=short-iso",
	)
	out := &tailBuffer{max: maxSystemLogBytes}
	var errOut strings.Builder
	cmd.Stdout = out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errOut.String())
		if msg != "" {
			if len(msg) > 200 {
				msg = msg[:200]
			}
			return nil, fmt.Errorf("journalctl: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("journalctl: %w", err)
	}
	return out.buf, nil
}

// ringLogSource serves the server's own stdout ring, the fallback for
// deployments without journald (sysvinit, a foreground process, tests).
type ringLogSource struct {
	ring *logging.Ring
}

func (r ringLogSource) Read(_ context.Context) ([]byte, error) {
	if r.ring == nil {
		return nil, errSystemLogUnavailable
	}
	lines, _ := r.ring.Lines(0)
	var b strings.Builder
	for _, line := range lines {
		fmt.Fprintf(&b, "%s %s %s\n",
			line.Time.UTC().Format(time.RFC3339), line.Stream, line.Text)
		if b.Len() > maxSystemLogBytes {
			// Keep building is pointless: boundSystemLog keeps the tail, but
			// trimming here prevents a large builder allocation.
			trimmed := b.String()
			trimmed = trimmed[len(trimmed)-maxSystemLogBytes:]
			b.Reset()
			b.WriteString(trimmed)
		}
	}
	return []byte(b.String()), nil
}

// systemLogReader prefers journald and falls back to another source (the
// stdout ring) when journald is unavailable, fails, or yields nothing.
type systemLogReader struct {
	journal  journalRunner
	fallback systemLogSource
}

func (r *systemLogReader) Read(ctx context.Context) ([]byte, error) {
	if r.journal != nil {
		data, err := r.journal(ctx)
		if err == nil && len(bytes.TrimSpace(data)) > 0 {
			return data, nil
		}
	}
	if r.fallback != nil {
		return r.fallback.Read(ctx)
	}
	return nil, errSystemLogUnavailable
}

// boundSystemLog keeps at most maxSystemLogBytes of the tail and at most
// maxSystemLogLines lines, so even an injected or misbehaving source cannot
// produce an unbounded download.
func boundSystemLog(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	if len(data) > maxSystemLogBytes {
		cut := len(data) - maxSystemLogBytes
		data = data[cut:]
		// Start at the beginning of the first complete line we kept, so the
		// download does not open with a half line.
		if i := bytes.IndexByte(data, '\n'); i >= 0 && i+1 < len(data) {
			data = data[i+1:]
		}
	}
	text := strings.TrimRight(string(data), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maxSystemLogLines {
		lines = lines[len(lines)-maxSystemLogLines:]
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// systemLogToken is one outstanding download token: bound to the admin
// account and session that minted it and valid until expires.
type systemLogToken struct {
	account types.AccountID
	session string
	expires time.Time
}

// systemLogTokenRegistry holds hashed download tokens in memory.
type systemLogTokenRegistry struct {
	mu         sync.Mutex
	now        func() time.Time
	ttl        time.Duration
	maxEntries int
	entries    map[[32]byte]systemLogToken
}

func newSystemLogTokenRegistry() *systemLogTokenRegistry {
	return &systemLogTokenRegistry{
		now:        time.Now,
		ttl:        systemLogTokenTTL,
		maxEntries: maxSystemLogTokens,
		entries:    make(map[[32]byte]systemLogToken),
	}
}

func systemLogTokenKey(token string) [32]byte {
	return sha256.Sum256([]byte(token))
}

// Issue mints a new token bound to account and sessionKey. Expired entries
// are swept first; if the registry is still full the entry closest to expiry
// is dropped so the map stays bounded.
func (r *systemLogTokenRegistry) Issue(account types.AccountID, sessionKey string) string {
	token := tokenutil.Gen128Base64()
	key := systemLogTokenKey(token)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	for k, v := range r.entries {
		if !now.Before(v.expires) {
			delete(r.entries, k)
		}
	}
	if len(r.entries) >= r.maxEntries {
		var oldestKey [32]byte
		var oldest time.Time
		first := true
		for k, v := range r.entries {
			if first || v.expires.Before(oldest) {
				oldestKey, oldest, first = k, v.expires, false
			}
		}
		if !first {
			delete(r.entries, oldestKey)
		}
	}
	r.entries[key] = systemLogToken{
		account: account,
		session: sessionKey,
		expires: now.Add(r.ttl),
	}
	return token
}

// Take validates and consumes a token. A known token is removed on the first
// attempt whether it is expired, bound to another account/session, or valid,
// so a presented token is single use. Reports whether the caller may stream.
func (r *systemLogTokenRegistry) Take(token string, account types.AccountID, sessionKey string) bool {
	if token == "" {
		return false
	}
	key := systemLogTokenKey(token)
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.entries[key]
	if !ok {
		return false
	}
	delete(r.entries, key)
	if !r.now().Before(entry.expires) {
		return false
	}
	return entry.account == account && entry.session == sessionKey
}

type adminLogsData struct {
	CSRFToken string
}

// handleAdminLogs implements GET /admin/logs: the warning and the form that
// requests a single-use system-log download.
func (s *server) handleAdminLogs(w http.ResponseWriter, req *http.Request) {
	sess, _, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	csrfToken, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("admin logs: reading CSRF token", "error", err)
		http.Error(w, "could not load the system log page", http.StatusInternalServerError)
		return
	}
	s.renderHTML(req, w, http.StatusOK, adminLogsTmpl, adminLogsData{CSRFToken: csrfToken})
}

// handleAdminLogToken implements POST /admin/logs/token: admin + CSRF, rate
// limited per admin, mints a token, audits the issuance and redirects to the
// one-use download URL. The token value is never logged or audited.
func (s *server) handleAdminLogToken(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	if !s.checkCSRF(w, req, sess) {
		return
	}
	if s.logMintLimiter == nil || !s.logMintLimiter.Allow(string(actor)) {
		http.Error(w, "too many log download requests; wait a moment and try again",
			http.StatusTooManyRequests)
		return
	}
	tx, err := s.db.BeginWriteTx(req.Context())
	if err != nil {
		s.log.Error("admin log token: beginning transaction", "error", err)
		http.Error(w, "could not create a log download token", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, actor, auditActionLogToken, string(actor), ""); err != nil {
		s.log.Error("admin log token: audit", "error", err)
		http.Error(w, "could not create a log download token", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("admin log token: commit", "error", err)
		http.Error(w, "could not create a log download token", http.StatusInternalServerError)
		return
	}
	token := s.logTokens.Issue(actor, session.IDKey(sess.SessionID))
	http.Redirect(w, req, "/admin/logs/download/"+url.PathEscape(token), http.StatusSeeOther)
}

// handleAdminLogDownload implements GET /admin/logs/download/{token}. It
// requires the admin session the token was bound to, consumes the token
// before reading anything, audits the download, enforces the concurrency cap
// and streams the bounded log as an attachment.
func (s *server) handleAdminLogDownload(w http.ResponseWriter, req *http.Request) {
	sess, actor, ok := s.requireAdmin(w, req)
	if !ok {
		return
	}
	select {
	case s.logDownloadSlots <- struct{}{}:
		defer func() { <-s.logDownloadSlots }()
	default:
		http.Error(w, "too many system log downloads in progress; try again shortly",
			http.StatusTooManyRequests)
		return
	}
	token := mux.Vars(req)["token"]
	if !s.logTokens.Take(token, actor, session.IDKey(sess.SessionID)) {
		http.Error(w, "invalid or expired log download token", http.StatusNotFound)
		return
	}
	// Consume first, then audit: a client that disconnects mid-stream still
	// leaves the download record, and an audit failure cannot be retried with
	// the same token.
	if err := s.auditLogDownload(req.Context(), actor); err != nil {
		s.log.Error("admin log download: audit", "error", err)
		http.Error(w, "could not record the log download", http.StatusInternalServerError)
		return
	}
	if s.logSource == nil {
		http.Error(w, "system log is unavailable", http.StatusServiceUnavailable)
		return
	}
	data, err := s.logSource.Read(req.Context())
	if err != nil {
		if !errors.Is(err, errSystemLogUnavailable) {
			s.log.Error("admin log download: reading system log", "error", err)
		}
		http.Error(w, "could not read the system log", http.StatusServiceUnavailable)
		return
	}
	data = boundSystemLog(data)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", `attachment; filename="tempest.log"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// auditLogDownload records one download in its own short transaction. The row
// names the acting admin and never the token.
func (s *server) auditLogDownload(ctx context.Context, actor types.AccountID) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.writeAudit(tx, actor, auditActionLogDownload, string(actor), ""); err != nil {
		return err
	}
	return tx.Commit()
}

var adminLogsTmpl = parsePage("admin-logs", templateSource("admin-logs"))
