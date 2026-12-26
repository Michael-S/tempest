package servermain

import (
	"context"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
)

// shareCap calls SandstormApi.shareCap and copies the two capabilities out of
// the results message (which is recycled when the call ends). The caller
// releases both.
func shareCap(t *testing.T, api grain.SandstormApi, cap capnp.Client, title string) (capnp.Client, grain.SharingLink) {
	t.Helper()
	fut, rel := api.ShareCap(context.Background(), func(p grain.SandstormApi_shareCap_Params) error {
		if err := p.SetCap(cap.AddRef()); err != nil {
			return err
		}
		if title == "" {
			return nil
		}
		info, err := p.NewDisplayInfo()
		if err != nil {
			return err
		}
		lt, err := info.NewTitle()
		if err != nil {
			return err
		}
		return lt.SetDefaultText(title)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	shared := res.SharedCap().AddRef()
	link := grain.SharingLink{}
	if res.HasLink() {
		link = res.Link().AddRef()
	}
	return shared, link
}

func shareCapTestView() (*fakeMainView, grain.UiView) {
	view := &fakeMainView{permissionCount: 2}
	return view, grain.UiView_ServerToClient(view)
}

func TestShareCapReturnsRevocableMembrane(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "Shared document")
	defer shared.Release()
	require.True(t, shared.IsValid(), "shareCap must return a sharedCap membrane")
	require.True(t, link.IsValid(), "shareCap must return a SharingLink")
	defer link.Release()

	// Calls through the membrane reach the wrapped capability unchanged.
	require.NoError(t, callViewNewSession(t, grain.UiView(shared), []bool{true, true}))
	assert.Equal(t, []bool{true, true}, view.gotPermissions)

	// The petname carries the display title.
	assert.Equal(t, "Shared document", petnameOf(t, grain.ViewSharingLink(link)))
}

func TestShareCapRevokedWhenLinkDropped(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	_, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "Shared document")
	defer shared.Release()
	require.NoError(t, callViewNewSession(t, grain.UiView(shared), []bool{true, true}))

	link.Release()

	deadline := time.Now().Add(2 * time.Second)
	for {
		err := callViewNewSession(t, grain.UiView(shared), []bool{true, true})
		if err != nil {
			assert.Equal(t, exc.Failed, exc.TypeOf(err))
			assert.Contains(t, err.Error(), "revoked")
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dropping the link must revoke the shared capability")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShareCapRefusesNilCap(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	fut, rel := api.ShareCap(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "no capability")
}

func TestShareCapPetnameFallsBackToGrainTitle(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	_, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "")
	defer shared.Release()
	defer link.Release()
	assert.Equal(t, "Test grain", petnameOf(t, grain.ViewSharingLink(link)))
}

func TestShareCapWritesAuditAndNoGrantOrToken(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	_, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "  Shared\n\t document  ")
	defer shared.Release()
	defer link.Release()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	assert.Empty(t, grants, "shareCap must not create a named grant")
	tokens, err := tx.SharingTokensForGrain("grain123")
	require.NoError(t, err)
	assert.Empty(t, tokens, "shareCap must not mint a sharing token")

	entry, ok, err := tx.LatestAuditForAction("capability.share")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, types.AccountID("id_alice"), entry.Actor)
	assert.Equal(t, "grain123", entry.Target)
	assert.Equal(t, "Shared document", entry.Detail)
}

func TestShareCapRespectsOutsideCollaboration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy bool
		want   string
	}{
		{name: "policy on refuses", policy: true, want: "does not allow sharing outside"},
		{name: "no policy allows", policy: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			orgFixture(t, db, tc.policy)
			srv, store := newTestServer(t, db)
			api := newGrainAPI(srv, store, "grain123")
			defer api.Release()

			_, viewClient := shareCapTestView()
			defer viewClient.Release()
			fut, rel := api.ShareCap(context.Background(), func(p grain.SandstormApi_shareCap_Params) error {
				return p.SetCap(capnp.Client(viewClient.AddRef()))
			})
			defer rel()
			res, err := fut.Struct()
			if tc.want == "" {
				require.NoError(t, err)
				shared := res.SharedCap().AddRef()
				link := res.Link().AddRef()
				shared.Release()
				link.Release()
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestShareCapRevokedWhenGrainTrashed(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	_, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "Shared document")
	defer shared.Release()
	defer link.Release()
	require.NoError(t, callViewNewSession(t, grain.UiView(shared), []bool{true, true}))

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())

	err = callViewNewSession(t, grain.UiView(shared), []bool{true, true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "revoked")
}

// TestShareCapRestrictedApiTokenCannotWiden covers R4 under the grain-scoped
// design: shareCap mints no grants or tokens and, when a capability reaches a
// restricted API-token session, that session's permission cap still bounds the
// permissions passed through the shareCap membrane.
func TestShareCapRestrictedApiTokenCannotWiden(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	setBobGrant(t, db, []bool{true, true})
	srv, store := newTestServer(t, db)
	api := newGrainAPI(srv, store, "grain123")
	defer api.Release()

	view, viewClient := shareCapTestView()
	defer viewClient.Release()
	shared, link := shareCap(t, api, capnp.Client(viewClient), "Shared view")
	defer shared.Release()
	defer link.Release()

	att := &attenuatedUIView{
		inner:       shared.AddRef(),
		db:          db,
		accountID:   "id_bob",
		sourceGrain: "grain123",
		sessionCap:  []bool{true, false},
		server:      srv,
		log:         srv.log,
	}
	attClient := grain.UiView_ServerToClient(att)
	defer attClient.Release()

	require.NoError(t, callViewNewSession(t, attClient, []bool{true, true}))
	assert.Equal(t, []bool{true, false}, view.gotPermissions,
		"the restricted API-token session cap must still bound the forwarded permissions")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	grants, err := tx.GrantsForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, grants, 1, "shareCap must not add a grant")
	assert.Equal(t, types.AccountID("id_bob"), grants[0].GranteeID)
}
