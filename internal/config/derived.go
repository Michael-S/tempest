package config

// Constants derived from compile-time config paths:

const (
	TempDir     = Localstatedir + "/tmp/tempest"
	PackagesDir = Localstatedir + "/sandstorm/apps"
	GrainsDir   = Localstatedir + "/sandstorm/grains"

	// ChrootMnt is where tempest-sandbox-launcher bind-mounts a grain's image
	// before pivot_root (CHROOT_MNT in c/sandbox-launcher.c). It must exist;
	// `make install` creates it.
	ChrootMnt = Localstatedir + "/sandstorm/mnt"
)
