package servermain

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/diskquota"
)

// TestGrainCreationAssignsProjectQuota covers R1's creation path: when the
// grains filesystem supports project quotas, creating a grain allocates a
// project id in its row and invokes the launcher's assign-project helper on
// its sandbox directory; on a filesystem without project quotas neither
// happens and the grain is still created.
func TestGrainCreationAssignsProjectQuota(t *testing.T) {
	db := openTestDB(t)
	overrideDataDirs(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: types.DevCredential, ScopedID: "alice"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, cred)

	view := &fakeMainView{permissionNames: []string{"read", "write"}}
	fakeContainerFactories(t, srv, view)

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddPackage(database.Package{
		ID:       "pkg_alice",
		AppID:    "app1",
		Owner:    "id_alice",
		Manifest: testManifest(t, 1),
	}))
	dbPkg, _, err := tx.PackageByID("pkg_alice")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	createGrain := func() string {
		ctrl := external.Package_Controller_ServerToClient(pkgController{
			visitorSessionImpl: testUserSession(srv, store, cred).visitor,
			pkg:                dbPkg,
		})
		defer ctrl.Release()
		fut, rel := ctrl.Create(context.Background(),
			func(p external.Package_Controller_create_Params) error {
				p.SetActionIndex(0)
				return p.SetTitle("Quota grain")
			})
		defer rel()
		res, err := fut.Struct()
		require.NoError(t, err)
		id, err := res.Id()
		require.NoError(t, err)
		return id
	}

	// Without project quotas: no project id, no helper call, grain exists.
	id := createGrain()
	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err := tx.GrainDisk(types.GrainID(id))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Zero(t, rec.ProjectID, "no project id without project-quota support")

	// With project quotas: the id is allocated in the row and the helper is
	// invoked recursively on the new sandbox directory with the default quota.
	oldAvailable := projectQuotaAvailable
	projectQuotaAvailable = func(string) bool { return true }
	t.Cleanup(func() { projectQuotaAvailable = oldAvailable })
	type applied struct {
		dir       string
		projid    uint32
		quota     string
		recursive bool
	}
	var calls []applied
	oldApply := applyProjectQuota
	applyProjectQuota = func(dir string, projid uint32, quota string, recursive bool) error {
		calls = append(calls, applied{dir, projid, quota, recursive})
		return nil
	}
	t.Cleanup(func() { applyProjectQuota = oldApply })

	id = createGrain()
	tx, err = db.Begin()
	require.NoError(t, err)
	rec, err = tx.GrainDisk(types.GrainID(id))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, int64(1), rec.ProjectID, "the first grain gets project id 1")
	require.Len(t, calls, 1)
	assert.Equal(t, filepath.Join(grainsDir, id, "sandbox"), calls[0].dir)
	assert.Equal(t, uint32(1), calls[0].projid)
	assert.Equal(t, diskquota.DefaultQuotaBytes, calls[0].quota)
	assert.True(t, calls[0].recursive, "first assignment must tag the whole tree")
}
