package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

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
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest check-update [--channel stable|beta] [--manifest-url URL]")
		return 2
	}

	url, err := update.ResolveManifestURL(*manifestURL, *channel)
	if err != nil {
		if errors.Is(err, update.ErrNoManifestURL) {
			usageError(stderr, err.Error())
			return 2
		}
		fmt.Fprintf(stderr, "tempest: check-update: %v\n", err)
		return 2
	}

	key, err := update.ReleaseKey()
	if err != nil {
		fmt.Fprintf(stderr, "tempest: check-update: %v\n", err)
		return 1
	}

	m, err := update.FetchAndVerify(url, key)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: check-update: %v\n", err)
		return 1
	}
	if m.Channel != *channel {
		fmt.Fprintf(stderr, "tempest: check-update: manifest at %s is for channel %q, not %q\n",
			url, m.Channel, *channel)
		return 1
	}

	report := update.Check(readVersionInfo().Version, m)
	fmt.Fprintln(stdout, report.String())
	if !report.UpToDate && m.NotesURL != "" {
		fmt.Fprintf(stdout, "release notes: %s\n", m.NotesURL)
	}
	return 0
}
