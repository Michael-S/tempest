package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	t.Setenv("DESTDIR", "")
	root := t.TempDir()
	c := Config{
		User:   "sandstorm",
		Group:  "sandstorm",
		Prefix: filepath.Join(root, "usr/local"),
	}
	c.Normalize()
	// Keep every install path inside the test's temp tree.
	c.SystemdDir = filepath.Join(root, "etc/systemd/system")
	c.SysvinitDir = filepath.Join(root, "etc/init.d")
	c.EnvDir = filepath.Join(root, "etc/tempest")
	return c
}

// TestUnitFileContainsUserAndExecStart generates the unit into a temp dir and
// parses its [Service] section.
func TestUnitFileContainsUserAndExecStart(t *testing.T) {
	c := testConfig(t)
	wrote, err := installUnit(c, false)
	if err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Fatal("installUnit did not write a new unit")
	}
	data, err := os.ReadFile(filepath.Join(c.SystemdDir, "tempest.service"))
	if err != nil {
		t.Fatal(err)
	}

	service := make(map[string]string)
	inService := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "[Service]" {
			inService = true
			continue
		}
		if strings.HasPrefix(line, "[") {
			inService = false
			continue
		}
		if !inService || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok {
			service[k] = v
		}
	}

	want := map[string]string{
		"User":                 "sandstorm",
		"Group":                "sandstorm",
		"Type":                 "simple",
		"ExecStart":            c.Bindir + "/tempest",
		"EnvironmentFile":      "-" + c.EnvDir + "/env",
		"ProtectHome":          "yes",
		"ProtectSystem":        "strict",
		"PrivateTmp":           "no", // sandbox pivot_root mounts need this off
		"ProtectControlGroups": "no", // sandbox needs a cgroup namespace
	}
	for k, v := range want {
		if service[k] != v {
			t.Errorf("[Service] %s = %q, want %q", k, service[k], v)
		}
	}
	// NoNewPrivileges must not be set: the kernel ignores the sandbox
	// launcher's file capabilities on exec under it, which breaks namespace,
	// mount, cgroup and disk-quota setup.
	if _, ok := service["NoNewPrivileges"]; ok {
		t.Errorf("[Service] NoNewPrivileges = %q, want absent (launcher file capabilities)", service["NoNewPrivileges"])
	}
	rw := service["ReadWritePaths"]
	if !strings.Contains(rw, c.Localstatedir+"/sandstorm") {
		t.Errorf("ReadWritePaths %q does not include the sandstorm data dir", rw)
	}
	if !strings.Contains(rw, c.Localstatedir+"/tmp/tempest") {
		t.Errorf("ReadWritePaths %q does not include the server temp dir", rw)
	}
	if !strings.Contains(string(data), "WantedBy=multi-user.target") {
		t.Errorf("unit missing [Install] WantedBy")
	}
}

// TestSystemdUnitDoesNotDisableCapabilities guards the deployment posture: the
// unit must not disable file capabilities with NoNewPrivileges, while keeping
// the rest of the hardening directives.
func TestSystemdUnitDoesNotDisableCapabilities(t *testing.T) {
	c := testConfig(t)
	unit := systemdUnit(c)

	for _, line := range strings.Split(unit, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "NoNewPrivileges=") {
			t.Errorf("unit sets NoNewPrivileges, which disables the launcher's file capabilities: %q", trimmed)
		}
	}

	for _, directive := range []string{
		"ProtectSystem=strict",
		"ProtectHome=yes",
		"ProtectKernelTunables=yes",
		"ProtectKernelModules=yes",
		"PrivateTmp=no",
		"ProtectControlGroups=no",
		"RestrictSUIDSGID=yes",
	} {
		found := false
		for _, line := range strings.Split(unit, "\n") {
			if strings.TrimSpace(line) == directive {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("unit missing hardening directive %q", directive)
		}
	}
}

// TestUnitNotOverwritten checks that local edits survive an install unless
// --force is passed.
func TestUnitNotOverwritten(t *testing.T) {
	c := testConfig(t)
	if wrote, err := installUnit(c, false); err != nil || !wrote {
		t.Fatalf("first installUnit = (%v, %v), want (true, nil)", wrote, err)
	}
	path := filepath.Join(c.SystemdDir, "tempest.service")
	const localEdit = "# local edit\n"
	if err := os.WriteFile(path, []byte(localEdit), 0644); err != nil {
		t.Fatal(err)
	}

	if wrote, err := installUnit(c, false); err != nil || wrote {
		t.Fatalf("second installUnit = (%v, %v), want (false, nil)", wrote, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != localEdit {
		t.Fatalf("unit was overwritten without --force: %q", data)
	}

	if wrote, err := installUnit(c, true); err != nil || !wrote {
		t.Fatalf("forced installUnit = (%v, %v), want (true, nil)", wrote, err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == localEdit || !strings.Contains(string(data), "[Service]") {
		t.Fatalf("forced install did not replace the unit")
	}
}

// TestUninstallKeepsDataByDefault proves uninstall removes program/service
// files, reports where the data is, and leaves the data tree alone until
// --purge.
func TestUninstallKeepsDataByDefault(t *testing.T) {
	c := testConfig(t)
	dataFile := filepath.Join(c.Localstatedir, "sandstorm/grains/g1/data")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}

	touched := []string{
		filepath.Join(c.Bindir, "tempest"),
		filepath.Join(c.Libdir, "tempest/1.0.0/tempest"),
		filepath.Join(c.Libdir, "tempest/current"),
		filepath.Join(c.Libexecdir, "tempest/tempest-sandbox-launcher"),
		filepath.Join(c.Libexecdir, "tempest/tempest-grain-agent"),
		filepath.Join(c.SystemdDir, "tempest.service"),
		filepath.Join(c.SysvinitDir, "tempest"),
		filepath.Join(c.EnvDir, "env.example"),
	}
	for _, p := range touched {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := uninstall(c, false, &out); err != nil {
		t.Fatal(err)
	}
	for _, p := range touched {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists after uninstall", p)
		}
	}
	if _, err := os.Stat(dataFile); err != nil {
		t.Fatalf("data file was removed without --purge: %v", err)
	}
	if !strings.Contains(out.String(), filepath.Join(c.Localstatedir, "sandstorm")) {
		t.Errorf("uninstall output %q does not say where the data is", out.String())
	}

	out.Reset()
	if err := uninstall(c, true, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(c.Localstatedir, "sandstorm")); !os.IsNotExist(err) {
		t.Errorf("data dir still exists after --purge")
	}
}

// TestEnvExampleIsSystemdSyntaxAndEnvIsPreserved checks R2: the example comes
// from env.sh.example without shell "export" lines, and an operator's env
// file is never overwritten.
func TestEnvExampleIsSystemdSyntaxAndEnvIsPreserved(t *testing.T) {
	c := testConfig(t)
	if err := os.MkdirAll(c.EnvDir, 0755); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(c.EnvDir, "env")
	if err := os.WriteFile(envPath, []byte("SMTP_PASSWORD=keep-me\n"), 0600); err != nil {
		t.Fatal(err)
	}

	src := "# example\nexport ACME_DIRECTORY_URL='https://example.test/dir'\nexport BIND_ADDRESS=''\n"
	if err := installEnvExample(c, []byte(src)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(c.EnvDir, "env.example"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if strings.Contains(got, "export ") {
		t.Errorf("env.example still contains shell 'export':\n%s", got)
	}
	if !strings.Contains(got, "ACME_DIRECTORY_URL='https://example.test/dir'") {
		t.Errorf("env.example lost a setting:\n%s", got)
	}
	if !strings.Contains(got, "EnvironmentFile") || !strings.Contains(got, "NOT a shell script") {
		t.Errorf("env.example does not document systemd syntax:\n%s", got)
	}
	env, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != "SMTP_PASSWORD=keep-me\n" {
		t.Errorf("existing env file was modified: %q", env)
	}
}

func TestProtectHomeWarning(t *testing.T) {
	c := testConfig(t)
	c.Localstatedir = "/opt/tempest/var/lib"
	if w := protectHomeWarning(c); w != "" {
		t.Errorf("unexpected warning for /opt path: %s", w)
	}
	c.Localstatedir = "/home/operator/var/lib"
	if w := protectHomeWarning(c); !strings.Contains(w, "ProtectHome") {
		t.Errorf("expected ProtectHome warning, got %q", w)
	}
	c.Localstatedir = "/root/var/lib"
	if w := protectHomeWarning(c); w == "" {
		t.Errorf("expected warning for /root localstatedir")
	}
}

// TestSysvinitScript checks the optional LSB script is generated with the
// configured user and start-stop-daemon.
func TestSysvinitScript(t *testing.T) {
	c := testConfig(t)
	script := sysvinitScript(c)
	for _, want := range []string{
		"### BEGIN INIT INFO",
		"start-stop-daemon",
		"USER=sandstorm",
		"GROUP=sandstorm",
		"DAEMON=" + c.Bindir + "/tempest",
		"ENVFILE=" + c.EnvDir + "/env",
		"serve",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("sysvinit script missing %q", want)
		}
	}

	wrote, err := installSysvinit(c, false)
	if err != nil || !wrote {
		t.Fatalf("installSysvinit = (%v, %v), want (true, nil)", wrote, err)
	}
	fi, err := os.Stat(filepath.Join(c.SysvinitDir, "tempest"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&0111 == 0 {
		t.Errorf("sysvinit script is not executable: mode %v", fi.Mode())
	}
}

// TestSanitizeVersionDir: the installed version becomes a safe directory name
// under <libdir>/tempest/ (M5-05b R1).
func TestSanitizeVersionDir(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3":                 "1.2.3",
		"v0.0.0-20261214+dirty": "v0.0.0-20261214+dirty",
		"1.2.3-rc.1":            "1.2.3-rc.1",
		"../escape":             ".._escape",
		"a/b":                   "a_b",
		"":                      "dev",
		"  ":                    "dev",
		".":                     "dev",
		"..":                    "dev",
	} {
		if got := sanitizeVersionDir(in); got != want {
			t.Errorf("sanitizeVersionDir(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTempestVersionFromJSON(t *testing.T) {
	got, err := tempestVersionFromJSON([]byte(`{"version":"1.2.3","commit":"abc","buildDate":"x"}`))
	if err != nil || got != "1.2.3" {
		t.Fatalf("tempestVersionFromJSON = %q, %v; want 1.2.3", got, err)
	}
	got, err = tempestVersionFromJSON([]byte(`{"version":"","commit":""}`))
	if err != nil || got != "dev" {
		t.Fatalf("empty version = %q, %v; want dev", got, err)
	}
	if _, err := tempestVersionFromJSON([]byte("not json")); err == nil {
		t.Error("accepted invalid JSON")
	}
}

// TestTempestBinLinkTarget: for the default layout the stable bin symlink is
// ../lib/tempest/current/tempest, as R1 specifies.
func TestTempestBinLinkTarget(t *testing.T) {
	c := Config{Prefix: "/usr/local"}
	c.Normalize()
	got, err := tempestBinLinkTarget(c)
	if err != nil {
		t.Fatal(err)
	}
	if got != "../lib/tempest/current/tempest" {
		t.Errorf("tempestBinLinkTarget = %q, want ../lib/tempest/current/tempest", got)
	}
}

// TestInstallStateDirsRepairsTmpParentPermissions covers the startup failure
// where <localstatedir>/tmp was left 0700 (for example because an earlier
// six-digit-mode MkdirAll of TempDir created it): installStateDirs must make
// the parent traversable, give the service user its temp directory, and set
// the expected modes.
func TestInstallStateDirsRepairsTmpParentPermissions(t *testing.T) {
	c := testConfig(t)
	tmpParent := filepath.Join(c.Localstatedir, "tmp")
	if err := os.MkdirAll(tmpParent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmpParent, 0700); err != nil {
		t.Fatal(err)
	}

	if err := installStateDirs(c, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(tmpParent)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0755 {
		t.Errorf("%s mode = %o, want 0755", tmpParent, fi.Mode().Perm())
	}

	tempDir := filepath.Join(tmpParent, "tempest")
	fi, err = os.Stat(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0700 {
		t.Errorf("%s mode = %o, want 0700", tempDir, fi.Mode().Perm())
	}

	mntDir := filepath.Join(c.Localstatedir, "sandstorm", "mnt")
	fi, err = os.Stat(mntDir)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0755 {
		t.Errorf("%s mode = %o, want 0755", mntDir, fi.Mode().Perm())
	}
}

// TestInstallCgroupV2DelegatesToServiceUser covers the install step that makes
// /sys/fs/cgroup/tempest writable by the service user and enables the
// controllers the sandbox launcher needs. The root is a temporary directory
// standing in for /sys/fs/cgroup.
func TestInstallCgroupV2DelegatesToServiceUser(t *testing.T) {
	t.Setenv("DESTDIR", "")
	old := cgroupV2Root
	root := t.TempDir()
	cgroupV2Root = root
	t.Cleanup(func() { cgroupV2Root = old })

	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	// Simulate a base directory left with the wrong mode and ownership by an
	// earlier manual setup; install must repair it.
	base := filepath.Join(root, tempestCgroupName)
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "cgroup.subtree_control"), nil, 0644); err != nil {
		t.Fatal(err)
	}

	uid, gid := os.Getuid(), os.Getgid()
	if err := installCgroupV2(uid, gid); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0755 {
		t.Errorf("%s mode = %o, want 0755", base, fi.Mode().Perm())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s: no syscall.Stat_t", base)
	}
	if int(st.Uid) != uid || int(st.Gid) != gid {
		t.Errorf("%s owner = %d:%d, want %d:%d", base, st.Uid, st.Gid, uid, gid)
	}
	for _, path := range []string{
		filepath.Join(root, "cgroup.subtree_control"),
		filepath.Join(base, "cgroup.subtree_control"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); got != "+cpu +memory +pids\n" {
			t.Errorf("%s = %q, want %q", path, got, "+cpu +memory +pids\n")
		}
	}
}

// TestInstallCgroupV2SkipsExistingControllersAndStagedInstalls: a host whose
// subtree_control already lists the controllers is left alone, a host without
// cgroup v2 is a warning not an install failure, and a DESTDIR staged install
// never touches the host cgroup tree.
func TestInstallCgroupV2SkipsExistingControllersAndStagedInstalls(t *testing.T) {
	old := cgroupV2Root
	t.Cleanup(func() { cgroupV2Root = old })

	t.Run("existing controllers", func(t *testing.T) {
		t.Setenv("DESTDIR", "")
		root := t.TempDir()
		cgroupV2Root = root
		if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0644); err != nil {
			t.Fatal(err)
		}
		const existing = "cpuset cpu memory pids\n"
		if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte(existing), 0644); err != nil {
			t.Fatal(err)
		}
		if err := installCgroupV2(os.Getuid(), os.Getgid()); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(root, "cgroup.subtree_control"))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != existing {
			t.Errorf("root subtree_control changed to %q, want %q", data, existing)
		}
		baseData, err := os.ReadFile(filepath.Join(root, tempestCgroupName, "cgroup.subtree_control"))
		if err != nil {
			t.Fatal(err)
		}
		if string(baseData) != "+cpu +memory +pids\n" {
			t.Errorf("tempest subtree_control = %q, want %q", baseData, "+cpu +memory +pids\n")
		}
	})

	t.Run("no cgroup v2", func(t *testing.T) {
		t.Setenv("DESTDIR", "")
		root := t.TempDir()
		cgroupV2Root = root
		if err := installCgroupV2(os.Getuid(), os.Getgid()); err != nil {
			t.Fatalf("installCgroupV2 on a host without cgroup v2: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, tempestCgroupName)); !os.IsNotExist(err) {
			t.Errorf("created %s without cgroup v2: %v", tempestCgroupName, err)
		}
	})

	t.Run("DESTDIR skips", func(t *testing.T) {
		t.Setenv("DESTDIR", t.TempDir())
		root := t.TempDir()
		cgroupV2Root = root
		if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := installCgroupV2(os.Getuid(), os.Getgid()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, tempestCgroupName)); !os.IsNotExist(err) {
			t.Errorf("staged install created %s: %v", tempestCgroupName, err)
		}
	})
}

// TestInstallSymlinkReplacesExisting: installSymlink replaces a regular file
// left by an older non-versioned install and is idempotent.
func TestInstallSymlinkReplacesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bin", "tempest")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old binary"), 0750); err != nil {
		t.Fatal(err)
	}
	target := "../lib/tempest/current/tempest"
	if err := installSymlink(path, target); err != nil {
		t.Fatalf("installSymlink: %v", err)
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Fatalf("readlink = %q, %v; want %q", got, err, target)
	}
	// Second install replaces the symlink in place.
	if err := installSymlink(path, target); err != nil {
		t.Fatalf("second installSymlink: %v", err)
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Fatalf("readlink after reinstall = %q, %v; want %q", got, err, target)
	}
}
