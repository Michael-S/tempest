package main

import (
	"flag"
	"fmt"
	"os"
	"sort"

	"zenhack.net/go/tempest/internal/common/types"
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
		summary, err := legacy.Import(*sqlitePath, *snapshotDir)
		util.Chkfatal(err)
		printSummary(summary)
	}
}

// printSummary prints only counts and warning names; the summary never
// contains credentials, invite tokens, or API token secrets (M7-05a R5).
func printSummary(s legacy.Summary) {
	fmt.Printf(
		"imported: accounts=%d (admin %d, user %d, visitor %d) "+
			"credentials=%d packages=%d grains=%d grants=%d invites=%d "+
			"apiTokens=%d orgs=%d publishedSites=%d\n",
		s.Accounts, s.Admins, s.Users, s.Visitors,
		s.Credentials, s.Packages, s.Grains, s.Grants, s.Invites,
		s.APITokens, s.Orgs, s.PublishedSites,
	)
	if len(s.CredentialTypes) > 0 {
		names := make([]string, 0, len(s.CredentialTypes))
		for t := range s.CredentialTypes {
			names = append(names, string(t))
		}
		sort.Strings(names)
		fmt.Print("credentials by type:")
		for _, name := range names {
			fmt.Printf(" %s=%d", name, s.CredentialTypes[types.CredentialType(name)])
		}
		fmt.Println()
	}
	for _, w := range s.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
}
