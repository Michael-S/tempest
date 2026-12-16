package main

import (
	"flag"
	"fmt"
	"io"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/database/legacy"
)

// importCommand implements `tempest import [--snapshot-dir DIR] [--sqlite-path
// PATH] [--dry-run]` (M7-05b). It runs the schema migrations (inside Import's
// InitDB), imports the Sandstorm MongoDB snapshot, verifies the imported
// counts against the snapshot, and prints the summary. Exit codes: 0 on
// success, 1 with a one-line reason on refusal or failure (non-empty database,
// unreadable snapshot, migration failure, verification mismatch), 2 on usage
// errors. A dry run never opens or creates the target database.
func importCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	snapshotDir := fs.String("snapshot-dir", "./mongo-snapshot",
		"directory holding the Sandstorm MongoDB snapshot to import")
	dbPath := fs.String("sqlite-path", database.DBPath(),
		"path to the SQLite database to import into")
	dryRun := fs.Bool("dry-run", false,
		"print what would be imported without writing anything")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest import [--snapshot-dir DIR] [--sqlite-path PATH] [--dry-run]")
		return 2
	}

	summary, err := legacy.Import(*dbPath, *snapshotDir, legacy.Options{DryRun: *dryRun})
	if err != nil {
		fmt.Fprintf(stderr, "tempest: import: %v\n", oneLine(err.Error()))
		return 1
	}
	fmt.Fprint(stdout, summary.Format(*dryRun))
	return 0
}

// oneLine folds an error message onto one line, so a refusal is always a
// single diagnostic line (M7-05b R5).
func oneLine(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n', '\r':
			if len(out) == 0 || out[len(out)-1] != ' ' {
				out = append(out, ' ')
			}
		default:
			out = append(out, s[i])
		}
	}
	return string(out)
}
