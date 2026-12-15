package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/backup"
	"zenhack.net/go/tempest/internal/server/update"
)

// checkUpdateCommand implements `tempest check-update [--channel stable|beta]
// [--manifest-url URL]` (M5-05a R2).
//
// It fetches the signed release manifest, verifies the Ed25519 signature, and
// reports whether a newer release exists. It is safe in cron: no prompts, no
// writes to the install directory, and exit 0 whenever the fetch and
// verification succeed (R2, R6). Enforcing minFromVersion and major-version
// jumps on an apply is M5-05b.
func checkUpdateCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("check-update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	channel := fs.String("channel", update.DefaultChannel, `release channel: "stable" or "beta"`)
	manifestURL := fs.String("manifest-url", "", "URL of the signed release manifest (default $TEMPEST_MANIFEST_URL)")
	sandstormDir := fs.String("sandstorm-dir", filepath.Join(config.Localstatedir, "sandstorm"),
		"the server's data directory (for reading OFFLINE_MODE)")
	envFile := fs.String("env-file", backup.DefaultEnvFile,
		"the service environment file (for reading OFFLINE_MODE)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest check-update [--channel stable|beta] [--manifest-url URL]")
		return 2
	}

	m, code := fetchVerifiedRelease(stderr, "check-update", *channel, *manifestURL, *sandstormDir, *envFile)
	if code != 0 {
		return code
	}

	report := update.Check(readVersionInfo().Version, m)
	fmt.Fprintln(stdout, report.String())
	if !report.UpToDate && m.NotesURL != "" {
		fmt.Fprintf(stdout, "release notes: %s\n", m.NotesURL)
	}
	return 0
}

// fetchVerifiedRelease resolves the manifest URL, loads the release key,
// fetches and verifies the manifest and checks the channel. On failure it
// writes the operator-facing error to stderr and returns the process exit
// code (2 for usage errors, 1 for fetch/verify/key/channel errors).
func fetchVerifiedRelease(stderr io.Writer, command, channel, manifestURL, sandstormDir, envFile string) (update.Manifest, int) {
	// M5-07 R6: offline mode refuses every outbound fetch, including the
	// update check. Check before URL resolution so the refusal is the same
	// whether or not a manifest URL is configured.
	if offlineModeActive(sandstormDir, envFile) {
		fmt.Fprintf(stderr, "tempest: %s: offline mode is enabled; network access is disabled\n", command)
		return update.Manifest{}, 1
	}
	url, err := update.ResolveManifestURL(manifestURL, channel)
	if err != nil {
		if errors.Is(err, update.ErrNoManifestURL) {
			usageError(stderr, err.Error())
			return update.Manifest{}, 2
		}
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return update.Manifest{}, 2
	}

	key, err := update.ReleaseKey()
	if err != nil {
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return update.Manifest{}, 1
	}

	m, err := update.FetchAndVerify(url, key)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return update.Manifest{}, 1
	}
	if m.Channel != channel {
		fmt.Fprintf(stderr, "tempest: %s: manifest at %s is for channel %q, not %q\n",
			command, url, m.Channel, channel)
		return update.Manifest{}, 1
	}
	return m, 0
}
