package servermain

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/session"
)

const limitsTestGrainID = types.GrainID("abcdefghijklmnopqrstuv") // 22 chars

type mapLimitSettings map[string]string

func (m mapLimitSettings) GetString(name string) string { return m[name] }

func srvLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestResolveGrainLimits covers M6-05a R1/R4/R6: schema defaults, server
// settings, per-grain overrides, and malformed values falling back rather
// than failing the start.
func TestResolveGrainLimits(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, limitsTestGrainID, "id_alice")
	require.NoError(t, tx.Commit())

	// No settings source, no overrides: the schema defaults win.
	lim := resolveGrainLimits(db, nil, limitsTestGrainID, srvLogger(t))
	assert.Equal(t, cgroup.Limits{
		MemoryMax: "2147483648", CPUMax: "50000 100000", PidsMax: "512",
	}, lim)

	// Server settings override the defaults.
	src := mapLimitSettings{
		"MEMORY_MAX": "1073741824",
		"CPU_MAX":    "25000 100000",
		"PIDS_MAX":   "256",
	}
	lim = resolveGrainLimits(db, src, limitsTestGrainID, srvLogger(t))
	assert.Equal(t, cgroup.Limits{
		MemoryMax: "1073741824", CPUMax: "25000 100000", PidsMax: "256",
	}, lim)

	// Per-grain overrides win over server settings; PIDs has no override.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainLimits(limitsTestGrainID, "536870912", "100000 100000"))
	require.NoError(t, tx.Commit())
	lim = resolveGrainLimits(db, src, limitsTestGrainID, srvLogger(t))
	assert.Equal(t, cgroup.Limits{
		MemoryMax: "536870912", CPUMax: "100000 100000", PidsMax: "256",
	}, lim)

	// Malformed settings and overrides are ignored individually.
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainLimits(limitsTestGrainID, "not-bytes", "also bad"))
	require.NoError(t, tx.Commit())
	lim = resolveGrainLimits(db, mapLimitSettings{
		"MEMORY_MAX": "nope", "CPU_MAX": "a b", "PIDS_MAX": "zero",
	}, limitsTestGrainID, srvLogger(t))
	assert.Equal(t, cgroup.DefaultLimits(), lim)
}

// TestGetUsage covers M6-05a R5 server side: with no cgroup the response
// carries the effective configured limits and Available=false; with cgroup
// files it carries live counters and the cgroup's own limits; a non-owner is
// refused.
func TestGetUsage(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, limitsTestGrainID, "id_alice")
	cred := addTestCredential(t, tx, "id_alice")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "tempest")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	ctrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: limitsTestGrainID,
		Session: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		DB:      db,
		Server:  srv,
	})
	t.Cleanup(ctrl.Release)
	getUsageVals := func(c external.UiView_Controller) (available bool, memCur, memMax, cpuUsec, cpuQuota, cpuPeriod, pidsCur, pidsMax uint64) {
		fut, rel := c.GetUsage(context.Background(), nil)
		defer rel()
		res, err := fut.Struct()
		require.NoError(t, err)
		u, err := res.Usage()
		require.NoError(t, err)
		return u.Available(), u.MemoryCurrent(), u.MemoryMax(), u.CpuUsageUsec(),
			u.CpuMaxQuota(), u.CpuMaxPeriod(), u.PidsCurrent(), u.PidsMax()
	}
	type memDetails struct {
		peak, anon, file, kernel, slab, sock, shmem      uint64
		evHigh, evMax, evOOM, evOOMKill, sampledAtMillis uint64
	}
	getMemDetails := func(c external.UiView_Controller) memDetails {
		fut, rel := c.GetUsage(context.Background(), nil)
		defer rel()
		res, err := fut.Struct()
		require.NoError(t, err)
		u, err := res.Usage()
		require.NoError(t, err)
		return memDetails{
			peak: u.MemoryPeak(), anon: u.MemoryAnon(), file: u.MemoryFile(),
			kernel: u.MemoryKernel(), slab: u.MemorySlab(), sock: u.MemorySock(),
			shmem: u.MemoryShmem(), evHigh: u.MemoryEventsHigh(),
			evMax: u.MemoryEventsMax(), evOOM: u.MemoryEventsOom(),
			evOOMKill: u.MemoryEventsOomKill(), sampledAtMillis: u.SampledAtMillis(),
		}
	}

	// No cgroup directory: unavailable, configured limits shown, and the
	// M9-02 memory details are all zero (nothing was sampled).
	avail, memCur, memMax, cpuUsec, cpuQuota, cpuPeriod, pidsCur, pidsMax := getUsageVals(ctrl)
	assert.False(t, avail)
	assert.Zero(t, memCur)
	assert.Equal(t, uint64(2147483648), memMax)
	assert.Zero(t, cpuUsec)
	assert.Equal(t, uint64(50000), cpuQuota)
	assert.Equal(t, uint64(100000), cpuPeriod)
	assert.Zero(t, pidsCur)
	assert.Equal(t, uint64(512), pidsMax)
	assert.Zero(t, getMemDetails(ctrl), "unavailable usage must leave the memory details zero")

	// A live cgroup directory supplies the counters and its own limits.
	dir := filepath.Join(cgroup.BasePath, string(limitsTestGrainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range map[string]string{
		"memory.current": "2097152\n",
		"memory.max":     "536870912\n",
		"cpu.max":        "100000 100000\n",
		"cpu.stat":       "usage_usec 5000000\n",
		"pids.current":   "3\n",
		"pids.max":       "128\n",
		"memory.peak":    "4194304\n",
		"memory.stat":    "anon 1000\nfile 2000\nkernel 300\nslab 150\nsock 50\nshmem 25\n",
		"memory.events":  "high 2\nmax 1\noom 1\noom_kill 3\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	avail, memCur, memMax, cpuUsec, cpuQuota, cpuPeriod, pidsCur, pidsMax = getUsageVals(ctrl)
	assert.True(t, avail)
	assert.Equal(t, uint64(2097152), memCur)
	assert.Equal(t, uint64(536870912), memMax)
	assert.Equal(t, uint64(5000000), cpuUsec)
	assert.Equal(t, uint64(100000), cpuQuota)
	assert.Equal(t, uint64(100000), cpuPeriod)
	assert.Equal(t, uint64(3), pidsCur)
	assert.Equal(t, uint64(128), pidsMax)
	details := getMemDetails(ctrl)
	assert.Equal(t, uint64(4194304), details.peak)
	assert.Equal(t, uint64(1000), details.anon)
	assert.Equal(t, uint64(2000), details.file)
	assert.Equal(t, uint64(300), details.kernel)
	assert.Equal(t, uint64(150), details.slab)
	assert.Equal(t, uint64(50), details.sock)
	assert.Equal(t, uint64(25), details.shmem)
	assert.Equal(t, uint64(2), details.evHigh)
	assert.Equal(t, uint64(1), details.evMax)
	assert.Equal(t, uint64(1), details.evOOM)
	assert.Equal(t, uint64(3), details.evOOMKill)
	assert.NotZero(t, details.sampledAtMillis, "a live sample carries its timestamp")

	// Another user cannot read this grain's usage.
	bobCtrl := external.UiView_Controller_ServerToClient(uiViewControllerImpl{
		GrainID: limitsTestGrainID,
		Session: session.UserSession{Credential: bobCred, SessionID: []byte("sid2")},
		DB:      db,
		Server:  srv,
	})
	t.Cleanup(bobCtrl.Release)
	bobFut, bobRel := bobCtrl.GetUsage(context.Background(), nil)
	defer bobRel()
	_, err = bobFut.Struct()
	assert.Error(t, err, "a non-owner must be refused GetUsage")
}

// TestAdminGrainLimitsPageAndSave covers M6-05a R4 through the admin UI: the
// page lists grains and defaults, a save stores the override and audits it,
// a blank save clears it back to NULL, an invalid value is refused without a
// write or audit row, and a non-admin gets 403.
func TestAdminGrainLimitsPageAndSave(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)

	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestGrain(t, tx, "grain_page", "id_alice")
	require.NoError(t, tx.Commit())

	// A user is refused on both routes.
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec := withCookie(t, srv, "GET", "/admin/grains", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"memoryMax": {"1073741824"}}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = withCookie(t, srv, "GET", "/admin/grains", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "grain_page")
	assert.Contains(t, body, "/admin/grains/grain_page/limits")
	assert.Contains(t, body, "2147483648")

	// Save an override.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"memoryMax": {"1073741824"}, "cpuMax": {"25000 100000"}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	mem, cpu, err := tx.GrainLimits("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "1073741824", mem)
	assert.Equal(t, "25000 100000", cpu)
	rows := auditRows(t, db)
	require.Len(t, rows, 1)
	assert.Equal(t, auditActionGrainLimits, rows[0].Action)
	assert.Equal(t, "grain_page", rows[0].Target)

	// A malformed value is refused before any write or audit.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"memoryMax": {"not-a-number"}}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	tx, err = db.Begin()
	require.NoError(t, err)
	mem, _, err = tx.GrainLimits("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, "1073741824", mem, "invalid save must not change the override")
	assert.Len(t, auditRows(t, db), 1)

	// A blank save clears the override (NULL -> server default).
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"memoryMax": {""}, "cpuMax": {""}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	tx, err = db.Begin()
	require.NoError(t, err)
	mem, cpu, err = tx.GrainLimits("grain_page")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Empty(t, mem)
	assert.Empty(t, cpu)
	assert.Len(t, auditRows(t, db), 2)

	// Saving identical values writes no extra audit row.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/grain_page/limits",
		url.Values{"memoryMax": {""}, "cpuMax": {""}}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Len(t, auditRows(t, db), 2)

	// An unknown grain is 404.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/no_such_grain/limits",
		url.Values{"memoryMax": {"1024"}}, adminCookie))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestNoCgroupV2Degrades covers R6 at the server seam: with no cgroup v2
// directory present, GetUsage succeeds with Available=false and the effective
// configured limits instead of returning an error.
func TestNoCgroupV2Degrades(t *testing.T) {
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	alice := ownerTestGrain(t, tx)
	cred := addTestCredential(t, tx, alice)
	require.NoError(t, tx.Commit())
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "no-such-cgroup-v2")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	ctrl := external.UiView_Controller_ServerToClient(restartController(t, db, srv, cred))
	t.Cleanup(ctrl.Release)
	fut, rel := ctrl.GetUsage(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err, "a missing cgroup must degrade, not fail")
	u, err := res.Usage()
	require.NoError(t, err)
	assert.False(t, u.Available())
}
