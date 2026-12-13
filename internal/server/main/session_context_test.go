package servermain

import (
	"context"
	"testing"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
)

// readSharedPermissions performs the app-visible half of
// SessionContext.getSharedPermissions -> Getter.get() on an existing session
// context client and returns the permission list.
func readSharedPermissions(t *testing.T, ctx context.Context, client grain.SessionContext) []bool {
	t.Helper()

	permsFut, permsRel := client.GetSharedPermissions(ctx, nil)
	defer permsRel()
	permsRes, err := permsFut.Struct()
	require.NoError(t, err)

	getter := permsRes.Var()
	defer getter.Release()

	valueFut, valueRel := getter.Get(ctx, nil)
	defer valueRel()
	valueRes, err := valueFut.Struct()
	require.NoError(t, err)

	ptr, err := valueRes.Value()
	require.NoError(t, err)
	require.True(t, ptr.IsValid(), "get() returned a null value")

	lst := capnp.BitList(ptr.List())
	out := make([]bool, lst.Len())
	for i := range out {
		out[i] = lst.At(i)
	}
	return out
}

// getSharedPermissions runs the round trip against an in-process client built
// from the given permission list.
func getSharedPermissions(t *testing.T, perms []bool) []bool {
	t.Helper()
	ctx := context.Background()
	client := grain.SessionContext_ServerToClient(sessionCtxImpl{perms: perms})
	defer client.Release()
	return readSharedPermissions(t, ctx, client)
}

func TestGetSharedPermissionsRoundTrip(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []bool{true, false, true}, getSharedPermissions(t, []bool{true, false, true}))
}

func TestGetSharedPermissionsEmpty(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []bool{}, getSharedPermissions(t, nil))
}

func TestGetSharedPermissionsBareContextHasNoObserver(t *testing.T) {
	// A permsGetter built without a session (unit tests only) refuses to
	// subscribe; the real getter always has the session's watcher, see
	// TestSubscribeSendsCurrentValue.
	t.Parallel()
	ctx := context.Background()

	client := grain.SessionContext_ServerToClient(sessionCtxImpl{perms: []bool{true}})
	defer client.Release()

	permsFut, permsRel := client.GetSharedPermissions(ctx, nil)
	defer permsRel()
	permsRes, err := permsFut.Struct()
	require.NoError(t, err)

	getter := permsRes.Var()
	defer getter.Release()

	handleFut, handleRel := getter.Subscribe(ctx, func(p utilcp.Getter_subscribe_Params) error {
		return nil
	})
	defer handleRel()
	_, err = handleFut.Struct()
	require.Error(t, err)
	assert.Equal(t, exc.Failed, exc.TypeOf(err))
}
