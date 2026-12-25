package database

// Inbound-mail storage queries (M17-04).
//
// A mailbox is an opaque random local part (22-character unpadded base64url)
// plus metadata; the public address is <id>@<INBOUND_MAIL_DOMAIN>. Mailbox
// rows are independent of the grain's keyring, so rotating or revoking an
// address does not touch sharing. The unique partial index
// mailboxes_one_active allows at most one live (revokedAt IS NULL) mailbox per
// grain; revoked rows stay for history.

import (
	"database/sql"
	"errors"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// newMailboxID returns a random 16-byte base64url token (22 characters, no
// padding). The local part is never derived from the grain or account id.
func newMailboxID() string { return tokenutil.Gen128Base64() }

// ErrNoSuchMailbox is returned when an id or grain names no live (or, where a
// specific lookup says so, no) mailbox.
var ErrNoSuchMailbox = errors.New("no such mailbox")

// ErrMailboxExists is returned when creating a mailbox for a grain that
// already has an active one (rotate replaces it instead).
var ErrMailboxExists = errors.New("grain already has an active mailbox")

// ErrNoSuchMailMessage is returned when a message id names no stored message.
var ErrNoSuchMailMessage = errors.New("no such mail message")

// Mailbox is one row of mailboxes.
type Mailbox struct {
	ID          string
	GrainID     types.GrainID
	CreatedAt   time.Time
	RevokedAt   *time.Time
	RotatedFrom string
}

// Active reports whether the mailbox is not revoked (the state in which its
// address resolves).
func (m Mailbox) Active() bool { return m.RevokedAt == nil }

// MailMessage is one row of mailMessages. Path is relative to the mail root
// (<grainID>/<mailboxID>/<messageID>.eml).
type MailMessage struct {
	ID         string
	MailboxID  string
	GrainID    types.GrainID
	ReceivedAt time.Time
	Size       int64
	Path       string
	MessageID  string
	Sender     string
	Subject    string
	ReadAt     *time.Time
}

// mailboxesColumns is the projection used by every Mailbox scan.
const mailboxesColumns = `id, grainId, createdAt, revokedAt, rotatedFrom`

// mailMessagesColumns is the projection used by every MailMessage scan.
const mailMessagesColumns = `id, mailboxId, grainId, receivedAt, size, path,
	messageId, sender, subject, readAt`

type mailboxScanner interface {
	Scan(dest ...any) error
}

func scanMailbox(row mailboxScanner) (Mailbox, error) {
	var (
		m         Mailbox
		createdAt int64
		revokedAt sql.NullInt64
		rotated   sql.NullString
	)
	if err := row.Scan(&m.ID, &m.GrainID, &createdAt, &revokedAt, &rotated); err != nil {
		return Mailbox{}, err
	}
	m.CreatedAt = time.Unix(createdAt, 0)
	if revokedAt.Valid {
		t := time.Unix(revokedAt.Int64, 0)
		m.RevokedAt = &t
	}
	m.RotatedFrom = rotated.String
	return m, nil
}

func scanMailMessage(row mailboxScanner) (MailMessage, error) {
	var (
		m          MailMessage
		receivedAt int64
		messageID  sql.NullString
		sender     sql.NullString
		subject    sql.NullString
		readAt     sql.NullInt64
	)
	if err := row.Scan(
		&m.ID, &m.MailboxID, &m.GrainID, &receivedAt, &m.Size, &m.Path,
		&messageID, &sender, &subject, &readAt,
	); err != nil {
		return MailMessage{}, err
	}
	m.ReceivedAt = time.Unix(receivedAt, 0)
	m.MessageID = messageID.String
	m.Sender = sender.String
	m.Subject = subject.String
	if readAt.Valid {
		t := time.Unix(readAt.Int64, 0)
		m.ReadAt = &t
	}
	return m, nil
}

// CreateMailbox inserts a new active mailbox for grainID and returns it. It
// refuses when the grain already has an active mailbox (ErrMailboxExists);
// use RotateMailbox to replace one.
func (tx Tx) CreateMailbox(grainID types.GrainID, now time.Time) (Mailbox, error) {
	var active int
	if err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM mailboxes WHERE grainId = ? AND revokedAt IS NULL`,
		grainID,
	).Scan(&active); err != nil {
		return Mailbox{}, err
	}
	if active > 0 {
		return Mailbox{}, ErrMailboxExists
	}
	id := newMailboxID()
	if _, err := tx.sqlTx.Exec(
		`INSERT INTO mailboxes (id, grainId, createdAt) VALUES (?, ?, ?)`,
		id, grainID, now.Unix(),
	); err != nil {
		return Mailbox{}, err
	}
	return Mailbox{ID: id, GrainID: grainID, CreatedAt: time.Unix(now.Unix(), 0)}, nil
}

// RotateMailbox revokes the grain's active mailbox (if any) and inserts a new
// active one whose rotatedFrom names the old id. The old address stops
// resolving immediately because lookups only see revokedAt IS NULL rows.
func (tx Tx) RotateMailbox(grainID types.GrainID, now time.Time) (Mailbox, error) {
	var oldID string
	err := tx.sqlTx.QueryRow(
		`SELECT id FROM mailboxes WHERE grainId = ? AND revokedAt IS NULL ORDER BY createdAt DESC, rowid DESC LIMIT 1`,
		grainID,
	).Scan(&oldID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		oldID = ""
	case err != nil:
		return Mailbox{}, err
	default:
		if _, err := tx.sqlTx.Exec(
			`UPDATE mailboxes SET revokedAt = ? WHERE id = ? AND revokedAt IS NULL`,
			now.Unix(), oldID,
		); err != nil {
			return Mailbox{}, err
		}
	}
	id := newMailboxID()
	var rotatedFrom any
	if oldID != "" {
		rotatedFrom = oldID
	}
	if _, err := tx.sqlTx.Exec(
		`INSERT INTO mailboxes (id, grainId, createdAt, rotatedFrom) VALUES (?, ?, ?, ?)`,
		id, grainID, now.Unix(), rotatedFrom,
	); err != nil {
		return Mailbox{}, err
	}
	m := Mailbox{ID: id, GrainID: grainID, CreatedAt: time.Unix(now.Unix(), 0), RotatedFrom: oldID}
	return m, nil
}

// RevokeMailbox revokes the grain's active mailbox, leaving the row (and any
// stored messages) in place. It returns ErrNoSuchMailbox when none is active.
func (tx Tx) RevokeMailbox(grainID types.GrainID, now time.Time) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE mailboxes SET revokedAt = ? WHERE grainId = ? AND revokedAt IS NULL`,
		now.Unix(), grainID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoSuchMailbox
	}
	return nil
}

// MailboxByLocalPart returns the live (not revoked) mailbox whose id equals
// localPart, or ErrNoSuchMailbox. A revoked address is indistinguishable from
// an unknown one to callers (SMTP must not reveal whether it ever existed).
func (tx Tx) MailboxByLocalPart(localPart string) (Mailbox, error) {
	if localPart == "" {
		return Mailbox{}, ErrNoSuchMailbox
	}
	row := tx.sqlTx.QueryRow(
		`SELECT `+mailboxesColumns+` FROM mailboxes WHERE id = ? AND revokedAt IS NULL`,
		localPart,
	)
	m, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Mailbox{}, ErrNoSuchMailbox
	}
	return m, err
}

// ActiveMailboxForGrain returns the grain's live mailbox, or ErrNoSuchMailbox.
func (tx Tx) ActiveMailboxForGrain(grainID types.GrainID) (Mailbox, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+mailboxesColumns+` FROM mailboxes
		WHERE grainId = ? AND revokedAt IS NULL
		ORDER BY createdAt DESC, rowid DESC LIMIT 1`,
		grainID,
	)
	m, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Mailbox{}, ErrNoSuchMailbox
	}
	return m, err
}

// MailboxesForGrain returns every mailbox row for a grain, newest first,
// including revoked history rows.
func (tx Tx) MailboxesForGrain(grainID types.GrainID) ([]Mailbox, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+mailboxesColumns+` FROM mailboxes
		WHERE grainId = ? ORDER BY createdAt DESC, rowid DESC`,
		grainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mailbox
	for rows.Next() {
		m, err := scanMailbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MailboxByID returns any mailbox row (revoked or active), or
// ErrNoSuchMailbox.
func (tx Tx) MailboxByID(id string) (Mailbox, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+mailboxesColumns+` FROM mailboxes WHERE id = ?`, id,
	)
	m, err := scanMailbox(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Mailbox{}, ErrNoSuchMailbox
	}
	return m, err
}

// InsertMailMessage records one stored message. The caller must have written
// the file at m.Path first.
func (tx Tx) InsertMailMessage(m MailMessage) error {
	var (
		messageID any
		sender    any
		subject   any
		readAt    any
	)
	if m.MessageID != "" {
		messageID = m.MessageID
	}
	if m.Sender != "" {
		sender = m.Sender
	}
	if m.Subject != "" {
		subject = m.Subject
	}
	if m.ReadAt != nil {
		readAt = m.ReadAt.Unix()
	}
	_, err := tx.sqlTx.Exec(
		`INSERT INTO mailMessages (`+mailMessagesColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.MailboxID, m.GrainID, m.ReceivedAt.Unix(), m.Size, m.Path,
		messageID, sender, subject, readAt,
	)
	return err
}

// MailMessageByID returns one stored message row, or ErrNoSuchMailMessage.
func (tx Tx) MailMessageByID(id string) (MailMessage, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+mailMessagesColumns+` FROM mailMessages WHERE id = ?`, id,
	)
	m, err := scanMailMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return MailMessage{}, ErrNoSuchMailMessage
	}
	return m, err
}

// MailMessagesForMailbox returns a mailbox's messages oldest first (by
// receivedAt, then insertion order), which is the eviction order.
func (tx Tx) MailMessagesForMailbox(mailboxID string) ([]MailMessage, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+mailMessagesColumns+` FROM mailMessages
		WHERE mailboxId = ? ORDER BY receivedAt ASC, rowid ASC`,
		mailboxID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MailMessage
	for rows.Next() {
		m, err := scanMailMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MailStats summarizes every stored inbound mailbox and message, for the
// admin mail page (M17-06 R4). ActiveMailboxes counts rows with revokedAt
// NULL; Mailboxes includes revoked history rows. Bytes is the sum of stored
// message sizes.
type MailStats struct {
	Mailboxes       int
	ActiveMailboxes int
	Messages        int
	Bytes           int64
}

// MailStats reports server-wide mailbox and message counts.
func (tx Tx) MailStats() (MailStats, error) {
	var stats MailStats
	if err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN revokedAt IS NULL THEN 1 ELSE 0 END), 0)
		FROM mailboxes`,
	).Scan(&stats.Mailboxes, &stats.ActiveMailboxes); err != nil {
		return MailStats{}, err
	}
	if err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM mailMessages`,
	).Scan(&stats.Messages, &stats.Bytes); err != nil {
		return MailStats{}, err
	}
	return stats, nil
}

// MailboxMessageStats reports the number of stored messages and their total
// byte size for a mailbox.
func (tx Tx) MailboxMessageStats(mailboxID string) (count int, bytes int64, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM mailMessages WHERE mailboxId = ?`,
		mailboxID,
	).Scan(&count, &bytes)
	return count, bytes, err
}

// EvictMailboxMessages deletes the oldest messages of a mailbox until it has
// at most maxMessages rows and maxBytes total bytes. A limit <= 0 means no
// limit in that dimension. The deleted rows are returned so the caller can
// remove their files after the transaction commits (never before: a rollback
// must not leave rows pointing at missing files).
func (tx Tx) EvictMailboxMessages(mailboxID string, maxMessages int, maxBytes int64) ([]MailMessage, error) {
	messages, err := tx.MailMessagesForMailbox(mailboxID)
	if err != nil {
		return nil, err
	}
	count := len(messages)
	var bytes int64
	for _, m := range messages {
		bytes += m.Size
	}
	var evicted []MailMessage
	for _, m := range messages {
		overCount := maxMessages > 0 && count > maxMessages
		overBytes := maxBytes > 0 && bytes > maxBytes
		if !overCount && !overBytes {
			break
		}
		if _, err := tx.sqlTx.Exec(`DELETE FROM mailMessages WHERE id = ?`, m.ID); err != nil {
			return evicted, err
		}
		evicted = append(evicted, m)
		count--
		bytes -= m.Size
	}
	return evicted, nil
}

// MarkMailMessageRead sets readAt for a message if it is not already set.
// It returns ErrNoSuchMailMessage when the id names no message.
func (tx Tx) MarkMailMessageRead(id string, now time.Time) error {
	res, err := tx.sqlTx.Exec(
		`UPDATE mailMessages SET readAt = COALESCE(readAt, ?) WHERE id = ?`,
		now.Unix(), id,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNoSuchMailMessage
	}
	return nil
}

// DeleteMailMessage deletes one message row and returns it (so the caller can
// remove its file after the transaction commits).
func (tx Tx) DeleteMailMessage(id string) (MailMessage, error) {
	m, err := tx.MailMessageByID(id)
	if err != nil {
		return MailMessage{}, err
	}
	if _, err := tx.sqlTx.Exec(`DELETE FROM mailMessages WHERE id = ?`, id); err != nil {
		return MailMessage{}, err
	}
	return m, nil
}

// DeleteMailbox deletes a mailbox row (cascading its message rows) and returns
// the deleted message rows so the caller can remove the files after the
// transaction commits.
func (tx Tx) DeleteMailbox(id string) ([]MailMessage, error) {
	if _, err := tx.MailboxByID(id); err != nil {
		return nil, err
	}
	messages, err := tx.MailMessagesForMailbox(id)
	if err != nil {
		return nil, err
	}
	if _, err := tx.sqlTx.Exec(`DELETE FROM mailMessages WHERE mailboxId = ?`, id); err != nil {
		return nil, err
	}
	if _, err := tx.sqlTx.Exec(`DELETE FROM mailboxes WHERE id = ?`, id); err != nil {
		return nil, err
	}
	return messages, nil
}

// MailMessagesForGrain returns every stored message for a grain, used by
// cleanup paths and tests.
func (tx Tx) MailMessagesForGrain(grainID types.GrainID) ([]MailMessage, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+mailMessagesColumns+` FROM mailMessages
		WHERE grainId = ? ORDER BY receivedAt ASC, rowid ASC`,
		grainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MailMessage
	for rows.Next() {
		m, err := scanMailMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
