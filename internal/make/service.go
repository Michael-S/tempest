package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"zenhack.net/go/tempest/internal/server/bundle"
)

// stagedPath prefixes path with DESTDIR when the caller is staging an
// install into a package root. An empty DESTDIR leaves the path unchanged.
func stagedPath(path string) string {
	return os.Getenv("DESTDIR") + path
}

// systemdUnit renders the tempest.service unit. The hardening directives are
// kept deliberately permissive where the grain sandbox requires it:
// ProtectControlGroups=yes breaks unshare(CLONE_NEWCGROUP) and PrivateTmp=yes
// breaks the pivot_root mount layout (M0-08). ReadWritePaths covers both the
// sandbox data under <localstatedir>/sandstorm and the runtime temp directory
// <tempdir>.
//
// NoNewPrivileges is intentionally not set: the sandbox launcher relies on its
// file capabilities (cap_sys_admin,cap_net_admin,cap_mknod+ep) for namespace,
// mount and cgroup setup and for the --assign-project disk-quota helper, and
// the kernel ignores file capabilities on exec when that directive is enabled.
// The launcher itself sets PR_SET_NO_NEW_PRIVS inside the grain sandbox.
//
// ExecStart is <bindir>/tempest, which is the stable symlink
// ../latest/tempest; the updater swaps the "latest" symlink and the unit needs
// no change.
//
// Delegate=yes plus DelegateSubgroup=supervisor delegates the unit's own
// cgroup to the service user and places the server in a child subgroup, so
// the unit cgroup itself has no processes and can enable the cpu/memory/pids
// controllers for per-grain child cgroups. The server derives that base
// cgroup from /proc/self/cgroup at startup (internal/server/cgroup), so the
// systemd unit remains in control of the service's cgroup and KillMode etc.
// DelegateSubgroup requires systemd 254 or newer.
func systemdUnit(c Config) string {
	return bundle.RenderServiceUnit(bundle.ServiceUnitTemplate(), bundle.ServiceConfig{
		User:          c.User,
		Group:         c.Group,
		Bindir:        c.Bindir,
		Localstatedir: c.Localstatedir,
		TempDir:       c.TempDir,
		EnvFile:       c.EnvFile,
	})
}

// sysvinitScript renders an LSB init script that starts the server with
// start-stop-daemon. It is installed only when --with-sysvinit is set. The
// template is shared with `tempest install-service --type sysvinit`.
func sysvinitScript(c Config) string {
	return bundle.RenderSysvinitScript(bundle.SysvinitScriptTemplate(), bundle.ServiceConfig{
		User:          c.User,
		Group:         c.Group,
		Bindir:        c.Bindir,
		Localstatedir: c.Localstatedir,
		TempDir:       c.TempDir,
		EnvFile:       c.EnvFile,
		LogFile:       filepath.Join(c.Localstatedir, "sandstorm", "tempest.log"),
	})
}

// systemdEnvExample converts a shell env file (env.sh.example) into a
// systemd EnvironmentFile example. systemd's parser is not a shell: it takes
// KEY=VALUE lines, does not accept "export", and does not interpolate.
func systemdEnvExample(envFile, src string) string {
	return bundle.SystemdEnvExample(envFile, src)
}

// writeFileIfAbsent writes content to path with mode, unless path exists.
// It returns whether the file was written and creates parent directories.
func writeFileIfAbsent(path string, content []byte, mode os.FileMode) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, content, mode); err != nil {
		return false, err
	}
	if err := os.Chmod(path, mode); err != nil {
		return false, err
	}
	return true, nil
}

// writeFileForce writes content to path, replacing any existing file.
func writeFileForce(path string, content []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(path, content, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// installUnit writes the systemd unit. An existing unit is preserved unless
// force is set; the return value reports whether it was written.
func installUnit(c Config, force bool) (bool, error) {
	path := stagedPath(c.SystemdDir + "/tempest.service")
	content := []byte(systemdUnit(c))
	if force {
		return true, writeFileForce(path, content, 0644)
	}
	return writeFileIfAbsent(path, content, 0644)
}

// installSysvinit writes the sysvinit script, if requested. Like the unit,
// an existing script is preserved unless force is set.
func installSysvinit(c Config, force bool) (bool, error) {
	path := stagedPath(c.SysvinitDir + "/tempest")
	content := []byte(sysvinitScript(c))
	if force {
		return true, writeFileForce(path, content, 0755)
	}
	return writeFileIfAbsent(path, content, 0755)
}

// installEnvExample writes <envfile>.example. It never creates or touches
// <envfile> itself: that file belongs to the operator and may contain secrets.
func installEnvExample(c Config, envSrc []byte) error {
	path := stagedPath(c.EnvFile + ".example")
	return writeFileForce(path, []byte(systemdEnvExample(c.EnvFile, string(envSrc))), 0644)
}

// protectHomeWarning returns a warning when the configured data directory
// sits under /home or /root, which the unit's ProtectHome=yes makes
// inaccessible. It returns "" when the path is fine.
func protectHomeWarning(c Config) string {
	dataDir := c.Localstatedir + "/sandstorm"
	home := dataDir == "/home" || strings.HasPrefix(dataDir, "/home/") ||
		dataDir == "/root" || strings.HasPrefix(dataDir, "/root/")
	if !home {
		return ""
	}
	return fmt.Sprintf("warning: localstatedir %q is under /home or /root, but the systemd unit sets ProtectHome=yes and the service will not be able to reach it; choose a localstatedir outside home or edit %s/tempest.service",
		c.Localstatedir, c.SystemdDir)
}

// Release layout helpers. The same naming is used by the updater in
// internal/server/update:
//
//	<prefix>/tempest-<version>/
//	<prefix>/latest -> tempest-<version>
//	<prefix>/bin/tempest -> ../latest/tempest
func releaseName(version string) string {
	return "tempest-" + version
}

func (c Config) versionDir(version string) string {
	return filepath.Join(c.Prefix, releaseName(version))
}

func (c Config) latestLink() string {
	return filepath.Join(c.Prefix, "latest")
}

// sanitizeVersionDir maps a version string to a safe path component for the
// versioned layout. Anything outside [A-Za-z0-9._+-] becomes '_'; an empty or
// dot-only name falls back to "dev".
func sanitizeVersionDir(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.', r == '_', r == '-', r == '+':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	name := b.String()
	if name == "" || name == "." || name == ".." {
		return "dev"
	}
	return name
}

// tempestVersionFromJSON parses `tempest version --json` and returns the
// directory-safe version name `make install` uses.
func tempestVersionFromJSON(data []byte) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return "", fmt.Errorf("parsing tempest version --json: %w", err)
	}
	return sanitizeVersionDir(v.Version), nil
}

// tempestBinLinkTarget returns the relative target for the stable
// <bindir>/tempest symlink: ../latest/tempest for the default prefix.
func tempestBinLinkTarget(c Config) (string, error) {
	return binLinkTarget(c, "tempest")
}

func binLinkTarget(c Config, name string) (string, error) {
	return filepath.Rel(c.Bindir, c.latestLink()+"/"+name)
}

// installSymlink atomically points path at target, creating parent
// directories and replacing an existing file or symlink at path.
func installSymlink(path, target string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".symlink-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	if err := os.Remove(tmpName); err != nil {
		return err
	}
	if err := os.Symlink(target, tmpName); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// uninstall removes installed program files and service definitions. With
// purge it also deletes the data directory; otherwise it leaves the data in
// place and reports where it is.
func uninstall(c Config, purge bool, out io.Writer) error {
	files := []string{
		c.Bindir + "/tempest",
		c.SystemdDir + "/tempest.service",
		c.SysvinitDir + "/tempest",
		c.EnvFile + ".example",
	}
	for _, f := range files {
		path := stagedPath(f)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing %s: %w", f, err)
		}
	}
	// Every release directory, the latest symlink and update staging.
	root := stagedPath(c.Prefix)
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading %s: %w", c.Prefix, err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == "latest" || name == "staging" || strings.HasPrefix(name, "tempest-") {
			p := filepath.Join(root, name)
			if err := os.RemoveAll(p); err != nil {
				return fmt.Errorf("removing %s: %w", filepath.Join(c.Prefix, name), err)
			}
		}
	}

	dataDir := c.Localstatedir + "/sandstorm"
	tempDir := c.TempDir
	if purge {
		for _, d := range []string{dataDir, tempDir} {
			if err := os.RemoveAll(stagedPath(d)); err != nil {
				return fmt.Errorf("removing %s: %w", d, err)
			}
		}
		fmt.Fprintf(out, "removed data in %s\n", dataDir)
	} else {
		fmt.Fprintf(out, "data preserved in %s (pass --purge to remove)\n", dataDir)
	}
	return nil
}

// installFlags are the per-invocation switches for `make install`; they are
// distinct from configure options stored in config.json.
type installFlags struct {
	force        bool
	systemdDir   string
	sysvinitDir  string
	envFile      string
	withSysvinit *bool
}
