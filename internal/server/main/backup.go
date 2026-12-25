package servermain

import (
	"archive/zip"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/atomicfile"
	"zenhack.net/go/tempest/internal/common/types"
	serverbackup "zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// requireBackupCSRF verifies the session's CSRF token for a backup download.
// Unlike requireShellCSRF (which only accepts the X-Tempest-CSRF header), a
// native browser navigation cannot set headers, so the shell posts a hidden
// form with a "csrf" field instead; the browser then streams the zip response
// straight to disk. The header is checked first without touching the body.
func (s *server) requireBackupCSRF(w http.ResponseWriter, req *http.Request, sess session.UserSession) bool {
	want, err := s.csrfToken(sess)
	if err != nil {
		s.log.Error("backup: reading CSRF token", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not verify CSRF token")
		return false
	}
	got := req.Header.Get("X-Tempest-CSRF")
	if got == "" {
		mediaType, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
		if err == nil && strings.EqualFold(mediaType, "application/x-www-form-urlencoded") {
			req.Body = http.MaxBytesReader(w, req.Body, 4096)
			if err := req.ParseForm(); err == nil {
				got = req.PostForm.Get("csrf")
			}
		}
	}
	if got == "" || want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		s.log.Debug("backup: rejected a request with a bad CSRF token", "url", req.URL)
		s.writeJSONError(w, http.StatusForbidden, "invalid or missing CSRF token")
		return false
	}
	return true
}

// handleGrainBackup streams a grain backup as a zip containing a
// grain.GrainInfo at "metadata" and the contents of the grain's sandbox. The
// default Tempest format uses "var/" and unframed canonical metadata; the
// optional ?format=sandstorm (or form field format=sandstorm) selects the
// Sandstorm-compatible layout: "data/" plus stream-framed metadata.
//
// The grain is stopped before anything is read and left stopped: a running
// app may be writing to its sandbox, and there is no way to take a consistent
// snapshot of a live process from outside it. This is a visible side effect
// (the next request that opens the grain starts a fresh container), which is
// why the shell labels the control as a download and the endpoint is a
// CSRF-protected POST rather than a side-effecting GET.
func (s *server) handleGrainBackup(w http.ResponseWriter, req *http.Request) {
	grainID := types.GrainID(mux.Vars(req)["id"])

	sess, _, err := s.readUserSession(req)
	if err != nil {
		s.log.Debug("backup denied: no live user session",
			"error", err,
			"grain", grainID,
		)
		if errors.Is(err, errSessionRejected) {
			session.ClearCookie(w, sess.CookieName(), s.cfg.HTTP.isHTTPS(req))
		}
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}

	// M13-02: stopping the grain is a side effect, so the request must carry
	// the session's CSRF token. This runs before authorization and the stop,
	// and before any response header is written.
	if !s.requireBackupCSRF(w, req, sess) {
		return
	}

	format, err := grainBackupFormatFromRequest(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	title, metaBytes, ok := s.authorizeGrainBackup(w, grainID, sess, format)
	if !ok {
		return
	}

	// Everything the archive needs from the database has been read and the
	// transaction is rolled back (inside authorizeGrainBackup), so the
	// container can be stopped without holding a SQLite read lock.

	// Stop first, wait for the launcher to unmount the sandbox, and only then
	// walk the directory; otherwise a running app can still be writing files
	// we are about to copy.
	if killed, found := s.dropGrainRuntime(grainID); found {
		killed.Wait()
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+backupFilename(title)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	sandboxDir := filepath.Join(s.grainsDir(), string(grainID), "sandbox")
	if err := writeGrainBackupWithFormat(w, metaBytes, sandboxDir, format); err != nil {
		// At least one byte has already gone to the client, so the status is
		// committed; a dropped connection or a read error mid-stream is a
		// normal outcome, not a panic.
		s.log.Debug("streaming grain backup failed",
			"error", err,
			"grain", grainID,
		)
	}
}

// authorizeGrainBackup checks that sess may download grainID and returns the
// grain's title plus its encoded metadata. ok is false when a response has
// already been written (401/403/404/410/500) and the caller must return.
//
// The database transaction is always rolled back before returning: this is a
// read-only operation and must not take a write lock or create an account for
// an unknown credential (see database.Tx.CredentialAccountID).
func (s *server) authorizeGrainBackup(w http.ResponseWriter, grainID types.GrainID, sess session.UserSession, format grainBackupFormat) (title string, metaBytes []byte, ok bool) {
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("backup: beginning transaction", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	defer tx.Rollback()

	// 404 for a grain that does not exist, 410 for one in the trash. The
	// trashed check comes before authorization so an owner still gets a
	// meaningful answer instead of a 403.
	trashed, err := tx.GrainTrashed(grainID)
	switch {
	case errors.Is(err, database.ErrNoSuchGrain):
		http.NotFound(w, nil)
		return "", nil, false
	case err != nil:
		s.log.Error("backup: checking grain", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	if trashed {
		http.Error(w, "grain is in the trash", http.StatusGone)
		return "", nil, false
	}

	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		s.log.Error("backup: reading grain owner", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	accountID, err := tx.CredentialAccountID(sess.Credential)
	if err != nil {
		s.log.Error("backup: resolving account", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}

	allowed := accountID != "" && accountID == owner
	if !allowed {
		// Admins may back up any grain they can see. Everyone else needs to
		// own it: a shared grain's grant does not extend to exporting the
		// owner's data.
		role, err := tx.CredentialRole(sess.Credential)
		if err != nil {
			s.log.Error("backup: resolving role", "error", err, "grain", grainID)
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return "", nil, false
		}
		allowed = role == types.RoleAdmin
	}
	if !allowed {
		s.log.Debug("backup denied: not owner or admin",
			"grain", grainID,
			"account", accountID,
		)
		http.Error(w, "forbidden", http.StatusForbidden)
		return "", nil, false
	}

	info, err := tx.GrainInfo(grainID)
	if err != nil {
		s.log.Error("backup: reading grain info", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	metaBytes, err = encodeGrainBackupMetadataForFormat(tx, info, format)
	if err != nil {
		s.log.Error("backup: encoding metadata", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	return info.Title, metaBytes, true
}

// encodeGrainBackupMetadataForFormat builds the metadata bytes for format:
// the legacy canonical unframed GrainInfo, or the same message with the
// Sandstorm stream framing wrapped around it (M17-07).
func encodeGrainBackupMetadataForFormat(
	tx database.Tx,
	info database.GrainInfo,
	format grainBackupFormat,
) ([]byte, error) {
	metaBytes, err := encodeGrainBackupMetadata(tx, info)
	if err != nil {
		return nil, err
	}
	if format == grainBackupFormatSandstorm {
		metaBytes, err = frameGrainBackupMetadata(metaBytes)
		if err != nil {
			return nil, err
		}
	}
	return metaBytes, nil
}

// encodeGrainBackupMetadata builds the canonical GrainInfo stored at the root
// of a backup.
//
// The encoding is a raw canonical capnp message (capnp.Canonicalize): a single
// segment of struct data with no stream framing and no packing. The database
// stores capnp packed; a backup file deliberately does not, because the format
// is the one M1-03b reads back and keeping it canonical makes a backup's
// metadata byte-for-byte reproducible from the same grain state.
//
// appId and appVersion come from the package row (M1-06); a legacy package
// whose appId could not be backfilled writes an empty appId, which M1-03b
// rejects on restore with a clear message.
func encodeGrainBackupMetadata(tx database.Tx, info database.GrainInfo) ([]byte, error) {
	pkgID, err := tx.GrainPackageID(info.ID)
	if err != nil {
		return nil, fmt.Errorf("reading grain's package id: %w", err)
	}
	pkg, _, err := tx.PackageByID(types.ID[database.Package](pkgID))
	if err != nil {
		return nil, fmt.Errorf("reading grain's package: %w", err)
	}

	_, seg := capnp.NewSingleSegmentMessage(nil)
	g, err := grain.NewRootGrainInfo(seg)
	if err != nil {
		return nil, err
	}
	if err := g.SetTitle(info.Title); err != nil {
		return nil, err
	}
	if err := g.SetOwnerIdentityId(info.Owner); err != nil {
		return nil, err
	}
	if err := g.SetAppId(pkg.AppID); err != nil {
		return nil, err
	}
	g.SetAppVersion(pkg.AppVersion)
	// R6: the grain id is not part of the format; restore assigns a new one.

	accountIDs, err := tx.GrainKeyringAccountIDs(info.ID)
	if err != nil {
		return nil, fmt.Errorf("listing grain keyring: %w", err)
	}
	users, err := g.NewUsers(int32(len(accountIDs)))
	if err != nil {
		return nil, err
	}
	for i, accountID := range accountIDs {
		user := users.At(i)
		if err := user.SetIdentityId(string(accountID)); err != nil {
			return nil, err
		}
		creds, err := tx.LoginCredentials(accountID)
		if err != nil {
			return nil, fmt.Errorf("reading credentials for %s: %w", accountID, err)
		}
		credIDs, err := user.NewCredentialIds(int32(len(creds)))
		if err != nil {
			return nil, err
		}
		for j, cred := range creds {
			if err := credIDs.Set(j, backupCredentialID(cred)); err != nil {
				return nil, err
			}
		}
		profile, err := tx.AccountProfile(accountID)
		if err != nil {
			return nil, fmt.Errorf("reading profile for %s: %w", accountID, err)
		}
		if err := user.SetProfile(profile); err != nil {
			return nil, err
		}
	}

	return capnp.Canonicalize(capnp.Struct(g))
}

// backupCredentialID renders a credential the way it is recorded in backup
// metadata. The type is included so an email address and a dev login with the
// same scoped id do not collide, and so a restore can look the credential up
// again with CredentialAccount.
func backupCredentialID(cred types.Credential) string {
	return string(cred.Type) + ":" + cred.ScopedID
}

// backupFilename turns a grain title into a safe zip filename. Only ASCII
// letters, digits, space, dot, underscore and dash survive; everything else
// (including quotes, slashes and newlines) becomes an underscore. The result
// is capped at 80 characters so the Content-Disposition header stays bounded.
func backupFilename(title string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z',
			r >= 'a' && r <= 'z',
			r >= '0' && r <= '9',
			r == ' ', r == '.', r == '_', r == '-':
			return r
		default:
			return '_'
		}
	}, title)
	name = strings.TrimSpace(name)
	if len(name) > 80 {
		name = strings.TrimRight(name[:80], " .")
	}
	if name == "" {
		name = "grain"
	}
	return name + ".zip"
}

// writeGrainBackup writes a legacy Tempest-format backup.
func writeGrainBackup(w io.Writer, metaBytes []byte, sandboxDir string) error {
	return writeGrainBackupWithFormat(w, metaBytes, sandboxDir, grainBackupFormatTempest)
}

// writeGrainBackupWithFormat writes metadata and the sandbox tree to w as a
// zip stream in the requested format. The metadata bytes must already be
// encoded for that format (canonical unframed for Tempest, stream-framed for
// Sandstorm). Directory entries are included so empty directories survive a
// restore. Sockets, FIFOs and devices are skipped; they are not part of a
// grain's persistent data and cannot be recreated usefully.
func writeGrainBackupWithFormat(w io.Writer, metaBytes []byte, sandboxDir string, format grainBackupFormat) error {
	zw := zip.NewWriter(w)

	method := zip.Store
	if format == grainBackupFormatSandstorm {
		// Sandstorm shells out to `zip` with its default deflate compression.
		method = zip.Deflate
	}
	meta, err := zw.CreateHeader(&zip.FileHeader{
		Name:     "metadata",
		Method:   method,
		Modified: time.Now(),
	})
	if err != nil {
		return err
	}
	if _, err := meta.Write(metaBytes); err != nil {
		return err
	}

	if err := addSandboxToZip(zw, sandboxDir, format); err != nil {
		return err
	}
	return zw.Close()
}

func writeGrainBackupToFile(path string, metaBytes []byte, sandboxDir string) error {
	// Write to a temporary file in the destination directory and rename into
	// place, so an interrupted update never leaves a truncated file that
	// looks like a backup. CreateTemp opens it 0600, matching the grains
	// directory's privacy.
	if err := atomicfile.Write(path, 0600, func(w io.Writer) error {
		return writeGrainBackup(w, metaBytes, sandboxDir)
	}); err != nil {
		return fmt.Errorf("writing backup file: %w", err)
	}
	return nil
}

func addSandboxToZip(zw *zip.Writer, sandboxDir string, format grainBackupFormat) error {
	prefix := format.dataPrefix()
	method := zip.Store
	if format == grainBackupFormatSandstorm {
		method = zip.Deflate
	}

	// Always include the sandbox root directory entry, even when the grain
	// has never started and the directory does not exist, so the archive's
	// format is detectable and an empty sandbox round-trips.
	rootHdr := &zip.FileHeader{
		Name:     prefix,
		Method:   method,
		Modified: time.Now(),
	}
	rootHdr.SetMode(fs.ModeDir | 0755)
	if _, err := zw.CreateHeader(rootHdr); err != nil {
		return err
	}

	// The walk is shared with the whole-server backup (M5-04): both archives
	// must agree on what a grain's data is, including which entry kinds are
	// skipped. A grain that has never started has no sandbox; its backup is
	// metadata-only rather than an error.
	return serverbackup.WalkTree(sandboxDir, func(e serverbackup.TreeEntry) error {
		info := e.Info
		mode := info.Mode()

		// The launcher mounts the sandbox's *contents* at /var inside the
		// app's image; Sandstorm's backup tool archives the same tree under
		// data/.
		name := prefix + e.Rel

		hdr := &zip.FileHeader{
			Name:     name,
			Method:   method,
			Modified: info.ModTime(),
		}
		// Keep permissions simple: the sandbox runs as the server's uid, and
		// group/other write bits must never be preserved (a restore may run
		// with a different sandbox uid).
		perm := mode.Perm() &^ 0022

		switch {
		case mode.IsDir():
			hdr.Name += "/"
			hdr.SetMode(perm | fs.ModeDir)
			_, err := zw.CreateHeader(hdr)
			return err

		case mode.IsRegular():
			hdr.SetMode(perm)
			f, err := os.Open(e.Path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			dst, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = io.Copy(dst, f)
			return err

		case mode&fs.ModeSymlink != 0:
			// Store the link itself, like `zip -y`. The restore path is
			// responsible for rejecting links that escape the sandbox.
			hdr.SetMode(fs.ModeSymlink | 0777)
			dst, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = dst.Write([]byte(e.Link))
			return err

		default:
			// WalkTree already filtered these out.
			return nil
		}
	})
}
