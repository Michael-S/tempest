package servermain

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// newPlatformSaveTestAPI builds a SandstormApi wired to srv; callers seed
// Alice owning grain123 so saved capability calls can resolve permissions.
func newPlatformSaveTestAPI(
	t *testing.T,
	srv *server,
) (*sandstormApiImpl, grain.SandstormApi) {
	t.Helper()
	store := session.NewStore([][32]byte{{}})
	impl := &sandstormApiImpl{
		db:       srv.db,
		sessions: store,
		grainID:  types.GrainID("grain123"),
		server:   srv,
		log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	return impl, grain.SandstormApi_ServerToClient(impl)
}

func saveAnyCap(t *testing.T, api grain.SandstormApi, cap capnp.Client) []byte {
	t.Helper()
	fut, rel := api.Save(context.Background(), func(p grain.SandstormApi_save_Params) error {
		return p.SetCap(cap.AddRef())
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	token, err := res.Token()
	require.NoError(t, err)
	return append([]byte(nil), token...)
}

func callSavedWebSessionGet(cap capnp.Client) error {
	ctx := context.Background()
	fut, rel := websession.WebSession(cap).Get(ctx, func(p websession.WebSession_get_Params) error {
		_, err := p.NewContext()
		return err
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

func restoreCapErr(api grain.SandstormApi, token []byte) error {
	fut, rel := api.Restore(context.Background(), func(p grain.SandstormApi_restore_Params) error {
		return p.SetToken(token)
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// TestPlatformApiSessionSaveRestoreRoundTrip covers Q2: a claimed powerbox
// ApiSession is saved with SandstormApi.save, restored with the bearer token
// the sandbox bridge proxy would present, and dropped cleanly.
func TestPlatformApiSessionSaveRestoreRoundTrip(t *testing.T) {
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedGrain(t, db, "id_alice")

	_, api := newPlatformSaveTestAPI(t, srv)
	defer api.Release()

	ws := &apiTokenTestWebSession{body: "via api session"}
	impl := &apiSessionImpl{
		server:         srv,
		ws:             websession.WebSession_ServerToClient(ws),
		accountID:      types.AccountID("id_alice"),
		grainID:        types.GrainID("grain123"),
		apiName:        "api",
		permissionName: []string{"read", "write"},
	}
	capClient := capnp.Client(websession.WebSession_ServerToClient(impl))

	first := saveAnyCap(t, api, capClient)
	require.NotEmpty(t, first)
	second := saveAnyCap(t, api, capClient)
	assert.Equal(t, first, second, "saving one ApiSession twice must return one token")

	restored := restoreCap(t, api, first)
	defer restored.Release()
	require.True(t, restored.IsValid())
	require.NoError(t, callSavedWebSessionGet(restored),
		"the restore token must hand back a working ApiSession")

	// Dropping the saved token deletes the row, revokes every restored
	// reference and removes the registry entry.
	dropFut, dropRel := api.Drop(context.Background(), func(p grain.SandstormApi_drop_Params) error {
		return p.SetToken(first)
	})
	defer dropRel()
	_, err := dropFut.Struct()
	require.NoError(t, err)

	err = callSavedWebSessionGet(restored)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")

	require.Error(t, restoreCapErr(api, first),
		"a dropped platform capability cannot be restored again")
}

// TestPlatformApiSessionSaveRefusedWhenRevoked covers the revoked-session
// refusal: a dead ApiSession cannot be saved into a live restore token.
func TestPlatformApiSessionSaveRefusedWhenRevoked(t *testing.T) {
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedGrain(t, db, "id_alice")

	_, api := newPlatformSaveTestAPI(t, srv)
	defer api.Release()

	impl := &apiSessionImpl{
		server:    srv,
		accountID: types.AccountID("id_alice"),
		grainID:   types.GrainID("grain123"),
	}
	impl.revoke()
	capClient := capnp.Client(websession.WebSession_ServerToClient(impl))

	_, err := func() ([]byte, error) {
		fut, rel := api.Save(context.Background(), func(p grain.SandstormApi_save_Params) error {
			return p.SetCap(capClient.AddRef())
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			return nil, err
		}
		tok, err := res.Token()
		return append([]byte(nil), tok...), err
	}()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")
}

// TestPlatformApiSessionRevokedByGrainTeardown covers cleanup through the
// M17-16 registry: revoking a grain's capabilities drops the saved entry so a
// later restore fails instead of resurrecting a dead session.
func TestPlatformApiSessionRevokedByGrainTeardown(t *testing.T) {
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedGrain(t, db, "id_alice")

	_, api := newPlatformSaveTestAPI(t, srv)
	defer api.Release()

	ws := &apiTokenTestWebSession{body: "teardown"}
	impl := &apiSessionImpl{
		server:         srv,
		ws:             websession.WebSession_ServerToClient(ws),
		accountID:      types.AccountID("id_alice"),
		grainID:        types.GrainID("grain123"),
		apiName:        "api",
		permissionName: []string{"read", "write"},
	}
	capClient := capnp.Client(websession.WebSession_ServerToClient(impl))
	token := saveAnyCap(t, api, capClient)

	restored := restoreCap(t, api, token)
	defer restored.Release()
	require.NoError(t, callSavedWebSessionGet(restored))

	srv.revokeCapabilities(capFilter{grainID: types.GrainID("grain123")})
	require.Error(t, restoreCapErr(api, token),
		"a revoked platform capability must not restore")
	require.Error(t, callSavedWebSessionGet(restored),
		"already-open restored references must be refused")
}

// TestPlatformApiSessionDetectedThroughTiedHook covers the production shape:
// the ApiSession reaches the app wrapped in the claim's tie membrane, and
// saving still recognises it as the platform capability.
func TestPlatformApiSessionDetectedThroughTiedHook(t *testing.T) {
	impl := &apiSessionImpl{}
	capClient := capnp.Client(websession.WebSession_ServerToClient(impl))
	defer capClient.Release()

	snap := capClient.Snapshot()
	defer snap.Release()
	tied := capnp.NewClient(&tiedHook{inner: &snap})
	defer tied.Release()

	got, ok := platformApiSessionImpl(tied)
	require.True(t, ok, "a tied ApiSession must be recognised")
	assert.Same(t, impl, got)
}
