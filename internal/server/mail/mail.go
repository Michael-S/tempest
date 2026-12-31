// Package mail implements Tempest's inbound-mail storage model (M17-04).
//
// A mailbox is an opaque random local part (22-character unpadded base64url)
// at <id>@<INBOUND_MAIL_DOMAIN>. Raw messages live on disk under
// <localstatedir>/sandstorm/mail/<grainID>/<mailboxID>/<messageID>.eml with
// owner-only permissions, and a mailMessages row records their metadata. The
// file is written (temp + rename) before the row is inserted, so a crash can
// leave an orphan file but never a row pointing at a missing file.
//
// This package owns the filesystem side and eviction; all SQL lives in
// internal/server/database. M17-05's SMTP listener and M17-06's shell/API use
// these helpers instead of duplicating address or storage logic.
package mail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Defaults mirror the INBOUND_EMAIL_* settings (M17-04 R1).
const (
	DefaultMaxMessages = 1000
	DefaultMaxBytes    = int64(500 << 20) // 500 MiB
)

// Config is the inbound-mail policy snapshot a caller derives from settings.
// Active means both the domain is configured and enabled is true.
type Config struct {
	Domain      string
	MaxMessages int
	MaxBytes    int64
	Enabled     bool
}

// Active reports whether inbound mail is enabled for this configuration.
func (c Config) Active() bool { return c.Enabled && c.Domain != "" }

// Address renders localPart@Domain.
func (c Config) Address(localPart string) string {
	if localPart == "" || c.Domain == "" {
		return ""
	}
	return localPart + "@" + c.Domain
}

// Store owns the mail directory and the database side of mailboxes/messages.
type Store struct {
	db  database.DB
	dir string
}

// NewStore returns a Store rooted at dir.
func NewStore(db database.DB, dir string) *Store {
	return &Store{db: db, dir: dir}
}

// Dir is the mail root directory.
func (s *Store) Dir() string { return s.dir }

// CreateMailbox creates the grain's active mailbox. ErrMailboxExists is
// returned when one already exists; RotateMailbox replaces it.
func (s *Store) CreateMailbox(ctx context.Context, grainID types.GrainID, now time.Time) (database.Mailbox, error) {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return database.Mailbox{}, err
	}
	defer tx.Rollback()
	m, err := tx.CreateMailbox(grainID, now)
	if err != nil {
		return database.Mailbox{}, err
	}
	return m, tx.Commit()
}

// RotateMailbox revokes the grain's active mailbox (if any) and creates a new
// active one; the old address stops resolving immediately.
func (s *Store) RotateMailbox(ctx context.Context, grainID types.GrainID, now time.Time) (database.Mailbox, error) {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return database.Mailbox{}, err
	}
	defer tx.Rollback()
	m, err := tx.RotateMailbox(grainID, now)
	if err != nil {
		return database.Mailbox{}, err
	}
	return m, tx.Commit()
}

// RevokeMailbox revokes the grain's active address, keeping the row and any
// stored messages for history.
func (s *Store) RevokeMailbox(ctx context.Context, grainID types.GrainID, now time.Time) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.RevokeMailbox(grainID, now); err != nil {
		return err
	}
	return tx.Commit()
}

// MailboxesForGrain lists every address row (newest first, including revoked
// history rows).
func (s *Store) MailboxesForGrain(ctx context.Context, grainID types.GrainID) ([]database.Mailbox, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.MailboxesForGrain(grainID)
}

// ActiveMailboxForGrain returns the grain's live address, or
// database.ErrNoSuchMailbox.
func (s *Store) ActiveMailboxForGrain(ctx context.Context, grainID types.GrainID) (database.Mailbox, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return database.Mailbox{}, err
	}
	defer tx.Rollback()
	return tx.ActiveMailboxForGrain(grainID)
}

// ResolveAddress resolves a full recipient address to a live mailbox. It
// returns ok=false for a disabled configuration, a different domain, a
// malformed address, a revoked address or an unknown local part -- all of
// which SMTP must treat identically as "unknown".
func (s *Store) ResolveAddress(ctx context.Context, cfg Config, address string) (database.Mailbox, bool, error) {
	if !cfg.Active() {
		return database.Mailbox{}, false, nil
	}
	at := strings.LastIndexByte(address, '@')
	if at <= 0 || at == len(address)-1 {
		return database.Mailbox{}, false, nil
	}
	local, domain := address[:at], address[at+1:]
	if !strings.EqualFold(domain, cfg.Domain) {
		return database.Mailbox{}, false, nil
	}
	if !validLocalPart(local) {
		return database.Mailbox{}, false, nil
	}
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return database.Mailbox{}, false, err
	}
	defer tx.Rollback()
	m, err := tx.MailboxByLocalPart(local)
	if errors.Is(err, database.ErrNoSuchMailbox) {
		return database.Mailbox{}, false, nil
	}
	if err != nil {
		return database.Mailbox{}, false, err
	}
	return m, true, nil
}

// validLocalPart reports whether local is the 22-character unpadded base64url
// shape every generated mailbox id has.
func validLocalPart(local string) bool {
	if len(local) != 22 {
		return false
	}
	for i := 0; i < len(local); i++ {
		c := local[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// MessageMeta is the parsed metadata recorded alongside the raw message.
type MessageMeta struct {
	MessageID string
	Sender    string
	Subject   string
}

// messageRelPath returns the on-disk path for a message id, relative to the
// mail root.
func messageRelPath(grainID types.GrainID, mailboxID, messageID string) string {
	return path.Join(string(grainID), mailboxID, messageID+".eml")
}

// StoreMessage writes raw to disk and inserts its mailMessages row, evicting
// the mailbox's oldest messages beyond cfg's limits. Files for evicted rows
// are removed only after the transaction commits.
func (s *Store) StoreMessage(
	ctx context.Context,
	cfg Config,
	mailbox database.Mailbox,
	raw []byte,
	meta MessageMeta,
	now time.Time,
) (database.MailMessage, error) {
	if mailbox.RevokedAt != nil {
		return database.MailMessage{}, errors.New("mail: cannot store a message for a revoked mailbox")
	}
	msgID := tokenutil.Gen128Base64()
	relPath := messageRelPath(mailbox.GrainID, mailbox.ID, msgID)
	if err := s.writeFile(relPath, raw); err != nil {
		return database.MailMessage{}, err
	}
	cleanup := func() { _ = os.Remove(s.fullPath(relPath)) }

	row := database.MailMessage{
		ID:         msgID,
		MailboxID:  mailbox.ID,
		GrainID:    mailbox.GrainID,
		ReceivedAt: time.Unix(now.Unix(), 0),
		Size:       int64(len(raw)),
		Path:       relPath,
		MessageID:  meta.MessageID,
		Sender:     meta.Sender,
		Subject:    meta.Subject,
	}

	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		cleanup()
		return database.MailMessage{}, err
	}
	defer tx.Rollback()
	if err := tx.InsertMailMessage(row); err != nil {
		cleanup()
		return database.MailMessage{}, err
	}
	evicted, err := tx.EvictMailboxMessages(mailbox.ID, cfg.MaxMessages, cfg.MaxBytes)
	if err != nil {
		cleanup()
		return database.MailMessage{}, err
	}
	for _, m := range evicted {
		if m.ID == row.ID {
			// The new message alone exceeds the byte limit; refuse it and
			// leave the mailbox as it was.
			return database.MailMessage{}, fmt.Errorf("mail: message exceeds the %d-byte mailbox limit", cfg.MaxBytes)
		}
	}
	if err := tx.Commit(); err != nil {
		cleanup()
		return database.MailMessage{}, err
	}
	for _, m := range evicted {
		_ = os.Remove(s.fullPath(m.Path))
	}
	return row, nil
}

// ReadMessage returns the raw bytes of a stored message by its relative path.
func (s *Store) ReadMessage(relPath string) ([]byte, error) {
	full, err := s.safePath(relPath)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(full)
}

// MessageByID returns the metadata row for a stored message.
func (s *Store) MessageByID(ctx context.Context, id string) (database.MailMessage, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return database.MailMessage{}, err
	}
	defer tx.Rollback()
	return tx.MailMessageByID(id)
}

// MessagesForGrain lists every stored message for a grain (newest first), used
// by the grain-scoped mail listing route (M17-05 R6).
func (s *Store) MessagesForGrain(ctx context.Context, grainID types.GrainID) ([]database.MailMessage, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return tx.MailMessagesForGrain(grainID)
}

// MarkMessageRead marks a message read.
func (s *Store) MarkMessageRead(ctx context.Context, id string, now time.Time) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := tx.MarkMailMessageRead(id, now); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteMessage deletes one message row and its .eml file (after the commit).
func (s *Store) DeleteMessage(ctx context.Context, id string) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	m, err := tx.DeleteMailMessage(id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_ = os.Remove(s.fullPath(m.Path))
	return nil
}

// DeleteMailbox deletes a mailbox, its message rows and their files.
func (s *Store) DeleteMailbox(ctx context.Context, id string) error {
	tx, err := s.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	mailbox, err := tx.MailboxByID(id)
	if err != nil {
		return err
	}
	messages, err := tx.DeleteMailbox(id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, m := range messages {
		_ = os.Remove(s.fullPath(m.Path))
	}
	_ = os.RemoveAll(filepath.Join(s.dir, string(mailbox.GrainID), mailbox.ID))
	return nil
}

// RemoveGrainFiles removes a grain's entire mail tree. The database rows are
// removed by PermanentlyDeleteGrain; call this after that transaction commits.
func (s *Store) RemoveGrainFiles(grainID types.GrainID) error {
	if s.dir == "" || grainID == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(s.dir, string(grainID)))
}

// writeFile writes data to relPath atomically (temp + rename) with owner-only
// permissions, creating parent directories with 0700.
func (s *Store) writeFile(relPath string, data []byte) error {
	full, err := s.safePath(relPath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, full); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// fullPath maps a stored relative path to the filesystem path. It refuses
// paths that escape the mail directory.
func (s *Store) fullPath(relPath string) string {
	return filepath.Join(s.dir, filepath.FromSlash(relPath))
}

// safePath validates relPath and returns the filesystem path.
func (s *Store) safePath(relPath string) (string, error) {
	if relPath == "" || strings.HasPrefix(relPath, "/") || strings.Contains(relPath, "\\") {
		return "", fmt.Errorf("mail: invalid message path %q", relPath)
	}
	clean := path.Clean(relPath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != relPath {
		return "", fmt.Errorf("mail: invalid message path %q", relPath)
	}
	return filepath.Join(s.dir, filepath.FromSlash(clean)), nil
}
