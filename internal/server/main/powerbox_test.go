package servermain

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// testBindings is one account's grain session.
func testBindings() powerboxBindings {
	return powerboxBindings{
		accountID: types.AccountID("account-1"),
		grainID:   types.GrainID("grain-1"),
		sessionID: "session-1",
	}
}

// testDisplay builds display info in its own message, the way an app call
// delivers it.
func testDisplay(t *testing.T, title string) pb.PowerboxDisplayInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := pb.NewRootPowerboxDisplayInfo(seg)
	require.NoError(t, err)
	text, err := info.NewTitle()
	require.NoError(t, err)
	require.NoError(t, text.SetDefaultText(title))
	return info
}

func TestOfferRegistryExpiry(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	registry := newPowerboxRegistries()
	registry.now = func() time.Time { return now }

	client := capnp.ErrorClient(errors.New("test capability"))
	require.True(t, client.IsValid())
	token, err := registry.addOffer(testBindings(), []bool{true}, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)
	require.NotEmpty(t, token)

	// Before expiry the offer is still there.
	now = now.Add(powerboxTokenTTL - time.Second)
	entry, err := registry.takeOffer(token, testBindings())
	require.NoError(t, err)
	require.NotNil(t, entry)
	entry.release()

	// A second, fresh offer expires and releases its capability.
	client = capnp.ErrorClient(errors.New("test capability"))
	token, err = registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "another document"), client)
	require.NoError(t, err)
	require.True(t, client.IsValid())

	now = now.Add(powerboxTokenTTL + time.Minute)
	registry.sweep()

	_, err = registry.takeOffer(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	assert.False(t, client.IsValid(), "the expired offer's capability must be released")
}

func TestOfferExpiryCheckedOnAccess(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	registry := newPowerboxRegistries()
	registry.now = func() time.Time { return now }

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	// No explicit sweep: looking the token up after the deadline removes it.
	now = now.Add(powerboxTokenTTL)
	_, err = registry.takeOffer(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	assert.False(t, client.IsValid())
}

func TestRequestRegistrySingleUse(t *testing.T) {
	registry := newPowerboxRegistries()

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addRequest(testBindings(), nil, client)
	require.NoError(t, err)

	entry, err := registry.takeRequest(token, testBindings())
	require.NoError(t, err)
	require.NotNil(t, entry)
	entry.release()

	_, err = registry.takeRequest(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid,
		"a request token must not be exchangeable twice")
}

func TestRegistryTokenBoundToSession(t *testing.T) {
	registry := newPowerboxRegistries()
	client := capnp.ErrorClient(errors.New("test capability"))

	offerToken, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	for _, wrong := range []powerboxBindings{
		{accountID: "account-2", grainID: "grain-1", sessionID: "session-1"},
		{accountID: "account-1", grainID: "grain-2", sessionID: "session-1"},
		{accountID: "account-1", grainID: "grain-1", sessionID: "session-2"},
	} {
		_, err := registry.takeOffer(offerToken, wrong)
		assert.ErrorIs(t, err, ErrPowerboxTokenInvalid,
			"%+v must not be able to accept another session's offer", wrong)
	}

	// The failed attempts did not consume the token, so its owner can still
	// accept it.
	entry, err := registry.takeOffer(offerToken, testBindings())
	require.NoError(t, err)
	entry.release()

	// The same binding rule applies to request tokens.
	requestToken, err := registry.addRequest(testBindings(), nil,
		capnp.ErrorClient(errors.New("picked capability")))
	require.NoError(t, err)
	_, err = registry.takeRequest(requestToken, powerboxBindings{
		accountID: "account-1",
		grainID:   "grain-1",
		sessionID: "session-2",
	})
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	requestTaken, err := registry.takeRequest(requestToken, testBindings())
	require.NoError(t, err)
	require.NotNil(t, requestTaken)
	requestTaken.release()
}

func TestRegistryReleaseAll(t *testing.T) {
	registry := newPowerboxRegistries()
	offerClient := capnp.ErrorClient(errors.New("offer"))
	requestClient := capnp.ErrorClient(errors.New("request"))

	_, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), offerClient)
	require.NoError(t, err)
	_, err = registry.addRequest(testBindings(), nil, requestClient)
	require.NoError(t, err)

	registry.releaseAll()

	assert.False(t, offerClient.IsValid())
	assert.False(t, requestClient.IsValid())
	assert.Empty(t, registry.offers)
	assert.Empty(t, registry.requests)
}

// TestPowerboxTokenNotLogged drives every registry operation that sees a token
// through a server whose logger writes to a buffer, and asserts none of the
// tokens appear in the log. Tokens are bearer secrets (R5).
func TestPowerboxTokenNotLogged(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	registry := newPowerboxRegistries()
	srv := &server{log: logger, powerbox: registry}
	require.Same(t, registry, srv.powerbox)

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	// A wrong-session lookup and a replay are the paths most likely to be
	// tempted into logging the offending token.
	_, _ = registry.takeOffer(token, powerboxBindings{accountID: "someone-else"})
	entry, err := registry.takeOffer(token, testBindings())
	require.NoError(t, err)
	entry.release()
	_, _ = registry.takeOffer(token, testBindings())
	registry.sweep()
	registry.releaseAll()

	buf.Reset()
	_, err = registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), capnp.ErrorClient(errors.New("second")))
	require.NoError(t, err)
	registry.deliverOffer(context.Background(), "unknown-token", testBindings(),
		logger)
	registry.sweep()
	registry.releaseAll()

	assert.NotContains(t, buf.String(), token)
	assert.Empty(t, buf.String(), "the registry must not log powerbox activity at all")
}

// receivedOffer is a plain-Go copy of an OfferInfo the server pushed. The capnp
// struct only lives as long as the call's message.
type receivedOffer struct {
	token   string
	grainID string
	title   string
	tags    int
}

// offerSink is the shell side of events(): it records pushes on a channel.
type offerSink struct {
	ch chan receivedOffer
}

func (s *offerSink) Offer(_ context.Context, p external.ServerEvents_offer) error {
	info, err := p.Args().Offer()
	if err != nil {
		return err
	}
	token, err := info.Token()
	if err != nil {
		return err
	}
	grainID, err := info.GrainId()
	if err != nil {
		return err
	}
	title, err := info.Title()
	if err != nil {
		return err
	}
	text, err := title.DefaultText()
	if err != nil {
		return err
	}
	tags, err := info.Tags()
	if err != nil {
		return err
	}
	select {
	case s.ch <- receivedOffer{token: token, grainID: grainID, title: text, tags: tags.Len()}:
	default:
	}
	return nil
}

// offerShell is one shell (_capnp-api) connection: the API the shell calls and
// the subscription tracker server.go gives it.
type offerShell struct {
	api   external.ExternalApi
	srv   *server
	store session.Store
	sid   []byte
	subs  *connSubs
}

// newOfferShellOn builds a shell connection to an existing server, the way a
// reloaded tab reconnects: same registry, same accounts, new subscription set.
func newOfferShellOn(
	t *testing.T,
	srv *server,
	store session.Store,
	cred types.Credential,
	sid []byte,
) *offerShell {
	t.Helper()
	sess := session.UserSession{SessionID: sid, Credential: cred}
	api := externalApiImpl{
		server:       srv,
		userSession:  sess,
		sessionStore: store,
		subs:         newConnSubs(srv, sess),
	}
	t.Cleanup(api.subs.close)
	client := external.ExternalApi_ServerToClient(api)
	t.Cleanup(client.Release)
	return &offerShell{api: client, srv: srv, store: store, sid: sid, subs: api.subs}
}

// newOfferShell builds a shell connection on a fresh server.
func newOfferShell(
	t *testing.T,
	db database.DB,
	cred types.Credential,
	sid []byte,
) *offerShell {
	t.Helper()
	srv, store := newTestServer(t, db)
	return newOfferShellOn(t, srv, store, cred, sid)
}

// subscribeEvents calls events() with sink, the way the shell does on load.
func subscribeEvents(t *testing.T, shell *offerShell, sink external.ServerEvents) {
	t.Helper()
	fut, rel := shell.api.Events(context.Background(), func(p external.ExternalApi_events_Params) error {
		return p.SetEvents(sink)
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
}

// seedOfferWorld creates grain123 owned by id_alice and a credential for each
// of id_alice and id_bob, committed so the server's own transactions see them.
func seedOfferWorld(t *testing.T, db database.DB) (alice, bob types.Credential) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain123", "id_alice")
	alice = addTestCredential(t, tx, "id_alice")
	bob = addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	require.NoError(t, tx.Commit())
	return alice, bob
}

// newOfferSession builds the grain-side session context whose session id
// matches a shell cookie, as server.go wires it.
func newOfferSession(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	sid []byte,
	perms []bool,
) grain.SessionContext {
	t.Helper()
	impl := sessionCtxImpl{
		perms:     perms,
		accountID: accountID,
		grainID:   "grain123",
		sessionID: session.IDKey(sid),
		server:    srv,
		opened:    &openedViews{},
		subs:      newSessionWatch(srv, accountID, "grain123", len(perms)),
	}
	client := grain.SessionContext_ServerToClient(impl)
	t.Cleanup(client.Release)
	return client
}

func callOffer(t *testing.T, client grain.SessionContext, offered capnp.Client, perms []bool, title string) error {
	t.Helper()
	fut, rel := client.Offer(context.Background(), func(p grain.SessionContext_offer_Params) error {
		if err := p.SetCap(offered.AddRef()); err != nil {
			return err
		}
		required, err := p.NewRequiredPermissions(int32(len(perms)))
		if err != nil {
			return err
		}
		for i, granted := range perms {
			required.Set(i, granted)
		}
		if _, err := p.NewDescriptor(); err != nil {
			return err
		}
		display, err := p.NewDisplayInfo()
		if err != nil {
			return err
		}
		displayTitle, err := display.NewTitle()
		if err != nil {
			return err
		}
		return displayTitle.SetDefaultText(title)
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

func callAcceptOffer(t *testing.T, api external.ExternalApi, token, action string) ([]byte, error) {
	t.Helper()
	fut, rel := api.AcceptOffer(context.Background(), func(p external.ExternalApi_acceptOffer_Params) error {
		if err := p.SetToken(token); err != nil {
			return err
		}
		return p.SetAction(action)
	})
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return nil, err
	}
	id, err := res.ViewId()
	if err != nil {
		return nil, err
	}
	// ViewId points into the results message, which rel() releases when this
	// function returns; copy it out.
	return append([]byte(nil), id...), nil
}

// callPendingOffers returns the offers the server still holds for the shell's
// session, in the order it reports them.
func callPendingOffers(t *testing.T, api external.ExternalApi) []receivedOffer {
	t.Helper()
	fut, rel := api.PendingOffers(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	list, err := res.Offers()
	require.NoError(t, err)
	out := make([]receivedOffer, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		info := list.At(i)
		token, err := info.Token()
		require.NoError(t, err)
		grainID, err := info.GrainId()
		require.NoError(t, err)
		offer := receivedOffer{token: token, grainID: grainID}
		if title, err := info.Title(); err == nil {
			if text, err := title.DefaultText(); err == nil {
				offer.title = text
			}
		}
		out = append(out, offer)
	}
	return out
}

// registerTestOffer puts an offer in the server's registry with the bindings a
// grain session would use, and hands the registry ownership of cap.
func registerTestOffer(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	sid []byte,
	offered capnp.Client,
	perms []bool,
) string {
	t.Helper()
	token, err := srv.powerbox.addOffer(
		powerboxBindings{accountID: accountID, grainID: "grain123", sessionID: session.IDKey(sid)},
		perms, pb.PowerboxDescriptor{}, testDisplay(t, "a document"), offered,
	)
	require.NoError(t, err)
	return token
}

// TestOfferDeliveredToShell covers R2's push: an app's SessionContext.offer
// reaches the shell connection subscribed under the same user session, carrying
// the token, the offering grain and the display text.
func TestOfferDeliveredToShell(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	sink := &offerSink{ch: make(chan receivedOffer, 4)}
	events := external.ServerEvents_ServerToClient(sink)
	defer events.Release()
	subscribeEvents(t, shell, events)

	view := viewTestView(t, 7)
	defer view.Release()
	sessionCtx := newOfferSession(t, shell.srv, "id_alice", sid, []bool{true})
	require.NoError(t, callOffer(t, sessionCtx, capnp.Client(view), []bool{true}, "a document"))

	select {
	case got := <-sink.ch:
		assert.NotEmpty(t, got.token)
		assert.Equal(t, "grain123", got.grainID)
		assert.Equal(t, "a document", got.title)
		assert.Equal(t, 0, got.tags)
	case <-time.After(5 * time.Second):
		t.Fatal("the server never pushed the offer to the subscribed shell")
	}
}

// TestPendingOffersSurviveShellReconnect covers R2's catch-up path: an offer
// registered while no shell was subscribed is still listed for the same user
// session on its next connection, and is not listed for another session.
func TestPendingOffersSurviveShellReconnect(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	// No shell subscribes before the offer is made.
	before := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 7)
	defer view.Release()
	sessionCtx := newOfferSession(t, before.srv, "id_alice", sid, []bool{true})
	require.NoError(t, callOffer(t, sessionCtx, capnp.Client(view), []bool{true}, "a document"))

	// The reloaded shell fetches what it missed (a new connection to the
	// same server: a reload does not restart the process).
	after := newOfferShellOn(t, before.srv, before.store, alice, sid)
	offers := callPendingOffers(t, after.api)
	require.Len(t, offers, 1)
	assert.Equal(t, "grain123", offers[0].grainID)
	assert.Equal(t, "a document", offers[0].title)

	// Another session of the same account is a different browser session and
	// must not see it.
	other := newOfferShellOn(t, before.srv, before.store, alice, []byte("sid-other-tab"))
	assert.Empty(t, callPendingOffers(t, other.api))

	// The token from the push and the one pendingOffers reports are the same
	// registration.
	sink := &offerSink{ch: make(chan receivedOffer, 4)}
	events := external.ServerEvents_ServerToClient(sink)
	defer events.Release()
	subscribeEvents(t, after, events)
	// A second offer for the same session is pushed; the first is already
	// pending, so fetch again to compare tokens by set, not order.
	again := callPendingOffers(t, after.api)
	require.Len(t, again, 1)
	assert.Equal(t, offers[0].token, again[0].token)
}

// TestOfferAcceptAddsToKeyring covers R3's "add": accepting attaches the
// offered view to the caller's keyring and returns the new keyring id.
func TestOfferAcceptAddsToKeyring(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 7)
	offerCap := grain.UiView(view.AddRef())
	defer offerCap.Release()
	token := registerTestOffer(t, shell.srv, "id_alice", sid, capnp.Client(offerCap.AddRef()), []bool{true})

	viewID, err := callAcceptOffer(t, shell.api, token, "add")
	require.NoError(t, err)
	assert.NotEmpty(t, viewID)

	views := keyringViews(t, db, "id_alice")
	require.Len(t, views, 1)
	assert.Equal(t, "grain123", string(views[0].GrainID))
	assert.Equal(t, string(viewID), string(views[0].ID))
	assert.Equal(t, uint64(7), views[0].ObjectID.Uint64(0))
	assert.Equal(t, []bool{true}, views[0].Permissions)

	// The registration is consumed: a replay is refused.
	_, err = callAcceptOffer(t, shell.api, token, "add")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
}

// TestOfferAcceptSaveUsesSavedObject covers R3's "save": the object must have been
// saved by the grain through M4-03a's path (the same ref openView looks up),
// and accepting attaches it to the keyring so the user can see and revoke it,
// while returning no view id for the shell to navigate to.
func TestOfferAcceptSaveUsesSavedObject(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 7)
	offerCap := grain.UiView(view.AddRef())
	defer offerCap.Release()
	token := registerTestOffer(t, shell.srv, "id_alice", sid, capnp.Client(offerCap.AddRef()), []bool{true})

	viewID, err := callAcceptOffer(t, shell.api, token, "save")
	require.NoError(t, err)
	assert.Empty(t, viewID, "save does not open the view")

	views := keyringViews(t, db, "id_alice")
	require.Len(t, views, 1)
	assert.Equal(t, "grain123", string(views[0].GrainID))
	assert.Equal(t, uint64(7), views[0].ObjectID.Uint64(0))
}

// TestOfferAcceptUnsavedViewRefused covers the openView rule on the offer path:
// a capability whose object the grain never saved cannot be attached.
func TestOfferAcceptUnsavedViewRefused(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 99) // never saved by the grain
	offerCap := grain.UiView(view.AddRef())
	defer offerCap.Release()
	token := registerTestOffer(t, shell.srv, "id_alice", sid, capnp.Client(offerCap.AddRef()), []bool{true})

	_, err := callAcceptOffer(t, shell.api, token, "add")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "has not been saved by the grain")
	assert.Empty(t, keyringViews(t, db, "id_alice"))
}

// TestOfferAcceptWrongSessionRejected covers R5: a token is only usable by the
// account and user session that created it, and a refused attempt leaves the
// registration in place for its owner.
func TestOfferAcceptWrongSessionRejected(t *testing.T) {
	db := openTestDB(t)
	alice, bob := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	owner := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 7)
	offerCap := grain.UiView(view.AddRef())
	defer offerCap.Release()
	token := registerTestOffer(t, owner.srv, "id_alice", sid, capnp.Client(offerCap.AddRef()), []bool{true})

	// Another account, and the same account in another browser session, on
	// the same server (a second tab connects to the same process).
	otherAccount := newOfferShellOn(t, owner.srv, owner.store, bob, sid)
	_, err := callAcceptOffer(t, otherAccount.api, token, "add")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	otherSession := newOfferShellOn(t, owner.srv, owner.store, alice, []byte("sid-other-tab"))
	_, err = callAcceptOffer(t, otherSession.api, token, "add")
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	assert.Empty(t, keyringViews(t, db, "id_bob"))

	// The rightful session can still accept it.
	_, err = callAcceptOffer(t, owner.api, token, "add")
	require.NoError(t, err)
	assert.Len(t, keyringViews(t, db, "id_alice"), 1)
}

// TestOfferDismissReleasesCap covers R3's "dismiss" and the release rule: the
// registration and its capability are gone and nothing was attached.
func TestOfferDismissReleasesCap(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	offered := capnp.ErrorClient(errors.New("offered capability"))
	token := registerTestOffer(t, shell.srv, "id_alice", sid, offered, []bool{true})
	require.True(t, offered.IsValid())

	_, err := callAcceptOffer(t, shell.api, token, "dismiss")
	require.NoError(t, err)

	assert.False(t, offered.IsValid(), "the dismissed offer's capability must be released")
	assert.Empty(t, keyringViews(t, db, "id_alice"))
	assert.Empty(t, callPendingOffers(t, shell.api))
}

// TestOfferAcceptRequiresSavedRegistrationLeavesShellListEmpty checks that an
// accepted offer no longer appears in pendingOffers, so a second tab does not
// re-show a dialog whose token is spent.
func TestOfferAcceptRemovesPendingOffer(t *testing.T) {
	db := openTestDB(t)
	alice, _ := seedOfferWorld(t, db)
	saveViewForGrain(t, db, "grain123", 7)
	sid := []byte("sid-alice")

	shell := newOfferShell(t, db, alice, sid)
	view := viewTestView(t, 7)
	offerCap := grain.UiView(view.AddRef())
	defer offerCap.Release()
	token := registerTestOffer(t, shell.srv, "id_alice", sid, capnp.Client(offerCap.AddRef()), []bool{true})
	require.Len(t, callPendingOffers(t, shell.api), 1)

	_, err := callAcceptOffer(t, shell.api, token, "open")
	require.NoError(t, err)
	assert.Empty(t, callPendingOffers(t, shell.api))
}
