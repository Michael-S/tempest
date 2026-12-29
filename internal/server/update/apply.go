package update

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// defaultHealthTimeout is how long the new version has to answer
	// GET /health after a restart before the update is rolled back (R2).
	defaultHealthTimeout = 60 * time.Second
	// defaultHealthPollInterval is the gap between health probes.
	defaultHealthPollInterval = 500 * time.Millisecond
	// keepOldVersions is how many previous versions (".old" directories)
	// are kept after a successful update (R2).
	keepOldVersions = 2
	// maxArchiveBytes bounds one release archive download and
	// maxExtractedFile bounds one file inside it.
	maxArchiveBytes     = 1 << 30
	maxExtractedFile    = 512 << 20
	archiveFetchTimeout = 10 * time.Minute
)

// BinaryInstall describes one executable installed in a version directory
// (M5-05b R1). The three binaries move together so a rollback switches the
// server and its helpers as one unit.
type BinaryInstall struct {
	Name string
	// Caps is the file capability set applied with setcap(8) after
	// extraction; "" means none.
	Caps string
}

// InstallBinaries is the complete set of executables a version directory
// holds, with the capabilities `make install` gives them.
var InstallBinaries = []BinaryInstall{
	{Name: "tempest", Caps: "cap_net_bind_service+ep"},
	{Name: "tempest-sandbox-launcher", Caps: "cap_sys_admin,cap_net_admin,cap_mknod+ep"},
	{Name: "tempest-grain-agent"},
}

// Layout is the Sandstorm-like flat release layout:
//
//	<prefix>/tempest-1.2.3/{tempest,tempest-sandbox-launcher,tempest-grain-agent}
//	<prefix>/latest -> tempest-1.2.3
//	<prefix>/tempest-1.1.0.old/
//	<prefix>/staging/                       (download/extract workspace)
//	<prefix>/bin/tempest -> ../latest/tempest
type Layout struct {
	// Root is <prefix>.
	Root string
	// BinLink is the stable <prefix>/bin/tempest symlink. It points through
	// "latest", so the updater only has to move the "latest" symlink.
	BinLink string
}

// DefaultLayout returns the layout under prefix.
func DefaultLayout(prefix string) Layout {
	return Layout{
		Root:    prefix,
		BinLink: filepath.Join(prefix, "bin", "tempest"),
	}
}

// VersionName returns the directory/symlink-target name for a release.
func VersionName(version string) string {
	return "tempest-" + version
}

// VersionDir is the directory of an installed version.
func (l Layout) VersionDir(version string) string {
	return filepath.Join(l.Root, VersionName(version))
}

// CurrentLink is the stable symlink to the active version directory.
func (l Layout) CurrentLink() string {
	return filepath.Join(l.Root, "latest")
}

// CurrentDir is the active version directory through the latest symlink.
func (l Layout) CurrentDir() string {
	return l.CurrentLink()
}

// StagingRoot holds in-progress downloads and extractions.
func (l Layout) StagingRoot() string {
	return filepath.Join(l.Root, "staging")
}

// OldDir is the name the previous version directory gets after a successful
// swap (R2: rename the current dir to tempest-<version>.old).
func (l Layout) OldDir(version string) string {
	return filepath.Join(l.Root, VersionName(version)+".old")
}

// CurrentVersion reads the version the latest symlink points at.
func (l Layout) CurrentVersion() (string, error) {
	return l.currentVersion()
}

// currentVersion reads the version the latest symlink points at.
func (l Layout) currentVersion() (string, error) {
	target, err := os.Readlink(l.CurrentLink())
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", l.CurrentLink(), err)
	}
	name := filepath.Base(filepath.Clean(target))
	if !strings.HasPrefix(name, "tempest-") {
		return "", fmt.Errorf("reading %s: target %q is not tempest-<version>", l.CurrentLink(), target)
	}
	return strings.TrimPrefix(name, "tempest-"), nil
}

// ServiceManager controls the tempest service during an update. The updater
// refuses to run when Available reports an error rather than signalling an
// unrelated process tree (R5).
type ServiceManager interface {
	// Available reports whether this manager can control the tempest
	// service.
	Available() error
	Stop() error
	Start() error
}

// ApplyOptions configures Apply. The side-effecting collaborators are
// injectable so the swap, rollback and prune are testable without systemd,
// setcap(8) or a live server.
type ApplyOptions struct {
	Layout         Layout
	Manifest       Manifest
	CurrentVersion string
	// AllowMajor permits a major-version jump (R2).
	AllowMajor bool

	// Service stops and starts the tempest unit. Required.
	Service ServiceManager
	// HealthCheck probes the restarted server; a nil error means healthy.
	// Apply polls it for HealthTimeout before deciding to roll back.
	HealthCheck func(ctx context.Context) error
	// Backup snapshots the database to the given path before the swap. A
	// failure aborts the update (Pitfalls). Required.
	Backup func(dest string) error
	// BackupDir is where the pre-update backup is written.
	BackupDir string
	// SetCap applies file capabilities to an extracted binary path.
	SetCap func(path, caps string) error

	// HealthTimeout overrides the 60s health-check budget.
	HealthTimeout time.Duration
	// HealthPollInterval overrides the 500ms probe gap.
	HealthPollInterval time.Duration
	// Now is the clock for backup names and old-directory timestamps.
	Now func() time.Time
	// HTTPClient downloads the release archive.
	HTTPClient *http.Client
	// ArchivePath, when non-empty, is a local .tar.zst archive to apply
	// instead of downloading from Manifest.URL (M17-26 bundle upgrades). Its
	// SHA-256 is still verified against the manifest before extraction.
	ArchivePath string
	// Log receives progress lines; nil discards them.
	Log *slog.Logger
}

// ApplyResult describes what Apply did.
type ApplyResult struct {
	// UpToDate is true when the running version is already at or above the
	// manifest's version and nothing changed.
	UpToDate bool
	// OldVersion is the version that was running.
	OldVersion string
	// NewVersion is the manifest's version.
	NewVersion string
	// BackupPath is the database backup written before the swap.
	BackupPath string
	// RolledBack is true when the new version failed its health check and
	// the old version was restored.
	RolledBack bool
}

// Apply verifies the upgrade restrictions and applies the verified manifest
// manifest atomically: download, hash check, extract, backup, stop, swap,
// start, health check, prune. If the new version does not pass its health
// check within the budget, the old version is restored and restarted and an
// error is returned (R2, R6).
func Apply(ctx context.Context, opts ApplyOptions) (ApplyResult, error) {
	layout := opts.Layout
	res := ApplyResult{OldVersion: opts.CurrentVersion}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	m := opts.Manifest
	if err := m.Validate(); err != nil {
		return res, fmt.Errorf("invalid manifest: %w", err)
	}
	res.NewVersion = m.Version

	check := Check(opts.CurrentVersion, m)
	if !check.CurrentKnown {
		return res, fmt.Errorf("running version %q is not a release; refusing to apply an update", opts.CurrentVersion)
	}
	if check.UpToDate {
		res.UpToDate = true
		return res, nil
	}
	if check.RequiresIntermediate != "" {
		return res, fmt.Errorf("update refused: requires intermediate %s (running %s, target %s)",
			check.RequiresIntermediate, opts.CurrentVersion, m.Version)
	}
	if check.MajorJump && !opts.AllowMajor {
		return res, fmt.Errorf("update refused: major update needs --allow-major (%s -> %s)",
			opts.CurrentVersion, m.Version)
	}
	if layout.Root == "" {
		return res, errors.New("no install layout configured")
	}
	if opts.Service == nil {
		return res, errors.New("no service manager: refusing to update an install tempest did not start")
	}
	if err := opts.Service.Available(); err != nil {
		return res, fmt.Errorf("refusing to update: %w", err)
	}
	if opts.Backup == nil || opts.BackupDir == "" {
		return res, errors.New("no database backup configured; refusing to update")
	}
	if opts.HealthCheck == nil {
		return res, errors.New("no health check configured; refusing to update")
	}
	if opts.SetCap == nil {
		return res, errors.New("no setcap configured; refusing to update")
	}
	for _, bin := range InstallBinaries {
		if _, ok := m.Files[bin.Name]; !ok {
			return res, fmt.Errorf("manifest files: missing required binary %q", bin.Name)
		}
	}
	installed, err := layout.currentVersion()
	if err != nil {
		return res, err
	}
	if installed != opts.CurrentVersion {
		return res, fmt.Errorf("installed version is %q but the running binary reports %q; refusing to update",
			installed, opts.CurrentVersion)
	}

	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: archiveFetchTimeout}
	}

	newDir := layout.VersionDir(m.Version)
	oldDir := layout.OldDir(opts.CurrentVersion)
	if _, err := os.Lstat(newDir); err == nil {
		return res, fmt.Errorf("target version directory %s already exists", newDir)
	} else if !os.IsNotExist(err) {
		return res, fmt.Errorf("checking target version directory %s: %w", newDir, err)
	}

	// 1. Download, extract and verify in staging, all on the same
	// filesystem as Root so the move into place is a rename (Pitfalls).
	staging := filepath.Join(layout.StagingRoot(), m.Version)
	if err := os.MkdirAll(layout.StagingRoot(), 0755); err != nil {
		return res, fmt.Errorf("creating staging directory: %w", err)
	}
	if err := os.RemoveAll(staging); err != nil {
		return res, fmt.Errorf("clearing staging directory: %w", err)
	}
	if err := os.MkdirAll(staging, 0755); err != nil {
		return res, fmt.Errorf("creating staging directory: %w", err)
	}
	staged := true
	cleanupStaging := func() {
		if staged {
			_ = os.RemoveAll(staging)
		}
	}
	defer cleanupStaging()

	archivePath := opts.ArchivePath
	if archivePath != "" {
		if err := verifyFileSHA256(archivePath, m.SHA256); err != nil {
			return res, err
		}
	} else {
		archivePath = filepath.Join(layout.StagingRoot(), "."+m.Version+".tar.zst")
		if err := downloadArchive(ctx, client, m.URL, archivePath, m.SHA256); err != nil {
			return res, err
		}
		defer func() { _ = os.Remove(archivePath) }()
	}
	if err := extractVerified(archivePath, staging, m.Files); err != nil {
		return res, err
	}
	if err := prepareStagedFiles(layout, staging, m.Files, opts.SetCap, log); err != nil {
		return res, err
	}
	// Publish the verified release beside the running one before stopping
	// the service. Only the symlink swap and restart need the service down.
	if err := os.Rename(staging, newDir); err != nil {
		return res, fmt.Errorf("moving the new version into place: %w", err)
	}
	staged = false

	// 2. Back up the database before anything is stopped or swapped. A
	// failed backup aborts the update (Pitfalls).
	if err := os.MkdirAll(opts.BackupDir, 0755); err != nil {
		return res, fmt.Errorf("creating the backup directory: %w", err)
	}
	backupDest := filepath.Join(opts.BackupDir,
		fmt.Sprintf("pre-update-%s-%s.tar.zst", opts.CurrentVersion, now().UTC().Format("20060102T150405Z")))
	if err := opts.Backup(backupDest); err != nil {
		_ = os.RemoveAll(newDir)
		return res, fmt.Errorf("pre-update database backup failed; update aborted: %w", err)
	}
	res.BackupPath = backupDest
	log.Info("pre-update backup written", "path", backupDest)

	// 3. Stop, swap the latest symlink and start the new version.
	if err := opts.Service.Stop(); err != nil {
		_ = os.RemoveAll(newDir)
		return res, fmt.Errorf("stopping the tempest service: %w", err)
	}
	restartOld := func(cause error) (ApplyResult, error) {
		if err := os.RemoveAll(newDir); err != nil {
			log.Warn("update rollback: removing the new version directory failed", "path", newDir, "error", err)
		}
		if startErr := opts.Service.Start(); startErr != nil {
			return res, fmt.Errorf("%w; restarting the old version also failed: %w", cause, startErr)
		}
		return res, cause
	}
	if err := swapSymlink(layout.CurrentLink(), VersionName(m.Version)); err != nil {
		return restartOld(fmt.Errorf("swapping the latest symlink: %w", err))
	}

	// 4. Start the new version and wait for its health check. The old
	// version directory stays in place until the check passes (R6).
	startErr := opts.Service.Start()
	var healthErr error
	if startErr == nil {
		healthErr = waitHealthy(ctx, opts.HealthCheck, opts.HealthTimeout, opts.HealthPollInterval)
	}
	if startErr != nil || healthErr != nil {
		reason := ""
		if startErr != nil {
			reason = fmt.Sprintf("the new version did not start: %v", startErr)
		} else {
			reason = fmt.Sprintf("the new version failed its health check: %v", healthErr)
		}
		log.Error("update failed; rolling back", "reason", reason)
		rbErr := rollback(layout, opts.Service, opts.CurrentVersion, m.Version, log)
		res.RolledBack = rbErr == nil
		if rbErr != nil {
			return res, fmt.Errorf("%s; rollback failed: %w", reason, rbErr)
		}
		return res, fmt.Errorf("%s; rolled back to %s", reason, opts.CurrentVersion)
	}

	// Health passed. Move the old release aside for rollback retention and
	// prune older ones, keeping the two most recent.
	oldVersionDir := layout.VersionDir(opts.CurrentVersion)
	if err := os.RemoveAll(oldDir); err != nil {
		log.Warn("could not remove a stale old version directory", "path", oldDir, "error", err)
	} else if err := os.Rename(oldVersionDir, oldDir); err != nil {
		log.Warn("could not move the old version aside", "path", oldVersionDir, "error", err)
	} else if err := os.Chtimes(oldDir, now(), now()); err != nil {
		log.Warn("could not update the old version directory's timestamp", "path", oldDir, "error", err)
	}
	if err := pruneOldVersions(layout, keepOldVersions, log); err != nil {
		// The update itself succeeded; a pruning failure is a warning, not
		// a rollback trigger.
		log.Warn("could not prune old versions", "error", err)
	}
	return res, nil
}

// rollback restores oldVersion after newVersion failed to come up. The failed
// directory is removed, the latest symlink switched back and the old service
// started.
func rollback(layout Layout, svc ServiceManager, oldVersion, newVersion string, log *slog.Logger) error {
	// Stop whatever is left of the failed attempt; ignore errors because it
	// may never have started.
	if err := svc.Stop(); err != nil {
		log.Debug("rollback: stopping the failed update", "error", err)
	}
	failedDir := layout.VersionDir(newVersion)
	if err := os.RemoveAll(failedDir); err != nil {
		log.Warn("rollback: removing the failed version directory failed", "path", failedDir, "error", err)
	}
	if err := swapSymlink(layout.CurrentLink(), VersionName(oldVersion)); err != nil {
		return fmt.Errorf("switching the latest symlink back: %w", err)
	}
	if err := svc.Start(); err != nil {
		return fmt.Errorf("starting the old version: %w", err)
	}
	return nil
}

// pruneOldVersions removes all but keep most recently replaced ".old"
// version directories. It never removes the directory latest points at.
func pruneOldVersions(layout Layout, keep int, log *slog.Logger) error {
	current, err := layout.currentVersion()
	if err != nil {
		// Without a current target, removing anything could delete the
		// running version; do nothing.
		return nil
	}
	entries, err := os.ReadDir(layout.Root)
	if err != nil {
		return err
	}
	type oldVersion struct {
		name string
		mod  time.Time
	}
	var olds []oldVersion
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), ".old") || !strings.HasPrefix(e.Name(), "tempest-") {
			continue
		}
		if e.Name() == VersionName(current)+".old" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		olds = append(olds, oldVersion{name: e.Name(), mod: info.ModTime()})
	}
	if len(olds) <= keep {
		return nil
	}
	sort.Slice(olds, func(i, j int) bool {
		if !olds[i].mod.Equal(olds[j].mod) {
			return olds[i].mod.After(olds[j].mod)
		}
		return olds[i].name > olds[j].name
	})
	for _, old := range olds[keep:] {
		p := filepath.Join(layout.Root, old.name)
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("removing old version %s: %w", p, err)
		}
		log.Info("pruned old version", "path", p)
	}
	return nil
}

// swapSymlink atomically points linkPath at target: it creates a temporary
// symlink beside it and renames it over the old one (atomic on POSIX).
func swapSymlink(linkPath, target string) error {
	dir := filepath.Dir(linkPath)
	tmp, err := os.CreateTemp(dir, ".current-*")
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
	if err := os.Rename(tmpName, linkPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// downloadArchive fetches url to dest and verifies its SHA-256 against
// wantSHA before renaming it into place. A mismatch is a hard error (R2).
func downloadArchive(ctx context.Context, client *http.Client, url, dest, wantSHA string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: unexpected HTTP status %s", url, resp.Status)
	}
	out, err := os.CreateTemp(filepath.Dir(dest), ".archive-*")
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	tmpName := out.Name()
	cleanup := func() {
		_ = out.Close()
		_ = os.Remove(tmpName)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		cleanup()
		return fmt.Errorf("download %s: %w", url, err)
	}
	if n > maxArchiveBytes {
		cleanup()
		return fmt.Errorf("download %s: archive exceeds %d bytes", url, maxArchiveBytes)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("download %s: %w", url, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantSHA) {
		_ = os.Remove(tmpName)
		return fmt.Errorf("archive sha256 mismatch: got %s, want %s", got, wantSHA)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("download %s: %w", url, err)
	}
	return nil
}

// VerifyArchiveSHA256 verifies that the file at archivePath has the given hex
// SHA-256 digest (M17-26: bundles verify the archive before extracting it).
func VerifyArchiveSHA256(archivePath, wantSHA string) error {
	return verifyFileSHA256(archivePath, wantSHA)
}

func verifyFileSHA256(archivePath, wantSHA string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("opening archive %s: %w", archivePath, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxArchiveBytes+1))
	if err != nil {
		return fmt.Errorf("reading archive %s: %w", archivePath, err)
	}
	if n > maxArchiveBytes {
		return fmt.Errorf("archive %s exceeds %d bytes", archivePath, maxArchiveBytes)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantSHA) {
		return fmt.Errorf("archive sha256 mismatch: got %s, want %s", got, wantSHA)
	}
	return nil
}

// ExtractVerified extracts a tar.zst archive into dest, accepting only the
// regular files listed in files and verifying each file's SHA-256 against the
// manifest. Directories and entries not listed in the manifest are refused.
// It is exported for the release-bundle installer (M17-26), which uses the
// same verification rules as the in-place updater.
func ExtractVerified(archivePath, dest string, files map[string]string) error {
	return extractVerified(archivePath, dest, files)
}

// extractVerified extracts a tar.zst archive into dest, accepting only the
// regular files listed in files and verifying each file's SHA-256 against the
// manifest. Directories and entries not listed in the manifest are refused
// (unexpected entries mean the archive is not the one the manifest describes).
func extractVerified(archivePath, dest string, files map[string]string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return fmt.Errorf("opening archive: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	seen := make(map[string]bool, len(files))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("reading archive: %w", err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("archive entry %q: unsupported tar entry type %d", hdr.Name, hdr.Typeflag)
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		want, ok := files[name]
		if !ok {
			return fmt.Errorf("archive entry %q is not listed in the manifest", hdr.Name)
		}
		if seen[name] {
			return fmt.Errorf("archive entry %q appears more than once", hdr.Name)
		}
		seen[name] = true
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(filepath.Separator)) {
			return fmt.Errorf("archive entry %q escapes the staging directory", hdr.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0750)
		if err != nil {
			return err
		}
		h := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(tr, maxExtractedFile+1))
		closeErr := out.Close()
		if copyErr != nil {
			return fmt.Errorf("extracting %q: %w", name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("extracting %q: %w", name, closeErr)
		}
		if n > maxExtractedFile {
			return fmt.Errorf("archive entry %q exceeds %d bytes", name, maxExtractedFile)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("file %q: sha256 mismatch: got %s, want %s", name, got, want)
		}
	}
	for name := range files {
		if !seen[name] {
			return fmt.Errorf("archive is missing %q listed in the manifest", name)
		}
	}
	return nil
}

// prepareStagedFiles sets ownership, mode and capabilities on the extracted
// files before the swap, so a failure here aborts while the old version is
// still running. Ownership is copied from the currently installed tempest
// binary; modes are 0750 and the known binaries get their capabilities via
// setcap (M5-05b decision 4). Chown runs only as root: unprivileged callers
// (tests) keep their own ownership, and an installed server's updater runs as
// root because it also has to stop the unit.
func prepareStagedFiles(layout Layout, staging string, files map[string]string, setCap func(string, string) error, log *slog.Logger) error {
	caps := make(map[string]string, len(InstallBinaries))
	for _, b := range InstallBinaries {
		caps[b.Name] = b.Caps
	}
	var uid, gid = -1, -1
	if os.Geteuid() == 0 {
		fi, err := os.Stat(filepath.Join(layout.CurrentDir(), "tempest"))
		if err != nil {
			return fmt.Errorf("reading the installed tempest ownership: %w", err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return errors.New("cannot read the installed tempest ownership")
		}
		uid, gid = int(st.Uid), int(st.Gid)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		target := filepath.Join(staging, filepath.FromSlash(name))
		if err := os.Chmod(target, 0750); err != nil {
			return fmt.Errorf("setting mode on %s: %w", name, err)
		}
		if uid >= 0 {
			if err := os.Chown(target, uid, gid); err != nil {
				return fmt.Errorf("setting ownership on %s: %w", name, err)
			}
		}
		if c := caps[name]; c != "" {
			if err := setCap(target, c); err != nil {
				return fmt.Errorf("setting capabilities on %s: %w", name, err)
			}
		}
	}
	if log != nil {
		log.Debug("staged binaries prepared", "count", len(names))
	}
	return nil
}

// waitHealthy polls check until it returns nil or timeout elapses.
func waitHealthy(ctx context.Context, check func(context.Context) error, timeout, interval time.Duration) error {
	if timeout <= 0 {
		timeout = defaultHealthTimeout
	}
	if interval <= 0 {
		interval = defaultHealthPollInterval
	}
	deadline := time.Now().Add(timeout)
	var last error
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if last == nil {
				last = errors.New("no answer")
			}
			return fmt.Errorf("health check did not pass within %s: %w", timeout, last)
		}
		attemptTimeout := 2 * time.Second
		if remaining < attemptTimeout {
			attemptTimeout = remaining
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		err := check(attemptCtx)
		cancel()
		if err == nil {
			return nil
		}
		last = err
		wait := interval
		if left := time.Until(deadline); left < wait {
			if left < 0 {
				left = 0
			}
			wait = left
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}
