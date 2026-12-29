package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/cgroup"
)

type Config struct {
	User, Group string

	// The flat, Sandstorm-like install layout:
	//   <prefix>/tempest-<version>/   release binaries
	//   <prefix>/latest -> tempest-<version>
	//   <prefix>/bin/tempest -> ../latest/tempest
	//   <prefix>/var/...              state (localstatedir)
	//   <prefix>/tmp/...              runtime scratch (tempdir)
	//   <prefix>/tempest.conf         environment file (envfile)
	Prefix        string
	Bindir        string
	Localstatedir string
	TempDir       string
	EnvFile       string

	// Install locations for service integration. SystemdDir defaults to
	// /etc/systemd/system and SysvinitDir to /etc/init.d.
	SystemdDir   string
	SysvinitDir  string
	WithSysvinit bool

	WithGoCapnp string

	// Actual arguments passed to configure:
	Args []string
}

func getGid(name string) int {
	g, err := user.LookupGroup(name)
	chkfatal(err)
	id, err := strconv.Atoi(g.Gid)
	chkfatal(err)
	return id
}

func getUid(name string) int {
	u, err := user.Lookup(name)
	chkfatal(err)
	id, err := strconv.Atoi(u.Uid)
	chkfatal(err)
	return id
}

func (c *Config) ParseFlags(args []string, name string, errorHandling flag.ErrorHandling) {
	c.Args = args[1:]

	fs := flag.NewFlagSet(name, errorHandling)
	fs.StringVar(&c.User, "user", "sandstorm", "the user to run as")
	fs.StringVar(&c.Group, "group", "sandstorm", "the group to run as")

	fs.StringVar(&c.Prefix, "prefix", "/opt/tempest", "install prefix")
	fs.StringVar(&c.Bindir, "bindir", "", "path for executables (default ${PREFIX}/bin)")
	fs.StringVar(&c.Localstatedir, "localstatedir", "",
		`path to store run-time data (default "${PREFIX}/var")`)
	fs.StringVar(&c.TempDir, "tempdir", "",
		`path for runtime temporary files (default "${PREFIX}/tmp")`)
	fs.StringVar(&c.EnvFile, "env-file", "",
		`path for the environment file and its example (default "${PREFIX}/tempest.conf")`)
	fs.StringVar(&c.SystemdDir, "systemd-dir", "",
		`path for the systemd unit (default "/etc/systemd/system")`)
	fs.StringVar(&c.SysvinitDir, "sysvinit-dir", "",
		`path for the sysvinit script (default "/etc/init.d")`)
	fs.BoolVar(&c.WithSysvinit, "with-sysvinit", false,
		"also install a sysvinit script")

	fs.StringVar(&c.WithGoCapnp, "with-go-capnp", "", "path to go-capnp source")

	// currently unused, but permitted, for compatibility with gnu coding guidelines/autoconf.
	fs.String("exec-prefix", "", "unused (binaries go to ${PREFIX}/bin)")
	fs.String("libdir", "", "unused (releases live in ${PREFIX}/tempest-<version>)")
	fs.String("libexecdir", "", "unused")
	fs.String("sbindir", "", "unused")
	fs.String("sysconfdir", "", "unused")
	fs.String("sharedstatedir", "", "unused")
	fs.String("runstatedir", "", "unused")
	fs.String("includedir", "", "unused")
	fs.String("oldincludedir", "", "unused")
	fs.String("datarootdir", "", "unused")
	fs.String("datadir", "", "unused")
	fs.String("infodir", "", "unused")
	fs.String("mandir", "", "unused")
	fs.String("docdir", "", "unused")
	fs.String("htmldir", "", "unused")
	fs.String("dvidir", "", "unused")
	fs.String("pdfdir", "", "unused")
	fs.String("psdir", "", "unused")

	_ = fs.Parse(args[1:])
	c.Normalize()
}

// Normalize fills in the derived install paths. It is also applied when
// reading config.json so a config written before a field existed still works.
func (c *Config) Normalize() {
	if c.Prefix == "" {
		c.Prefix = "/opt/tempest"
	}
	if c.Bindir == "" {
		c.Bindir = c.Prefix + "/bin"
	}
	if c.Localstatedir == "" {
		c.Localstatedir = c.Prefix + "/var"
	}
	if c.TempDir == "" {
		c.TempDir = c.Prefix + "/tmp"
	}
	if c.EnvFile == "" {
		c.EnvFile = c.Prefix + "/tempest.conf"
	}
	if c.SystemdDir == "" {
		c.SystemdDir = "/etc/systemd/system"
	}
	if c.SysvinitDir == "" {
		c.SysvinitDir = "/etc/init.d"
	}
}

func (c Config) GoSrc() string {
	return fmt.Sprintf(`package config

// Variables rather than constants so config.SetLocalstatedir can make the
// installed data paths injectable (M7-01a). The compiled-in defaults are the
// configured install paths.
var (
	Prefix = %q
	Localstatedir = %q
	TempDir = %q
	EnvFile = %q
)
`,
		c.Prefix,
		c.Localstatedir,
		c.TempDir,
		c.EnvFile,
	)
}

func (c Config) CSrc() string {
	return fmt.Sprintf(`#pragma once
#define PREFIX %q
#define LOCALSTATEDIR %q
`,
		c.Prefix,
		c.Localstatedir,
	)
}

func chkfatal(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func withMyOuts(cmd *exec.Cmd) *exec.Cmd {
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd
}

func runInDir(dir, bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	return withMyOuts(cmd).Run()
}

// ensureInstallDir creates path if needed and then enforces its mode and
// ownership. os.MkdirAll alone does not repair a directory left with the wrong
// permissions by an earlier install, and it applies its mode to missing
// parents as well.
func ensureInstallDir(path string, mode os.FileMode, uid, gid int) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	if uid >= 0 || gid >= 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

// installStateDirs creates/repairs the state and temp directories the service
// user needs. <tempdir> belongs to the service user (0700) and its parent must
// be traversable; <localstatedir>/sandstorm/mnt is the sandbox mount point.
func installStateDirs(c Config, uid, gid int) error {
	rootDir := stagedPath(c.Prefix)
	tempDir := stagedPath(c.TempDir)
	mntDir := stagedPath(c.Localstatedir + "/sandstorm/mnt")
	if err := ensureInstallDir(rootDir, 0755, -1, -1); err != nil {
		return err
	}
	if parent := stagedPath(filepath.Dir(c.TempDir)); parent != tempDir {
		if err := ensureInstallDir(parent, 0755, -1, -1); err != nil {
			return err
		}
	}
	if err := ensureInstallDir(tempDir, 0700, uid, gid); err != nil {
		return err
	}
	return ensureInstallDir(mntDir, 0755, -1, -1)
}

// cgroupV2Root is the unified cgroup v2 mount point. It is a variable so tests
// can substitute a temporary directory; production never changes it. The
// legacy tempest subtree name matches cgroup.defaultBasePath and
// CGROUP_BASE_DEFAULT in c/sandbox-launcher.c; the systemd service itself uses
// the unit's systemd-delegated cgroup instead (see internal/make/service.go).
var cgroupV2Root = "/sys/fs/cgroup"

const tempestCgroupName = "tempest"

// installCgroupV2 creates and delegates the legacy /sys/fs/cgroup/tempest
// subtree to the service user and enables the cpu, memory and pids controllers
// in the root and tempest subtree_control files. The globals and per-grain
// cgroups used by the sandbox launcher when it is run outside the systemd unit
// (sysvinit, direct test invocations) need this; the systemd unit instead
// delegates its own unit cgroup with Delegate=yes/DelegateSubgroup=supervisor
// and the server enables controllers there at startup. A host without cgroup
// v2 is not an install failure: warn and let grains run without limits. A
// staged install (DESTDIR) never touches the host cgroup tree.
func installCgroupV2(uid, gid int) error {
	if os.Getenv("DESTDIR") != "" {
		return nil
	}
	root := cgroupV2Root
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		if os.IsNotExist(err) {
			log.Printf("warning: cgroup v2 is not available at %s; grains will run without resource limits", root)
			return nil
		}
		return fmt.Errorf("checking cgroup v2 at %s: %w", root, err)
	}
	if err := cgroup.EnableControllers(filepath.Join(root, "cgroup.subtree_control")); err != nil {
		return err
	}
	base := filepath.Join(root, tempestCgroupName)
	if err := os.MkdirAll(base, 0755); err != nil {
		return fmt.Errorf("creating %s: %w", base, err)
	}
	if err := os.Chmod(base, 0755); err != nil {
		return fmt.Errorf("chmod %s: %w", base, err)
	}
	if err := os.Chown(base, uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", base, err)
	}
	if err := cgroup.EnableControllers(filepath.Join(base, "cgroup.subtree_control")); err != nil {
		return err
	}
	return nil
}

func installExe(cfg Config, exe, dir, caps string) {
	destDir := os.Getenv("DESTDIR")
	src, err := os.Open("./_build/" + exe)
	chkfatal(err)
	defer func() { _ = src.Close() }()
	dstPathDir := destDir + dir + "/"
	chkfatal(os.MkdirAll(dstPathDir, 0755))
	dstPath := dstPathDir + exe
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0750)
	chkfatal(err)
	defer func() { _ = dst.Close() }()
	_, err = io.Copy(dst, src)
	chkfatal(err)
	// OpenFile only applies the mode on create; make a reinstall keep 0750.
	chkfatal(os.Chmod(dstPath, 0750))
	chkfatal(os.Chown(dstPath, 0, getGid(cfg.Group)))
	if caps != "" {
		chkfatal(withMyOuts(exec.Command("setcap", caps, dstPath)).Run())
	}
}

func buildC() error {
	log.Println("Building C executable")
	return runInDir("c", "make")
}

func buildConfig(r *BuildRecord) {
	if r.IsModified("./config.json") {
		cfg := readConfig()
		files := []struct {
			path    string
			content string
		}{
			{
				path:    "./internal/config/config.go",
				content: cfg.GoSrc(),
			},
			{
				path:    "./c/config.h",
				content: cfg.CSrc(),
			},
		}
		for _, f := range files {
			content := []byte(f.content)
			if strings.HasSuffix(f.path, ".go") {
				// Keep generated Go source gofmt-clean: `gofmt -l` is a CI
				// lint gate (M7-02), and the raw string template is not
				// column-aligned.
				formatted, err := format.Source(content)
				chkfatal(err)
				content = formatted
			}
			chkfatal(os.WriteFile(f.path, content, 0600))
			chkfatal(r.RecordFile(f.path))
		}
	}
}

func capnpStdDir(c Config) string {
	dir := c.WithGoCapnp
	if dir == "" {
		// Resolve the module directory from the build's own module graph,
		// so no separate checkout of go-capnp is required.
		cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "capnproto.org/go/capnp/v3")
		cmd.Env = append(cmd.Env, os.Environ()...)
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		dir = strings.TrimSpace(string(out))
	}
	return dir + "/std"
}

func buildCapnp(r *BuildRecord) {
	log.Println("Compiling capnp schema")
	c := readConfig()
	stdDir := capnpStdDir(c)
	if stdDir == "" {
		log.Fatal("could not locate go-capnp std schema directory; pass --with-go-capnp")
	}
	dirs := []string{
		"capnp",
		"internal/capnp",
	}

	for _, d := range dirs {
		files, err := filepath.Glob(d + "/*.capnp")
		chkfatal(err)

		for _, file := range files {
			dir := file[:len(file)-len(".capnp")]
			err := os.MkdirAll(dir, 0755)
			chkfatal(err)
			cmd := exec.Command("capnp",
				"compile",
				"-o-",
				"--src-prefix="+d+"/",
				"-I", stdDir,
				"-I", "capnp",
				file,
			)
			cmd.Stderr = os.Stderr
			cgr, err := cmd.Output()
			chkfatal(err)
			cgrPath := file + ".cgr"
			pkgDir := file[:len(file)-len(".capnp")]
			goFile := pkgDir + "/" + filepath.Base(pkgDir) + ".capnp.go"
			oldSig, ok := r.Files[cgrPath]
			_, statErr := os.Stat(goFile)
			goFileMissing := statErr != nil
			if !ok || oldSig.Stamp.Size != int64(len(cgr)) || goFileMissing {
				hash := sha256.Sum256(cgr)
				if goFileMissing || !bytes.Equal(hash[:], oldSig.Hash) {
					log.Printf("Generating go code for %q", file)
					chkfatal(os.WriteFile(cgrPath, cgr, 0644))
					cmd := exec.Command("capnpc-go")
					cmd.Dir = dir
					cmd.Stdin, err = os.Open(cgrPath)
					chkfatal(err)
					chkfatal(withMyOuts(cmd).Run())
					chkfatal(r.RecordFile(cgrPath))
				}
			}
		}
	}
}

func buildGo(r *BuildRecord) error {
	buildCapnp(r)

	exes := []struct {
		name   string
		static bool
	}{
		{"sandstorm-import-tool", false},
		{"tempest", false},
		{"tempest-make-user", false},
		{"tempest-make-invite", false},
		{"tempest-dev-login", false},
		{"tempest-grain-agent", true},
		{"test-app", true},
		{"tempest-release-key", false},
		{"spk", false},
	}
	for _, exe := range exes {
		err := compileGoExe(exe.name, exe.static)
		if err != nil {
			return err
		}
	}
	return nil
}

func compileGoExe(name string, static bool) error {
	log.Printf("Compiling go executable %q (static = %v)", name, static)
	cmd := exec.Command("go", goBuildArgs(name, time.Now().UTC())...)
	cmd.Env = append(cmd.Env, os.Environ()...)
	if static {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=0")
	} else {
		cmd.Env = append(cmd.Env, "CGO_ENABLED=1")
	}
	return withMyOuts(cmd).Run()
}

// goBuildArgs returns the `go build` argument list for one command: the go
// command requires build flags (including -ldflags) before the package path,
// so ldflagsFor's arguments must not be appended after "./cmd/<name>".
func goBuildArgs(name string, now time.Time) []string {
	args := []string{"build", "-v", "-o", "_build/" + name}
	args = append(args, ldflagsFor(name, now)...)
	args = append(args, "./cmd/"+name)
	return args
}

// ldflagsFor returns the -ldflags arguments for the named executable
// (M5-05a, M17-26).
//
// `tempest` always gets the build date for `tempest version --json` (R3). The
// release signing key and default manifest URL are pinned only when the
// corresponding build-time environment variable is set: the pinned values start
// empty because no Tempest release key exists yet, and a missing key makes
// check-update fail clearly rather than trust an unverified manifest. Values
// must not contain whitespace: the go command splits -ldflags on spaces.
//
// M17-26 adds the build-time default channel and trusted-key allowlist pins.
// pinnedReleaseKey is stamped only when a manifest URL pin is also set (so a
// build without an official manifest URL never carries a pinned key).
func ldflagsFor(name string, now time.Time) []string {
	if name != "tempest" {
		return nil
	}
	flags := "-X main.buildDate=" + now.UTC().Format(time.RFC3339)
	if key := strings.TrimSpace(os.Getenv("TEMPEST_BUILD_RELEASE_KEY")); key != "" {
		// M17-26: a pinned key is only meaningful (and only stamped) when an
		// official manifest URL is also pinned.
		if strings.TrimSpace(os.Getenv("TEMPEST_BUILD_MANIFEST_URL")) != "" {
			flags += " -X zenhack.net/go/tempest/internal/server/update.pinnedReleaseKey=" + key
		}
	}
	if url := strings.TrimSpace(os.Getenv("TEMPEST_BUILD_MANIFEST_URL")); url != "" {
		flags += " -X zenhack.net/go/tempest/internal/server/update.pinnedManifestURL=" + url
	}
	if channel := strings.TrimSpace(os.Getenv("TEMPEST_BUILD_DEFAULT_CHANNEL")); channel != "" {
		flags += " -X zenhack.net/go/tempest/internal/server/update.pinnedDefaultChannel=" + channel
	}
	if keys := strings.TrimSpace(os.Getenv("TEMPEST_BUILD_TRUSTED_KEYS")); keys != "" {
		flags += " -X zenhack.net/go/tempest/internal/server/update.pinnedTrustedKeys=" + keys
	}
	return []string{"-ldflags", flags}
}

// spkPackArgs returns the arguments to `spk pack` used to build the test app.
//
// includeDir, when non-empty, is passed as -I. The test app's package
// definition imports the absolute path /sandstorm/package.capnp, which spk only
// resolves against its default include dirs (its own install layout and
// /usr/include). On a machine without a Sandstorm install, a source checkout
// supplies that schema at bundle/usr/include, so the caller sets
// SANDSTORM_INCLUDE to point spk there.
func spkPackArgs(includeDir, keyringPath, outPath string) []string {
	args := []string{"pack"}
	if includeDir != "" {
		args = append(args, "-I", includeDir)
	}
	return append(args, "--keyring", keyringPath, outPath)
}

// testAppSpkArgs is the argument list buildTestSpk runs, reading the optional
// schema include dir from the environment.
func testAppSpkArgs() []string {
	return spkPackArgs(
		os.Getenv("SANDSTORM_INCLUDE"),
		"./sandstorm-keyring",
		"../../_build/test-app.spk",
	)
}

func buildTestSpk() error {
	return runInDir("cmd/test-app", testAppSpkBinary(), testAppSpkArgs()...)
}

// testAppSpkBinary returns the built Tempest spk CLI used for make test-app.
// It is resolved to an absolute path because the command runs with cmd/test-app
// as its working directory.
func testAppSpkBinary() string {
	path, err := filepath.Abs("_build/spk")
	if err != nil {
		return "_build/spk"
	}
	return path
}

// testAppV2SpkArgs is the spk argument list for the staged v2 test app
// (M7-01b). The staging directory sits at _build/test-app-v2, so the same
// relative keyring and output paths resolve the same way as for part a.
func testAppV2SpkArgs() []string {
	return spkPackArgs(
		os.Getenv("SANDSTORM_INCLUDE"),
		"./sandstorm-keyring",
		"../../_build/test-app-v2.spk",
	)
}

// rewritePkgDefAppVersion sets the manifest's appVersion in a test-app
// package definition to version (M7-01b). spk pack has no version flag, so
// the v2 package is built from a staged copy of cmd/test-app with this one
// field raised; the same keyring signs it, so it is an update of the same
// app rather than an unrelated package. The version comment on the line is
// preserved.
func rewritePkgDefAppVersion(pkgDef []byte, version uint32) ([]byte, error) {
	const old = "appVersion = 0,"
	if strings.Count(string(pkgDef), old) != 1 {
		return nil, fmt.Errorf("test-app pkgdef: expected exactly one %q, found %d",
			old, strings.Count(string(pkgDef), old))
	}
	replacement := fmt.Sprintf("appVersion = %d,", version)
	return []byte(strings.Replace(string(pkgDef), old, replacement, 1)), nil
}

// buildTestSpkV2 builds _build/test-app-v2.spk: the same test app with
// appVersion 1, signed by the same keyring, for the app-update journey.
func buildTestSpkV2() error {
	const (
		src   = "cmd/test-app"
		stage = "_build/test-app-v2"
	)
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	for _, name := range []string{
		"main.go", "sandstorm-files.list", "sandstorm-keyring",
		"sandstorm-pkgdef.capnp",
	} {
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if name == "sandstorm-keyring" {
			mode = 0o600
		}
		if name == "sandstorm-pkgdef.capnp" {
			data, err = rewritePkgDefAppVersion(data, 1)
			if err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(stage, name), data, mode); err != nil {
			return err
		}
	}
	return runInDir(stage, testAppSpkBinary(), testAppV2SpkArgs()...)
}

// Run configure if its outputs aren't already present.
func maybeConfigure() {
	_, errJson := os.Stat("./config.json")
	if errJson == nil {
		// Config is already present; we're done.
		return
	}
	log.Println("'configure' has not been run; running with default options.")
	run("configure")
}

func run(args ...string) {
	switch args[0] {
	case "build":
		maybeConfigure()
		chkfatal(os.MkdirAll("_build", 0755))
		r := GetBuildRecord()
		buildConfig(r)
		chkfatal(buildC())
		chkfatal(buildGo(r))
		r.Save()
	case "test-app":
		run("build")
		chkfatal(buildTestSpk())
		chkfatal(buildTestSpkV2())
	case "bundle":
		runBundle(args[1:])
	case "export-import":
		maybeConfigure()
		run("build")
		exportImport(readConfig())
	case "configure":
		cfg := &Config{}
		cfg.ParseFlags(args, "configure", flag.ExitOnError)
		jsonData, err := json.MarshalIndent(cfg, "", "  ")
		chkfatal(err)
		chkfatal(os.WriteFile(
			"./config.json",
			jsonData,
			0600))
	case "install":
		var opts installFlags
		fs := flag.NewFlagSet("install", flag.ExitOnError)
		fs.BoolVar(&opts.force, "force", false, "overwrite an existing unit or init script")
		fs.StringVar(&opts.systemdDir, "systemd-dir", "", "override the systemd unit directory")
		fs.StringVar(&opts.sysvinitDir, "sysvinit-dir", "", "override the sysvinit script directory")
		fs.StringVar(&opts.envFile, "env-file", "", "override the environment file path")
		var withSysvinit bool
		fs.BoolVar(&withSysvinit, "with-sysvinit", false, "also install a sysvinit script")
		chkfatal(fs.Parse(args[1:]))
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "with-sysvinit" {
				opts.withSysvinit = &withSysvinit
			}
		})

		run("build")
		c := readConfig()
		if opts.systemdDir != "" {
			c.SystemdDir = opts.systemdDir
		}
		if opts.sysvinitDir != "" {
			c.SysvinitDir = opts.sysvinitDir
		}
		if opts.envFile != "" {
			c.EnvFile = opts.envFile
		}
		if opts.withSysvinit != nil {
			c.WithSysvinit = *opts.withSysvinit
		}
		// Sandstorm-like flat release layout: all three binaries live in
		// <prefix>/tempest-<version>/; <prefix>/latest is a symlink to the
		// active release and <bindir>/tempest points through it.
		versionJSON, err := exec.Command("./_build/tempest", "version", "--json").Output()
		chkfatal(err)
		version, err := tempestVersionFromJSON(versionJSON)
		chkfatal(err)
		versionDir := c.versionDir(version)
		installExe(c, "tempest", versionDir, "cap_net_bind_service+ep")
		installExe(c, "tempest-sandbox-launcher", versionDir,
			"cap_sys_admin,cap_net_admin,cap_mknod+ep")
		installExe(c, "tempest-grain-agent", versionDir, "")
		installExe(c, "spk", versionDir, "")
		chkfatal(installSymlink(stagedPath(c.latestLink()), releaseName(version)))
		binTarget, err := tempestBinLinkTarget(c)
		chkfatal(err)
		chkfatal(installSymlink(stagedPath(c.Bindir+"/tempest"), binTarget))
		spkTarget, err := binLinkTarget(c, "spk")
		chkfatal(err)
		chkfatal(installSymlink(stagedPath(c.Bindir+"/spk"), spkTarget))
		uid := getUid(c.User)
		gid := getGid(c.Group)
		chkfatal(installStateDirs(c, uid, gid))
		chkfatal(installCgroupV2(uid, gid))

		if warn := protectHomeWarning(c); warn != "" {
			log.Println(warn)
		}
		envSrc, err := os.ReadFile("env.sh.example")
		chkfatal(err)
		chkfatal(installEnvExample(c, envSrc))
		wroteUnit, err := installUnit(c, opts.force)
		chkfatal(err)
		if wroteUnit {
			log.Printf("installed systemd unit %s/tempest.service", c.SystemdDir)
		} else {
			log.Printf("preserved existing %s/tempest.service (use --force to overwrite)", c.SystemdDir)
		}
		if c.WithSysvinit {
			wroteInit, err := installSysvinit(c, opts.force)
			chkfatal(err)
			if wroteInit {
				log.Printf("installed sysvinit script %s/tempest", c.SysvinitDir)
			} else {
				log.Printf("preserved existing %s/tempest (use --force to overwrite)", c.SysvinitDir)
			}
		}
		log.Printf("run 'systemctl daemon-reload && systemctl enable --now tempest' to start the service")
	case "uninstall":
		maybeConfigure()
		fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
		var purge bool
		fs.BoolVar(&purge, "purge", false, "also remove the data directory")
		chkfatal(fs.Parse(args[1:]))
		c := readConfig()
		chkfatal(uninstall(c, purge, os.Stdout))
	case "dev":
		run("install")
		c := readConfig()
		cmd := withMyOuts(
			exec.Command("sudo",
				"--preserve-env",
				"-u", c.User,
				"-g", c.Group,
				c.Bindir+"/tempest",
			),
		)
		cmd.Env = os.Environ()
		chkfatal(cmd.Run())
	default:
		fmt.Fprintln(os.Stderr, "Unknown command:", args[0])
		os.Exit(1)
	}
}

func readConfig() Config {
	var c Config
	data, err := os.ReadFile("config.json")
	chkfatal(err)
	chkfatal(json.Unmarshal(data, &c))
	c.Normalize()
	return c
}

func main() {
	if len(os.Args) < 2 {
		run("build")
	} else {
		run(os.Args[1:]...)
	}
}

const buildRecordPath = "_build/build_record.json"

func GetBuildRecord() *BuildRecord {
	empty := &BuildRecord{
		Files: make(map[string]FileSig),
	}
	data, err := os.ReadFile(buildRecordPath)
	if err != nil {
		return empty
	}
	var ret BuildRecord
	err = json.Unmarshal(data, &ret)
	if err != nil {
		return empty
	}
	return &ret
}

type BuildRecord struct {
	Files map[string]FileSig
}

func (r *BuildRecord) Save() {
	data, err := json.Marshal(r)
	chkfatal(err)
	chkfatal(os.WriteFile(buildRecordPath, data, 0644))
}

func (r *BuildRecord) IsModified(path string) bool {
	stamp, err := StampFile(path)
	if err != nil {
		return true
	}
	sig, ok := r.Files[path]
	if !ok {
		return true
	}

	if stamp == sig.Stamp {
		return false
	}
	hash, err := HashFile(path)
	if err != nil {
		return true
	}
	return !bytes.Equal(hash, sig.Hash)
}

func (r *BuildRecord) RecordFile(path string) error {
	stamp, err := StampFile(path)
	if err != nil {
		return err
	}
	hash, err := HashFile(path)
	if err != nil {
		return err
	}
	r.Files[path] = FileSig{
		Stamp: stamp,
		Hash:  hash,
	}
	return nil
}

func HashFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	_, err = io.Copy(h, f)
	if err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func StampFile(path string) (FileStamp, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return FileStamp{}, err
	}
	return FileStamp{
		Size:    fi.Size(),
		Mode:    fi.Mode(),
		ModTime: fi.ModTime(),
	}, nil
}

type FileStamp struct {
	Size    int64
	Mode    fs.FileMode
	ModTime time.Time
}

type FileSig struct {
	Stamp FileStamp
	Hash  []byte
}

func exportImport(cfg Config) {
	dbPath := cfg.Localstatedir + "/sandstorm/sandstorm.sqlite3"
	chkfatal(runInDir(".", "_build/sandstorm-import-tool", "export"))
	chkfatal(os.Remove(dbPath))
	chkfatal(runInDir(".", "_build/sandstorm-import-tool", "import"))
	chkfatal(runInDir(".", "chown", cfg.User+":"+cfg.Group, dbPath))
}
