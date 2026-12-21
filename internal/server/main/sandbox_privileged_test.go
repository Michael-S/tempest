//go:build linux

package servermain

// Tests that the sandbox really drops privilege. These are the only tests in
// the suite that start a real sandbox: they need tempest-sandbox-launcher
// installed (with its cap_sys_admin file capability) and writable package and
// grain directories, so they are skipped unless TEMPEST_PRIVILEGED_TESTS=1.
//
// What "drops privilege" means here is specific to c/sandbox-launcher.c: it
// never calls setuid(), so the grain runs as the same uid as the server. The
// properties that actually matter, and that these tests assert, are: no
// surviving capabilities, NoNewPrivs set, seccomp installed, no inherited
// environment, a read-only root with a writable /var, and a private pid
// namespace.
//
// The sandbox does not mount a procfs (the launcher only bind-mounts the host's
// /proc/cpuinfo), so kernel facts are read from the host side of
// /proc/<grain-pid>; the app probe reports only what the app itself can see.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/capnp/external"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

const privilegedEnvVar = "TEMPEST_PRIVILEGED_TESTS"

// launcherPath is where `make install` puts the launcher: through the latest
// release symlink.
var launcherPath = config.Prefix + "/latest/tempest-sandbox-launcher"

// manifestEnv mirrors the environ of the test app's start command in
// cmd/test-app/sandstorm-pkgdef.capnp. The grain agent execs the app with
// exactly this environment, so nothing from the server's environment may leak
// in. Update both files together.
var manifestEnv = []string{
	"PATH=/usr/local/bin:/usr/bin:/bin",
	"SANDSTORM=1",
}

// bridgeEnv is added by sandstorm-http-bridge for the app it launches, so that
// the app's outbound HTTP goes through the bridge
// (src/sandstorm/sandstorm-http-bridge.c++, PROXY_PORT).
var bridgeEnv = []string{
	"http_proxy=http://127.0.0.1:15239/",
	"HTTP_PROXY=http://127.0.0.1:15239/",
	"no_proxy=localhost,127.0.0.1",
}

// envKeys returns the variable names of a KEY=VALUE list.
func envKeys(env []string) map[string]bool {
	ret := make(map[string]bool, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok {
			ret[k] = true
		}
	}
	return ret
}

// probeJSON mirrors the /sandbox-probe response of cmd/test-app.
type probeJSON struct {
	UID            int      `json:"uid"`
	GID            int      `json:"gid"`
	PID            int      `json:"pid"`
	Cwd            string   `json:"cwd"`
	Env            []string `json:"env"`
	ProcSelfStatus bool     `json:"procSelfStatus"`
}

// fsJSON mirrors the /sandbox-fs response of cmd/test-app.
type fsJSON struct {
	RootWritable    bool     `json:"rootWritable"`
	RootError       string   `json:"rootError"`
	TmpWritable     bool     `json:"tmpWritable"`
	TmpError        string   `json:"tmpError"`
	VarWritable     bool     `json:"varWritable"`
	VarError        string   `json:"varError"`
	CpuInfoReadable bool     `json:"cpuinfoReadable"`
	CpuInfoError    string   `json:"cpuinfoError"`
	ProcEntries     []string `json:"procEntries"`
}

// requireSandboxEnvironment skips unless this process can start a real
// sandbox. Skipping is reserved for "this machine cannot run the sandbox at
// all"; once the preconditions are met, failures are failures.
func requireSandboxEnvironment(t *testing.T) {
	t.Helper()
	if os.Getenv(privilegedEnvVar) != "1" {
		t.Skipf("set %s=1 to run the sandbox tests: they start a real sandbox and "+
			"need an installed launcher (root or cap_sys_admin) and writable "+
			"package and grain directories", privilegedEnvVar)
	}
	fi, err := os.Stat(launcherPath)
	if err != nil {
		t.Skipf("sandbox launcher is not installed at %s (%v); run `make install`",
			launcherPath, err)
	}
	if fi.Mode()&0o111 == 0 {
		t.Skipf("sandbox launcher at %s is not executable", launcherPath)
	}
	if os.Geteuid() != 0 && !hasCapSysAdmin(t, launcherPath) {
		t.Skipf("%s has no cap_sys_admin file capability and this process is "+
			"unprivileged (euid %d), so it cannot create namespaces or mounts; "+
			"`make install` sets the capability, or run the suite as root",
			launcherPath, os.Geteuid())
	}
	for _, dir := range []string{config.TempDir, config.PackagesDir, config.GrainsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Skipf("cannot use state directory %s: %v", dir, err)
		}
	}
	if fi, err := os.Stat(config.ChrootMnt); err != nil || !fi.IsDir() {
		t.Skipf("sandbox mount point %s is missing; `make install` creates it",
			config.ChrootMnt)
	}
}

// hasCapSysAdmin reports whether path carries CAP_SYS_ADMIN in its file
// capabilities. That is how an unprivileged server gets to set up the
// sandbox's namespaces and mounts.
func hasCapSysAdmin(t *testing.T, path string) bool {
	t.Helper()
	buf := make([]byte, 24)
	n, err := unix.Getxattr(path, "security.capability", buf)
	if err != nil {
		t.Logf("reading file capabilities of %s: %v", path, err)
		return false
	}
	if n < 8 {
		return false
	}
	// struct vfs_cap_data { u32 magic_etc; { u32 permitted; u32 inheritable; } data[2]; }
	// The revision sits in the top byte; the first word of data[0] is identical
	// in revisions 1 through 3.
	switch buf[3] {
	case 1, 2, 3:
	default:
		t.Logf("unrecognized capability revision 0x%02x on %s", buf[3], path)
		return false
	}
	const capSysAdmin = 21
	permitted := binary.LittleEndian.Uint32(buf[4:8])
	return permitted&(1<<capSysAdmin) != 0
}

// sandboxFixture is a grain running in a real sandbox, reachable through a
// real WebSession.
type sandboxFixture struct {
	srv      *server
	session  websession.WebSession
	grainID  types.GrainID
	pid      int // host-visible pid of the grain's init (what the launcher prints)
	agentPid int // host-visible pid of the grain agent, the init's only child
	ctr      container.Container
}

// agentPidOf returns the host pid of the grain agent. The launcher's reaper
// forks exactly once; that child execs tempest-grain-agent, which in turn
// starts the app. The agent is the process that must have no capabilities and
// no inherited environment, so it is the interesting one to inspect.
func agentPidOf(t *testing.T, initPid int) int {
	t.Helper()
	path := fmt.Sprintf("/proc/%d/task/%d/children", initPid, initPid)
	data, err := os.ReadFile(path)
	require.NoError(t, err, "reading %s", path)
	pids := strings.Fields(string(data))
	require.Len(t, pids, 1,
		"the sandbox's init must have exactly one child (the grain agent); got %q",
		string(data))
	pid, err := strconv.Atoi(pids[0])
	require.NoError(t, err)
	return pid
}

// startSandbox installs _build/test-app.spk into the real package directory,
// creates a grain (which starts the real launcher, with no container factory
// stub), and opens a session on it.
func startSandbox(t *testing.T) *sandboxFixture {
	t.Helper()
	spkPath := testAppSPK(t)
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	cred := types.Credential{Type: "dev", ScopedID: "sandbox-probe"}
	addTestAccountWithRole(t, db, "id_sandbox", types.RoleUser, cred)
	us := testUserSession(srv, store, cred)

	// The launcher's paths are compiled in, so the package has to land in the
	// real directory for the image to be mounted. Remove only directories this
	// test added.
	before := dirNames(t, packagesDir)
	pkgID := installTestApp(t, us, spkPath)
	t.Cleanup(func() {
		for name := range dirNames(t, packagesDir) {
			if !before[name] {
				assert.NoError(t, os.RemoveAll(filepath.Join(packagesDir, name)))
			}
		}
	})

	tx, err := db.Begin()
	require.NoError(t, err)
	dbPkg, ready, err := tx.PackageByID(types.ID[database.Package](pkgID))
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	require.True(t, ready, "installed package must be ready")

	ctrl := external.Package_Controller_ServerToClient(pkgController{
		visitorSessionImpl: us.visitor,
		pkg:                dbPkg,
	})
	defer ctrl.Release()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	createFut, rel := ctrl.Create(ctx, func(p external.Package_Controller_create_Params) error {
		if err := p.SetTitle("sandbox probe"); err != nil {
			return err
		}
		p.SetActionIndex(0)
		return nil
	})
	defer rel()
	createRes, err := createFut.Struct()
	require.NoError(t, err, "creating the grain starts the real sandbox; "+
		"launcher output on stderr explains a failure to set up namespaces")
	grainIDStr, err := createRes.Id()
	require.NoError(t, err)
	grainID := types.GrainID(grainIDStr)

	var ctr container.Container
	srv.state.With(func(st *serverState) {
		ctr = st.containers.containersByGrainID[grainID]
	})
	require.NotZero(t, ctr.Pid(),
		"the container set has no started sandbox for grain %s", grainID)

	// LIFO: the session is released, then the sandbox is killed, and only then
	// is the grain directory removed.
	t.Cleanup(func() {
		assert.NoError(t, os.RemoveAll(filepath.Join(grainsDir, string(grainID))))
	})
	t.Cleanup(func() {
		ctr.Kill()
		ctr.Wait()
	})

	ws, err := srv.getWebSession(
		context.Background(),
		webSessionParams{BasePath: "http://ui-sandbox.example.com", UserAgent: "sandbox-test"},
		session.GrainSession{
			GrainID:   grainID,
			SessionID: []byte("sid"),
			AccountID: "id_sandbox",
		},
	)
	require.NoError(t, err)
	t.Cleanup(ws.Release)

	return &sandboxFixture{
		srv:      srv,
		session:  ws,
		grainID:  grainID,
		pid:      ctr.Pid(),
		agentPid: agentPidOf(t, ctr.Pid()),
		ctr:      ctr,
	}
}

// dirNames returns the set of entry names in dir.
func dirNames(t *testing.T, dir string) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	ret := make(map[string]bool, len(entries))
	for _, e := range entries {
		ret[e.Name()] = true
	}
	return ret
}

// getJSON asks the app for path through a real WebSession and decodes the
// response. The app is started lazily by sandstorm-http-bridge on the first
// request, so transient failures before it listens are retried.
func (f *sandboxFixture) getJSON(t *testing.T, path string, into any) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		ServeApp(f.session, rec, req, "example.com")
		if rec.Code == http.StatusOK {
			body := rec.Body.Bytes()
			require.NoError(t, json.Unmarshal(body, into),
				"decoding %s response %q", path, string(body))
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s never succeeded; last response was %d %q",
				path, rec.Code, rec.Body.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// procStatus reads /proc/<pid>/status on the host into a field map and returns
// the raw text for failure messages.
func procStatus(t *testing.T, pid int) (map[string]string, string) {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	require.NoError(t, err, "the grain must be visible from the host's /proc")
	fields := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			fields[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return fields, string(data)
}

// TestSandboxDropsPrivileges asserts the privilege state of a running grain:
// same uid/gid as the server (the launcher never setuid's), no capabilities,
// NoNewPrivs set, seccomp installed, and only the manifest's environment.
func TestSandboxDropsPrivileges(t *testing.T) {
	requireSandboxEnvironment(t)
	f := startSandbox(t)

	var probe probeJSON
	f.getJSON(t, "/sandbox-probe", &probe)
	status, raw := procStatus(t, f.agentPid)
	initStatus, initRaw := procStatus(t, f.pid)

	assert.Equal(t, os.Geteuid(), probe.UID,
		"the app must run as the server's uid; raw /proc/%d/status:\n%s", f.agentPid, raw)
	assert.Equal(t, os.Getegid(), probe.GID,
		"the app must run as the server's gid; raw /proc/%d/status:\n%s", f.agentPid, raw)

	// The launcher clears the ambient set and then zeroes its own capability
	// sets before exec'ing the agent, so nothing it was started with (as root,
	// or via the CAP_SYS_ADMIN file capability `make install` sets) may reach
	// the grain.
	amb, err := strconv.ParseUint(status["CapAmb"], 16, 64)
	require.NoError(t, err, "CapAmb is not hexadecimal; raw status:\n%s", raw)
	assert.Zero(t, amb, "the ambient capability set must be empty; raw status:\n%s", raw)

	// The agent is the process the launcher execs after installing the
	// seccomp filter; it must not inherit the launcher's capabilities
	// (CAP_SYS_ADMIN/CAP_NET_ADMIN/CAP_MKNOD, or root's full set).
	for _, key := range []string{"CapEff", "CapPrm"} {
		got, err := strconv.ParseUint(status[key], 16, 64)
		require.NoError(t, err, "%s is not hexadecimal; raw status:\n%s", key, raw)
		assert.Zero(t, got,
			"%s must be empty in the grain agent; raw status:\n%s", key, raw)
	}
	// The init that reaps the grain never execs, so the launcher has to drop
	// its capabilities explicitly; otherwise CAP_SYS_ADMIN stays reachable
	// inside the sandbox.
	for _, key := range []string{"CapEff", "CapPrm"} {
		got, err := strconv.ParseUint(initStatus[key], 16, 64)
		require.NoError(t, err, "%s is not hexadecimal; raw status:\n%s", key, initRaw)
		assert.Zero(t, got,
			"%s must be empty in the sandbox's init; raw status:\n%s", key, initRaw)
	}
	assert.Equal(t, "1", status["NoNewPrivs"],
		"PR_SET_NO_NEW_PRIVS must survive exec; raw status:\n%s", raw)
	assert.Equal(t, "2", status["Seccomp"],
		"the seccomp filter must be installed (mode 2); raw status:\n%s", raw)

	// The app sees the manifest's environment plus the vars the bridge adds
	// for itself, and nothing inherited from the server: an inherited
	// variable (TEMPEST_PRIVILEGED_TESTS, HOME, a proxy nobody set, ...) would
	// be an ambient-state leak into the sandbox.
	gotEnv := envKeys(probe.Env)
	allowed := envKeys(append(append([]string{}, manifestEnv...), bridgeEnv...))
	for _, kv := range manifestEnv {
		assert.Contains(t, probe.Env, kv,
			"the app must see the manifest's %q; got %v", kv, probe.Env)
	}
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || allowed[k] {
			continue
		}
		assert.False(t, gotEnv[k],
			"the app must not inherit %s from the server; app env: %v", k, probe.Env)
	}
	assert.Equal(t, "/", probe.Cwd, "the app must start at the sandbox's root")

	// Documents the sandbox's shape rather than asserting it: there is no
	// procfs inside, which is why this test reads kernel facts from the host.
	t.Logf("app sees /proc/self/status: %v", probe.ProcSelfStatus)
}

// TestSandboxFilesystemLayout asserts the mount layout: read-only image,
// writable /tmp and /var, and the host's /proc/cpuinfo.
func TestSandboxFilesystemLayout(t *testing.T) {
	requireSandboxEnvironment(t)
	f := startSandbox(t)

	var fs fsJSON
	f.getJSON(t, "/sandbox-fs", &fs)

	assert.False(t, fs.RootWritable,
		"the package image must be mounted read-only; write error: %q", fs.RootError)
	assert.Contains(t, fs.RootError, "read-only file system",
		"expected a read-only /, got: %q", fs.RootError)
	assert.True(t, fs.TmpWritable,
		"expected a writable tmpfs at /tmp: %q", fs.TmpError)
	assert.True(t, fs.VarWritable,
		"expected the grain's storage at /var: %q", fs.VarError)
	assert.True(t, fs.CpuInfoReadable,
		"expected the host's /proc/cpuinfo to be bind-mounted: %q", fs.CpuInfoError)
}

// TestSandboxPidNamespace asserts the grain is in its own pid namespace and
// that no host processes are visible from inside.
func TestSandboxPidNamespace(t *testing.T) {
	requireSandboxEnvironment(t)
	f := startSandbox(t)

	var probe probeJSON
	f.getJSON(t, "/sandbox-probe", &probe)
	var fs fsJSON
	f.getJSON(t, "/sandbox-fs", &fs)

	status, raw := procStatus(t, f.pid)
	nspid := strings.Fields(status["NSpid"])
	require.GreaterOrEqual(t, len(nspid), 2,
		"the grain's init must be in a nested pid namespace (NSpid missing); "+
			"raw status:\n%s", raw)
	assert.Equal(t, "1", nspid[len(nspid)-1],
		"the grain's init must be pid 1 inside its namespace; raw status:\n%s", raw)

	assert.GreaterOrEqual(t, probe.PID, 1)
	assert.Less(t, probe.PID, 100,
		"the app's pid (%d) must come from the sandbox's pid namespace, not the "+
			"host's (host pid %d)", probe.PID, f.pid)
	assert.NotEqual(t, f.pid, probe.PID,
		"the app must not report the host-visible pid")

	// /proc inside the sandbox holds only the bind-mounted cpuinfo; any
	// numeric entry would be a process (host or grain) leaking through.
	for _, name := range fs.ProcEntries {
		_, err := strconv.Atoi(name)
		assert.Error(t, err,
			"/proc inside the sandbox must expose no processes, found %q", name)
	}
	assert.Contains(t, fs.ProcEntries, "cpuinfo",
		"expected /proc inside the sandbox to hold the bind-mounted cpuinfo, got %v",
		fs.ProcEntries)
}

// requireCgroupV2 is the precise preflight for the M6-05a tests: the sandbox
// must be runnable and the host must expose the cgroup v2 controllers file.
func requireCgroupV2(t *testing.T) {
	t.Helper()
	requireSandboxEnvironment(t)
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Skipf("cgroup v2 is not available on this host (%v): the grain cgroup "+
			"tests need the unified hierarchy mounted read-write", err)
	}
}

func cgroupPath(grainID types.GrainID, file string) string {
	return filepath.Join("/sys/fs/cgroup/tempest", string(grainID), file)
}

func readCgroupFile(t *testing.T, grainID types.GrainID, file string) string {
	t.Helper()
	data, err := os.ReadFile(cgroupPath(grainID, file))
	require.NoError(t, err, "reading %s", cgroupPath(grainID, file))
	return strings.TrimSpace(string(data))
}

// TestCgroupCreatedWithLimits covers M6-05a R1/R3: starting a grain creates
// its cgroup directory with the configured memory, CPU and PID limits and
// the OOM-kill-the-whole-group policy.
func TestCgroupCreatedWithLimits(t *testing.T) {
	requireCgroupV2(t)
	t.Setenv("MEMORY_MAX", "")
	t.Setenv("CPU_MAX", "")
	t.Setenv("PIDS_MAX", "")
	f := startSandbox(t)
	assert.Equal(t, "2147483648", readCgroupFile(t, f.grainID, "memory.max"))
	assert.Equal(t, "50000 100000", readCgroupFile(t, f.grainID, "cpu.max"))
	assert.Equal(t, "512", readCgroupFile(t, f.grainID, "pids.max"))
	assert.Equal(t, "1", readCgroupFile(t, f.grainID, "memory.oom.group"))
	assert.NotEmpty(t, readCgroupFile(t, f.grainID, "cgroup.procs"))
}

// TestCgroupCleanedUpOnExit covers R2: the supervisor removes the grain's
// cgroup directory after the container exits.
func TestCgroupCleanedUpOnExit(t *testing.T) {
	requireCgroupV2(t)
	f := startSandbox(t)
	dir := filepath.Join("/sys/fs/cgroup/tempest", string(f.grainID))
	f.ctr.Kill()
	f.ctr.Wait()
	_, err := os.Stat(dir)
	assert.True(t, os.IsNotExist(err), "the cgroup directory must be removed after exit")
}

// TestMemoryLimitKillsGrain covers R3: an app allocating more than its
// memory.max is killed by the cgroup OOM policy, the server survives, and the
// supervisor reports the oom_kill count it read from memory.events.
func TestMemoryLimitKillsGrain(t *testing.T) {
	requireCgroupV2(t)
	t.Setenv("MEMORY_MAX", "1073741824") // 1 GiB
	f := startSandbox(t)

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodGet,
			"/allocate?bytes=2147483648", nil) // 2 GiB, over the limit
		rec := httptest.NewRecorder()
		ServeApp(f.session, rec, req, "example.com")
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the memory hog request never finished")
	}

	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		f.ctr.Wait()
	}()
	select {
	case <-waitDone:
	case <-time.After(60 * time.Second):
		t.Fatal("the container did not exit after exceeding memory.max")
	}
	assert.Greater(t, f.ctr.CgroupOOMKills(), uint64(0),
		"memory.events must record an oom_kill for the killed grain")
	assert.NoError(t, f.srv.db.Ping(context.Background()),
		"the server database must survive the grain's OOM")
	_, err := os.Stat(filepath.Join("/sys/fs/cgroup/tempest", string(f.grainID)))
	assert.True(t, os.IsNotExist(err), "the cgroup directory must be cleaned up")
}

// TestPidLimit covers R1/R4 for pids.max: a configured PIDS_MAX is written to
// the grain's cgroup and pids.current reports live tasks. (The sandboxed test
// app has no way to fork real processes, so this asserts the limit is in
// force rather than attempting to exhaust it.)
func TestPidLimit(t *testing.T) {
	requireCgroupV2(t)
	t.Setenv("PIDS_MAX", "100")
	f := startSandbox(t)
	assert.Equal(t, "100", readCgroupFile(t, f.grainID, "pids.max"))
	current := readCgroupFile(t, f.grainID, "pids.current")
	n, err := strconv.ParseUint(current, 10, 64)
	require.NoError(t, err)
	assert.Greater(t, n, uint64(0), "the grain's tasks must be counted in pids.current")
}

// TestSandboxLauncherWaitpidEINTR covers M6-06 R3. The launcher installs no
// signal handler, so a catchable signal cannot be delivered from outside to
// force waitpid to return EINTR deterministically; this test does the next
// best thing: it storms SIGSTOP/SIGCONT at the launcher while it is blocked in
// waitpid, then kills the grain agent so init exits with the documented exit
// status 2 ("grain agent exited"). Passing means the launcher neither hung nor
// lost the status, and container.Wait accepted status 2 instead of panicking.
func TestSandboxLauncherWaitpidEINTR(t *testing.T) {
	requireSandboxEnvironment(t)
	f := startSandbox(t)

	status, raw := procStatus(t, f.pid)
	launcherPid, err := strconv.Atoi(status["PPid"])
	require.NoError(t, err, "reading the launcher pid; raw /proc/%d/status:\n%s", f.pid, raw)
	require.Greater(t, launcherPid, 0)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var once sync.Once
	stopStorm := func() {
		once.Do(func() {
			close(stop)
			wg.Wait()
		})
	}
	t.Cleanup(stopStorm)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			_ = unix.Kill(launcherPid, unix.SIGCONT)
			_ = unix.Kill(launcherPid, unix.SIGSTOP)
			time.Sleep(1 * time.Millisecond)
			// Always resume before the stop check so the launcher is never
			// left stopped if the storm ends here.
			_ = unix.Kill(launcherPid, unix.SIGCONT)
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()

	// Give the storm a few rounds, then end the agent's life normally so the
	// sandbox's init reaps it and exits 2.
	time.Sleep(100 * time.Millisecond)
	require.NoError(t, unix.Kill(f.agentPid, unix.SIGKILL))

	done := make(chan struct{})
	go func() {
		defer close(done)
		f.ctr.Wait()
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("container Wait hung after the agent exited (waitpid EINTR not handled?)")
	}
	stopStorm()

	// The supervisor reaped the launcher; it must not be left behind.
	_, statErr := os.Stat(fmt.Sprintf("/proc/%d", launcherPid))
	assert.True(t, os.IsNotExist(statErr), "the launcher process must be reaped, not left behind")
}
