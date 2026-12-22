package servermain

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// Limits for a grain restore upload. The archive body is streamed to a temp
// file, so the request size is bounded before it can exhaust memory; the
// per-entry and total limits bound what extraction can write (a zip bomb's
// compressed size says nothing about its contents).
//
// These are variables so tests can shrink them; production never reassigns
// them.
var (
	maxRestoreArchiveBytes  uint64 = 2 << 30   // 2 GiB, request and extracted total
	maxRestoreFileBytes     uint64 = 256 << 20 // 256 MiB per file
	maxRestoreMetadataBytes uint64 = 1 << 20   // 1 MiB; a GrainInfo is tiny
)

// errZipSlip is returned when a zip entry would be written outside the
// staging directory: an absolute name, a ".." component, or a symlink whose
// target escapes.
var errZipSlip = errors.New("archive entry escapes the restore directory")

// restoreError is an error with the HTTP status the restore endpoint should
// report for it. Anything else is a server-side failure (500).
type restoreError struct {
	status int
	msg    string
}

func (e *restoreError) Error() string { return e.msg }

func restoreErr(status int, format string, args ...any) error {
	return &restoreError{status: status, msg: fmt.Sprintf(format, args...)}
}

// grainBackupMetadata is the part of a backup's `metadata` file the restore
// path acts on. The full grain.GrainInfo is not kept: the users list is
// informational (M1-03a) and sharing is not restored, and the title must be
// sanitised before it is stored.
type grainBackupMetadata struct {
	Title      string
	AppID      string
	AppVersion uint32
}

// handleGrainRestore implements POST /grain/restore: it accepts a backup zip
// produced by POST /grain/{id}/backup and creates a new grain owned by the
// caller with the archived data.
//
// The request body is a raw application/zip stream, not multipart: the only
// field is the archive, and streaming it avoids buffering in memory. The body
// is copied to a file under tempDir first because archive/zip needs random
// access to the central directory.
//
// Restore is a two-phase operation. The archive's metadata is validated
// against the installed packages, the var/ tree is extracted into a staging
// directory, and only then is the staging directory renamed into place and
// the grain row inserted. A failure at any point leaves no grain visible in
// the caller's keyring and no directory under grainsDir.
//
// M5-08 documents this endpoint for operators.
func (s *server) handleGrainRestore(w http.ResponseWriter, req *http.Request) {
	sess, _, err := s.readUserSession(req)
	if err != nil {
		s.log.Debug("restore denied: no live user session", "error", err)
		if errors.Is(err, errSessionRejected) {
			session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
		}
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}

	// Resolve the caller once. Restoring creates a grain, so it has the same
	// role requirement as creating one through the app UI (pkgController.Create):
	// a visitor may not. Unlike the backup path this may mint an account for an
	// unknown credential, which is correct for a creating operation.
	accountID, role, err := s.restoreAccountID(sess)
	if err != nil {
		if errors.Is(err, errRestoreNeedsUserRole) {
			http.Error(w, "restoring a grain requires the user role", http.StatusForbidden)
			return
		}
		s.log.Error("restore: resolving account", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// Bound concurrent uploads (M13-08, M14-05): each one can hold up to
	// maxRestoreArchiveBytes of temp space, and at most one upload per account
	// may run at a time. The slot is acquired after the role check so a
	// visitor cannot occupy it, and released on every return path. A request
	// that finds no slot is refused before its body is read, so it creates no
	// temp file and no grain.
	release, ok := s.restoreSlots.Acquire(accountID)
	if !ok {
		s.respondRestoreError(w, restoreErr(http.StatusTooManyRequests,
			"too many restores in progress; try again later"))
		return
	}
	defer release()

	archivePath, err := s.receiveRestoreUpload(w, req)
	if err != nil {
		s.respondRestoreError(w, err)
		return
	}
	defer func() { _ = os.Remove(archivePath) }()

	meta, err := readGrainBackupMetadata(archivePath)
	if err != nil {
		s.respondRestoreError(w, err)
		return
	}

	pkg, err := s.packageForRestore(accountID, role, meta)
	if err != nil {
		s.respondRestoreError(w, err)
		return
	}

	title, err := s.uniqueRestoreTitle(accountID, meta.Title)
	if err != nil {
		s.log.Error("restore: choosing title", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	newID, err := s.restoreGrainData(accountID, pkg, title, archivePath)
	if err != nil {
		s.respondRestoreError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(struct {
		ID string `json:"id"`
	}{ID: string(newID)}); err != nil {
		// The grain is already restored and the 201 is committed; logging is
		// all that is left.
		s.log.Error("restore: writing response", "grainID", newID, "error", err)
	}
}

// errRestoreNeedsUserRole reports that the caller authenticated but does not
// hold the user role.
var errRestoreNeedsUserRole = errors.New("restoring a grain requires the user role")

// restoreAccountID resolves the session's account and role, and checks that
// the account holds the user role.
func (s *server) restoreAccountID(sess session.UserSession) (types.AccountID, types.Role, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()

	accountID, err := tx.CredentialAccount(sess.Credential)
	if err != nil {
		return "", "", fmt.Errorf("resolving credential: %w", err)
	}
	role, err := tx.CredentialRole(sess.Credential)
	if err != nil {
		return "", "", fmt.Errorf("resolving role: %w", err)
	}
	if !role.Encompasses(types.RoleUser) {
		return "", "", errRestoreNeedsUserRole
	}
	return accountID, role, nil
}

// receiveRestoreUpload copies the request body to a temp file and returns its
// path. The caller removes the file. The body is bounded by
// maxRestoreArchiveBytes before and during the copy, and by a longer read
// deadline than the middleware's ordinary budget (M13-08): a real multi-
// gigabyte restore takes minutes, but a stuck upload is still bounded.
func (s *server) receiveRestoreUpload(w http.ResponseWriter, req *http.Request) (string, error) {
	clearDeadline := s.setRestoreBodyDeadline(w)
	defer clearDeadline()
	if req.ContentLength > 0 && uint64(req.ContentLength) > maxRestoreArchiveBytes {
		return "", restoreErr(http.StatusRequestEntityTooLarge,
			"backup is larger than the %d byte limit", maxRestoreArchiveBytes)
	}
	if err := os.MkdirAll(s.tempDir(), 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.tempDir(), "grain-restore-*.zip")
	if err != nil {
		return "", err
	}
	path := f.Name()
	n, err := io.Copy(f, io.LimitReader(req.Body, int64(maxRestoreArchiveBytes)+1))
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(path)
		return "", restoreErr(http.StatusBadRequest, "reading backup upload: %v", err)
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return "", closeErr
	}
	if uint64(n) > maxRestoreArchiveBytes {
		_ = os.Remove(path)
		return "", restoreErr(http.StatusRequestEntityTooLarge,
			"backup is larger than the %d byte limit", maxRestoreArchiveBytes)
	}
	return path, nil
}

// readGrainBackupMetadata opens the archive and decodes its single `metadata`
// entry. The metadata is a raw canonical capnp message (M1-03a): one segment
// with no stream framing, read through a single-segment Message rather than
// capnp.Unmarshal.
func readGrainBackupMetadata(archivePath string) (grainBackupMetadata, error) {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"backup is not a zip archive: %v", err)
	}
	defer func() { _ = zr.Close() }()

	var (
		metaBytes []byte
		found     bool
	)
	for _, f := range zr.File {
		if normalizeZipName(f.Name) != "metadata" {
			continue
		}
		if found {
			return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
				"backup has more than one metadata entry")
		}
		found = true
		metaBytes, err = readZipEntry(f, maxRestoreMetadataBytes)
		if err != nil {
			return grainBackupMetadata{}, err
		}
	}
	if !found {
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"backup has no metadata entry")
	}

	msg := &capnp.Message{Arena: capnp.SingleSegment(metaBytes)}
	info, err := grain.ReadRootGrainInfo(msg)
	if err != nil {
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"backup metadata is not a grain.GrainInfo: %v", err)
	}
	title, err := info.Title()
	if err != nil {
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"reading backup title: %v", err)
	}
	appID, err := info.AppId()
	if err != nil {
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"reading backup app id: %v", err)
	}
	if appID == "" {
		// Backups made before M1-06, or of a package whose app id could not be
		// recovered, cannot be matched to an installed app. Say which field is
		// missing instead of failing later on an empty lookup.
		return grainBackupMetadata{}, restoreErr(http.StatusBadRequest,
			"backup metadata has no app id; it was made before app identity "+
				"was recorded (or the package's app id could not be recovered), "+
				"so it cannot be matched to an installed app")
	}
	return grainBackupMetadata{
		Title:      title,
		AppID:      appID,
		AppVersion: info.AppVersion(),
	}, nil
}

// packageForRestore finds the installed package a backup belongs to and
// checks that the server can run its data. A backup made by a newer version
// of the app may need schema migrations the installed version does not have,
// so it is refused rather than opened.
//
// Only packages the caller may use count as "installed": a global package,
// their own, or any package for an admin. Another user's private package must
// not be reachable by naming its appId in a backup.
func (s *server) packageForRestore(
	accountID types.AccountID,
	role types.Role,
	meta grainBackupMetadata,
) (database.Package, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return database.Package{}, err
	}
	defer tx.Rollback()

	pkgs, err := tx.PackagesByAppId(meta.AppID)
	if err != nil {
		return database.Package{}, fmt.Errorf("looking up app %q: %w", meta.AppID, err)
	}
	if len(pkgs) == 0 {
		return database.Package{}, restoreErr(http.StatusConflict,
			"the backup is for app %q, which is not installed on this server; "+
				"install the app first, then restore the backup", meta.AppID)
	}
	var accessible []database.Package
	for _, candidate := range pkgs {
		if packageAccessibleTo(role, accountID, candidate) {
			accessible = append(accessible, candidate)
		}
	}
	if len(accessible) == 0 {
		return database.Package{}, restoreErr(http.StatusConflict,
			"app %q is installed, but not for this account; ask its owner to "+
				"install it for everyone, or install your own copy", meta.AppID)
	}
	// PackagesByAppId returns the newest appVersion first: restoring an older
	// backup into the newest installed version is an upgrade, which is what a
	// user expects from "restore" on a server that has moved on.
	//
	// A package whose install has not finished (ready = false) has no files in
	// place yet, so skip it and consider older versions: the grain could not
	// start against it.
	var newestReady database.Package
	haveReady := false
	for _, candidate := range accessible {
		_, ready, err := tx.PackageByID(candidate.ID)
		if err != nil {
			return database.Package{}, fmt.Errorf("reading package %q: %w", candidate.ID, err)
		}
		if ready {
			newestReady = candidate
			haveReady = true
			break
		}
	}
	if !haveReady {
		return database.Package{}, restoreErr(http.StatusConflict,
			"app %q is installed but not ready yet (its installation has not "+
				"finished); retry the restore once it is", meta.AppID)
	}
	if meta.AppVersion > newestReady.AppVersion {
		return database.Package{}, restoreErr(http.StatusConflict,
			"the backup was made by version %d of app %q, but this server only "+
				"has version %d installed; upgrade the app before restoring",
			meta.AppVersion, meta.AppID, newestReady.AppVersion)
	}
	return newestReady, nil
}

// uniqueRestoreTitle sanitises the title from the archive and appends
// " (restored)" when the caller already has a grain with that title, so a
// restore does not silently produce two identically named grains.
func (s *server) uniqueRestoreTitle(accountID types.AccountID, raw string) (string, error) {
	title := sanitizeRestoreTitle(raw)
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	taken, err := tx.AccountGrainTitleExists(accountID, title)
	if err != nil {
		return "", err
	}
	if !taken {
		return title, nil
	}
	base := title
	for i := 1; i < 100; i++ {
		var suffix string
		if i == 1 {
			suffix = " (restored)"
		} else {
			suffix = fmt.Sprintf(" (restored %d)", i)
		}
		// Trim the base rather than the suffix so the title stays within the
		// same bound renameGrain enforces.
		candidate := truncateTitle(base, maxGrainTitleLen-len(suffix)) + suffix
		taken, err := tx.AccountGrainTitleExists(accountID, candidate)
		if err != nil {
			return "", err
		}
		if !taken {
			return candidate, nil
		}
	}
	// Unreachable in practice: 99 identically titled grains. Fall back to a
	// suffix that cannot collide.
	suffix := " (restored " + string(newGrainID()) + ")"
	return truncateTitle(base, maxGrainTitleLen-len(suffix)) + suffix, nil
}

// restoreGrainData extracts the archive into a staging directory, renames it
// into a fresh grain directory, and inserts the grain row. The row is written
// last, so a partially restored grain is never visible in a keyring.
func (s *server) restoreGrainData(
	accountID types.AccountID,
	pkg database.Package,
	title string,
	archivePath string,
) (types.GrainID, error) {
	if err := os.MkdirAll(s.grainsDir(), 0700); err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp(s.grainsDir(), ".restore-*")
	if err != nil {
		return "", err
	}
	// RemoveAll is a no-op once the staging directory has been renamed into
	// place, and cleans up after any failure before that.
	defer func() { _ = os.RemoveAll(staging) }()

	if err := extractGrainBackup(archivePath, staging); err != nil {
		return "", err
	}

	newID := newGrainID()
	grainDir := filepath.Join(s.grainsDir(), string(newID))
	if err := os.MkdirAll(grainDir, 0770); err != nil {
		return "", err
	}
	if err := os.Rename(staging, filepath.Join(grainDir, "sandbox")); err != nil {
		_ = os.RemoveAll(grainDir)
		return "", err
	}

	tx, err := s.db.Begin()
	if err != nil {
		_ = os.RemoveAll(grainDir)
		return "", err
	}
	defer tx.Rollback()
	// AddGrain attaches the owner's keyring entry; the owner holds every
	// permission regardless of the entry's stored set, so an empty set is
	// correct here (sharing is not restored from metadata).
	if err := tx.AddGrain(database.NewGrain{
		GrainID: newID,
		PkgID:   pkg.ID,
		OwnerID: accountID,
		Title:   title,
	}); err != nil {
		_ = os.RemoveAll(grainDir)
		return "", fmt.Errorf("creating restored grain: %w", err)
	}
	if err := tx.Commit(); err != nil {
		_ = os.RemoveAll(grainDir)
		return "", fmt.Errorf("creating restored grain: %w", err)
	}
	s.log.Debug("restored grain from backup",
		"grain", newID,
		"app", pkg.AppID,
		"appVersion", pkg.AppVersion,
		"owner", accountID,
	)
	return newID, nil
}

// extractGrainBackup writes the archive's var/ tree into dest. Entries outside
// var/ are ignored (the backup format only defines var/ and metadata), and
// metadata itself is not extracted: it is read separately.
//
// Every path is checked after cleaning: absolute names, ".." components and
// symlinks that resolve outside dest are rejected. Modes are taken from the
// archive for regular files (minus group/other write bits, and without any
// setuid/setgid/sticky flag: zip.FileHeader.Mode's permission bits cannot
// carry them, and they are never set explicitly). Directory modes are not
// trusted: directories are created 0755.
func extractGrainBackup(archivePath, dest string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return restoreErr(http.StatusBadRequest, "backup is not a zip archive: %v", err)
	}
	defer func() { _ = zr.Close() }()

	var total uint64
	for _, f := range zr.File {
		name := normalizeZipName(f.Name)
		if name == "metadata" {
			continue
		}
		if name == "" || name == "." || name == "var" {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return restoreErr(http.StatusBadRequest, "%v: %q", errZipSlip, f.Name)
		}
		if !strings.HasPrefix(name, "var/") {
			// The archive format defines only metadata and var/; anything else
			// is not part of a grain's data.
			continue
		}
		rel := strings.TrimPrefix(name, "var/")
		dst := filepath.Join(dest, filepath.FromSlash(rel))
		if !pathWithin(dest, dst) {
			return restoreErr(http.StatusBadRequest, "%v: %q", errZipSlip, f.Name)
		}

		mode := f.Mode()
		switch {
		case mode.IsDir() || strings.HasSuffix(f.Name, "/"):
			// Do not trust the archive's directory mode.
			if err := os.MkdirAll(dst, 0755); err != nil {
				return restoreErr(http.StatusBadRequest,
					"backup entry %q: %v", f.Name, err)
			}

		case mode&fs.ModeSymlink != 0:
			target, err := readZipEntry(f, 4096)
			if err != nil {
				return err
			}
			if err := checkSymlinkTarget(dest, dst, string(target)); err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
				return restoreErr(http.StatusBadRequest,
					"backup entry %q: %v", f.Name, err)
			}
			if err := os.Symlink(string(target), dst); err != nil {
				return restoreErr(http.StatusBadRequest,
					"backup entry %q: %v", f.Name, err)
			}

		case mode.IsRegular():
			if f.UncompressedSize64 > maxRestoreFileBytes {
				return restoreErr(http.StatusRequestEntityTooLarge,
					"backup entry %q is larger than the %d byte per-file limit",
					f.Name, maxRestoreFileBytes)
			}
			if total+f.UncompressedSize64 > maxRestoreArchiveBytes {
				return restoreErr(http.StatusRequestEntityTooLarge,
					"backup contents exceed the %d byte limit", maxRestoreArchiveBytes)
			}
			n, err := extractZipFile(f, dst)
			if err != nil {
				return err
			}
			total += n
			if total > maxRestoreArchiveBytes {
				return restoreErr(http.StatusRequestEntityTooLarge,
					"backup contents exceed the %d byte limit", maxRestoreArchiveBytes)
			}

		default:
			// Sockets, FIFOs and device nodes are not persistent grain data.
			continue
		}
	}
	return nil
}

// extractZipFile writes one regular-file entry to dst and returns the number
// of bytes written. The size check is enforced on the bytes actually read:
// the header's UncompressedSize64 is attacker-controlled.
func extractZipFile(f *zip.File, dst string) (uint64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, err)
	}
	defer func() { _ = rc.Close() }()

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return 0, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, err)
	}
	// Perm() never carries setuid/setgid/sticky; drop group/other write bits
	// so a restored tree matches what the backup path stores.
	perm := f.Mode().Perm() &^ 0022
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, err)
	}
	n, copyErr := io.Copy(out, io.LimitReader(rc, int64(maxRestoreFileBytes)+1))
	closeErr := out.Close()
	if copyErr != nil {
		return 0, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, copyErr)
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if uint64(n) > maxRestoreFileBytes {
		return 0, restoreErr(http.StatusRequestEntityTooLarge,
			"backup entry %q is larger than the %d byte per-file limit",
			f.Name, maxRestoreFileBytes)
	}
	return uint64(n), nil
}

// checkSymlinkTarget rejects a symlink whose target is absolute or resolves
// outside the restore directory.
func checkSymlinkTarget(dest, linkPath, target string) error {
	if target == "" {
		return restoreErr(http.StatusBadRequest,
			"backup entry %q is an empty symlink", linkPath)
	}
	if filepath.IsAbs(target) {
		return restoreErr(http.StatusBadRequest,
			"%v: symlink %q points at %q", errZipSlip, linkPath, target)
	}
	resolved := filepath.Join(filepath.Dir(linkPath), target)
	if !pathWithin(dest, resolved) {
		return restoreErr(http.StatusBadRequest,
			"%v: symlink %q points at %q", errZipSlip, linkPath, target)
	}
	return nil
}

// readZipEntry reads a whole entry, refusing entries larger than limit.
func readZipEntry(f *zip.File, limit uint64) ([]byte, error) {
	if f.UncompressedSize64 > limit {
		return nil, restoreErr(http.StatusRequestEntityTooLarge,
			"backup entry %q is larger than the %d byte limit", f.Name, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
	if err != nil {
		return nil, restoreErr(http.StatusBadRequest,
			"backup entry %q: %v", f.Name, err)
	}
	if uint64(len(data)) > limit {
		return nil, restoreErr(http.StatusRequestEntityTooLarge,
			"backup entry %q is larger than the %d byte limit", f.Name, limit)
	}
	return data, nil
}

// normalizeZipName turns a zip entry name into a cleaned, slash-separated
// path relative to the archive root. Backslashes are treated as separators so
// a Windows-made archive cannot smuggle "..\..\x" past the check.
func normalizeZipName(name string) string {
	return filepath.Clean(strings.ReplaceAll(name, "\\", "/"))
}

// pathWithin reports whether p is dir itself or below it, after cleaning.
func pathWithin(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// sanitizeRestoreTitle makes an attacker-controlled title safe to store and
// render: control characters are dropped (newlines become spaces), runs of
// whitespace collapse, and the result is capped at maxGrainTitleLen bytes on
// a rune boundary. An empty title becomes "Restored grain".
func sanitizeRestoreTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, title)
	title = strings.Join(strings.Fields(title), " ")
	if title == "" {
		return "Restored grain"
	}
	return truncateTitle(title, maxGrainTitleLen)
}

// truncateTitle cuts s to at most maxLen bytes without splitting a rune.
func truncateTitle(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	if len(s) <= maxLen {
		return s
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut])
}

// respondRestoreError writes the status a restore error maps to, and logs
// unexpected failures.
func (s *server) respondRestoreError(w http.ResponseWriter, err error) {
	var re *restoreError
	if errors.As(err, &re) {
		s.log.Debug("grain restore rejected", "status", re.status, "error", re.msg)
		http.Error(w, re.msg, re.status)
		return
	}
	s.log.Error("grain restore failed", "error", err)
	http.Error(w, "internal server error", http.StatusInternalServerError)
}
