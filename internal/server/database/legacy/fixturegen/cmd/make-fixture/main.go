// Command make-fixture regenerates the committed legacy-import fixture.
// testdata/make-fixture.sh is the supported entry point.
package main

import (
	"flag"
	"fmt"
	"os"

	"zenhack.net/go/tempest/internal/server/database/legacy/fixturegen"
)

func main() {
	snapshotDir := flag.String("snapshot-dir", "", "directory for the snapshot collection files")
	appsDir := flag.String("apps-dir", "", "directory for unpacked package manifests")
	flag.Parse()
	if *snapshotDir == "" || *appsDir == "" {
		fmt.Fprintln(os.Stderr, "usage: make-fixture -snapshot-dir DIR -apps-dir DIR")
		os.Exit(2)
	}
	if err := fixturegen.WriteFixture(*snapshotDir, *appsDir); err != nil {
		fmt.Fprintln(os.Stderr, "make-fixture:", err)
		os.Exit(1)
	}
}
