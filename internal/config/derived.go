package config

// Constants derived from compile-time config paths:

const (
	TempDir     = Localstatedir + "/tmp/tempest"
	PackagesDir = Localstatedir + "/sandstorm/apps"
	GrainsDir   = Localstatedir + "/sandstorm/grains"

	// BackupsDir holds the backup written automatically before a grain is
	// updated to a new package version (M1-08). It has the same ownership
	// and permissions as GrainsDir.
	BackupsDir = Localstatedir + "/sandstorm/backups"

	// AvatarsDir holds per-account profile pictures, one directory per
	// account with a 64.png and a 256.png (M3-03).
	AvatarsDir = Localstatedir + "/sandstorm/avatars"

	// OrgsDir holds organization branding, one directory per org with the
	// uploaded logo and splash images (M3-08). orgs.logoPath/splashPath are
	// relative to this directory.
	OrgsDir = Localstatedir + "/sandstorm/orgs"

	// ChrootMnt is where tempest-sandbox-launcher bind-mounts a grain's image
	// before pivot_root (CHROOT_MNT in c/sandbox-launcher.c). It must exist;
	// `make install` creates it.
	ChrootMnt = Localstatedir + "/sandstorm/mnt"

	// ControlSocket is the unix socket the server listens on for the local
	// control commands the tempest CLI sends: currently stopping a grain so a
	// whole-server backup can copy its data (M5-04). It is mode 0600 and only
	// accepts connections from the server's own uid (or root).
	ControlSocket = Localstatedir + "/sandstorm/control.sock"

	// CertsDir holds TLS certificate stores, one subdirectory per root domain
	// (<root>/cert.pem, key.pem, meta.json; M5-06).
	CertsDir = Localstatedir + "/sandstorm/certs"

	// AcmeDir holds the ACME account key and registration (account.key,
	// account.json) and the persisted order-attempt log (attempts.json; M5-06).
	AcmeDir = Localstatedir + "/sandstorm/acme"

	// IndexDir holds the verified app-index cache (index.json, index.meta.json)
	// and proxied icons (icons/<appId>.png; M6-01a).
	IndexDir = Localstatedir + "/sandstorm/index"
)
