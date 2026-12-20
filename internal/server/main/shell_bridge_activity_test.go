package servermain

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/activity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// shellActivityFixture is an on-disk test server with two user-role accounts
// (alice owns grain123, bob owns grain456) and a visitor. Alice has three feed
// events (one already read, two unread, distinct fields/timestamps); bob has
// one event of his own. Every account has a live session cookie and CSRF
// token.
type shellActivityFixture struct {
	db            database.DB
	srv           *server
	store         session.Store
	aliceCookie   *http.Cookie
	bobCookie     *http.Cookie
	visitorCookie *http.Cookie
	aliceCSRF     string
	bobCSRF       string
	visitorCSRF   string
	aliceEventIDs map[string]int64
	bobEventID    int64
}

func newShellActivityFixture(t *testing.T) *shellActivityFixture {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })

	tx := beginTestTx(t, db)
	aliceCred := addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	bobCred := addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	visitorCred := addTestAccountWithCredential(t, tx, "id_visitor", types.RoleVisitor)
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain456", PkgID: "pkg123", OwnerID: "id_bob", Title: "Bob project",
	}))

	for _, a := range []database.NewActivity{
		{
			GrainID: "grain123", AccountID: "id_alice", Path: "issues/1",
			ThreadPath: "issues/1/thread", TypeID: 7, Title: "Mentioned",
			Body: "hello", CreatedAt: time.Unix(1700000000, 0),
		},
		{
			GrainID: "grain123", AccountID: "id_alice", Path: "issues/2",
			TypeID: 3, Title: "Second", Body: "world",
			CreatedAt: time.Unix(1700000002, 0),
		},
		{
			GrainID: "grain123", AccountID: "id_alice", Path: "issues/3",
			TypeID: 1, Title: "Read event", Body: "old",
			CreatedAt: time.Unix(1700000001, 0),
		},
	} {
		require.NoError(t, tx.InsertActivity(a))
	}
	require.NoError(t, tx.InsertActivity(database.NewActivity{
		GrainID: "grain456", AccountID: "id_bob", Path: "docs/1",
		TypeID: 2, Title: "Bob event", Body: "bobbody",
		CreatedAt: time.Unix(1700000010, 0),
	}))

	aliceRows, err := tx.ActivityForAccount("id_alice", 0, 100)
	require.NoError(t, err)
	aliceIDs := make(map[string]int64, len(aliceRows))
	for _, row := range aliceRows {
		aliceIDs[row.Title] = row.ID
	}
	require.Len(t, aliceIDs, 3)
	_, err = tx.MarkActivityRead("id_alice", []int64{aliceIDs["Read event"]}, time.Now())
	require.NoError(t, err)

	bobRows, err := tx.ActivityForAccount("id_bob", 0, 100)
	require.NoError(t, err)
	require.Len(t, bobRows, 1)
	bobEventID := bobRows[0].ID
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	aliceCookie := addLiveSession(t, srv, store, aliceCred)
	bobCookie := addLiveSession(t, srv, store, bobCred)
	visitorCookie := addLiveSession(t, srv, store, visitorCred)
	return &shellActivityFixture{
		db:            db,
		srv:           srv,
		store:         store,
		aliceCookie:   aliceCookie,
		bobCookie:     bobCookie,
		visitorCookie: visitorCookie,
		aliceCSRF:     csrfFor(t, srv, aliceCookie),
		bobCSRF:       csrfFor(t, srv, bobCookie),
		visitorCSRF:   csrfFor(t, srv, visitorCookie),
		aliceEventIDs: aliceIDs,
		bobEventID:    bobEventID,
	}
}

func insertShellNotification(t *testing.T, db database.DB, n database.OngoingNotification) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.InsertOngoingNotification(n))
	require.NoError(t, tx.Commit())
}

// TestShellActivity covers M12-14 R1/R3: ordering, every DTO field, the next
// cursor and unread count, since filtering, account scoping, validation and
// the user-role gate.
func TestShellActivity(t *testing.T) {
	f := newShellActivityFixture(t)

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	var body shellActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	require.Len(t, body.Events, 3)
	assert.Equal(t, []string{"Read event", "Second", "Mentioned"},
		[]string{body.Events[0].Title, body.Events[1].Title, body.Events[2].Title},
		"events are newest first")
	assert.Equal(t, uint64(f.aliceEventIDs["Read event"]), body.Next,
		"next is the highest id returned")
	assert.Equal(t, 2, body.Unread)

	readEvent := body.Events[0]
	assert.Equal(t, uint64(f.aliceEventIDs["Read event"]), readEvent.ID)
	assert.Equal(t, "grain123", readEvent.GrainID)
	assert.Equal(t, "Test grain", readEvent.GrainTitle)
	assert.Equal(t, "issues/3", readEvent.Path)
	assert.Equal(t, "", readEvent.ThreadPath)
	assert.Equal(t, uint16(1), readEvent.TypeID)
	assert.Equal(t, "old", readEvent.Body)
	assert.Equal(t, uint64(1700000001), readEvent.Created)
	assert.True(t, readEvent.Read)

	mentioned := body.Events[2]
	assert.Equal(t, uint64(f.aliceEventIDs["Mentioned"]), mentioned.ID)
	assert.Equal(t, "grain123", mentioned.GrainID)
	assert.Equal(t, "Test grain", mentioned.GrainTitle)
	assert.Equal(t, "issues/1", mentioned.Path)
	assert.Equal(t, "issues/1/thread", mentioned.ThreadPath)
	assert.Equal(t, uint16(7), mentioned.TypeID)
	assert.Equal(t, "hello", mentioned.Body)
	assert.Equal(t, uint64(1700000000), mentioned.Created)
	assert.False(t, mentioned.Read)

	// The cursor from the first page returns nothing newer and stays put.
	rec = serveHTTP(t, f.srv, shellPanelGet(
		fmt.Sprintf("/shell/api/activity?since=%d", body.Next), f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var empty shellActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &empty), "body: %s", rec.Body.String())
	assert.NotNil(t, empty.Events, "an empty page is [], never null")
	assert.Empty(t, empty.Events)
	assert.Equal(t, body.Next, empty.Next)
	assert.Equal(t, 2, empty.Unread)

	// A cursor in the middle returns only newer events and the highest of
	// those as the new next.
	rec = serveHTTP(t, f.srv, shellPanelGet(
		fmt.Sprintf("/shell/api/activity?since=%d", f.aliceEventIDs["Mentioned"]), f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var newer shellActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &newer))
	require.Len(t, newer.Events, 2)
	assert.Equal(t, []string{"Read event", "Second"},
		[]string{newer.Events[0].Title, newer.Events[1].Title})
	assert.Equal(t, uint64(f.aliceEventIDs["Read event"]), newer.Next)

	// Bob sees only his own event, with his grain title.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity", f.bobCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var bobBody shellActivityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bobBody))
	require.Len(t, bobBody.Events, 1)
	assert.Equal(t, uint64(f.bobEventID), bobBody.Events[0].ID)
	assert.Equal(t, "grain456", bobBody.Events[0].GrainID)
	assert.Equal(t, "Bob project", bobBody.Events[0].GrainTitle)
	assert.Equal(t, "Bob event", bobBody.Events[0].Title)
	assert.Equal(t, uint64(1700000010), bobBody.Events[0].Created)
	assert.False(t, bobBody.Events[0].Read)
	assert.Equal(t, uint64(f.bobEventID), bobBody.Next)
	assert.Equal(t, 1, bobBody.Unread)

	// Malformed, negative and out-of-range cursors are 400.
	for _, bad := range []string{"abc", "-1", "18446744073709551615", "1.5"} {
		rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity?since="+bad, f.aliceCookie))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "since=%s body: %s", bad, rec.Body.String())
	}

	// A visitor or guest is forbidden, not an empty 200.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity", f.visitorCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "body: %s", rec.Body.String())
}

// TestShellMarkActivityRead covers M12-14 R1/R3: marking only the caller's
// ids, returning the recomputed unread count, idempotence, an empty list as a
// no-op, another account's id staying unread, CSRF and the user-role gate.
func TestShellMarkActivityRead(t *testing.T) {
	f := newShellActivityFixture(t)
	mentionedID := f.aliceEventIDs["Mentioned"]
	secondID := f.aliceEventIDs["Second"]

	post := func(cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
		return serveHTTP(t, f.srv, shellGrainsPost(
			"/shell/api/activity/read", body, cookie, csrf))
	}
	unreadFrom := func(rec *httptest.ResponseRecorder) int {
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var out shellMarkActivityReadResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body: %s", rec.Body.String())
		return out.Unread
	}
	activityFor := func(cookie *http.Cookie) shellActivityResponse {
		rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/activity", cookie))
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var out shellActivityResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body: %s", rec.Body.String())
		return out
	}
	eventByTitle := func(body shellActivityResponse, title string) shellActivityEventDTO {
		for _, ev := range body.Events {
			if ev.Title == title {
				return ev
			}
		}
		t.Fatalf("event %q not in feed", title)
		return shellActivityEventDTO{}
	}

	// Marking one unread event returns the recomputed count and flips it read.
	assert.Equal(t, 1, unreadFrom(post(
		f.aliceCookie, f.aliceCSRF, fmt.Sprintf(`{"ids":[%d]}`, mentionedID))))
	feed := activityFor(f.aliceCookie)
	assert.True(t, eventByTitle(feed, "Mentioned").Read)
	assert.False(t, eventByTitle(feed, "Second").Read)
	assert.Equal(t, 1, feed.Unread)

	// A repeat call and an empty id list are idempotent no-ops.
	assert.Equal(t, 1, unreadFrom(post(
		f.aliceCookie, f.aliceCSRF, fmt.Sprintf(`{"ids":[%d]}`, mentionedID))))
	assert.Equal(t, 1, unreadFrom(post(f.aliceCookie, f.aliceCSRF, `{"ids":[]}`)))
	assert.Equal(t, 1, unreadFrom(post(f.aliceCookie, f.aliceCSRF, `{}`)))

	// Bob's event id is not marked through alice's session, and bob's own feed
	// keeps it unread.
	assert.Equal(t, 1, unreadFrom(post(
		f.aliceCookie, f.aliceCSRF, fmt.Sprintf(`{"ids":[%d]}`, f.bobEventID))))
	bobFeed := activityFor(f.bobCookie)
	require.Len(t, bobFeed.Events, 1)
	assert.False(t, bobFeed.Events[0].Read, "another account's id must not be marked")
	assert.Equal(t, 1, bobFeed.Unread)

	// Marking the remaining unread event reaches zero.
	assert.Equal(t, 0, unreadFrom(post(
		f.aliceCookie, f.aliceCSRF, fmt.Sprintf(`{"ids":[%d]}`, secondID))))
	feed = activityFor(f.aliceCookie)
	assert.Equal(t, 0, feed.Unread)
	assert.True(t, eventByTitle(feed, "Second").Read)

	// A visitor is forbidden, CSRF is required, malformed body is 400.
	rec := post(f.visitorCookie, f.visitorCSRF, fmt.Sprintf(`{"ids":[%d]}`, secondID))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = post(f.aliceCookie, "", `{"ids":[]}`)
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = post(f.aliceCookie, f.aliceCSRF, `{bad`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	rec = post(f.aliceCookie, f.aliceCSRF, `{"ids":"nope"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// TestShellNotifications covers M12-14 R1/R3: listing fields/order, dismissal
// scoping, the stay-awake cancel seam and the user-role gate.
func TestShellNotifications(t *testing.T) {
	f := newShellActivityFixture(t)

	insertShellNotification(t, f.db, database.OngoingNotification{
		ID: "notif1", AccountID: "id_alice", GrainID: "grain123",
		Caption: "first", CreatedAt: time.Unix(1700000100, 0),
	})
	insertShellNotification(t, f.db, database.OngoingNotification{
		ID: "notif2", AccountID: "id_alice", GrainID: "grain123",
		Caption: "second", CreatedAt: time.Unix(1700000200, 0),
	})
	insertShellNotification(t, f.db, database.OngoingNotification{
		ID: "bobnotif", AccountID: "id_bob", GrainID: "grain456",
		Caption: "bob notif", CreatedAt: time.Unix(1700000150, 0),
	})

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/notifications", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellNotificationsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	require.Len(t, body.Notifications, 2)
	assert.Equal(t, shellNotificationDTO{
		ID: "notif1", GrainID: "grain123", GrainTitle: "Test grain",
		Caption: "first", Created: 1700000100,
	}, body.Notifications[0])
	assert.Equal(t, shellNotificationDTO{
		ID: "notif2", GrainID: "grain123", GrainTitle: "Test grain",
		Caption: "second", Created: 1700000200,
	}, body.Notifications[1])

	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/notifications", f.bobCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var bobBody shellNotificationsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &bobBody))
	require.Len(t, bobBody.Notifications, 1)
	assert.Equal(t, "bobnotif", bobBody.Notifications[0].ID)
	assert.Equal(t, "Bob project", bobBody.Notifications[0].GrainTitle)

	// A visitor is forbidden; no session is 401.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/notifications", f.visitorCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/notifications", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "body: %s", rec.Body.String())

	// Register a real stay-awake notification for alice's grain and one for
	// bob's, so dismissal can be observed through the cancel seam, not only by
	// the row disappearing.
	aliceAPI := newGrainAPI(f.srv, f.store, "grain123")
	defer aliceAPI.Release()
	aliceNotif := &fakeOngoingNotification{}
	aliceHandle := callStayAwake(t, aliceAPI,
		activity.OngoingNotification_ServerToClient(aliceNotif), "recording")
	defer aliceHandle.Release()
	require.Equal(t, 1, f.srv.stayAwakes.count("grain123"))

	bobAPI := newGrainAPI(f.srv, f.store, "grain456")
	defer bobAPI.Release()
	bobNotif := &fakeOngoingNotification{}
	bobHandle := callStayAwake(t, bobAPI,
		activity.OngoingNotification_ServerToClient(bobNotif), "bob keepalive")
	defer bobHandle.Release()
	require.Equal(t, 1, f.srv.stayAwakes.count("grain456"))

	var aliceRowID string
	for _, row := range registeredNotifications(t, f.db, "id_alice") {
		if row.Caption == "recording" {
			aliceRowID = row.ID
		}
	}
	require.NotEmpty(t, aliceRowID)
	var bobRowID string
	for _, row := range registeredNotifications(t, f.db, "id_bob") {
		if row.Caption == "bob keepalive" {
			bobRowID = row.ID
		}
	}
	require.NotEmpty(t, bobRowID)

	// Dismissing alice's own notification removes the row, tells the app and
	// releases the keepalive.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/"+aliceRowID+"/dismiss", `{}`, f.aliceCookie, f.aliceCSRF))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.JSONEq(t, `{}`, rec.Body.String())
	assert.Equal(t, 0, f.srv.stayAwakes.count("grain123"))
	assert.Equal(t, int32(1), atomic.LoadInt32(&aliceNotif.cancelled))
	for _, row := range registeredNotifications(t, f.db, "id_alice") {
		assert.NotEqual(t, aliceRowID, row.ID, "the dismissed row must be gone")
	}

	// A second dismiss and an unknown id are quiet 200 no-ops.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/"+aliceRowID+"/dismiss", `{}`, f.aliceCookie, f.aliceCSRF))
	assert.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/no-such-id/dismiss", `{}`, f.aliceCookie, f.aliceCSRF))
	assert.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	// Alice dismissing bob's notification is a silent no-op: the row stays and
	// bob's keepalive is not released.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/"+bobRowID+"/dismiss", `{}`, f.aliceCookie, f.aliceCSRF))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, 1, f.srv.stayAwakes.count("grain456"),
		"a foreign dismissal must not release another grain's keepalive")
	assert.Equal(t, int32(0), atomic.LoadInt32(&bobNotif.cancelled))
	foundBobRow := false
	for _, row := range registeredNotifications(t, f.db, "id_bob") {
		if row.ID == bobRowID {
			foundBobRow = true
		}
	}
	assert.True(t, foundBobRow, "a foreign dismissal must not delete the row")

	// Visitor is forbidden and CSRF is required for dismissal.
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/"+bobRowID+"/dismiss", `{}`, f.visitorCookie, f.visitorCSRF))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	rec = serveHTTP(t, f.srv, shellGrainsPost(
		"/shell/api/notifications/"+bobRowID+"/dismiss", `{}`, f.aliceCookie, ""))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
}
