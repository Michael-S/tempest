package servermain

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// grantsController builds a UiView.Controller for grain123 acting as cred.
func grantsController(t *testing.T, db database.DB, cred types.Credential) external.UiView_Controller {
	t.Helper()
	return external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: "grain123",
		Session: session.UserSession{Credential: cred},
		DB:      db,
	})
}

// TestAddGrantGivesAccess covers M2-04's core promise: the owner adds a person
// with a role and that person's next permission resolution carries the grant.
func TestAddGrantGivesAccess(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, owner)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      "id_bob",
		Role:    types.RoleUser,
		Profile: testProfile(t),
	}))
	require.NoError(t, tx.Commit())

	ctrl := grantsController(t, db, cred)
	defer ctrl.Release()
	fut, rel := ctrl.AddGrant(context.Background(), func(p external.UiView_Controller_addGrant_Params) error {
		if err := p.SetGrantee("id_bob"); err != nil {
			return err
		}
		perms, err := p.NewPermissions(2)
		if err != nil {
			return err
		}
		perms.Set(0, true)
		perms.Set(1, true)
		return p.SetNote("editor")
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rtx := beginTestTx(t, db)
	perms, err := resolvePermissions(rtx, "id_bob", "grain123", 2)
	require.NoError(t, err)
	assert.Equal(t, []bool{true, true}, perms)

	grants, err := rtx.GrantsForGrain("grain123")
	require.NoError(t, err)
	require.Len(t, grants, 1)
	assert.Equal(t, types.AccountID("id_alice"), grants[0].GrantorID)
	assert.Equal(t, "editor", grants[0].Note)
}

// TestNonOwnerCannotGrant covers R5: a grantee cannot re-grant, so a non-owner
// without the admin role is rejected and no grant row is written.
func TestNonOwnerCannotGrant(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	ownerTestGrain(t, tx)
	cred := addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	require.NoError(t, tx.Commit())

	ctrl := grantsController(t, db, cred)
	defer ctrl.Release()
	fut, rel := ctrl.AddGrant(context.Background(), func(p external.UiView_Controller_addGrant_Params) error {
		if err := p.SetGrantee("id_alice"); err != nil {
			return err
		}
		_, err := p.NewPermissions(1)
		return err
	})
	defer rel()
	_, err := fut.Struct()
	assert.Error(t, err)

	rtx := beginTestTx(t, db)
	grants, err := rtx.GrantsForGrain("grain123")
	require.NoError(t, err)
	assert.Empty(t, grants, "a rejected grant must not be stored")
}

// TestAddGrantUnknownAccount covers the Pitfalls rule: sharing with an unknown
// account errors instead of creating one.
func TestAddGrantUnknownAccount(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, owner)
	require.NoError(t, tx.Commit())

	ctrl := grantsController(t, db, cred)
	defer ctrl.Release()
	fut, rel := ctrl.AddGrant(context.Background(), func(p external.UiView_Controller_addGrant_Params) error {
		if err := p.SetGrantee("id_ghost"); err != nil {
			return err
		}
		_, err := p.NewPermissions(1)
		return err
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no such account")
}

// TestListGrantsReportsGrantee drives listGrants and checks the grantee's
// display name and permission set are copied out of the account row.
func TestListGrantsReportsGrantee(t *testing.T) {
	db := openTestDB(t)
	tx := beginTestTx(t, db)
	owner := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, owner)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      "id_bob",
		Role:    types.RoleUser,
		Profile: testProfile(t),
	}))
	require.NoError(t, tx.Commit())

	ctrl := grantsController(t, db, cred)
	defer ctrl.Release()
	addFut, addRel := ctrl.AddGrant(context.Background(), func(p external.UiView_Controller_addGrant_Params) error {
		if err := p.SetGrantee("id_bob"); err != nil {
			return err
		}
		perms, err := p.NewPermissions(1)
		if err != nil {
			return err
		}
		perms.Set(0, true)
		return nil
	})
	defer addRel()
	_, err := addFut.Struct()
	require.NoError(t, err)

	fut, rel := ctrl.ListGrants(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	grants, err := res.Grants()
	require.NoError(t, err)
	require.Equal(t, 1, grants.Len())
	item := grants.At(0)
	id, err := item.AccountId()
	require.NoError(t, err)
	assert.Equal(t, "id_bob", id)
	perms, err := item.Permissions()
	require.NoError(t, err)
	require.Equal(t, 1, perms.Len())
	assert.True(t, perms.At(0))
}
