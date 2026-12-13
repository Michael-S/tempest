package servermain

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// handleGrainBackup streams a grain backup as a zip containing a canonical
// grain.GrainInfo at "metadata" and the contents of the grain's sandbox under
// "var/".
//
// The grain is stopped before anything is read and left stopped: a running
// app may be writing to its sandbox, and there is no way to take a consistent
// snapshot of a live process from outside it. This is a visible side effect
// (the next request that opens the grain starts a fresh container), which is
// why the shell labels the link as a download rather than a silent action.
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

	title, metaBytes, ok := s.authorizeGrainBackup(w, grainID, sess)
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

	sandboxDir := filepath.Join(grainsDir, string(grainID), "sandbox")
	if err := writeGrainBackup(w, metaBytes, sandboxDir); err != nil {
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
func (s *server) authorizeGrainBackup(w http.ResponseWriter, grainID types.GrainID, sess session.UserSession) (title string, metaBytes []byte, ok bool) {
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
	metaBytes, err = encodeGrainBackupMetadata(tx, info)
	if err != nil {
		s.log.Error("backup: encoding metadata", "error", err, "grain", grainID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return "", nil, false
	}
	return info.Title, metaBytes, true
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

// writeGrainBackup writes metadata and the sandbox tree to w as a zip stream.
// Directory entries are included so empty directories survive a restore.
// Sockets, FIFOs and devices are skipped; they are not part of a grain's
// persistent data and cannot be recreated usefully.
func writeGrainBackup(w io.Writer, metaBytes []byte, sandboxDir string) error {
	zw := zip.NewWriter(w)

	meta, err := zw.CreateHeader(&zip.FileHeader{
		Name:     "metadata",
		Method:   zip.Store,
		Modified: time.Now(),
	})
	if err != nil {
		return err
	}
	if _, err := meta.Write(metaBytes); err != nil {
		return err
	}

	if err := addSandboxToZip(zw, sandboxDir); err != nil {
		return err
	}
	return zw.Close()
}

func writeGrainBackupToFile(path string, metaBytes []byte, sandboxDir string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("creating backup directory: %w", err)
	}
	// Write to a temporary file in the destination directory and rename into
	// place, so an interrupted update never leaves a truncated file that
	// looks like a backup. CreateTemp opens it 0600, matching the grains
	// directory's privacy.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("creating backup file: %w", err)
	}
	tmpName := tmp.Name()
	if err := writeGrainBackup(tmp, metaBytes, sandboxDir); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func addSandboxToZip(zw *zip.Writer, sandboxDir string) error {
	// A grain that has never started (or an imported row whose directory was
	// not restored yet) has no sandbox. Its backup is metadata-only rather
	// than an error.
	if _, err := os.Stat(sandboxDir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}

	return filepath.WalkDir(sandboxDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(sandboxDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()

		// Sandstorm's backup zips the sandbox as "var/" because that is where
		// the launcher mounts it inside the app's image. The tree on disk is
		// the *contents* of sandbox, so the prefix is var/, not sandbox/.
		name := "var/" + filepath.ToSlash(rel)

		hdr := &zip.FileHeader{
			Name:     name,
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
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			dst, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = io.Copy(dst, f)
			return err

		case mode&fs.ModeSymlink != 0:
			// Store the link itself, like `zip -y`. The restore path is
			// responsible for rejecting links that escape the sandbox.
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			hdr.SetMode(fs.ModeSymlink | 0777)
			dst, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = dst.Write([]byte(target))
			return err

		default:
			// Sockets, FIFOs and device nodes: nothing persistent to copy.
			return nil
		}
	})
}
