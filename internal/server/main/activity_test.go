package servermain

import (
	"context"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// identityForTest builds the platform Identity capability for acct, the same
// one identityForAccount hands out. The returned client survives the
// transaction it was built from.
func identityForTest(t *testing.T, srv *server, acct types.AccountID) identity.Identity {
	t.Helper()
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	id, err := srv.identityForAccount(tx, acct)
	require.NoError(t, err)
	return id
}

// postActivity calls SessionContext.activity on a session owned by acct and
// lets fill populate the event.
func postActivity(
	t *testing.T,
	srv *server,
	grainID types.GrainID,
	acct types.AccountID,
	fill func(activity.ActivityEvent) error,
) {
	t.Helper()
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{
		accountID: acct,
		grainID:   grainID,
		server:    srv,
	})
	defer client.Release()
	fut, rel := client.Activity(t.Context(), func(p grain.SessionContext_activity_Params) error {
		ev, err := p.NewEvent()
		if err != nil {
			return err
		}
		return fill(ev)
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

// activityRows reads acct's feed straight from the database.
func activityRows(t *testing.T, db database.DB, acct types.AccountID) []database.ActivityEntry {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ActivityForAccount(acct, 0, 100)
	require.NoError(t, err)
	return rows
}

// mentionUser adds one ActivityEvent.User for acct to ev. At least one of
// mentioned/subscribed must be set or the entry is ignored by design.
func mentionUser(t *testing.T, ev activity.ActivityEvent, acct identity.Identity, mentioned, subscribed bool) {
	t.Helper()
	users, err := ev.Users()
	require.NoError(t, err)
	var list activity.ActivityEvent_User_List
	if users.Len() == 0 {
		list, err = ev.NewUsers(1)
	} else {
		list, err = ev.NewUsers(int32(users.Len() + 1))
	}
	require.NoError(t, err)
	// Re-copy the entries we had; NewUsers reallocates the list.
	for i := 0; i < users.Len(); i++ {
		old := users.At(i)
		dst := list.At(i)
		require.NoError(t, dst.SetIdentity(identity.Identity(capnp.Client(old.Identity()).AddRef())))
		dst.SetMentioned(old.Mentioned())
		dst.SetSubscribed(old.Subscribed())
		dst.SetCanView(old.CanView())
	}
	dst := list.At(list.Len() - 1)
	require.NoError(t, dst.SetIdentity(identity.Identity(capnp.Client(acct).AddRef())))
	dst.SetMentioned(mentioned)
	dst.SetSubscribed(subscribed)
}

func TestActivityFanOutToMentioned(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	srv, _ := newTestServer(t, db)
	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		if err := ev.SetPath("issues/1"); err != nil {
			return err
		}
		ev.SetType(0)
		mentionUser(t, ev, bob, true, false)
		return nil
	})

	rows := activityRows(t, db, "id_bob")
	require.Len(t, rows, 1)
	assert.Equal(t, "issues/1", rows[0].Path)
	assert.Equal(t, types.GrainID("grain123"), rows[0].GrainID)
	assert.Equal(t, "Test grain", rows[0].GrainTitle)
	// No caption, no thread and no cached type definition: the generic title.
	assert.Equal(t, "Activity", rows[0].Title)
	assert.True(t, rows[0].ReadAt.IsZero(), "a fresh event is unread")
	// The actor is not a recipient unless the grain's type says so, so alice
	// has no row.
	assert.Empty(t, activityRows(t, db, "id_alice"))
}

func TestActivitySkipsUsersWithoutAccess(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_carol")
	srv, _ := newTestServer(t, db)
	carol := identityForTest(t, srv, "id_carol")
	defer carol.Release()

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		// The app claims carol can view the event, but she was never granted
		// the grain. The real permission model wins.
		mentionUser(t, ev, carol, true, false)
		return nil
	})

	assert.Empty(t, activityRows(t, db, "id_carol"),
		"a user with no grant must not receive a row, whatever canView says")
}

func TestActivityDedupesRecipients(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	srv, _ := newTestServer(t, db)
	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		// The same account is mentioned once and subscribed once; that is one
		// event to read, not two.
		mentionUser(t, ev, bob, true, false)
		mentionUser(t, ev, bob, false, true)
		return nil
	})

	assert.Len(t, activityRows(t, db, "id_bob"), 1)
}

// setEventTypes caches an ActivityTypeDef list on the grain, the only delivery
// path the platform has for type flags (UiView.ViewInfo.eventTypes).
func setEventTypes(t *testing.T, db database.DB, configure func(activity.ActivityTypeDef)) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	list, err := viewInfo.NewEventTypes(1)
	require.NoError(t, err)
	configure(list.At(0))
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))
	require.NoError(t, tx.Commit())
}

func TestActivityNotifiesSubscribedOwner(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	setEventTypes(t, db, func(def activity.ActivityTypeDef) {
		def.SetNotifySubscribers(true)
		require.NoError(t, def.SetName("newIssue"))
	})
	srv, _ := newTestServer(t, db)

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		ev.SetType(0)
		return nil
	})

	// autoSubscribeToGrain/notifySubscribers is the only subscription state
	// release 1 has, and the owner is the one account it can name.
	require.Len(t, activityRows(t, db, "id_alice"), 1)
}

func TestActivityTitleFromTypeDef(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	setEventTypes(t, db, func(def activity.ActivityTypeDef) {
		require.NoError(t, def.SetName("comment"))
		// notifySubscribers is what puts the owner in the recipient set; the
		// test is about the title, not about subscription.
		def.SetNotifySubscribers(true)
		verb, err := def.NewVerbPhrase()
		require.NoError(t, err)
		require.NoError(t, verb.SetDefaultText("created new comment"))
	})
	srv, _ := newTestServer(t, db)

	postActivity(t, srv, "grain123", "id_alice", func(ev activity.ActivityEvent) error {
		ev.SetType(0)
		return nil
	})

	rows := activityRows(t, db, "id_alice")
	require.Len(t, rows, 1)
	assert.Equal(t, "created new comment", rows[0].Title)
}

func TestBackgroundActivityNotifiesOwner(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	srv, _ := newTestServer(t, db)
	bob := identityForTest(t, srv, "id_bob")
	defer bob.Release()

	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{
		db:      db,
		grainID: "grain123",
		log:     srv.log,
	})
	defer api.Release()
	fut, rel := api.BackgroundActivity(t.Context(), func(p grain.SandstormApi_backgroundActivity_Params) error {
		ev, err := p.NewEvent()
		if err != nil {
			return err
		}
		// Even an explicitly mentioned user is ignored for a background
		// event: there is no acting user, so the only recipient is the owner.
		mentionUser(t, ev, bob, true, false)
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	require.Len(t, activityRows(t, db, "id_alice"), 1)
	assert.Empty(t, activityRows(t, db, "id_bob"))
}

// insertActivityRow inserts one feed row directly, for tests that need a known
// recipient/timestamp without going through an app session.
func insertActivityRow(t *testing.T, db database.DB, acct types.AccountID, createdAt time.Time) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.InsertActivity(database.NewActivity{
		GrainID:   "grain123",
		AccountID: acct,
		TypeID:    0,
		Title:     "event",
		CreatedAt: createdAt,
	}))
	require.NoError(t, tx.Commit())
}

func TestUnreadCount(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	insertActivityRow(t, db, "id_bob", time.Now())
	insertActivityRow(t, db, "id_bob", time.Now())
	insertActivityRow(t, db, "id_alice", time.Now())

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	n, err := tx.UnreadActivityCount("id_bob")
	require.NoError(t, err)
	assert.Equal(t, 2, n)
}

func TestMarkRead(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	insertActivityRow(t, db, "id_bob", time.Now())
	insertActivityRow(t, db, "id_bob", time.Now())
	rows := activityRows(t, db, "id_bob")
	require.Len(t, rows, 2)

	cred := types.Credential{Type: types.EmailCredential, ScopedID: "bob@example.com"}
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  "id_bob",
		Login:      true,
		Credential: cred,
	}))
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	user := external.UserSession_ServerToClient(userSessionImpl{
		visitor: visitorSessionImpl{externalApiImpl: externalApiImpl{
			server:      srv,
			userSession: session.UserSession{Credential: cred},
		}},
	})
	defer user.Release()

	// Only the first id; the second stays unread.
	fut, rel := user.MarkActivityRead(t.Context(), func(p external.UserSession_markActivityRead_Params) error {
		ids, err := p.NewIds(1)
		if err != nil {
			return err
		}
		ids.Set(0, uint64(rows[0].ID))
		return nil
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	assert.Equal(t, uint32(1), res.Unread())

	// The unread count reports the same number, without relying on the
	// markActivityRead reply.
	countFut, countRel := user.UnreadCount(t.Context(), nil)
	defer countRel()
	countRes, err := countFut.Struct()
	require.NoError(t, err)
	assert.Equal(t, uint32(1), countRes.Count())
}

func TestActivityRetention(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true})
	now := time.Now()
	insertActivityRow(t, db, "id_bob", now.Add(-91*24*time.Hour))
	insertActivityRow(t, db, "id_bob", now.Add(-89*24*time.Hour))

	srv, _ := newTestServer(t, db)
	srv.purgeActivityBefore(now.Add(-activityRetention))

	rows := activityRows(t, db, "id_bob")
	require.Len(t, rows, 1)
	assert.WithinDuration(t, now.Add(-89*24*time.Hour), rows[0].CreatedAt, time.Second)
}

func TestFeedFiltersLostAccess(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grain123",
		GranteeID:   "id_bob",
		GrantorID:   "id_alice",
		Permissions: []bool{true},
		CreatedAt:   time.Now(),
	}))
	require.NoError(t, tx.Commit())

	insertActivityRow(t, db, "id_bob", time.Now())
	require.Len(t, activityRows(t, db, "id_bob"), 1)

	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.RemoveGrant("grain123", "id_bob", "id_alice"))
	// The row is still in the table; only access changed.
	n, err := tx.UnreadActivityCount("id_bob")
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	require.NoError(t, tx.Commit())

	assert.Empty(t, activityRows(t, db, "id_bob"),
		"a recipient who lost access must not see the grain's title or path")
}

// TestActivityContextWithoutServer makes the nil-server guard explicit: a bare
// context (unit tests of other methods) cannot record activity.
func TestActivityContextWithoutServer(t *testing.T) {
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{})
	defer client.Release()
	fut, rel := client.Activity(context.Background(), func(p grain.SessionContext_activity_Params) error {
		_, err := p.NewEvent()
		return err
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
}
