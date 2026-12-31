// Package bundle implements the self-contained release bundle used by
// `make bundle`, `tempest install --bundle` and `tempest uninstall` (M17-26).
// It builds the signed tarball + sibling manifest, verifies and extracts a
// bundle, records an ownership manifest of every installed path, and removes
// only those recorded paths on uninstall.
package bundle

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"zenhack.net/go/tempest/internal/server/update"
)

const (
	// ServiceTemplateName is the archive entry holding the systemd unit
	// template.
	ServiceTemplateName = "tempest.service"
	// EnvExampleName is the archive entry holding the systemd env example
	// template.
	EnvExampleName = "tempest.conf.example"
	// LicenseName is the archive entry holding the license text.
	LicenseName = "license.txt"
	// DocsDir is the archive directory holding the documentation tree.
	DocsDir = "doc"
	// OwnershipFileName is the ownership manifest written under <prefix>.
	OwnershipFileName = "bundle-install.json"
	// ServiceOwnershipFileName records service definitions written by
	// `tempest install-service` so uninstall removes only files it owns.
	ServiceOwnershipFileName = "service-install.json"
)

// Binaries is the complete set of executables a release bundle contains, with
// the file capabilities the installer applies. It excludes the test/build-only
// tools (test-app, sandstorm-import-tool, tempest-release-key).
var Binaries = []update.BinaryInstall{
	{Name: "tempest", Caps: "cap_net_bind_service+ep"},
	{Name: "tempest-sandbox-launcher", Caps: "cap_sys_admin,cap_net_admin,cap_mknod+ep"},
	{Name: "tempest-grain-agent"},
	{Name: "spk"},
	{Name: "tempest-make-user"},
	{Name: "tempest-make-invite"},
	{Name: "tempest-dev-login"},
}

// ErrNeedsUpgrade is returned by Install when a bundle is installed over an
// existing installation without --upgrade.
var ErrNeedsUpgrade = errors.New("an existing Tempest installation was found; pass --upgrade to upgrade it")

// ErrSourceInstall is returned by Uninstall when the tree has no bundle
// ownership manifest but looks like a source (`make install`) tree.
var ErrSourceInstall = errors.New("this looks like a source install; use `make uninstall`")

// ErrDataPresent is returned by Uninstall when user data exists and neither
// --yes (keep data) nor --purge (delete data) was given.
var ErrDataPresent = errors.New("user data exists")

// Entry is one regular file placed in a release bundle archive.
type Entry struct {
	Name string
	Data []byte
	Mode fs.FileMode
}

// BuildOptions configures Build. SigningKey is nil for an unsigned bundle;
// installs refuse unsigned manifests.
type BuildOptions struct {
	OutDir      string
	Version     string
	Channel     string
	PublishedAt time.Time
	Entries     []Entry
	SigningKey  ed25519.PrivateKey
}

// BuildResult lists the files Build wrote.
type BuildResult struct {
	ArchivePath   string
	ManifestPath  string
	SignaturePath string
	Manifest      update.Manifest
}

// Build writes tempest-<version>-bundle.tar.zst, its sibling signed manifest
// tempest-<version>-bundle.json, and (when SigningKey is set) the detached
// tempest-<version>-bundle.json.sig. The manifest is in the update.Manifest
// shape: version, channel, url (the archive's file name), sha256 of the
// archive, and files mapping every archive-relative path to its hex SHA-256.
func Build(opts BuildOptions) (BuildResult, error) {
	var res BuildResult
	if opts.OutDir == "" {
		return res, errors.New("bundle: no output directory")
	}
	if err := validateVersionComponent(opts.Version); err != nil {
		return res, err
	}
	if err := update.ValidateChannel(opts.Channel); err != nil {
		return res, err
	}
	if len(opts.Entries) == 0 {
		return res, errors.New("bundle: no entries")
	}
	if err := os.MkdirAll(opts.OutDir, 0755); err != nil {
		return res, err
	}
	entries := make([]Entry, len(opts.Entries))
	copy(entries, opts.Entries)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	seen := map[string]bool{}
	for _, e := range entries {
		if !validArchivePath(e.Name) {
			return res, fmt.Errorf("bundle: invalid archive path %q", e.Name)
		}
		if seen[e.Name] {
			return res, fmt.Errorf("bundle: duplicate archive path %q", e.Name)
		}
		seen[e.Name] = true
	}

	base := "tempest-" + opts.Version + "-bundle"
	archivePath := filepath.Join(opts.OutDir, base+".tar.zst")
	manifestPath := filepath.Join(opts.OutDir, base+".json")
	sigPath := manifestPath + ".sig"

	tmp, err := os.CreateTemp(opts.OutDir, ".bundle-*.tar.zst")
	if err != nil {
		return res, err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	zw, err := zstd.NewWriter(tmp)
	if err != nil {
		cleanup()
		return res, err
	}
	tw := tar.NewWriter(zw)
	files := make(map[string]string, len(entries))
	for _, e := range entries {
		mode := e.Mode
		if mode == 0 {
			mode = 0644
		}
		hdr := &tar.Header{
			Name:     e.Name,
			Mode:     int64(mode.Perm()),
			Size:     int64(len(e.Data)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Unix(0, 0).UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			cleanup()
			return res, err
		}
		if _, err := tw.Write(e.Data); err != nil {
			cleanup()
			return res, err
		}
		sum := sha256.Sum256(e.Data)
		files[e.Name] = hex.EncodeToString(sum[:])
	}
	if err := tw.Close(); err != nil {
		cleanup()
		return res, err
	}
	if err := zw.Close(); err != nil {
		cleanup()
		return res, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return res, err
	}
	archiveSum, err := hashFile(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return res, err
	}
	if err := os.Chmod(tmpPath, 0644); err != nil {
		_ = os.Remove(tmpPath)
		return res, err
	}
	if err := os.Rename(tmpPath, archivePath); err != nil {
		_ = os.Remove(tmpPath)
		return res, err
	}

	published := opts.PublishedAt
	if published.IsZero() {
		published = time.Now()
	}
	m := update.Manifest{
		Version:     opts.Version,
		Channel:     opts.Channel,
		URL:         filepath.Base(archivePath),
		SHA256:      archiveSum,
		PublishedAt: published.UTC().Format(time.RFC3339),
		Files:       files,
	}
	body, err := json.Marshal(m)
	if err != nil {
		return res, err
	}
	if err := os.WriteFile(manifestPath, body, 0644); err != nil {
		return res, err
	}
	_ = os.Remove(sigPath)
	if opts.SigningKey != nil {
		sig := hex.EncodeToString(update.SignManifest(opts.SigningKey, body))
		if err := os.WriteFile(sigPath, []byte(sig+"\n"), 0644); err != nil {
			return res, err
		}
	}
	res = BuildResult{
		ArchivePath:   archivePath,
		ManifestPath:  manifestPath,
		SignaturePath: sigPath,
		Manifest:      m,
	}
	return res, nil
}

// ManifestPathForBundle returns the default manifest path for a bundle
// archive: tempest-<version>-bundle.tar.zst -> tempest-<version>-bundle.json.
func ManifestPathForBundle(bundlePath string) string {
	base := strings.TrimSuffix(bundlePath, ".tar.zst")
	return base + ".json"
}

// LoadVerifiedManifest reads manifestPath, verifies its Ed25519 signature
// (detached <manifest>.sig preferred, else an appended inline "signature"
// member) over the exact file bytes, parses it and validates its shape.
func LoadVerifiedManifest(manifestPath string, key ed25519.PublicKey) (update.Manifest, []byte, error) {
	var m update.Manifest
	if len(key) != ed25519.PublicKeySize {
		return m, nil, fmt.Errorf("release key must be %d bytes", ed25519.PublicKeySize)
	}
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		return m, nil, fmt.Errorf("reading manifest: %w", err)
	}
	sigBody, err := os.ReadFile(manifestPath + ".sig")
	if err != nil && !os.IsNotExist(err) {
		return m, nil, fmt.Errorf("reading detached signature: %w", err)
	}
	var signed, sig []byte
	if err == nil {
		sig, err = update.DecodeSignature(sigBody)
		if err != nil {
			return m, nil, fmt.Errorf("detached signature: %w", err)
		}
		signed = body
	} else {
		var ok bool
		signed, sig, ok, err = update.SplitInlineSignature(body)
		if err != nil {
			return m, nil, err
		}
		if !ok {
			return m, nil, fmt.Errorf("bundle manifest is not signed: no sibling .sig and no inline \"signature\" field")
		}
	}
	if !ed25519.Verify(key, signed, sig) {
		return m, nil, update.ErrBadSignature
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return m, nil, fmt.Errorf("parsing manifest: %w", err)
	}
	if err := ValidateManifest(m); err != nil {
		return m, nil, fmt.Errorf("invalid manifest: %w", err)
	}
	return m, body, nil
}

// ValidateManifest checks a bundle manifest's shape. Unlike update.Manifest's
// full release validation it allows a source-build version such as "dev" for
// local bundles; it still requires a valid channel, archive SHA-256, and a
// clean path/hash entry for every file.
func ValidateManifest(m update.Manifest) error {
	if err := validateVersionComponent(m.Version); err != nil {
		return err
	}
	if err := update.ValidateChannel(m.Channel); err != nil {
		return fmt.Errorf("channel: %w", err)
	}
	if !isSHA256Hex(m.SHA256) {
		return errors.New("sha256 must be 64 hex digits")
	}
	if len(m.Files) == 0 {
		return errors.New("missing files: the manifest must list the archive's file hashes")
	}
	for name, digest := range m.Files {
		if !validArchivePath(name) {
			return fmt.Errorf("files: invalid archive path %q (want a clean relative slash path)", name)
		}
		if !isSHA256Hex(digest) {
			return fmt.Errorf("files: %s: sha256 must be 64 hex digits", name)
		}
	}
	return nil
}

func validateRequiredEntries(m update.Manifest) error {
	for _, b := range Binaries {
		if _, ok := m.Files[b.Name]; !ok {
			return fmt.Errorf("bundle manifest: missing required binary %q", b.Name)
		}
	}
	for _, name := range []string{ServiceTemplateName, EnvExampleName, LicenseName} {
		if _, ok := m.Files[name]; !ok {
			return fmt.Errorf("bundle manifest: missing required file %q", name)
		}
	}
	return nil
}

// InstallOptions configures Install.
type InstallOptions struct {
	// BundlePath is the .tar.zst release bundle.
	BundlePath string
	// ManifestPath defaults to ManifestPathForBundle(BundlePath).
	ManifestPath string
	// Key is the trusted release public key.
	Key ed25519.PublicKey

	Prefix        string
	Bindir        string
	Localstatedir string
	TempDir       string
	EnvFile       string
	SystemdDir    string
	User          string
	Group         string

	Force   bool
	Upgrade bool
	Yes     bool

	// Side-effecting collaborators for the upgrade path (and setcap on a
	// fresh install). Systemd is required for a bundle upgrade.
	Service     update.ServiceManager
	HealthCheck func(ctx context.Context) error
	Backup      func(dest string) error
	BackupDir   string
	SetCap      func(path, caps string) error
	Now         func() time.Time
	Log         *slog.Logger
	Stdout      io.Writer
	// HealthTimeout and HealthPollInterval override the 60s/500ms health-check
	// budget of the upgrade path (tests use short values).
	HealthTimeout      time.Duration
	HealthPollInterval time.Duration
}

// InstallResult reports what Install did.
type InstallResult struct {
	Version    string
	OldVersion string
	Upgraded   bool
	WroteUnit  bool
	UnitPath   string
	Prefix     string
	BackupPath string
	RolledBack bool
}

// Install verifies the bundle's signed manifest and archive, then either lays
// a fresh installation into opts.Prefix or (with Upgrade on an existing
// install) runs the M5-05b swap/backup/health/rollback sequence.
func Install(ctx context.Context, opts InstallOptions) (InstallResult, error) {
	var res InstallResult
	if opts.Prefix == "" {
		return res, errors.New("bundle: no install prefix")
	}
	if opts.BundlePath == "" {
		return res, errors.New("bundle: no bundle path")
	}
	if opts.Bindir == "" {
		opts.Bindir = filepath.Join(opts.Prefix, "bin")
	}
	if opts.Localstatedir == "" {
		opts.Localstatedir = filepath.Join(opts.Prefix, "var")
	}
	if opts.TempDir == "" {
		opts.TempDir = filepath.Join(opts.Prefix, "tmp")
	}
	if opts.EnvFile == "" {
		opts.EnvFile = filepath.Join(opts.Prefix, "tempest.conf")
	}
	if opts.SystemdDir == "" {
		opts.SystemdDir = "/etc/systemd/system"
	}
	if opts.User == "" {
		opts.User = "sandstorm"
	}
	if opts.Group == "" {
		opts.Group = "sandstorm"
	}
	if opts.ManifestPath == "" {
		opts.ManifestPath = ManifestPathForBundle(opts.BundlePath)
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	m, _, err := LoadVerifiedManifest(opts.ManifestPath, opts.Key)
	if err != nil {
		return res, err
	}
	if err := validateRequiredEntries(m); err != nil {
		return res, err
	}
	if err := update.VerifyArchiveSHA256(opts.BundlePath, m.SHA256); err != nil {
		return res, err
	}
	if err := os.MkdirAll(opts.Prefix, 0755); err != nil {
		return res, err
	}
	layout := update.DefaultLayout(opts.Prefix)
	existingVersion := ""
	if _, statErr := os.Readlink(layout.CurrentLink()); statErr == nil {
		v, err := layout.CurrentVersion()
		if err != nil {
			return res, err
		}
		existingVersion = v
	} else if _, lerr := os.Lstat(layout.CurrentLink()); lerr == nil {
		return res, fmt.Errorf("bundle: %s exists but is not a tempest-<version> symlink", layout.CurrentLink())
	}

	if existingVersion != "" {
		if !opts.Upgrade {
			return res, fmt.Errorf("%w (installed version %s at %s)", ErrNeedsUpgrade, existingVersion, opts.Prefix)
		}
		if opts.BackupDir == "" {
			opts.BackupDir = filepath.Join(opts.Localstatedir, "sandstorm", "backups")
		}
		applyRes, err := update.Apply(ctx, update.ApplyOptions{
			Layout:             layout,
			Manifest:           m,
			CurrentVersion:     existingVersion,
			AllowMajor:         true,
			Service:            opts.Service,
			HealthCheck:        opts.HealthCheck,
			Backup:             opts.Backup,
			BackupDir:          opts.BackupDir,
			SetCap:             opts.SetCap,
			Now:                opts.Now,
			Log:                log,
			ArchivePath:        opts.BundlePath,
			HealthTimeout:      opts.HealthTimeout,
			HealthPollInterval: opts.HealthPollInterval,
		})
		res = InstallResult{
			Version:    m.Version,
			OldVersion: applyRes.OldVersion,
			Upgraded:   true,
			Prefix:     opts.Prefix,
			BackupPath: applyRes.BackupPath,
			RolledBack: applyRes.RolledBack,
		}
		if err == nil {
			if upErr := updateOwnershipAfterUpgrade(layout, opts, m, existingVersion); upErr != nil {
				log.Warn("could not update the ownership manifest after upgrade", "error", upErr)
			}
		}
		return res, err
	}

	// Fresh install.
	versionDir := layout.VersionDir(m.Version)
	if _, err := os.Lstat(versionDir); err == nil {
		return res, fmt.Errorf("bundle: target version directory %s already exists", versionDir)
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("bundle: checking target version directory: %w", err)
	}
	staging, err := os.MkdirTemp(layout.StagingRoot(), ".bundle-stage-*")
	if err != nil {
		if mkErr := os.MkdirAll(layout.StagingRoot(), 0755); mkErr != nil {
			return res, mkErr
		}
		staging, err = os.MkdirTemp(layout.StagingRoot(), ".bundle-stage-*")
		if err != nil {
			return res, err
		}
	}
	defer func() {
		_ = os.RemoveAll(staging)
		removeEmptyParents(filepath.Dir(staging))
	}()
	if err := update.ExtractVerified(opts.BundlePath, staging, m.Files); err != nil {
		return res, err
	}

	uid, gid, err := lookupIDs(opts.User, opts.Group)
	if err != nil {
		return res, err
	}

	var installed []string
	rollback := func() {
		for i := len(installed) - 1; i >= 0; i-- {
			removePath(installed[i])
		}
	}

	// Binaries go into the version directory.
	if err := os.MkdirAll(versionDir, 0755); err != nil {
		return res, err
	}
	installed = append(installed, versionDir)
	caps := map[string]string{}
	for _, b := range Binaries {
		caps[b.Name] = b.Caps
	}
	for _, b := range Binaries {
		src := filepath.Join(staging, filepath.FromSlash(b.Name))
		dst := filepath.Join(versionDir, b.Name)
		if err := moveFile(src, dst, 0750); err != nil {
			rollback()
			return res, fmt.Errorf("installing %s: %w", b.Name, err)
		}
		if err := chownFile(dst, 0, gid); err != nil {
			rollback()
			return res, fmt.Errorf("chown %s: %w", b.Name, err)
		}
		if c := caps[b.Name]; c != "" && opts.SetCap != nil {
			if err := opts.SetCap(dst, c); err != nil {
				rollback()
				return res, fmt.Errorf("setting capabilities on %s: %w", b.Name, err)
			}
		}
	}

	// Documentation tree and license.
	docDir := filepath.Join(opts.Prefix, DocsDir)
	installedDoc := false
	docRoot := filepath.Join(staging, DocsDir)
	if _, err := os.Stat(docRoot); err == nil {
		if err := os.MkdirAll(docDir, 0755); err != nil {
			rollback()
			return res, err
		}
		installed = append(installed, docDir)
		installedDoc = true
		err = filepath.WalkDir(docRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(docRoot, p)
			if err != nil {
				return err
			}
			if d.IsDir() {
				return os.MkdirAll(filepath.Join(docDir, rel), 0755)
			}
			if err := moveFile(p, filepath.Join(docDir, rel), 0644); err != nil {
				return err
			}
			return chownFile(filepath.Join(docDir, rel), 0, gid)
		})
		if err != nil {
			rollback()
			return res, err
		}
	}
	if licenseSrc := filepath.Join(staging, LicenseName); fileExists(licenseSrc) {
		if !installedDoc {
			if err := os.MkdirAll(docDir, 0755); err != nil {
				rollback()
				return res, err
			}
			installed = append(installed, docDir)
		}
		if err := moveFile(licenseSrc, filepath.Join(docDir, LicenseName), 0644); err != nil {
			rollback()
			return res, err
		}
		_ = chownFile(filepath.Join(docDir, LicenseName), 0, gid)
	}

	// State directories and temp dir.
	mntDir := filepath.Join(opts.Localstatedir, "sandstorm", "mnt")
	if err := ensureInstallDir(filepath.Join(opts.Prefix, "var"), 0755, -1, -1); err != nil {
		rollback()
		return res, err
	}
	if err := ensureInstallDir(filepath.Join(opts.Localstatedir, "sandstorm"), 0755, -1, -1); err != nil {
		rollback()
		return res, err
	}
	if err := ensureInstallDir(mntDir, 0755, -1, -1); err != nil {
		rollback()
		return res, err
	}
	if err := ensureInstallDir(opts.TempDir, 0700, uid, gid); err != nil {
		rollback()
		return res, err
	}

	// Env example template -> <prefix>/tempest.conf.example.
	envTmpl, err := os.ReadFile(filepath.Join(staging, EnvExampleName))
	if err != nil {
		rollback()
		return res, err
	}
	envExamplePath := opts.EnvFile + ".example"
	if err := writeFileForce(envExamplePath, []byte(RenderEnvExample(string(envTmpl), opts.EnvFile)), 0644); err != nil {
		rollback()
		return res, err
	}
	installed = append(installed, envExamplePath)

	// Unit template -> <systemdDir>/tempest.service unless one exists and
	// --force is not set.
	unitTmpl, err := os.ReadFile(filepath.Join(staging, ServiceTemplateName))
	if err != nil {
		rollback()
		return res, err
	}
	unitPath := filepath.Join(opts.SystemdDir, "tempest.service")
	unitContent := []byte(RenderServiceUnit(string(unitTmpl), ServiceConfig{
		User:          opts.User,
		Group:         opts.Group,
		Bindir:        opts.Bindir,
		Localstatedir: opts.Localstatedir,
		TempDir:       opts.TempDir,
		EnvFile:       opts.EnvFile,
	}))
	wroteUnit := false
	if opts.Force {
		if err := writeFileForce(unitPath, unitContent, 0644); err != nil {
			rollback()
			return res, err
		}
		wroteUnit = true
	} else {
		wrote, err := writeFileIfAbsent(unitPath, unitContent, 0644)
		if err != nil {
			rollback()
			return res, err
		}
		wroteUnit = wrote
	}
	if wroteUnit {
		installed = append(installed, unitPath)
	}

	// Stable symlinks: <prefix>/latest and <bindir>/{tempest,spk}.
	latest := layout.CurrentLink()
	if err := installSymlink(latest, update.VersionName(m.Version)); err != nil {
		rollback()
		return res, err
	}
	installed = append(installed, latest)
	for _, name := range []string{"tempest", "spk"} {
		link := filepath.Join(opts.Bindir, name)
		target, err := filepath.Rel(opts.Bindir, latest+"/"+name)
		if err != nil {
			rollback()
			return res, err
		}
		if err := installSymlink(link, target); err != nil {
			rollback()
			return res, err
		}
		installed = append(installed, link)
	}

	// Ownership manifest.
	manifestOut := filepath.Join(opts.Prefix, OwnershipFileName)
	paths := append([]string{}, installed...)
	paths = append(paths, manifestOut)
	own := Ownership{
		Version:     m.Version,
		Channel:     m.Channel,
		Bundle:      filepath.Base(opts.BundlePath),
		InstalledAt: opts.Now().UTC().Format(time.RFC3339),
		Paths:       paths,
	}
	ownBody, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		rollback()
		return res, err
	}
	ownBody = append(ownBody, '\n')
	if err := os.WriteFile(manifestOut, ownBody, 0644); err != nil {
		rollback()
		return res, err
	}

	return InstallResult{
		Version:   m.Version,
		WroteUnit: wroteUnit,
		UnitPath:  unitPath,
		Prefix:    opts.Prefix,
	}, nil
}

// updateOwnershipAfterUpgrade refreshes bundle-install.json after a
// successful --upgrade so uninstall records and removes the release that is
// now active. The previous version directory was moved aside by the updater
// (tempest-<old>.old) and is no longer listed.
func updateOwnershipAfterUpgrade(layout update.Layout, opts InstallOptions, m update.Manifest, oldVersion string) error {
	manifestOut := filepath.Join(opts.Prefix, OwnershipFileName)
	body, err := os.ReadFile(manifestOut)
	if err != nil {
		return err
	}
	var own Ownership
	if err := json.Unmarshal(body, &own); err != nil {
		return err
	}
	oldDir := layout.VersionDir(oldVersion)
	seen := map[string]bool{}
	var paths []string
	add := func(p string) {
		p = filepath.Clean(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		paths = append(paths, p)
	}
	for _, p := range own.Paths {
		if filepath.Clean(p) == oldDir {
			continue
		}
		add(p)
	}
	add(layout.VersionDir(m.Version))
	add(manifestOut)
	own.Version = m.Version
	own.Channel = m.Channel
	own.Bundle = filepath.Base(opts.BundlePath)
	own.InstalledAt = opts.Now().UTC().Format(time.RFC3339)
	own.Paths = paths
	out, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return os.WriteFile(manifestOut, out, 0644)
}

// Ownership is the bundle-install.json ownership manifest.
type Ownership struct {
	Version     string   `json:"version"`
	Channel     string   `json:"channel,omitempty"`
	Bundle      string   `json:"bundle,omitempty"`
	InstalledAt string   `json:"installedAt"`
	Paths       []string `json:"paths"`
}

// ServiceOwnership is the service-install.json manifest: the service
// definition paths (systemd unit, sysvinit or OpenRC script) that
// `tempest install-service` wrote for this prefix. Uninstall removes only the
// paths recorded here, so a pre-existing unowned file is left alone.
type ServiceOwnership struct {
	Type         string   `json:"type,omitempty"`
	ServicePaths []string `json:"servicePaths"`
}

// RecordServicePath adds path to <prefix>/service-install.json (creating it if
// needed), recording the service type when given. It refuses paths whose base
// name is not a Tempest service file.
func RecordServicePath(prefix, kind, path string) error {
	if prefix == "" {
		return errors.New("bundle: no install prefix")
	}
	if !ownedServiceBase(filepath.Base(path)) {
		return fmt.Errorf("bundle: refusing to record service path %q (unexpected base name)", path)
	}
	manifestPath := filepath.Join(prefix, ServiceOwnershipFileName)
	var own ServiceOwnership
	if body, err := os.ReadFile(manifestPath); err == nil {
		if err := json.Unmarshal(body, &own); err != nil {
			return fmt.Errorf("parsing %s: %w", manifestPath, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading %s: %w", manifestPath, err)
	}
	clean := filepath.Clean(path)
	found := false
	for _, p := range own.ServicePaths {
		if filepath.Clean(p) == clean {
			found = true
			break
		}
	}
	if !found {
		own.ServicePaths = append(own.ServicePaths, clean)
	}
	if kind != "" {
		own.Type = kind
	}
	if err := os.MkdirAll(prefix, 0755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	return os.WriteFile(manifestPath, body, 0644)
}

// ReadServiceOwnership loads <prefix>/service-install.json. A missing manifest
// returns an empty ownership value and nil error.
func ReadServiceOwnership(prefix string) (ServiceOwnership, error) {
	var own ServiceOwnership
	manifestPath := filepath.Join(prefix, ServiceOwnershipFileName)
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return own, nil
		}
		return own, err
	}
	if err := json.Unmarshal(body, &own); err != nil {
		return own, fmt.Errorf("parsing %s: %w", manifestPath, err)
	}
	return own, nil
}

func ownedServiceBase(base string) bool {
	switch base {
	case "tempest", "tempest.service":
		return true
	}
	return false
}

// UninstallOptions configures Uninstall.
type UninstallOptions struct {
	Prefix string
	Purge  bool
	Yes    bool
	Stdout io.Writer
}

// UninstallResult reports what Uninstall removed or preserved.
type UninstallResult struct {
	Removed       []string
	DataPreserved string
	DataRemoved   string
}

// Uninstall removes only the paths recorded in <prefix>/bundle-install.json.
// It refuses a source-install tree with no ownership manifest, refuses when
// user data exists unless --yes or --purge is given, never deletes a version
// directory newer than the recorded one, and keeps data (reporting its path)
// unless --purge is given.
func Uninstall(opts UninstallOptions) (UninstallResult, error) {
	var res UninstallResult
	if opts.Prefix == "" {
		return res, errors.New("bundle: no install prefix")
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	manifestPath := filepath.Join(opts.Prefix, OwnershipFileName)
	cleanPrefix := filepath.Clean(opts.Prefix)
	serviceOwn, err := ReadServiceOwnership(cleanPrefix)
	if err != nil {
		return res, err
	}
	serviceManifestPath := filepath.Join(cleanPrefix, ServiceOwnershipFileName)
	removeServiceFiles := func() error {
		for _, p := range serviceOwn.ServicePaths {
			p = filepath.Clean(p)
			if !ownedServiceBase(filepath.Base(p)) {
				continue
			}
			if err := removePath(p); err != nil {
				return err
			}
			res.Removed = append(res.Removed, p)
		}
		if len(serviceOwn.ServicePaths) > 0 {
			if err := os.Remove(serviceManifestPath); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("removing %s: %w", serviceManifestPath, err)
			}
			res.Removed = append(res.Removed, serviceManifestPath)
		}
		return nil
	}
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			if len(serviceOwn.ServicePaths) > 0 {
				return res, removeServiceFiles()
			}
			if looksLikeSourceInstall(opts.Prefix) {
				return res, ErrSourceInstall
			}
			return res, fmt.Errorf("no bundle installation found under %s (missing %s)", opts.Prefix, OwnershipFileName)
		}
		return res, fmt.Errorf("reading %s: %w", manifestPath, err)
	}
	var own Ownership
	if err := json.Unmarshal(body, &own); err != nil {
		return res, fmt.Errorf("parsing %s: %w", manifestPath, err)
	}
	if err := validateVersionComponent(own.Version); err != nil {
		return res, fmt.Errorf("ownership manifest: %w", err)
	}

	clean := filepath.Clean(opts.Prefix)
	sandstormDir := filepath.Join(clean, "var", "sandstorm")
	tempDir := filepath.Join(clean, "tmp")
	dataPath := ""
	if hasUserData(sandstormDir, tempDir) {
		dataPath = sandstormDir
		if !opts.Purge && !opts.Yes {
			return res, fmt.Errorf("%w in %s: pass --yes to uninstall and keep the data, or --purge to delete it", ErrDataPresent, dataPath)
		}
	}

	recordedVersionDir := filepath.Join(clean, update.VersionName(own.Version))
	var toRemove []string
	for _, p := range own.Paths {
		p = filepath.Clean(p)
		if p == manifestPath {
			continue
		}
		if !pathWithin(clean, p) {
			// The unit file may live outside the prefix. Only allow that one
			// path; anything else outside the prefix is ignored.
			if filepath.Base(p) != "tempest.service" {
				continue
			}
		}
		// Never delete a version directory newer than the recorded one.
		if filepath.Dir(p) == clean && strings.HasPrefix(filepath.Base(p), "tempest-") &&
			!strings.HasSuffix(filepath.Base(p), ".old") {
			if p != recordedVersionDir {
				continue
			}
		}
		toRemove = append(toRemove, p)
	}
	if len(toRemove) == 0 {
		return res, fmt.Errorf("ownership manifest %s lists no removable paths", manifestPath)
	}
	for _, p := range toRemove {
		if err := removePath(p); err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, p)
	}
	if err := os.Remove(manifestPath); err != nil && !os.IsNotExist(err) {
		return res, fmt.Errorf("removing %s: %w", manifestPath, err)
	}
	res.Removed = append(res.Removed, manifestPath)
	if err := removeServiceFiles(); err != nil {
		return res, err
	}

	if opts.Purge {
		if err := os.RemoveAll(sandstormDir); err != nil {
			return res, fmt.Errorf("removing %s: %w", sandstormDir, err)
		}
		if err := os.RemoveAll(tempDir); err != nil {
			return res, fmt.Errorf("removing %s: %w", tempDir, err)
		}
		res.DataRemoved = sandstormDir
		removeEmptyParents(filepath.Join(clean, "var"))
		fmt.Fprintf(opts.Stdout, "removed data in %s\n", sandstormDir)
		return res, nil
	}
	if dataPath != "" {
		res.DataPreserved = dataPath
		fmt.Fprintf(opts.Stdout, "data preserved in %s (pass --purge to remove)\n", dataPath)
		return res, nil
	}
	// No data: clean up the now-empty state directories install created.
	removeEmptyParents(sandstormDir)
	removeEmptyParents(filepath.Join(clean, "var"))
	_ = os.Remove(tempDir)
	return res, nil
}

func looksLikeSourceInstall(prefix string) bool {
	clean := filepath.Clean(prefix)
	if _, err := os.Lstat(filepath.Join(clean, "latest")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(clean, "config.json")); err == nil {
		return true
	}
	matches, _ := filepath.Glob(filepath.Join(clean, "tempest-*"))
	return len(matches) > 0
}

// hasUserData reports whether the data directory contains anything beyond
// install-created empty mount points, or the temp directory contains entries.
func hasUserData(sandstormDir, tempDir string) bool {
	entries, err := os.ReadDir(sandstormDir)
	if err == nil {
		for _, e := range entries {
			if e.Name() == "mnt" && e.IsDir() {
				sub, _ := os.ReadDir(filepath.Join(sandstormDir, "mnt"))
				if len(sub) == 0 {
					continue
				}
			}
			return true
		}
	}
	if entries, err := os.ReadDir(tempDir); err == nil && len(entries) > 0 {
		return true
	}
	return false
}

func removePath(p string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.IsDir() {
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("removing %s: %w", p, err)
		}
		return nil
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing %s: %w", p, err)
	}
	return nil
}

func removeEmptyParents(dir string) {
	for {
		if err := os.Remove(dir); err != nil {
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

func pathWithin(base, p string) bool {
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func moveFile(src, dst string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	if err := os.Chmod(dst, mode); err != nil {
		return err
	}
	return nil
}

func writeFileIfAbsent(p string, content []byte, mode fs.FileMode) (bool, error) {
	if _, err := os.Stat(p); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := writeFileForce(p, content, mode); err != nil {
		return false, err
	}
	return true, nil
}

func writeFileForce(p string, content []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(p, content, mode); err != nil {
		return err
	}
	return os.Chmod(p, mode)
}

func installSymlink(link, target string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(link), ".symlink-*")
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
	if err := os.Rename(tmpName, link); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func ensureInstallDir(p string, mode fs.FileMode, uid, gid int) error {
	if err := os.MkdirAll(p, mode); err != nil {
		return err
	}
	if err := os.Chmod(p, mode); err != nil {
		return err
	}
	return chownFile(p, uid, gid)
}

// lookupIDs resolves the service user and group when running as root. An
// unprivileged install (tests, a user temp prefix) skips ownership changes.
func lookupIDs(userName, groupName string) (uid, gid int, err error) {
	if os.Geteuid() != 0 {
		return -1, -1, nil
	}
	g, err := user.LookupGroup(groupName)
	if err != nil {
		return -1, -1, fmt.Errorf("looking up group %q: %w", groupName, err)
	}
	gid, err = strconv.Atoi(g.Gid)
	if err != nil {
		return -1, -1, err
	}
	u, err := user.Lookup(userName)
	if err != nil {
		return -1, -1, fmt.Errorf("looking up user %q: %w", userName, err)
	}
	uid, err = strconv.Atoi(u.Uid)
	if err != nil {
		return -1, -1, err
	}
	return uid, gid, nil
}

func chownFile(p string, uid, gid int) error {
	if os.Geteuid() != 0 {
		return nil
	}
	if uid < 0 && gid < 0 {
		return nil
	}
	return os.Chown(p, uid, gid)
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func validateVersionComponent(v string) error {
	if v == "" {
		return errors.New("missing version")
	}
	if v == "." || v == ".." || strings.ContainsAny(v, "/\\") || strings.ContainsRune(v, 0) || strings.ContainsAny(v, " \t\r\n") {
		return fmt.Errorf("invalid version %q (want a single safe path component)", v)
	}
	return nil
}

func validArchivePath(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// BuildArchive converts entries into a tar.zst byte slice (test helper used
// by bundle package tests and callers that want to inspect an archive).
func BuildArchive(entries []Entry) ([]byte, error) {
	sorted := make([]Entry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	tw := tar.NewWriter(zw)
	for _, e := range sorted {
		mode := e.Mode
		if mode == 0 {
			mode = 0644
		}
		hdr := &tar.Header{Name: e.Name, Mode: int64(mode.Perm()), Size: int64(len(e.Data)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(e.Data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
