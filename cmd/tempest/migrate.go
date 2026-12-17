package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"

	"zenhack.net/go/tempest/internal/server/database"
)

// migrateCommand implements `tempest migrate [--dry-run] [--db PATH]`.
//
// It applies every pending schema migration and reports the resulting
// version. --dry-run only lists the pending migrations and exits non-zero
// when any are pending, which lets a deploy script fail before starting a
// binary that would have to migrate.
func migrateCommand(stdout, stderr io.Writer, args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "list pending migrations and exit non-zero without applying them")
	dbPath := fs.String("db", database.DBPath(), "path to the SQLite database")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usageError(stderr, "usage: tempest migrate [--dry-run] [--db PATH]")
		return 2
	}

	sqlDB, err := database.OpenSQL(*dbPath)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: opening %s: %v\n", *dbPath, err)
		return 1
	}
	defer func() { _ = sqlDB.Close() }()

	if *dryRun {
		current, pending, err := database.PendingMigrations(sqlDB)
		if err != nil {
			fmt.Fprintf(stderr, "tempest: %v\n", err)
			return 1
		}
		if len(pending) == 0 {
			fmt.Fprintf(stdout, "database is up to date (version %d)\n", current)
			return 0
		}
		fmt.Fprintf(stdout, "database is at version %d; %d migration(s) pending:\n", current, len(pending))
		for _, m := range pending {
			fmt.Fprintf(stdout, "  %d: %s\n", m.Version, m.Description)
		}
		return 1
	}

	log := slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := database.Migrate(sqlDB, log); err != nil {
		fmt.Fprintf(stderr, "tempest: migrate: %v\n", err)
		return 1
	}
	current, pending, err := database.PendingMigrations(sqlDB)
	if err != nil {
		fmt.Fprintf(stderr, "tempest: %v\n", err)
		return 1
	}
	if len(pending) != 0 {
		fmt.Fprintf(stderr, "tempest: migrate stopped with %d migration(s) still pending\n", len(pending))
		return 1
	}
	fmt.Fprintf(stdout, "database is at version %d\n", current)
	return 0
}
