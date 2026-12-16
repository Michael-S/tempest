package main

import (
	"flag"
	"fmt"
	"os"

	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/database/legacy"
	"zenhack.net/go/util"
)

var (
	mongoHost  = flag.String("mongo-host", "127.0.0.1", "Host on which mongo is listening (export only)")
	mongoPort  = flag.Int("mongo-port", 6081, "Port on which mongo is listening (export only)")
	passwdFile = flag.String("passwd-file", "/opt/sandstorm/var/mongo/passwd",
		"File storing the mongo user password (export only)")
	snapshotDir = flag.String("snapshot-dir", "./mongo-snapshot",
		"Directory in which to store a temporary snapshot")
	sqlitePath = flag.String("sqlite-path", database.DBPath(), "path to sqlite database (import only)")
	dryRun     = flag.Bool("dry-run", false, "print what would be imported without writing (import only)")
)

func main() {
	flag.Parse()
	args := flag.Args()
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: sandstorm-import-tool [ flags ] <export | import>")
		os.Exit(1)
	}
	switch args[0] {
	case "export":
		util.Chkfatal(legacy.Export(*mongoHost, *mongoPort, *passwdFile, *snapshotDir))
	case "import":
		summary, err := legacy.Import(*sqlitePath, *snapshotDir, legacy.Options{DryRun: *dryRun})
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Print(summary.Format(*dryRun))
	}
}
