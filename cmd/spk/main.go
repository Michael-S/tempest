// Command spk is Tempest's package-authoring CLI: local keyring management,
// package definition creation, packing (which signs), verification and
// unpacking of .spk packages.
package main

import "os"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
