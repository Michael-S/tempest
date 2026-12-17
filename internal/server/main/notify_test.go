package servermain

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// sentMail is one message a fake relay accepted.
type sentMail struct {
	to   []string
	body string
}

// fakeMailer records the messages SendMail was handed and can fail on demand.
// failFor makes the send fail when any recipient matches; sends returns a
// snapshot of everything accepted.
type fakeMailer struct {
	mu      sync.Mutex
	sent    []sentMail
	failFor map[string]bool
}

func newFakeMailer() *fakeMailer {
	return &fakeMailer{failFor: make(map[string]bool)}
}

func (f *fakeMailer) send(_ SMTPConfig, to []string, msg []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, addr := range to {
		if f.failFor[addr] {
			return assert.AnError
		}
	}
	f.sent = append(f.sent, sentMail{to: append([]string(nil), to...), body: string(msg)})
	return nil
}

func (f *fakeMailer) sends() []sentMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMail(nil), f.sent...)
}

// configureSMTP points the live settings source at a relay. The notifier reads
// these on every send, so no restart is involved.
func configureSMTP(t *testing.T) {
	t.Helper()
	t.Setenv("SMTP_HOST", "smtp.example")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_USERNAME", "mailer@example.com")
	t.Setenv("SMTP_PASSWORD", "not-a-real-secret")
}

// openNotifyTestDB opens an on-disk database. The notifier flushes on a
// goroutine and opens its own transactions, which ":memory:" cannot serve: each
// pooled connection would get its own empty database.
func openNotifyTestDB(t *testing.T) database.DB {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// addTestAccountNamed creates an account whose profile names it.
func addTestAccountNamed(t *testing.T, tx database.Tx, id types.AccountID, name string) {
	t.Helper()
	profile, err := buildProfile(name, "", 0)
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      id,
		Role:    types.RoleUser,
		Profile: profile,
	}))
}

// addEmailCredential attaches a verified login email address to an existing
// account: exactly what the digest requires (R1).
func addEmailCredential(t *testing.T, tx database.Tx, id types.AccountID, addr string) {
	t.Helper()
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID: id,
		Login:     true,
		Credential: types.Credential{
			Type:     types.EmailCredential,
			ScopedID: addr,
		},
	}))
}

// newTestNotifier wires the server's own notifier to a fake relay, so the
// enqueue that SessionContext.activity performs lands where the test flushes.
// It also fixes the base URL, so link assertions do not depend on the server
// config.
func newTestNotifier(srv *server, mailer *fakeMailer) *notifier {
	n := srv.notifier
	n.send = mailer.send
	n.baseURL = func() string { return "https://example.com" }
	return n
}

// mentionBob posts an activity event by actor that mentions bob, the way an
// app does: through SessionContext.activity.
func mentionBob(t *testing.T, srv *server, actor types.AccountID) {
	t.Helper()
	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()
	postActivity(t, srv, "grain123", actor, func(ev activity.ActivityEvent) error {
		if err := ev.SetPath("notes/1"); err != nil {
			return err
		}
		mentionUser(t, ev, bob, true, false)
		return nil
	})
}

// TestEmailBatching asserts two mentions inside the hour produce one digest
// (R1): the first flush sends, the second is deferred, and nothing is lost —
// the account goes back on the queue.
func TestEmailBatching(t *testing.T) {
	configureSMTP(t)
	db := openNotifyTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	tx := beginTestTx(t, db)
	addEmailCredential(t, tx, "id_bob", "bob@example.com")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	mailer := newFakeMailer()
	n := newTestNotifier(srv, mailer)

	start := time.Now()
	mentionBob(t, srv, "id_alice")
	n.flush(start)
	require.Len(t, mailer.sends(), 1, "the first flush sends the mention")

	mentionBob(t, srv, "id_alice")
	n.flush(start.Add(30 * time.Minute))
	assert.Len(t, mailer.sends(), 1, "a second mention inside the hour must not send again")

	// The deferred account is still queued, so the next hour's flush sends
	// the backlog as one message.
	n.flush(start.Add(emailMinInterval + time.Minute))
	sends := mailer.sends()
	require.Len(t, sends, 2, "the backlog goes out when the hour floor expires")
	assert.Equal(t, []string{"bob@example.com"}, sends[1].to)
}

// TestEmailOptOut asserts the account flag suppresses the digest (R2).
func TestEmailOptOut(t *testing.T) {
	configureSMTP(t)
	db := openNotifyTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	tx := beginTestTx(t, db)
	addEmailCredential(t, tx, "id_bob", "bob@example.com")
	require.NoError(t, tx.SetAccountEmailNotifications("id_bob", false))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	mailer := newFakeMailer()
	n := newTestNotifier(srv, mailer)

	mentionBob(t, srv, "id_alice")
	n.flush(time.Now())
	assert.Empty(t, mailer.sends(), "opting out must suppress the digest")
}

// TestEmailSkipsUsersWithoutEmailCredential asserts only a verified email
// credential is a delivery address (R1): a dev-only account gets nothing.
func TestEmailSkipsUsersWithoutEmailCredential(t *testing.T) {
	configureSMTP(t)
	db := openNotifyTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	tx := beginTestTx(t, db)
	addTestCredential(t, tx, "id_bob") // dev credential, no email row
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	mailer := newFakeMailer()
	n := newTestNotifier(srv, mailer)

	mentionBob(t, srv, "id_alice")
	n.flush(time.Now())
	assert.Empty(t, mailer.sends(), "an account without an email credential is not emailed")
}

// TestEmailFailureDoesNotBlockOthers asserts one recipient's relay failure
// does not stop another recipient's digest (R3).
func TestEmailFailureDoesNotBlockOthers(t *testing.T) {
	configureSMTP(t)
	db := openNotifyTestDB(t)
	tx := beginTestTx(t, db)
	addTestAccountNamed(t, tx, "id_alice", "Alice")
	addTestAccountNamed(t, tx, "id_bob", "Bob")
	addEmailCredential(t, tx, "id_bob", "bob@example.com")
	addTestAccountNamed(t, tx, "id_carol", "Carol")
	addEmailCredential(t, tx, "id_carol", "carol@example.com")
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.AccountKeyring("id_carol").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	mailer := newFakeMailer()
	mailer.failFor["bob@example.com"] = true
	n := newTestNotifier(srv, mailer)

	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()
	carol := identityForTest(t, srv, "id_carol")
	defer carol.Release()
	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		mentionUser(t, ev, bob, true, false)
		mentionUser(t, ev, carol, true, false)
		return nil
	})

	n.flush(time.Now())

	sends := mailer.sends()
	require.Len(t, sends, 1, "carol's digest is sent even though bob's send failed")
	assert.Equal(t, []string{"carol@example.com"}, sends[0].to)
	assert.Contains(t, sends[0].body, "Alice", "the digest names the actor")
	assert.Contains(t, sends[0].body, "Test grain")
	assert.Contains(t, sends[0].body, "https://example.com/#/grain/grain123")
}

// TestEmailBodyIsPlainText asserts app-provided values cannot forge headers or
// inject HTML (R7).
func TestEmailBodyIsPlainText(t *testing.T) {
	body := newTestDigestBuilder().buildDigest(
		"bob@example.com", "mailer@example.com",
		[]database.ActivityDigestEntry{{
			ActivityEntry: database.ActivityEntry{
				GrainTitle: "Report\r\nBcc: victim@example.com",
				Title:      "<script>alert(1)</script>",
				GrainID:    "grain123",
				Path:       "a/b",
			},
			ActorID: "id_alice",
		}},
		map[types.AccountID]string{"id_alice": "Alice"},
	)
	assert.NotContains(t, string(body), "\r\nBcc:", "a newline in the grain title must not become a header")
	assert.NotContains(t, string(body), "\r\n\r\n<html", "the body is plain text")
	assert.Contains(t, string(body), "Content-Type: text/plain")
	assert.Contains(t, string(body), "<script>alert(1)</script>",
		"plain text means the angle brackets are literal, not stripped")
	assert.Contains(t, string(body), "https://example.com/#/grain/grain123/a/b")
}

func newTestDigestBuilder() *notifier {
	n := newNotifier(testLogger(), database.DB{}, nil, func() string {
		return "https://example.com"
	})
	return n
}

// callDismiss invokes ExternalApi.dismissNotification for the account behind
// cred.
func callDismiss(t *testing.T, srv *server, cred types.Credential, id string) error {
	t.Helper()
	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:      srv,
		userSession: session.UserSession{Credential: cred},
	})
	defer api.Release()
	fut, rel := api.DismissNotification(context.Background(),
		func(p external.ExternalApi_dismissNotification_Params) error {
			return p.SetId(id)
		})
	defer rel()
	_, err := fut.Struct()
	return err
}

// registeredNotifications reads the ongoingNotifications rows for acct.
func registeredNotifications(t *testing.T, db database.DB, acct types.AccountID) []database.OngoingNotification {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.OngoingNotificationsForAccount(acct)
	require.NoError(t, err)
	return rows
}

// TestOngoingNotificationDismissRemovesRow asserts R4/R5 end to end: stayAwake
// writes a row, the listing returns it, and dismissing through the RPC removes
// the row, tells the app to cancel, and releases the keepalive.
func TestOngoingNotificationDismissRemovesRow(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	tx := beginTestTx(t, db)
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	notif := &fakeOngoingNotification{}
	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(notif), "recording")
	defer handle.Release()

	rows := registeredNotifications(t, db, "id_alice")
	require.Len(t, rows, 1, "registering a stay-awake notification writes a row")
	assert.Equal(t, "recording", rows[0].Caption)
	assert.Equal(t, types.GrainID("grain123"), rows[0].GrainID)
	require.Equal(t, 1, srv.stayAwakes.count("grain123"))

	require.NoError(t, callDismiss(t, srv, cred, rows[0].ID))

	assert.Empty(t, registeredNotifications(t, db, "id_alice"),
		"dismissing removes the row")
	assert.Equal(t, 0, srv.stayAwakes.count("grain123"),
		"dismissing releases the stay-awake handle")
	assert.Equal(t, int32(1), atomic.LoadInt32(&notif.cancelled),
		"dismissing tells the app to prepare for shutdown")

	// A second dismiss of the same id is a no-op, not an error.
	require.NoError(t, callDismiss(t, srv, cred, rows[0].ID))
}

// TestOngoingNotificationDismissOtherAccountNoOp asserts the row is scoped to
// the account that registered it: another account's id does nothing.
func TestOngoingNotificationDismissOtherAccountNoOp(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tx := beginTestTx(t, db)
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	notif := &fakeOngoingNotification{}
	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(notif), "recording")
	defer handle.Release()
	rows := registeredNotifications(t, db, "id_alice")
	require.Len(t, rows, 1)

	require.NoError(t, callDismiss(t, srv, bobCred, rows[0].ID),
		"another account's id is ignored rather than rejected")
	assert.Len(t, registeredNotifications(t, db, "id_alice"), 1,
		"another account must not dismiss the notification")
	assert.Equal(t, int32(0), atomic.LoadInt32(&notif.cancelled))
}

// TestOngoingNotificationAppCancelRemovesRow asserts the app's own cancel path
// ends the row as well: otherwise the shell would list a notification nothing
// can dismiss.
func TestOngoingNotificationAppCancelRemovesRow(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	notif := &fakeOngoingNotification{}
	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(notif), "recording")
	defer handle.Release()
	infos := srv.stayAwakes.notifications()
	require.Len(t, infos, 1)

	srv.stayAwakes.cancel(infos[0].ID)
	assert.Empty(t, registeredNotifications(t, db, "id_alice"))
}

// TestOngoingNotificationNotRestoredOnRestart asserts R6: a row does not
// survive a server start, because the capability it names died with the old
// process.
func TestOngoingNotificationNotRestoredOnRestart(t *testing.T) {
	db := openNotifyTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(&fakeOngoingNotification{}), "recording")
	defer handle.Release()
	require.Len(t, registeredNotifications(t, db, "id_alice"), 1)

	// A second server on the same database is what a restart looks like; its
	// startup clears the stale rows.
	srv2 := newServer(Config{HTTP: HTTPConfig{RootDomain: "example.com"}}, testLogger(), db, store)
	assert.Empty(t, registeredNotifications(t, db, "id_alice"),
		"a restart must not resurrect a notification whose capability is gone")
	srv2.Release()
}

// TestOngoingNotificationsListing asserts the shell's getter reports the row.
func TestOngoingNotificationsListing(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	tx := beginTestTx(t, db)
	cred := addTestCredential(t, tx, "id_alice")
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()
	handle := callStayAwake(t, api, activity.OngoingNotification_ServerToClient(&fakeOngoingNotification{}), "recording")
	defer handle.Release()

	user := external.UserSession_ServerToClient(userSessionImpl{
		visitor: visitorSessionImpl{externalApiImpl: externalApiImpl{
			server:      srv,
			userSession: session.UserSession{Credential: cred},
		}},
	})
	defer user.Release()
	fut, rel := user.OngoingNotifications(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	list, err := res.Notifications()
	require.NoError(t, err)
	require.Equal(t, 1, list.Len())
	item := list.At(0)
	caption, err := item.Caption()
	require.NoError(t, err)
	assert.Equal(t, "recording", caption)
	title, err := item.GrainTitle()
	require.NoError(t, err)
	assert.Equal(t, "Test grain", title)
	id, err := item.Id()
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(id, "notification-"))
}
