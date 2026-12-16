package servermain

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
)

// seedResourcesGrain seeds a global package (appId "app-<pkg>") and one grain
// owned by the admin account "id_root".
func seedResourcesGrain(t *testing.T, db database.DB, pkgID types.ID[database.Package], grainID types.GrainID, title string) {
	t.Helper()
	seedPackage(t, db, "", pkgID)
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: grainID,
		PkgID:   pkgID,
		OwnerID: "id_root",
		Title:   title,
	}))
	require.NoError(t, tx.Commit())
}

// writeFakeGrainCgroup writes the required and optional cgroup files for
// grainID under cgroup.BasePath.
func writeFakeGrainCgroup(t *testing.T, grainID types.GrainID, files map[string]string) {
	t.Helper()
	dir := filepath.Join(cgroup.BasePath, string(grainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
}

func markGrainRunning(srv *server, grainID types.GrainID) {
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID[grainID] = container.NewTestContainer(capnp.Client{})
	})
}

// TestAdminResourcesPageShowsServerAndGrains covers M9-04 R2/R3: the page
// shows the server snapshot, the sampled grain with its app id and memory
// numbers, totals, by-app grouping, is read-only (no audit rows), and refuses
// a non-admin.
func TestAdminResourcesPageShowsServerAndGrains(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "tempest")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	seedResourcesGrain(t, db, "pkg_res", "abcdefghijklmnopqrstuv", "Resume")
	writeFakeGrainCgroup(t, "abcdefghijklmnopqrstuv", map[string]string{
		"memory.current": "2097152\n", // 2.0 MiB
		"memory.max":     "1073741824\n",
		"memory.peak":    "4194304\n", // 4.0 MiB
		"memory.stat":    "anon 1000\nfile 2000\n",
		"memory.events":  "max 1\noom_kill 2\n",
		"cpu.max":        "max 100000\n",
		"cpu.stat":       "usage_usec 1000\n",
		"pids.current":   "1\n",
		"pids.max":       "64\n",
	})
	markGrainRunning(srv, "abcdefghijklmnopqrstuv")
	srv.sampleResourcesOnce()

	rec := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()

	assert.Contains(t, body, "Server and grain resource usage")
	assert.Contains(t, body, "Process RSS", "server summary must be shown")
	assert.Contains(t, body, "Resume", "grain title must be shown")
	assert.Contains(t, body, "abcdefghijklmnopqrstuv", "grain id must be shown")
	assert.Contains(t, body, "app-pkg_res", "app id must be shown")
	assert.Contains(t, body, "2.0 MiB", "current memory must be formatted")
	assert.Contains(t, body, "4.0 MiB", "peak memory must be shown")
	grainSection, _, ok := strings.Cut(body, "By app")
	require.True(t, ok, "the page must have a by-app section")
	assert.Contains(t, grainSection, "<td>2.0 MiB</td>", "the grain row's current cell must carry the latest sample")
	assert.Contains(t, grainSection, "<td>4.0 MiB</td>", "the grain row's peak cell must carry the history peak")
	assert.Contains(t, body, "charged cgroup memory, not host RSS",
		"totals must be labelled as cgroup memory")
	assert.Contains(t, body, "2.0 MiB current, 4.0 MiB peak across 1 grain(s).",
		"totals must sum the shown grains")
	assert.Contains(t, body, "By app")
	assert.Contains(t, body, "running")

	assert.Empty(t, auditRows(t, db), "the read-only overview must write no audit rows")

	home := withCookie(t, srv, "GET", "/admin", adminCookie)
	require.Equal(t, http.StatusOK, home.Code)
	assert.Contains(t, home.Body.String(), "/admin/resources",
		"the admin home page must link to the resource overview")

	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec = withCookie(t, srv, "GET", "/admin/resources", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Resume",
		"a non-admin must not see grain titles")
}

// TestAdminResourcesPageNoCgroupDegrades covers R3: a running grain whose
// cgroup directory is unavailable is shown as pending/unavailable and the page
// still renders 200 without panicking.
func TestAdminResourcesPageNoCgroupDegrades(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "no-such-cgroup-v2")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	seedResourcesGrain(t, db, "pkg_nocg", "ABCDEFGHIJKLMNOPQRSTUV", "No cgroup")
	markGrainRunning(srv, "ABCDEFGHIJKLMNOPQRSTUV")
	srv.sampleResourcesOnce()

	res := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, res.Code, "body: %s", res.Body.String())
	body := res.Body.String()
	assert.Contains(t, body, "ABCDEFGHIJKLMNOPQRSTUV")
	assert.Contains(t, body, "not yet sampled")
	assert.Contains(t, body, "unavailable")
}

// TestAdminResourcesPageEmpty covers R3: an empty database renders the
// empty-state string with status 200.
func TestAdminResourcesPageEmpty(t *testing.T) {
	_, srv, adminCookie := newAdminServer(t)

	rec := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "No grains have been sampled yet")
}

// TestAdminResourcesPageRequiresAdmin covers R5: the page is admin-only for
// both visitors and user-role accounts.
func TestAdminResourcesPageRequiresAdmin(t *testing.T) {
	db, srv, _ := newAdminServer(t)

	visitorCookie, _ := loginDev(t, srv, "visitor", "")
	addTestAccountWithRole(t, db, "id_carol", types.RoleUser, devCred("carol"))
	userCookie, _ := loginDev(t, srv, "carol", "")

	for name, cookie := range map[string]*http.Cookie{
		"visitor": visitorCookie,
		"user":    userCookie,
	} {
		rec := withCookie(t, srv, "GET", "/admin/resources", cookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s GET /admin/resources", name)
	}
}
