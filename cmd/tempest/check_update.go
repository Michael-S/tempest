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
	channelFlag := fs.String("channel", "", `release channel: "stable" (default) or "beta"`)
	manifestURL := fs.String("manifest-url", "", "URL of the signed release manifest (default $TEMPEST_MANIFEST_URL, then UPDATE_MANIFEST_URL)")
	sandstormDir := fs.String("sandstorm-dir", filepath.Join(config.Localstatedir, "sandstorm"),
		"the server's data directory (for reading OFFLINE_MODE and update settings)")
	envFile := fs.String("env-file", backup.DefaultEnvFile,
		"the service environment file (for reading OFFLINE_MODE and update settings)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest check-update [--channel stable|beta] [--manifest-url URL]")
		return 2
	}
	channel, err := update.ResolveChannel(*channelFlag, installSetting("UPDATE_CHANNEL", *sandstormDir, *envFile))
	if err != nil {
		usageError(stderr, err.Error())
		return 2
	}

	rel, code := fetchVerifiedRelease(stderr, "check-update", channel, *manifestURL, *sandstormDir, *envFile)
	if code != 0 {
		return code
	}

	report := update.Check(readVersionInfo().Version, rel.Manifest)
	printReleaseAudit(stdout, channel, rel)
	fmt.Fprintln(stdout, report.String())
	if !report.UpToDate && rel.Manifest.NotesURL != "" {
		fmt.Fprintf(stdout, "release notes: %s\n", rel.Manifest.NotesURL)
	}
	return 0
}

// verifiedRelease is a fetched, signature-verified release manifest plus the
// resolved audit details (M17-26 R3: print channel, manifest URL host and key
// fingerprint so an operator can audit what was trusted).
type verifiedRelease struct {
	Manifest       update.Manifest
	URL            string
	KeyFingerprint string
}

// printReleaseAudit writes the channel, manifest URL and key fingerprint lines
// in plain text; check-update and update print them before the report.
func printReleaseAudit(stdout io.Writer, channel string, rel verifiedRelease) {
	fmt.Fprintf(stdout, "channel: %s\n", channel)
	fmt.Fprintf(stdout, "manifest: %s\n", rel.URL)
	fmt.Fprintf(stdout, "key fingerprint: sha256:%s\n", rel.KeyFingerprint)
}

// fetchVerifiedRelease resolves the manifest URL, loads the release key,
// fetches and verifies the manifest and checks the channel. On failure it
// writes the operator-facing error to stderr and returns the process exit
// code (2 for usage errors, 1 for fetch/verify/key/channel errors).
func fetchVerifiedRelease(stderr io.Writer, command, channel, manifestURL, sandstormDir, envFile string) (verifiedRelease, int) {
	var rel verifiedRelease
	// M5-07 R6: offline mode refuses every outbound fetch, including the
	// update check. Check before URL resolution so the refusal is the same
	// whether or not a manifest URL is configured.
	if offlineModeActive(sandstormDir, envFile) {
		fmt.Fprintf(stderr, "tempest: %s: offline mode is enabled; network access is disabled\n", command)
		return rel, 1
	}
	url, err := update.ResolveManifestURLSetting(manifestURL, installSetting("UPDATE_MANIFEST_URL", sandstormDir, envFile), channel)
	if err != nil {
		if errors.Is(err, update.ErrNoManifestURL) {
			usageError(stderr, err.Error())
			return rel, 2
		}
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return rel, 2
	}

	key, err := update.ReleaseKey()
	if err != nil {
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return rel, 1
	}

	m, err := update.FetchAndVerify(url, key)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: %s: %v\n", command, err)
		return rel, 1
	}
	if m.Channel != channel {
		fmt.Fprintf(stderr, "tempest: %s: manifest at %s is for channel %q, not %q\n",
			command, url, m.Channel, channel)
		return rel, 1
	}
	rel = verifiedRelease{
		Manifest:       m,
		URL:            url,
		KeyFingerprint: update.KeyFingerprint(key),
	}
	return rel, 0
}
