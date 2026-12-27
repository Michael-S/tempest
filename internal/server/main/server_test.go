package servermain

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/email"
	"zenhack.net/go/tempest/capnp/grain"
	hacksession "zenhack.net/go/tempest/capnp/hack-session"
	"zenhack.net/go/tempest/capnp/identity"
	pb "zenhack.net/go/tempest/capnp/powerbox"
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
	// permissionNames, when set, names the first len(permissionNames)
	// permissions; the rest are unnamed. It is how a test gives the share
	// dialog something to render.
	permissionNames []string
	// matchRequests/matchOffers are tag ids of descriptor tags the ViewInfo
	// advertises (M17-12).
	matchRequests []uint64
	matchOffers   []uint64
	// denied, when set, is the view's deniedPermissions bit set (M4-05).
	denied []bool
	// appTitle, when set, is the view's ViewInfo.appTitle.
	appTitle       string
	gotPermissions []bool
	// gotTabID is the tab id passed to the most recent newSession call.
	gotTabID string
	// gotContext is the SessionContext capability passed to the most recent
	// newSession call (held with an extra reference for the test to query).
	gotContext grain.SessionContext
	// UserInfo fields, copied for tests that check the profile plumbing.
	gotDisplayName, gotHandle, gotPictureURL string
	gotPronouns                              identity.Profile_Pronouns
	gotIdentityID                            []byte
	// gotIdentity is the UserInfo.identity capability passed to the most
	// recent newSession call (M17-15), held with an extra reference.
	gotIdentity identity.Identity
	// restoreFunc, when set, is what MainView.restore returns for a saved
	// object. The object id it receives points into the call's message and
	// is only valid during the call, so it is passed through rather than
	// stored.
	restoreFunc func(objectID capnp.Struct) (capnp.Client, error)
	// webSessionServer, when set, is the WebSession capability NewSession
	// returns. The default is unimplementedWebSession.
	webSessionServer websession.WebSession_Server
	// hackEmailServer, when set, is the HackEmailSession capability returned
	// for a HackEmailSession newSession (M17-05). hackSessionErr makes
	// newSession fail instead.
	hackEmailServer hacksession.HackEmailSession_Server
	hackSessionErr  error
	gotSessionType  uint64
	newSessionCalls int
	// gotBasePath is the WebSession.Params basePath of the most recent
	// WebSession newSession call (M17-19 fallback tests).
	gotBasePath string
	// gotRemoteAddr is the ApiSession.Params.remoteAddress of the most recent
	// ApiSession newSession call, as text; empty when absent (M17-19).
	gotRemoteAddr string
	// apiSessionErr, when set, makes newSession fail for the ApiSession
	// session type with that error (M17-19 fallback tests).
	apiSessionErr error
	// dropMu guards gotDroppedIDs, which records the object ids
	// MainView.drop was called with (in call order).
	dropMu        sync.Mutex
	gotDroppedIDs []uint64

	// Powerbox provider session observations (M17-12).
	newRequestSessionCalls int
	gotRequestInfo         [][]uint64 // tag ids per descriptor passed to requestInfo
	gotRequestTabID        string
	gotRequestContext      grain.SessionContext
	newOfferSessionCalls   int
	gotOfferDescriptor     []uint64 // tag ids of the offered descriptor
	gotOfferTabID          string
	gotOfferHasCap         bool
	gotOfferContext        grain.SessionContext
	newRequestSessionErr   error
	newOfferSessionErr     error
}

// droppedIDs returns the object ids MainView.drop was called with.
func (v *fakeMainView) droppedIDs() []uint64 {
	v.dropMu.Lock()
	defer v.dropMu.Unlock()
	return append([]uint64(nil), v.gotDroppedIDs...)
}

func (v *fakeMainView) Restore(_ context.Context, p grain.MainView_restore) error {
	oid, err := p.Args().ObjectId()
	if err != nil {
		return err
	}
	if v.restoreFunc == nil {
		return errors.New("unimplemented")
	}
	client, err := v.restoreFunc(oid.Struct())
	if err != nil {
		return err
	}
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	return results.SetCap(client)
}

func (v *fakeMainView) Drop(_ context.Context, p grain.MainView_drop) error {
	oid, err := p.Args().ObjectId()
	if err != nil {
		return err
	}
	v.dropMu.Lock()
	v.gotDroppedIDs = append(v.gotDroppedIDs, oid.Struct().Uint64(0))
	v.dropMu.Unlock()
	_, err = p.AllocResults()
	return err
}

func (v *fakeMainView) GetViewInfo(ctx context.Context, p grain.UiView_getViewInfo) error {
	viewInfo, err := p.AllocResults()
	if err != nil {
		return err
	}
	n := v.permissionCount
	if len(v.permissionNames) > n {
		n = len(v.permissionNames)
	}
	perms, err := viewInfo.NewPermissions(int32(n))
	if err != nil {
		return err
	}
	for i, name := range v.permissionNames {
		if err := perms.At(i).SetName(name); err != nil {
			return err
		}
	}
	if len(v.denied) > 0 {
		bits, err := viewInfo.NewDeniedPermissions(int32(len(v.denied)))
		if err != nil {
			return err
		}
		for i, d := range v.denied {
			bits.Set(i, d)
		}
	}
	if v.appTitle != "" {
		title, err := viewInfo.NewAppTitle()
		if err != nil {
			return err
		}
		if err := title.SetDefaultText(v.appTitle); err != nil {
			return err
		}
	}
	setDescriptorTags := func(list pb.PowerboxDescriptor_List, tagIDs []uint64) error {
		for i, id := range tagIDs {
			tags, err := pb.NewPowerboxDescriptor_Tag_List(capnp.Struct(list.At(i)).Segment(), 1)
			if err != nil {
				return err
			}
			tags.At(0).SetId(id)
			if err := list.At(i).SetTags(tags); err != nil {
				return err
			}
		}
		return nil
	}
	if len(v.matchRequests) > 0 {
		list, err := viewInfo.NewMatchRequests(int32(len(v.matchRequests)))
		if err != nil {
			return err
		}
		if err := setDescriptorTags(list, v.matchRequests); err != nil {
			return err
		}
	}
	if len(v.matchOffers) > 0 {
		list, err := viewInfo.NewMatchOffers(int32(len(v.matchOffers)))
		if err != nil {
			return err
		}
		if err := setDescriptorTags(list, v.matchOffers); err != nil {
			return err
		}
	}
	return nil
}

func (v *fakeMainView) NewSession(ctx context.Context, p grain.UiView_newSession) error {
	userInfo, err := p.Args().UserInfo()
	if err != nil {
		return err
	}
	v.newSessionCalls++
	v.gotSessionType = p.Args().SessionType()
	if ptr, err := p.Args().SessionParams(); err == nil && ptr.IsValid() {
		switch v.gotSessionType {
		case apisession.ApiSession_TypeID:
			apiParams := apisession.ApiSession_Params(ptr.Struct())
			v.gotRemoteAddr = ""
			if apiParams.HasRemoteAddress() {
				if ipAddr, err := apiParams.RemoteAddress(); err == nil {
					if addr, ok := ipAddressToAddr(ipAddr); ok {
						v.gotRemoteAddr = addr.String()
					}
				}
			}
		case websession.WebSession_TypeID:
			webParams := websession.Params(ptr.Struct())
			if bp, err := webParams.BasePath(); err == nil {
				v.gotBasePath = bp
			}
		}
	}
	if v.apiSessionErr != nil && v.gotSessionType == apisession.ApiSession_TypeID {
		return v.apiSessionErr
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
	if dn, err := userInfo.DisplayName(); err == nil {
		v.gotDisplayName, _ = dn.DefaultText()
	}
	if v.gotHandle, err = userInfo.PreferredHandle(); err != nil {
		return err
	}
	v.gotPronouns = userInfo.Pronouns()
	if v.gotPictureURL, err = userInfo.PictureUrl(); err != nil {
		return err
	}
	// Copy: the slice points into the call's message, which is recycled once
	// NewSession returns.
	if v.gotIdentityID, err = userInfo.IdentityId(); err != nil {
		return err
	}
	v.gotIdentityID = append([]byte(nil), v.gotIdentityID...)
	if v.gotIdentity.IsValid() {
		v.gotIdentity.Release()
	}
	v.gotIdentity = userInfo.Identity().AddRef()
	if v.gotContext.IsValid() {
		v.gotContext.Release()
	}
	sessCtx := p.Args().Context()
	v.gotContext = sessCtx.AddRef()
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	if v.gotSessionType == hacksession.HackEmailSession_TypeID {
		if v.hackSessionErr != nil {
			return v.hackSessionErr
		}
		var hs hacksession.HackEmailSession_Server = unimplementedHackEmailSession{}
		if v.hackEmailServer != nil {
			hs = v.hackEmailServer
		}
		return results.SetSession(grain.UiSession(
			hacksession.HackEmailSession_ServerToClient(hs),
		))
	}
	var ws websession.WebSession_Server = unimplementedWebSession{}
	if v.webSessionServer != nil {
		ws = v.webSessionServer
	}
	return results.SetSession(grain.UiSession(
		websession.WebSession_ServerToClient(ws),
	))
}

func (v *fakeMainView) NewRequestSession(_ context.Context, p grain.UiView_newRequestSession) error {
	args := p.Args()
	v.newRequestSessionCalls++
	if v.newRequestSessionErr != nil {
		return v.newRequestSessionErr
	}
	v.gotRequestInfo = nil
	if lst, err := args.RequestInfo(); err == nil && lst.IsValid() {
		for i := 0; i < lst.Len(); i++ {
			tags, err := lst.At(i).Tags()
			if err != nil {
				return err
			}
			ids := make([]uint64, tags.Len())
			for j := range ids {
				ids[j] = tags.At(j).Id()
			}
			v.gotRequestInfo = append(v.gotRequestInfo, ids)
		}
	}
	if tab, err := args.TabId(); err == nil {
		v.gotRequestTabID = string(tab)
	}
	if v.gotRequestContext.IsValid() {
		v.gotRequestContext.Release()
	}
	v.gotRequestContext = args.Context().AddRef()
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	var ws websession.WebSession_Server = unimplementedWebSession{}
	if v.webSessionServer != nil {
		ws = v.webSessionServer
	}
	return results.SetSession(grain.UiSession(websession.WebSession_ServerToClient(ws)))
}

func (v *fakeMainView) NewOfferSession(_ context.Context, p grain.UiView_newOfferSession) error {
	args := p.Args()
	v.newOfferSessionCalls++
	if v.newOfferSessionErr != nil {
		return v.newOfferSessionErr
	}
	v.gotOfferDescriptor = nil
	if desc, err := args.Descriptor(); err == nil && desc.IsValid() {
		if tags, err := desc.Tags(); err == nil {
			for i := 0; i < tags.Len(); i++ {
				v.gotOfferDescriptor = append(v.gotOfferDescriptor, tags.At(i).Id())
			}
		}
	}
	v.gotOfferHasCap = args.HasOffer() && args.Offer().IsValid()
	if tab, err := args.TabId(); err == nil {
		v.gotOfferTabID = string(tab)
	}
	if v.gotOfferContext.IsValid() {
		v.gotOfferContext.Release()
	}
	v.gotOfferContext = args.Context().AddRef()
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	var ws websession.WebSession_Server = unimplementedWebSession{}
	if v.webSessionServer != nil {
		ws = v.webSessionServer
	}
	return results.SetSession(grain.UiSession(websession.WebSession_ServerToClient(ws)))
}

var _ = pb.PowerboxDescriptor{}

// unimplementedWebSession is a WebSession that is only ever constructed,
// never called; the tests assert on the parameters newSession received.
type unimplementedWebSession struct{}

// unimplementedHackEmailSession is the default HackEmailSession response for
// tests that only care about other session types.
type unimplementedHackEmailSession struct{}

func (unimplementedHackEmailSession) Send(context.Context, email.EmailSendPort_send) error {
	return errors.New("unimplemented hack email session")
}
func (unimplementedHackEmailSession) HintAddress(context.Context, email.EmailSendPort_hintAddress) error {
	return nil
}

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
	return newTestServerWithHTTP(t, db, HTTPConfig{RootDomain: "example.com"})
}

func newTestServerWithHTTP(t *testing.T, db database.DB, httpCfg HTTPConfig) (*server, session.Store) {
	t.Helper()
	// Most tests log in through /login/dev; DEV_LOGIN_ENABLED defaults to
	// false, so enable it for the test unless the test sets it explicitly.
	if _, ok := os.LookupEnv("DEV_LOGIN_ENABLED"); !ok {
		t.Setenv("DEV_LOGIN_ENABLED", "true")
	}
	store := session.NewStore([][32]byte{{}})
	srv := newServer(
		Config{HTTP: httpCfg},
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		db,
		store,
	)
	t.Cleanup(srv.Release)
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
	req.AddCookie(&http.Cookie{Name: sess.CookieName(), Value: token}) //nolint:gosec // test request cookie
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

	assert.Equal(t, view.gotPermissions, readSharedPermissions(context.Background(), t, view.gotContext))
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

// serveHTTP runs one request through the full handler chain.
func serveHTTP(t *testing.T, srv *server, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestHostValidationAcceptsRootAndGrain(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	// The root domain serves the shell; a grain host with no cookie must
	// reach the grain handler (which answers 401), not the host check.
	for _, tc := range []struct {
		host string
		want int
	}{
		{"example.com", http.StatusOK},
		{"ui-abc123.example.com", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest("GET", "http://"+tc.host+"/", nil)
		assert.Equal(t, tc.want, serveHTTP(t, srv, req).Code, "host %q", tc.host)
	}
}

func TestHostValidationRejectsForeignHost(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	req := httptest.NewRequest("GET", "http://evil.example/", nil)
	req.Host = "evil.example"
	assert.Equal(t, http.StatusForbidden, serveHTTP(t, srv, req).Code)
}

func TestHostValidationRejectsNestedSubdomain(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	req := httptest.NewRequest("GET", "http://a.b.example.com/", nil)
	req.Host = "a.b.example.com"
	assert.Equal(t, http.StatusForbidden, serveHTTP(t, srv, req).Code)
}

// capnpAPIRequest builds a websocket handshake for /_capnp-api. A
// httptest.ResponseRecorder cannot be hijacked, so an accepted request ends in
// a 500 from the upgrader; the tests only care that it was not forbidden.
func capnpAPIRequest(t *testing.T, host, origin string) *http.Request {
	t.Helper()
	req := httptest.NewRequest("GET", "http://"+host+"/_capnp-api", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func TestCapnpApiRejectsForeignOrigin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	rec := serveHTTP(t, srv, capnpAPIRequest(t, "example.com", "https://evil.example"))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Empty(t, rec.Result().Header.Get("Sec-WebSocket-Accept"),
		"a rejected request must not complete the handshake")
}

func TestCapnpApiAllowsMissingOrigin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	rec := serveHTTP(t, srv, capnpAPIRequest(t, "example.com", ""))
	assert.NotEqual(t, http.StatusForbidden, rec.Code,
		"non-browser clients send no Origin and must be allowed")
}

func TestCapnpApiAllowsRootOrigin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	rec := serveHTTP(t, srv, capnpAPIRequest(t, "example.com", "https://example.com"))
	assert.NotEqual(t, http.StatusForbidden, rec.Code)
}

func TestInitRejectsExternalRedirect(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)

	token, err := session.GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("sid"),
		AccountID: "id_alice",
	}.Seal(store)
	require.NoError(t, err)

	for _, target := range []string{
		"https://evil.example/",
		"//evil.example/",
		"/\\evil.example/",
	} {
		req := httptest.NewRequest(
			"GET",
			"http://ui-abc.example.com/_sandstorm-init?sandstorm-sid="+
				url.QueryEscape(token)+"&path="+url.QueryEscape(target),
			nil,
		)
		assert.Equal(t, http.StatusBadRequest, serveHTTP(t, srv, req).Code,
			"redirect target %q", target)
	}
}

func TestTrustProxyUsesForwardedHost(t *testing.T) {
	db := openTestDB(t)

	forwarded := func() *http.Request {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("X-Forwarded-Host", "example.com")
		req.Header.Set("X-Forwarded-Proto", "https")
		return req
	}

	trusted, _ := newTestServerWithHTTP(t, db, HTTPConfig{
		RootDomain: "example.com",
		TrustProxy: true,
	})
	assert.Equal(t, http.StatusOK, serveHTTP(t, trusted, forwarded()).Code)

	untrusted, _ := newTestServer(t, db)
	assert.Equal(t, http.StatusForbidden, serveHTTP(t, untrusted, forwarded()).Code)
}

func TestCookieSecureFlagFollowsForwardedProto(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{
		RootDomain: "example.com",
		TrustProxy: true,
	})

	login := func(proto string) *http.Cookie {
		req := httptest.NewRequest("POST", "/login/dev",
			strings.NewReader("name=alice"))
		req.Host = "127.0.0.1:8080"
		req.Header.Set("X-Forwarded-Host", "example.com")
		req.Header.Set("X-Forwarded-Proto", proto)
		rec := serveHTTP(t, srv, req)
		require.Equal(t, http.StatusSeeOther, rec.Code)

		var userSession session.UserSession
		for _, c := range rec.Result().Cookies() {
			if c.Name == userSession.CookieName() {
				return c
			}
		}
		t.Fatalf("no session cookie in response for proto %q", proto)
		return nil
	}

	assert.True(t, login("https").Secure, "https requests must set Secure cookies")
	assert.False(t, login("http").Secure, "http requests must not set Secure cookies")
}
