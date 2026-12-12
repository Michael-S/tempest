package servermain

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// fakeMainView is a grain.MainView that reports a fixed permission list and
// records the permissions it is asked to open sessions with.
type fakeMainView struct {
	permissionCount int
	gotPermissions  []bool
	// gotTabID is the tab id passed to the most recent newSession call.
	gotTabID string
	// gotContext is the SessionContext capability passed to the most recent
	// newSession call (held with an extra reference for the test to query).
	gotContext grain.SessionContext
}

func (v *fakeMainView) Restore(context.Context, grain.MainView_restore) error {
	return errors.New("unimplemented")
}

func (v *fakeMainView) Drop(context.Context, grain.MainView_drop) error {
	return errors.New("unimplemented")
}

func (v *fakeMainView) GetViewInfo(ctx context.Context, p grain.UiView_getViewInfo) error {
	viewInfo, err := p.AllocResults()
	if err != nil {
		return err
	}
	_, err = viewInfo.NewPermissions(int32(v.permissionCount))
	return err
}

func (v *fakeMainView) NewSession(ctx context.Context, p grain.UiView_newSession) error {
	userInfo, err := p.Args().UserInfo()
	if err != nil {
		return err
	}
	perms, err := userInfo.Permissions()
	if err != nil {
		return err
	}
	v.gotPermissions = make([]bool, perms.Len())
	for i := 0; i < perms.Len(); i++ {
		v.gotPermissions[i] = perms.At(i)
	}
	tabID, err := p.Args().TabId()
	if err != nil {
		return err
	}
	v.gotTabID = string(tabID)
	if v.gotContext.IsValid() {
		v.gotContext.Release()
	}
	sessCtx := p.Args().Context()
	v.gotContext = sessCtx.AddRef()
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetSession(grain.UiSession(
		websession.WebSession_ServerToClient(unimplementedWebSession{}),
	))
}

func (v *fakeMainView) NewRequestSession(context.Context, grain.UiView_newRequestSession) error {
	return errors.New("unimplemented")
}

func (v *fakeMainView) NewOfferSession(context.Context, grain.UiView_newOfferSession) error {
	return errors.New("unimplemented")
}

// unimplementedWebSession is a WebSession that is only ever constructed,
// never called; the tests assert on the parameters newSession received.
type unimplementedWebSession struct{}

var errUnimplementedWebSession = errors.New("unimplemented")

func (unimplementedWebSession) Get(context.Context, websession.WebSession_get) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Post(context.Context, websession.WebSession_post) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) OpenWebSocket(context.Context, websession.WebSession_openWebSocket) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Put(context.Context, websession.WebSession_put) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Delete(context.Context, websession.WebSession_delete) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) PostStreaming(context.Context, websession.WebSession_postStreaming) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) PutStreaming(context.Context, websession.WebSession_putStreaming) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Propfind(context.Context, websession.WebSession_propfind) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Proppatch(context.Context, websession.WebSession_proppatch) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Mkcol(context.Context, websession.WebSession_mkcol) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Copy(context.Context, websession.WebSession_copy) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Move(context.Context, websession.WebSession_move) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Lock(context.Context, websession.WebSession_lock) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Unlock(context.Context, websession.WebSession_unlock) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Acl(context.Context, websession.WebSession_acl) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Report(context.Context, websession.WebSession_report) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Options(context.Context, websession.WebSession_options) error {
	return errUnimplementedWebSession
}
func (unimplementedWebSession) Patch(context.Context, websession.WebSession_patch) error {
	return errUnimplementedWebSession
}

// seedGrain creates the accounts and grain used by the server tests, committing
// so getWebSession's own transactions can see them.
func seedGrain(t *testing.T, db database.DB, accounts ...types.AccountID) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	for _, a := range accounts {
		addTestAccount(t, tx, a)
	}
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())
}

func grantGrain(t *testing.T, db database.DB, account types.AccountID, permissions []bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AccountKeyring(account).AttachGrain("grain123", permissions))
	require.NoError(t, tx.Commit())
}

func newTestServer(t *testing.T, db database.DB) (*server, session.Store) {
	t.Helper()
	store := session.NewStore([][32]byte{{}})
	srv := newServer(
		Config{HTTP: HTTPConfig{RootDomain: "example.com"}},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		db,
		store,
	)
	return srv, store
}

// installFakeContainer makes the server treat view as the grain's running
// container, so getWebSession does not try to spawn a sandbox.
func installFakeContainer(srv *server, view *fakeMainView) {
	srv.state.With(func(state *serverState) {
		state.containers.containersByGrainID["grain123"] = container.Container{
			Bootstrap: capnp.Client(grain.MainView_ServerToClient(view)),
		}
	})
}

func TestGetWebSessionSendsRealPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_bob",
		},
	)
	require.NoError(t, err)
	ws.Release()

	// A viewer must not receive the all-true set the pre-M0-02 code sent.
	assert.Equal(t, []bool{true, false}, view.gotPermissions)
}

func TestGetWebSessionOwnerGetsAllPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 3}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_alice",
		},
	)
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, []bool{true, true, true}, view.gotPermissions)
}

func serveGrainRequest(t *testing.T, srv *server, store session.Store, sess session.GrainSession) *httptest.ResponseRecorder {
	t.Helper()
	token, err := sess.Seal(store)
	require.NoError(t, err)
	req := httptest.NewRequest("GET", "http://ui-abc.example.com/", nil)
	req.Host = "ui-abc.example.com"
	req.AddCookie(&http.Cookie{Name: sess.CookieName(), Value: token})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestGetWebSessionRejectsNonGrantee(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")

	srv, store := newTestServer(t, db)
	rec := serveGrainRequest(t, srv, store, session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_bob",
	})
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestGetWebSessionContextMatchesPermissions is the automated form of the
// manual check in M0-03's Definition of done: the permissions an app sees via
// SessionContext.getSharedPermissions equal the permissions it was given in
// UserInfo.permissions for a shared (non-owner) grain.
func TestGetWebSessionContextMatchesPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})

	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 2}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-abc.example.com"},
		session.GrainSession{
			GrainID:   "grain123",
			SessionID: []byte("sid"),
			AccountID: "id_bob",
		},
	)
	require.NoError(t, err)
	ws.Release()

	require.True(t, view.gotContext.IsValid(), "newSession did not receive a SessionContext")
	defer view.gotContext.Release()

	assert.Equal(t, view.gotPermissions, readSharedPermissions(t, context.Background(), view.gotContext))
	assert.Equal(t, []bool{true, false}, view.gotPermissions)
}

func TestGetWebSessionRejectsCookieWithoutAccount(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")

	srv, store := newTestServer(t, db)
	rec := serveGrainRequest(t, srv, store, session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
	})
	assert.Equal(t, http.StatusForbidden, rec.Code)
}
