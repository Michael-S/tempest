package servermain

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// base64urlGrainID is a 22-character grain id that exercises the full base64url
// alphabet, including '-' and '_' which the pre-M0-09 router rejected.
const base64urlGrainID = types.GrainID("ab-_cd1234567890ABCDEF")

// subdomainRecorder is a collection.Pusher that records the subdomain of every
// UiView pushed into it during a keyring sync.
type subdomainRecorder struct {
	mu         sync.Mutex
	subdomains []string
}

func (r *subdomainRecorder) Upsert(_ context.Context, p collection.Pusher_upsert) error {
	kv := p.Args()
	viewPtr, err := kv.Value()
	if err != nil {
		return err
	}
	view := external.UiView{}.DecodeFromPtr(viewPtr)
	sub, err := view.Subdomain()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.subdomains = append(r.subdomains, sub)
	r.mu.Unlock()
	return nil
}

func (r *subdomainRecorder) Remove(context.Context, collection.Pusher_remove) error { return nil }
func (r *subdomainRecorder) Clear(context.Context, collection.Pusher_clear) error   { return nil }
func (r *subdomainRecorder) Ready(context.Context, collection.Pusher_ready) error   { return nil }

// recorded returns a copy of the subdomains seen so far.
func (r *subdomainRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.subdomains...)
}

// syncSubdomains runs a real keyring sync through a client and returns the
// subdomain of every UiView it produced.
func syncSubdomains(t *testing.T, srv *server, store session.Store, cred types.Credential) []string {
	t.Helper()
	rec := &subdomainRecorder{}
	puller := collection.Puller_ServerToClient(viewsPuller{externalApiImpl: externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	}})
	defer puller.Release()

	fut, rel := puller.Sync(context.Background(), func(p collection.Puller_sync_Params) error {
		return p.SetInto(collection.Pusher_ServerToClient(rec))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)
	return rec.recorded()
}

// restoreSubdomain drives ExternalApi.restore for a sharing token through a
// real client and returns the subdomain of the resulting UiView.
func restoreSubdomain(t *testing.T, srv *server, store session.Store, cred types.Credential, token []byte) string {
	t.Helper()
	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	})
	defer api.Release()

	fut, rel := api.Restore(context.Background(), func(p external.ExternalApi_restore_Params) error {
		return p.SetSturdyRef(token)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)

	// restore answers with a util.Getter over a util.KeyValue whose value is
	// the UiView.
	getter := utilcp.Getter(res.Cap())
	defer getter.Release()
	gfut, grel := getter.Get(context.Background(), nil)
	defer grel()
	gres, err := gfut.Struct()
	require.NoError(t, err)
	kvPtr, err := gres.Value()
	require.NoError(t, err)
	kv := utilcp.KeyValue{}.DecodeFromPtr(kvPtr)
	viewPtr, err := kv.Value()
	require.NoError(t, err)
	view := external.UiView{}.DecodeFromPtr(viewPtr)
	sub, err := view.Subdomain()
	require.NoError(t, err)
	return sub
}

// mintSharingToken creates a sharing token for grainID granting perms.
func mintSharingToken(t *testing.T, db database.DB, grainID types.GrainID, owner types.AccountID, perms []bool) []byte {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	raw, err := makeSharingToken(tx, owner, grainID, perms, "test", 0)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return []byte(raw)
}

// seedOwnerGrain creates a user account and a grain it owns, committing so the
// capnp server's own transactions can see them.
func seedOwnerGrain(t *testing.T, db database.DB, cred types.Credential, grainID types.GrainID) {
	t.Helper()
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	addTestGrain(t, tx, grainID, "id_alice")
	require.NoError(t, tx.Commit())
}

func TestSubdomainIsGrainID(t *testing.T) {
	require.Len(t, string(base64urlGrainID), 22)

	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	db := openTestDB(t)
	seedOwnerGrain(t, db, cred, base64urlGrainID)
	srv, store := newTestServer(t, db)

	subs := syncSubdomains(t, srv, store, cred)
	require.Len(t, subs, 1, "expected one grain in the keyring")
	assert.Equal(t, string(base64urlGrainID), subs[0],
		"Sync must set the subdomain to the grain id")

	token := mintSharingToken(t, db, base64urlGrainID, "id_alice", []bool{true, false})
	assert.Equal(t, string(base64urlGrainID),
		restoreSubdomain(t, srv, store, cred, token),
		"Restore must set the subdomain to the grain id")
}

func TestSubdomainStableAcrossSyncs(t *testing.T) {
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	db := openTestDB(t)
	seedOwnerGrain(t, db, cred, base64urlGrainID)
	srv, store := newTestServer(t, db)

	first := syncSubdomains(t, srv, store, cred)
	second := syncSubdomains(t, srv, store, cred)

	require.Len(t, first, 1)
	require.Len(t, second, 1)
	assert.Equal(t, first[0], second[0],
		"a resync must not change the grain's view host")
}

func TestRouterAcceptsBase64URLGrainID(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	host := "ui-" + string(base64urlGrainID) + ".example.com"
	req := httptest.NewRequest("GET", "http://"+host+"/", nil)
	req.Host = host

	// No cookie, so the grain handler answers 401. Reaching it at all proves
	// the router matched a base64url id containing '-' and '_'.
	assert.Equal(t, http.StatusUnauthorized, serveHTTP(t, srv, req).Code)
}

func TestRouterRejectsMultiLabelSubdomain(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	req := httptest.NewRequest("GET", "http://ui-a.b.example.com/", nil)
	req.Host = "ui-a.b.example.com"
	assert.Equal(t, http.StatusForbidden, serveHTTP(t, srv, req).Code,
		"a multi-label host must not reach the grain handler")
}

func TestGrainCookieSurvivesResync(t *testing.T) {
	cred := types.Credential{Type: "dev", ScopedID: "alice"}
	db := openTestDB(t)
	seedOwnerGrain(t, db, cred, base64urlGrainID)
	srv, store := newTestServer(t, db)
	installFakeContainer(srv, &fakeMainView{permissionCount: 1})

	first := syncSubdomains(t, srv, store, cred)
	second := syncSubdomains(t, srv, store, cred)
	require.Len(t, first, 1)
	require.Len(t, second, 1)
	require.Equal(t, first[0], second[0])

	grainSession := session.GrainSession{
		GrainID:   base64urlGrainID,
		SessionID: []byte("sid"),
		AccountID: "id_alice",
	}
	token, err := grainSession.Seal(store)
	require.NoError(t, err)
	cookie := &http.Cookie{Name: grainSession.CookieName(), Value: token} //nolint:gosec // test request cookie

	serve := func() int {
		host := "ui-" + second[0] + ".example.com"
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		req.Host = host
		req.AddCookie(cookie)
		return serveHTTP(t, srv, req).Code
	}

	// The cookie was minted for the host Sync derived; after a second sync the
	// host is unchanged, so the same cookie is still accepted both times.
	// (ServeApp answers 500 because the fake web session is unimplemented;
	// what matters is that neither request is 401/403.)
	for i := 0; i < 2; i++ {
		code := serve()
		assert.NotEqual(t, http.StatusUnauthorized, code, "request %d: cookie rejected", i+1)
		assert.NotEqual(t, http.StatusForbidden, code, "request %d: access denied", i+1)
	}
}
