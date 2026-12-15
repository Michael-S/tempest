// Command tempest-release-key is the small keygen/sign helper for release
// manifests (M5-05a): it generates an Ed25519 key pair and signs a manifest's
// exact bytes, producing a signature that `tempest check-update` accepts as a
// detached `<manifest>.sig` sibling or as an inline "signature" member.
//
// It is a release tooling command, not part of the installed server layout.
package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"

	"zenhack.net/go/tempest/internal/server/update"
)

const usageText = `Usage: tempest-release-key keygen
       tempest-release-key sign [--key KEY] MANIFEST

keygen  print a new Ed25519 key pair as "public: <hex>" and "private: <hex>".
        Pin the public key at build time (TEMPEST_BUILD_RELEASE_KEY) or set it
        in TEMPEST_RELEASE_KEY; keep the private key offline.

sign    print the hex signature over MANIFEST's exact bytes. The key comes
        from --key or TEMPEST_RELEASE_PRIVATE_KEY (32-byte seed or 64-byte
        private key, hex or base64).

Example:
  tempest-release-key sign --key "$KEY" manifest.json > manifest.json.sig
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "keygen":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "tempest-release-key: keygen takes no arguments")
			return 2
		}
		pub, priv, err := update.GenerateKey()
		if err != nil {
			fmt.Fprintf(stderr, "tempest-release-key: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "public: %s\n", hex.EncodeToString(pub))
		fmt.Fprintf(stdout, "private: %s\n", hex.EncodeToString(priv))
		return 0
	case "sign":
		fs := flag.NewFlagSet("sign", flag.ContinueOnError)
		fs.SetOutput(stderr)
		key := fs.String("key", "", "Ed25519 private key (seed or full key, hex or base64); default $TEMPEST_RELEASE_PRIVATE_KEY")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		if fs.NArg() != 1 {
			fmt.Fprintln(stderr, "tempest-release-key: usage: tempest-release-key sign [--key KEY] MANIFEST")
			return 2
		}
		keyVal := *key
		if keyVal == "" {
			keyVal = os.Getenv("TEMPEST_RELEASE_PRIVATE_KEY")
		}
		if keyVal == "" {
			fmt.Fprintln(stderr, "tempest-release-key: no signing key: pass --key or set TEMPEST_RELEASE_PRIVATE_KEY")
			return 1
		}
		priv, err := update.ParsePrivateKey(keyVal)
		if err != nil {
			fmt.Fprintf(stderr, "tempest-release-key: %v\n", err)
			return 1
		}
		body, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(stderr, "tempest-release-key: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, hex.EncodeToString(update.SignManifest(priv, body)))
		return 0
	default:
		fmt.Fprintf(stderr, "tempest-release-key: unknown command %q\n", args[0])
		fmt.Fprint(stderr, usageText)
		return 2
	}
}
