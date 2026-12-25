package config

// Data directories derived from Localstatedir.
//
// These are variables rather than constants because M7-01a makes the
// installed paths injectable: SetLocalstatedir recomputes every one of them
// from a caller-supplied root. Production code never calls it, so the
// compiled-in paths are unchanged.
var (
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

	// SAMLSPKeyFile holds the SAML SP signing key and certificate (M17-03),
	// persisted so the SP certificate an IdP imported survives a restart.
	SAMLSPKeyFile = Localstatedir + "/sandstorm/saml-sp.key"

	// MailDir holds inbound mail storage (M17-04): one directory per grain,
	// then one per mailbox, then the raw .eml files.
	MailDir = Localstatedir + "/sandstorm/mail"
)

// SetLocalstatedir replaces Localstatedir and recomputes every derived
// directory from dir. It exists so a test binary can point the non-server
// paths (CLI helpers, backup, the legacy importer) at a temporary tree; the
// server's in-process harness instead uses per-server Config.Dirs overrides so
// parallel tests never mutate package globals. Production never calls it.
func SetLocalstatedir(dir string) {
	Localstatedir = dir
	TempDir = dir + "/tmp"
	PackagesDir = dir + "/sandstorm/apps"
	GrainsDir = dir + "/sandstorm/grains"
	BackupsDir = dir + "/sandstorm/backups"
	AvatarsDir = dir + "/sandstorm/avatars"
	OrgsDir = dir + "/sandstorm/orgs"
	ChrootMnt = dir + "/sandstorm/mnt"
	ControlSocket = dir + "/sandstorm/control.sock"
	CertsDir = dir + "/sandstorm/certs"
	AcmeDir = dir + "/sandstorm/acme"
	IndexDir = dir + "/sandstorm/index"
	SAMLSPKeyFile = dir + "/sandstorm/saml-sp.key"
	MailDir = dir + "/sandstorm/mail"
}
