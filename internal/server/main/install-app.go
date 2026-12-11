package servermain

import (
	"context"
	"io"
	"os"
	"path/filepath"

	capnpServer "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/external"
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
)

type installStream struct {
	util.ByteStream_Server
	cancel      context.CancelFunc
	userSession userSessionImpl

	ready chan struct{}

	// installErr is written before ready is closed when installation fails,
	// so GetPackage reports the real error instead of blocking forever.
	installErr error
	pkgID      types.ID[external.Package]
	pkg        external.Package
}

func (s *installStream) Shutdown() {
	s.cancel()
	if shutdowner, ok := s.ByteStream_Server.(capnpServer.Shutdowner); ok {
		shutdowner.Shutdown()
	}
}

func newInstallStream(userSession userSessionImpl) *installStream {
	r, w := bytestream.PipeServer()
	return startInstallStream(userSession, w, r)
}

// startInstallStream installs the .spk read from r. bs is the ByteStream the
// caller writes the archive to; tests that supply r directly pass nil.
func startInstallStream(userSession userSessionImpl, bs util.ByteStream_Server, r io.Reader) *installStream {
	ctx, cancel := context.WithCancel(context.Background())
	s := &installStream{
		ByteStream_Server: bs,
		cancel:            cancel,
		userSession:       userSession,
		ready:             make(chan struct{}),
	}
	go s.install(ctx, r)
	return s
}

func (s *installStream) install(ctx context.Context, r io.Reader) {
	// Always remove the unpacked tree. After a successful install the
	// directory has already been renamed into place, so this is a no-op for
	// the payload and only removes the scratch parent.
	var unpackedDir string
	defer func() {
		if unpackedDir != "" {
			os.RemoveAll(unpackedDir)
			os.RemoveAll(filepath.Dir(unpackedDir))
		}
		close(s.ready)
	}()

	err := exn.Try0(func(throw exn.Thrower) {
		db := s.userSession.visitor.server.db
		meta, err := spk.Unpack(tempDir, r)
		throw(err)
		unpackedDir = meta.Dir

		id := types.ID[external.Package](meta.Hash.ID())

		// AddPackage is idempotent: reinstalling an already-present package
		// does not fail, it just leaves the existing row in place.
		tx, err := db.Begin()
		throw(err)
		throw(tx.AddPackage(database.Package{
			ID:       types.ID[database.Package](id),
			Manifest: meta.Manifest,
		}))
		throw(tx.Commit())

		// Move the extracted package into place. If it is already there,
		// keep the existing copy and drop the fresh one.
		dest := filepath.Join(packagesDir, string(id))
		if _, err := os.Stat(dest); err == nil {
			// Already installed; nothing to move.
		} else if os.IsNotExist(err) {
			if err := os.MkdirAll(packagesDir, 0700); err != nil {
				throw(err)
			}
			throw(os.Rename(meta.Dir, dest))
		} else {
			throw(err)
		}

		tx, err = db.Begin()
		throw(err)
		throw(tx.ReadyPackage(types.ID[database.Package](id)))
		dbPkg, _, err := tx.PackageByID(types.ID[database.Package](id))
		throw(err)
		throw(tx.Commit())

		pkg, err := external.NewPackage(dbPkg.Manifest.Segment())
		throw(err)
		throw(pkg.SetManifest(dbPkg.Manifest))

		pkg.SetController(external.Package_Controller_ServerToClient(pkgController{
			visitorSessionImpl: s.userSession.visitor,
			pkg:                dbPkg,
		}))
		s.pkg = pkg
		s.pkgID = id
	})
	if err != nil {
		s.installErr = err
		// Unblock the writer, if any, with the real error.
		if closer, ok := r.(interface{ CloseWithError(error) error }); ok {
			closer.CloseWithError(err)
		}
	}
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
