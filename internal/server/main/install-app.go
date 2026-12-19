package servermain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	capnpServer "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/external"
	packagecapnp "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/pkg/exp/spk"
	"zenhack.net/go/tempest/pkg/exp/util/bytestream"
	"zenhack.net/go/util/exn"
)

// Data directories used by package installation and grain creation.
//
// These are variables rather than direct references to the compile-time
// config constants so that tests can redirect them at a temporary tree.
// Production code never reassigns them.
var (
	tempDir     = config.TempDir
	packagesDir = config.PackagesDir
	grainsDir   = config.GrainsDir
	backupsDir  = config.BackupsDir
)

// SupportedApiVersion is the version of the Sandstorm app API that Tempest
// implements. Apps declare the range they work with in their manifest's
// minApiVersion/maxApiVersion; a package that does not include this version
// cannot run here. Sandstorm's spk tool pins the current API version to 0
// (MAX_DEFINED_APIVERSION in src/sandstorm/spk.c++), and the apps in our
// compatibility matrix (test-app, EtherCalc, Wekan, Davros, ttrss) declare a
// range that includes 0.
const SupportedApiVersion = 0

// checkApiVersion reports whether the package's declared API version range
// includes SupportedApiVersion. The error names both ranges so an admin can
// tell whether the app or the server is out of date.
func checkApiVersion(m packagecapnp.Manifest) error {
	minVer, maxVer := m.MinApiVersion(), m.MaxApiVersion()
	if minVer > SupportedApiVersion || maxVer < SupportedApiVersion {
		return fmt.Errorf(
			"package supports app API version %d-%d, but this server implements API version %d",
			minVer, maxVer, SupportedApiVersion,
		)
	}
	return nil
}

type installStream struct {
	util.ByteStream_Server
	cancel      context.CancelFunc
	userSession userSessionImpl

	// global requests a server-wide install (owner NULL). Installing globally
	// requires the admin role; the server re-checks it here even though
	// UserSession.installPackage checks it too, because the stream runs
	// asynchronously.
	global bool

	// force bypasses the post-unpack duplicate guard (the explicit Reinstall
	// path).
	force bool

	ready chan struct{}

	// installErr is written before ready is closed when installation fails,
	// so GetPackage reports the real error instead of blocking forever.
	installErr error
	pkgID      types.ID[external.Package]
	pkg        external.Package
	// unchanged is set when the exact package ID was already installed in
	// scope and the guard skipped DB/filesystem mutation (M11-02b).
	unchanged bool
}

func (s *installStream) Shutdown() {
	s.cancel()
	if shutdowner, ok := s.ByteStream_Server.(capnpServer.Shutdowner); ok {
		shutdowner.Shutdown()
	}
}

func newInstallStream(userSession userSessionImpl, global bool) *installStream {
	r, w := bytestream.PipeServer()
	return startInstallStream(userSession, w, r, global, false)
}

// startInstallStream installs the .spk read from r. bs is the ByteStream the
// caller writes the archive to; tests that supply r directly pass nil.
// global requests a global install and requires the admin role. force skips
// the post-unpack duplicate guard (M11-02b).
func startInstallStream(
	userSession userSessionImpl,
	bs util.ByteStream_Server,
	r io.Reader,
	global bool,
	force bool,
) *installStream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &installStream{
		ByteStream_Server: bs,
		cancel:            cancel,
		userSession:       userSession,
		global:            global,
		force:             force,
		ready:             make(chan struct{}),
	}
	go s.install(ctx, r)
	return s
}

func (s *installStream) install(ctx context.Context, r io.Reader) {
	// Always remove the unpacked tree. After a successful install the
	// directory has already been renamed into place, so this is a no-op for
	// the payload and only removes the scratch parent.
	dirs := s.userSession.visitor.server
	var unpackedDir string
	defer func() {
		if unpackedDir != "" {
			_ = os.RemoveAll(unpackedDir)
			_ = os.RemoveAll(filepath.Dir(unpackedDir))
		}
		close(s.ready)
	}()

	err := exn.Try0(func(throw exn.Thrower) {
		db := s.userSession.visitor.server.db
		meta, err := spk.Unpack(dirs.tempDir(), r)
		throw(err)
		unpackedDir = meta.Dir
		throw(checkApiVersion(meta.Manifest))

		id := types.ID[external.Package](meta.Hash.ID())

		// AddPackage is idempotent: reinstalling an already-present package
		// updates its metadata (notably appId and the version columns) and
		// keeps the original install time.
		tx, err := db.BeginTx(ctx)
		throw(err)
		// Sandstorm packages are signed by an app key; the AppID is only
		// available here, from the verified signature, and is stored in
		// Sandstorm's base32 text format so it matches imported packages.
		accountID, err := tx.CredentialAccountID(s.userSession.visitor.userSession.Credential)
		throw(err)
		owner := accountID
		if s.global {
			role, err := tx.CredentialRole(s.userSession.visitor.userSession.Credential)
			throw(err)
			if !role.Encompasses(types.RoleAdmin) {
				throw(ErrInsufficientRole)
			}
			// A global install has no owner (NULL), so it is visible to
			// every account.
			owner = ""
		}
		// Post-unpack duplicate guard (M11-02b R4): only a ready row in the
		// requested scope counts as installed. A private package owned by
		// someone else does not satisfy a private or global install, and a
		// global row satisfies both. An unready row is repairable by the
		// normal path below.
		var dbPkg database.Package
		unchanged := false
		if !s.force {
			existing, ready, err := tx.PackageByID(types.ID[database.Package](id))
			switch {
			case err == nil && ready && packageVisibleInScope(existing, accountID, s.global):
				unchanged = true
				s.unchanged = true
				dbPkg = existing
			case err != nil && !errors.Is(err, sql.ErrNoRows):
				throw(err)
			}
		}
		if unchanged {
			_ = tx.Rollback()
		} else {
			// AddPackage is idempotent: reinstalling an already-present package
			// updates its metadata (notably appId and the version columns) and
			// keeps the original install time.
			throw(tx.AddPackage(database.Package{
				ID:          types.ID[database.Package](id),
				AppID:       meta.AppID.String(),
				Owner:       owner,
				InstallTime: time.Now(),
				Manifest:    meta.Manifest,
			}))
			throw(tx.Commit())

			// Move the extracted package into place. If it is already there,
			// keep the existing copy and drop the fresh one.
			dest := filepath.Join(dirs.packagesDir(), string(id))
			if _, err := os.Stat(dest); os.IsNotExist(err) {
				if err := os.MkdirAll(dirs.packagesDir(), 0700); err != nil {
					throw(err)
				}
				throw(os.Rename(meta.Dir, dest))
			} else if err != nil {
				throw(err)
			}
			// Otherwise it is already installed; nothing to move.

			tx, err = db.BeginTx(ctx)
			throw(err)
			throw(tx.ReadyPackage(types.ID[database.Package](id)))
			dbPkg, _, err = tx.PackageByID(types.ID[database.Package](id))
			throw(err)
			throw(tx.Commit())
		}

		pkg, err := packageCapnp(dbPkg, s.userSession.visitor)
		throw(err)
		s.pkg = pkg
		s.pkgID = id
	})
	if err != nil {
		s.installErr = err
		// Unblock the writer, if any, with the real error.
		if closer, ok := r.(interface{ CloseWithError(error) error }); ok {
			_ = closer.CloseWithError(err)
		}
	}
}

// packageVisibleInScope reports whether an installed package row satisfies an
// install in the given scope (M11-02b R4): a global install (global=true)
// requires a global row (empty owner); a private install accepts a global row
// or the caller's own private row.
func packageVisibleInScope(pkg database.Package, accountID types.AccountID, global bool) bool {
	if pkg.Owner == "" {
		return true
	}
	return !global && pkg.Owner == accountID
}

// packageCapnp builds the external.Package capability value for a stored
// package row, attaching the controller used for grain creation. Both the
// normal install path and the unchanged post-unpack guard share it.
func packageCapnp(dbPkg database.Package, visitor visitorSessionImpl) (external.Package, error) {
	pkg, err := external.NewPackage(dbPkg.Manifest.Segment())
	if err != nil {
		return external.Package{}, err
	}
	if err := pkg.SetManifest(dbPkg.Manifest); err != nil {
		return external.Package{}, err
	}
	if err := pkg.SetAppId(dbPkg.AppID); err != nil {
		return external.Package{}, err
	}
	_ = pkg.SetController(external.Package_Controller_ServerToClient(pkgController{
		visitorSessionImpl: visitor,
		pkg:                dbPkg,
	}))
	return pkg, nil
}

func (s *installStream) GetPackage(ctx context.Context, p external.Package_InstallStream_getPackage) error {
	p.Go()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.ready:
	}
	return exn.Try0(func(throw exn.Thrower) {
		if s.installErr != nil {
			throw(s.installErr)
		}
		results, err := p.AllocResults()
		throw(err)
		throw(results.SetId(string(s.pkgID)))
		throw(results.SetPackage(s.pkg))
	})
}
