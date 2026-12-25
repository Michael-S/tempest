package mail

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

func openMailTestStore(t *testing.T) (*Store, database.DB, string) {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	// Each connection to :memory: is its own database; keep the pool to the
	// one connection the transaction helpers use.
	sqlDB.SetMaxOpenConns(1)
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	dir := t.TempDir()
	return NewStore(db, dir), db, dir
}

func testConfig() Config {
	return Config{
		Domain:      "mail.example.com",
		MaxMessages: 1000,
		MaxBytes:    DefaultMaxBytes,
		Enabled:     true,
	}
}

func TestMailboxRoundTripAndLookup(t *testing.T) {
	store, db, dir := openMailTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0)

	mb, err := store.CreateMailbox(ctx, "grain123", now)
	require.NoError(t, err)
	assert.Len(t, mb.ID, 22)
	assert.True(t, mb.Active())

	cfg := testConfig()
	addr := cfg.Address(mb.ID)
	assert.Equal(t, mb.ID+"@mail.example.com", addr)
	resolved, ok, err := store.ResolveAddress(ctx, cfg, addr)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, mb.ID, resolved.ID)
	assert.Equal(t, types.GrainID("grain123"), resolved.GrainID)

	// Case-insensitive domain; unknown local part or wrong domain is unknown.
	_, ok, err = store.ResolveAddress(ctx, cfg, mb.ID+"@MAIL.EXAMPLE.COM")
	require.NoError(t, err)
	assert.True(t, ok)
	_, ok, err = store.ResolveAddress(ctx, cfg, mb.ID+"@elsewhere.example")
	require.NoError(t, err)
	assert.False(t, ok)
	_, ok, err = store.ResolveAddress(ctx, cfg, "unknown-local-part-xx@mail.example.com")
	require.NoError(t, err)
	assert.False(t, ok)

	// Round-trip a stored message: the file exists on disk, the row records
	// the metadata, and the path is under <grain>/<mailbox>/<id>.eml.
	raw := []byte("From: alice@example.org\r\nSubject: hi\r\n\r\nbody\r\n")
	msg, err := store.StoreMessage(ctx, cfg, mb, raw, MessageMeta{
		MessageID: "<msg-1@example.org>",
		Sender:    "alice@example.org",
		Subject:   "hi",
	}, now)
	require.NoError(t, err)
	assert.Len(t, msg.ID, 22)
	assert.Equal(t,
		filepath.ToSlash(filepath.Join("grain123", mb.ID, msg.ID+".eml")),
		msg.Path)
	full := filepath.Join(dir, filepath.FromSlash(msg.Path))
	got, err := os.ReadFile(full)
	require.NoError(t, err)
	assert.Equal(t, raw, got)
	info, err := os.Stat(full)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	stored, err := store.MessageByID(ctx, msg.ID)
	require.NoError(t, err)
	assert.Equal(t, "<msg-1@example.org>", stored.MessageID)
	assert.Equal(t, "alice@example.org", stored.Sender)
	assert.Equal(t, "hi", stored.Subject)
	assert.Equal(t, int64(len(raw)), stored.Size)
	assert.Nil(t, stored.ReadAt)

	require.NoError(t, store.MarkMessageRead(ctx, msg.ID, now.Add(time.Minute)))
	stored, err = store.MessageByID(ctx, msg.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.ReadAt)
	assert.Equal(t, now.Add(time.Minute).Unix(), stored.ReadAt.Unix())

	// Deleting a message removes both row and file.
	require.NoError(t, store.DeleteMessage(ctx, msg.ID))
	_, err = store.MessageByID(ctx, msg.ID)
	assert.ErrorIs(t, err, database.ErrNoSuchMailMessage)
	_, err = os.Stat(full)
	assert.True(t, os.IsNotExist(err))

	// Unused db is kept by the helper signature for symmetry.
	_ = db
}

func TestMailboxRotateRevokesOldAddressImmediately(t *testing.T) {
	store, _, _ := openMailTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	cfg := testConfig()

	first, err := store.CreateMailbox(ctx, "grain123", now)
	require.NoError(t, err)
	_, ok, err := store.ResolveAddress(ctx, cfg, cfg.Address(first.ID))
	require.NoError(t, err)
	require.True(t, ok)

	second, err := store.RotateMailbox(ctx, "grain123", now.Add(time.Minute))
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
	assert.Equal(t, first.ID, second.RotatedFrom)

	// The old address stops resolving immediately (also at the DB layer).
	_, ok, err = store.ResolveAddress(ctx, cfg, cfg.Address(first.ID))
	require.NoError(t, err)
	assert.False(t, ok)
	tx, err := store.db.Begin()
	require.NoError(t, err)
	_, err = tx.MailboxByLocalPart(first.ID)
	assert.ErrorIs(t, err, database.ErrNoSuchMailbox)
	require.NoError(t, tx.Rollback())

	// The new address resolves and history still lists both rows.
	_, ok, err = store.ResolveAddress(ctx, cfg, cfg.Address(second.ID))
	require.NoError(t, err)
	assert.True(t, ok)
	all, err := store.MailboxesForGrain(ctx, "grain123")
	require.NoError(t, err)
	require.Len(t, all, 2)
	var active, revoked int
	for _, m := range all {
		if m.Active() {
			active++
			assert.Equal(t, second.ID, m.ID)
		} else {
			revoked++
			assert.Equal(t, first.ID, m.ID)
			require.NotNil(t, m.RevokedAt)
		}
	}
	assert.Equal(t, 1, active)
	assert.Equal(t, 1, revoked)
}

func TestMailMessageEvictionByCountAndBytes(t *testing.T) {
	store, _, dir := openMailTestStore(t)
	ctx := context.Background()
	base := time.Unix(1700000000, 0)
	cfg := testConfig()
	cfg.MaxMessages = 2
	cfg.MaxBytes = 10_000

	mb, err := store.CreateMailbox(ctx, "grain123", base)
	require.NoError(t, err)
	var paths []string
	var rows []database.MailMessage
	for i := 0; i < 4; i++ {
		msg, err := store.StoreMessage(ctx, cfg, mb,
			[]byte("message body "+strings.Repeat("x", 10)),
			MessageMeta{Subject: "subject"}, base.Add(time.Duration(i)*time.Second))
		require.NoError(t, err)
		paths = append(paths, filepath.Join(dir, filepath.FromSlash(msg.Path)))
		rows = append(rows, msg)
	}
	// Count limit 2: the two oldest are evicted, files included.
	stored, err := store.db.Begin()
	require.NoError(t, err)
	messages, err := stored.MailMessagesForMailbox(mb.ID)
	require.NoError(t, err)
	stored.Rollback()
	require.Len(t, messages, 2)
	assert.Equal(t, rows[2].ID, messages[0].ID)
	assert.Equal(t, rows[3].ID, messages[1].ID)
	for i := 0; i < 2; i++ {
		_, err := os.Stat(paths[i])
		assert.True(t, os.IsNotExist(err), "evicted file %d must be removed", i)
	}
	for i := 2; i < 4; i++ {
		_, err := os.Stat(paths[i])
		assert.NoError(t, err, "newest files must remain")
	}

	// Byte limit: shrink it so only the newest message can stay.
	cfg.MaxMessages = 100
	cfg.MaxBytes = int64(rows[3].Size) + int64(len("message body ")) // newest + nothing else
	_, err = store.StoreMessage(ctx, cfg, mb,
		[]byte("newer message"), MessageMeta{Subject: "newer"}, base.Add(10*time.Second))
	require.NoError(t, err)
	stored2, err := store.db.Begin()
	require.NoError(t, err)
	messages, err = stored2.MailMessagesForMailbox(mb.ID)
	require.NoError(t, err)
	stored2.Rollback()
	require.NotEmpty(t, messages)
	count, bytes, err := func() (int, int64, error) {
		tx, err := store.db.Begin()
		if err != nil {
			return 0, 0, err
		}
		defer tx.Rollback()
		return tx.MailboxMessageStats(mb.ID)
	}()
	require.NoError(t, err)
	assert.LessOrEqual(t, count, 2)
	assert.LessOrEqual(t, bytes, cfg.MaxBytes)
}

func TestGrainDeleteCascadesMailboxAndFiles(t *testing.T) {
	store, _, dir := openMailTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	cfg := testConfig()

	mb, err := store.CreateMailbox(ctx, "grain123", now)
	require.NoError(t, err)
	msg, err := store.StoreMessage(ctx, cfg, mb, []byte("raw message"), MessageMeta{}, now)
	require.NoError(t, err)
	path := filepath.Join(dir, filepath.FromSlash(msg.Path))
	_, err = os.Stat(path)
	require.NoError(t, err)

	tx, err := store.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.PermanentlyDeleteGrain("grain123"))
	require.NoError(t, tx.Commit())
	require.NoError(t, store.RemoveGrainFiles("grain123"))

	tx2, err := store.db.Begin()
	require.NoError(t, err)
	defer tx2.Rollback()
	mailboxes, err := tx2.MailboxesForGrain("grain123")
	require.NoError(t, err)
	messages, err := tx2.MailMessagesForGrain("grain123")
	require.NoError(t, err)
	assert.Empty(t, mailboxes)
	assert.Empty(t, messages)
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err))
	_, err = os.Stat(filepath.Join(dir, "grain123"))
	assert.True(t, os.IsNotExist(err))
}

func TestMailboxUnknownWhenDomainDisabled(t *testing.T) {
	store, _, _ := openMailTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	enabled := testConfig()
	mb, err := store.CreateMailbox(ctx, "grain123", now)
	require.NoError(t, err)

	// Domain empty disables all addresses even when the flag is on.
	disabled := enabled
	disabled.Domain = ""
	_, ok, err := store.ResolveAddress(ctx, disabled, enabled.Address(mb.ID)+"@mail.example.com")
	require.NoError(t, err)
	assert.False(t, ok)
	// Explicitly disabled with a domain still configured.
	disabled = enabled
	disabled.Enabled = false
	_, ok, err = store.ResolveAddress(ctx, disabled, enabled.Address(mb.ID))
	require.NoError(t, err)
	assert.False(t, ok)
	// Revoked rows are unknown too.
	require.NoError(t, store.RevokeMailbox(ctx, "grain123", now))
	_, ok, err = store.ResolveAddress(ctx, enabled, enabled.Address(mb.ID))
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestMailboxAddressNotDerivedFromIDs(t *testing.T) {
	store, _, _ := openMailTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0)

	a, err := store.CreateMailbox(ctx, "grain-alpha-123", now)
	require.NoError(t, err)
	b, err := store.CreateMailbox(ctx, "grain-beta-456", now)
	require.NoError(t, err)

	for _, mb := range []database.Mailbox{a, b} {
		assert.Len(t, mb.ID, 22)
		assert.NotContains(t, mb.ID, string(mb.GrainID))
		assert.NotContains(t, mb.ID, "grain")
		assert.NotContains(t, mb.ID, "id_")
		assert.False(t, strings.ContainsAny(mb.ID, "=+\r\n"))
	}
	assert.NotEqual(t, a.ID, b.ID, "each mailbox id must be random")
}
