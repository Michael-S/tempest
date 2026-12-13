package servermain

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/server/database"
)

// tiedTestGetter is the capability a test hands to tieToUser: a Getter whose
// Shutdown flips a flag, so TestTieToUserReleasesInner can see the inner
// capability released through the wrapper.
type tiedTestGetter struct {
	permsGetter
	shutdown *atomic.Bool
}

func (g tiedTestGetter) Shutdown() {
	if g.shutdown != nil {
		g.shutdown.Store(true)
	}
}

// tieTestGrant gives id_bob a named grant on grain123 from the owner, the
// same row shape AddGrant writes (M2-04).
func tieTestGrant(t *testing.T, db database.DB, perms []bool) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grain123",
		GranteeID:   "id_bob",
		GrantorID:   "id_alice",
		Permissions: perms,
		CreatedAt:   time.Unix(1_700_000_000, 0),
	}))
	require.NoError(t, tx.Commit())
}

func tieTestRevoke(t *testing.T, db database.DB) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.RemoveGrant("grain123", "id_bob", "id_alice"))
	require.NoError(t, tx.Commit())
}

// newTieSession builds a session context for id_bob on grain123 with the
// given grant already in place, and returns the clock the cache reads. The
// clock starts at a fixed instant so tests advance it, never sleep.
func newTieSession(t *testing.T, perms []bool) (grain.SessionContext, database.DB, *time.Time) {
	t.Helper()
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	tieTestGrant(t, db, perms)
	srv, _ := newTestServer(t, db)

	clock := time.Unix(1_700_000_000, 0)
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{
		perms:     perms,
		accountID: "id_bob",
		grainID:   "grain123",
		server:    srv,
		now:       func() time.Time { return clock },
	})
	t.Cleanup(client.Release)
	return client, db, &clock
}

// tieCap runs SessionContext.tieToUser on client. It takes ownership of
// inner's reference (SetCap hands it to the params message's cap table).
func tieCap(
	t *testing.T,
	client grain.SessionContext,
	inner capnp.Client,
	required []bool,
) (grain.SessionContext_tieToUser_Results, capnp.ReleaseFunc) {
	t.Helper()
	fut, rel := client.TieToUser(context.Background(), func(p grain.SessionContext_tieToUser_Params) error {
		if err := p.SetCap(inner); err != nil {
			return err
		}
		list, err := p.NewRequiredPermissions(int32(len(required)))
		if err != nil {
			return err
		}
		for i, want := range required {
			list.Set(i, want)
		}
		return nil
	})
	res, err := fut.Struct()
	require.NoError(t, err)
	return res, rel
}

// callTiedGetter makes one RPC on a tied capability through the local
// (Send) path.
func callTiedGetter(t *testing.T, tied capnp.Client) error {
	t.Helper()
	fut, rel := utilcp.Getter(tied).Get(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	return err
}

func TestTieToUserForwardsWhenAllowed(t *testing.T) {
	client, _, _ := newTieSession(t, []bool{true, false})
	res, rel := tieCap(t, client, capnp.Client(utilcp.Getter_ServerToClient(permsGetter{perms: []bool{true, false}})), []bool{true})
	defer rel()

	tied := res.TiedCap()
	defer tied.Release()
	require.True(t, tied.IsValid())
	assert.NoError(t, callTiedGetter(t, tied))
}

func TestTieToUserBlocksAfterRevoke(t *testing.T) {
	client, db, clock := newTieSession(t, []bool{true, false})
	tiedCapRes, rel := tieCap(t, client, capnp.Client(utilcp.Getter_ServerToClient(permsGetter{perms: []bool{true}})), []bool{true})
	defer rel()
	tied := tiedCapRes.TiedCap()
	defer tied.Release()

	tieTestRevoke(t, db)

	// No call has primed the cache yet, so the check reads the database and
	// refuses immediately.
	err := callTiedGetter(t, tied)
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
	assert.Contains(t, err.Error(), "permission revoked")

	// Restoring the grant does not take effect until the 5-second cache
	// expires: that is the documented cost of not querying per call.
	tieTestGrant(t, db, []bool{true, false})
	err = callTiedGetter(t, tied)
	require.Error(t, err, "the cached revocation must still apply inside the TTL")

	*clock = clock.Add(tiedPermissionTTL)
	assert.NoError(t, callTiedGetter(t, tied), "the capability must work again after the grant returns")
}

// TestTieToUserReleasesInner checks R3: releasing the tied capability releases
// the inner one, i.e. Shutdown delegates.
func TestTieToUserReleasesInner(t *testing.T) {
	client, _, _ := newTieSession(t, []bool{true})
	var shut atomic.Bool
	inner := capnp.Client(utilcp.Getter_ServerToClient(tiedTestGetter{
		permsGetter: permsGetter{perms: []bool{true}},
		shutdown:    &shut,
	}))

	res, rel := tieCap(t, client, inner, []bool{true})
	tied := res.TiedCap()
	require.True(t, tied.IsValid())
	assert.False(t, shut.Load(), "inner must stay alive while the tied capability is held")

	// Drop the client and the results message (its cap table holds the
	// reference handed to it by SetTiedCap); the wrapper's Shutdown must then
	// release the inner capability. Server shutdown is asynchronous -- it
	// closes a call queue that a goroutine drains -- so poll for it.
	tied.Release()
	rel()
	require.Eventually(t, shut.Load, time.Second, 10*time.Millisecond,
		"releasing the tied capability must shut down the inner one")
}

// TestTiedHookRecvRejectsAfterRevoke covers the RPC path: an app calls the
// tied capability, so the enforcement site is Recv, not Send. It drives the
// hook directly with a recording Returner because a local test client always
// takes the Send path.
func TestTiedHookRecvRejectsAfterRevoke(t *testing.T) {
	// Bob owns no grain and holds no grant, so resolve reports ErrNoAccess
	// and the hook must reject the call instead of forwarding it to inner.
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	check := &tiedPermissions{
		db:        db,
		accountID: "id_bob",
		grainID:   "grain123",
		required:  []bool{true},
		ttl:       tiedPermissionTTL,
	}
	hook := &tiedHook{
		inner: &capnp.ClientSnapshot{},
		check: check,
	}
	rec := &recordingReturner{}
	hook.Recv(context.Background(), capnp.Recv{
		Method:      capnp.Method{InterfaceName: "Test", MethodName: "Get"},
		ReleaseArgs: func() {},
		Returner:    rec,
	})
	require.Error(t, rec.err)
	assert.Contains(t, rec.err.Error(), "permission revoked")
}

// recordingReturner records the exception Recv rejects with.
type recordingReturner struct {
	err error
}

func (r *recordingReturner) AllocResults(capnp.ObjectSize) (capnp.Struct, error) {
	return capnp.Struct{}, nil
}

func (r *recordingReturner) PrepareReturn(e error) { r.err = e }
func (r *recordingReturner) Return()               {}
func (r *recordingReturner) ReleaseResults()       {}
