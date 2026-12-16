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
	"zenhack.net/go/tempest/internal/server/resourcemon"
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

// writeFakeProcEntry writes a fake /proc/<pid> directory under root for the
// M9-05 process breakdown tests.
func writeFakeProcEntry(t *testing.T, root, pid string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
}

// useFakeProcRoot points resourcemon.ProcRoot at a temporary proc tree.
func useFakeProcRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "proc")
	old := resourcemon.ProcRoot
	resourcemon.ProcRoot = root
	t.Cleanup(func() { resourcemon.ProcRoot = old })
	return root
}

// TestAdminGrainResourcesPage covers M9-05 R2/R3: the admin page renders the
// grain title/app/owner, latest memory sample, process rows with escaped
// command lines, PSS/RSS totals, links back, the resources page links to it,
// and the page writes no audit rows.
func TestAdminGrainResourcesPage(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "tempest")
	t.Cleanup(func() { cgroup.BasePath = oldBase })
	procRoot := useFakeProcRoot(t)

	seedResourcesGrain(t, db, "pkg_res", "abcdefghijklmnopqrstuv", "Resume")
	writeFakeGrainCgroup(t, "abcdefghijklmnopqrstuv", map[string]string{
		"memory.current": "2097152\n", // 2.0 MiB
		"memory.max":     "1073741824\n",
		"memory.peak":    "4194304\n", // 4.0 MiB
		"memory.stat":    "anon 1000\nfile 2000\n",
		"memory.events":  "max 1\noom_kill 2\n",
		"cpu.max":        "max 100000\n",
		"cpu.stat":       "usage_usec 1000\n",
		"pids.current":   "2\n",
		"pids.max":       "64\n",
		"cgroup.procs":   "101\n102\n",
	})
	writeFakeProcEntry(t, procRoot, "101", map[string]string{
		"comm":    "app\n",
		"cmdline": "app\x00--serve\x00",
		"smaps_rollup": "Rss: 900 kB\nPss: 400 kB\n" +
			"Private_Clean: 50 kB\nPrivate_Dirty: 50 kB\n",
	})
	writeFakeProcEntry(t, procRoot, "102", map[string]string{
		"comm":    "bridge\n",
		"cmdline": "bridge\x00<script>\x00",
		"smaps_rollup": "Rss: 100 kB\nPss: 600 kB\n" +
			"Private_Clean: 0 kB\nPrivate_Dirty: 0 kB\n",
	})
	markGrainRunning(srv, "abcdefghijklmnopqrstuv")
	srv.sampleResourcesOnce()

	rec := withCookie(t, srv, "GET", "/admin/grains/abcdefghijklmnopqrstuv/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()

	assert.Contains(t, body, "Resume", "grain title must be shown")
	assert.Contains(t, body, "abcdefghijklmnopqrstuv", "grain id must be shown")
	assert.Contains(t, body, "app-pkg_res", "app id must be shown")
	assert.Contains(t, body, "id_root", "owner must be shown")
	assert.Contains(t, body, "Latest memory sample")
	assert.Contains(t, body, "2.0 MiB", "latest current memory must be shown")
	assert.Contains(t, body, "4.0 MiB", "history peak must be shown")
	assert.Contains(t, body, "Processes")
	assert.Contains(t, body, "<td>101</td>", "pid cell must be shown")
	assert.Contains(t, body, "app --serve", "command line must be shown")
	// PSS descending: bridge (600 KiB) before app (400 KiB).
	pssBridge := strings.Index(body, "bridge &lt;script&gt;")
	pssApp := strings.Index(body, "app --serve")
	require.GreaterOrEqual(t, pssBridge, 0, "bridge command must be escaped, not raw HTML")
	require.GreaterOrEqual(t, pssApp, 0)
	assert.Less(t, pssBridge, pssApp, "higher-PSS process must render first")
	assert.Contains(t, body, "bridge &lt;script&gt;", "untrusted command must be HTML-escaped")
	assert.NotContains(t, body, "<script>", "raw command markup must never reach the page")
	assert.Contains(t, body, "600 KiB", "process PSS must be formatted")
	assert.Contains(t, body, "400 KiB", "process PSS must be formatted")
	assert.Contains(t, body, "1000 KiB", "summed PSS/RSS totals must be shown")
	assert.Contains(t, body, "href=\"/admin/resources\"")
	assert.Contains(t, body, "href=\"/admin/grains\"")

	assert.Empty(t, auditRows(t, db), "the read-only diagnostic must write no audit rows")

	// /admin/resources links each grain row to the breakdown page.
	overview := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, overview.Code)
	assert.Contains(t, overview.Body.String(),
		"href=\"/admin/grains/abcdefghijklmnopqrstuv/resources\"",
		"the resources page must link to the per-grain breakdown")

	// Unknown (but well-formed) grain is 404; an invalid id is also refused
	// safely without touching the filesystem.
	for _, id := range []string{"ZZZZZZZZZZZZZZZZZZZZZZ", "not-a-grain"} {
		found := withCookie(t, srv, "GET", "/admin/grains/"+id+"/resources", adminCookie)
		assert.Equal(t, http.StatusNotFound, found.Code, "GET unknown/invalid grain %q", id)
	}
}

// TestAdminGrainResourcesPageRequiresAdmin covers R2/R3: only admins may view
// the per-grain process breakdown.
func TestAdminGrainResourcesPageRequiresAdmin(t *testing.T) {
	db, srv, _ := newAdminServer(t)
	overrideDataDirs(t)
	seedResourcesGrain(t, db, "pkg_res", "abcdefghijklmnopqrstuv", "Resume")

	visitorCookie, _ := loginDev(t, srv, "visitor", "")
	addTestAccountWithRole(t, db, "id_dave", types.RoleUser, devCred("dave"))
	userCookie, _ := loginDev(t, srv, "dave", "")

	for name, cookie := range map[string]*http.Cookie{
		"visitor": visitorCookie,
		"user":    userCookie,
	} {
		rec := withCookie(t, srv, "GET", "/admin/grains/abcdefghijklmnopqrstuv/resources", cookie)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s GET grain resources", name)
		assert.NotContains(t, rec.Body.String(), "Resume",
			"%s must not see the grain title", name)
	}
}

// TestAdminGrainResourcesPageNoCgroup covers R3's graceful degradation: with
// no cgroup directory the page still renders 200 and shows the unavailable
// and no-sample wording instead of process rows.
func TestAdminGrainResourcesPageNoCgroup(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "no-such-cgroup-v2")
	t.Cleanup(func() { cgroup.BasePath = oldBase })
	useFakeProcRoot(t)

	seedResourcesGrain(t, db, "pkg_nocg", "ABCDEFGHIJKLMNOPQRSTUV", "No cgroup")

	rec := withCookie(t, srv, "GET", "/admin/grains/ABCDEFGHIJKLMNOPQRSTUV/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "No cgroup")
	assert.Contains(t, body, "cgroup unavailable")
	assert.Contains(t, body, "No memory sample has been recorded")
	assert.NotContains(t, body, "<td>", "no process rows should be rendered without a cgroup")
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
