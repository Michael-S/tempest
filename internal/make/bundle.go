package main

import (
	"crypto/ed25519"
	"encoding/json"
	"flag"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/server/bundle"
	"zenhack.net/go/tempest/internal/server/update"
)

// runBundle implements `make bundle` (M17-26): build the binaries, then write
// _build/tempest-<version>-bundle.tar.zst with the sibling manifest
// tempest-<version>-bundle.json and (when a release signing key is set) the
// detached .json.sig. The output excludes the build/test-only tools test-app,
// sandstorm-import-tool and tempest-release-key.
func runBundle(args []string) {
	fs := flag.NewFlagSet("bundle", flag.ExitOnError)
	sign := fs.Bool("sign", false, "require a release signing key (TEMPEST_BUILD_RELEASE_KEY or TEMPEST_RELEASE_KEY)")
	chkfatal(fs.Parse(args))

	run("build")

	versionJSON, err := exec.Command("./_build/tempest", "version", "--json").Output()
	chkfatal(err)
	var ver struct {
		Version string `json:"version"`
	}
	chkfatal(json.Unmarshal(versionJSON, &ver))
	version := strings.TrimSpace(ver.Version)
	if version == "" {
		version = "dev"
	}

	channel, err := update.ResolveChannel("", "")
	chkfatal(err)

	keyRaw := strings.TrimSpace(os.Getenv("TEMPEST_BUILD_RELEASE_KEY"))
	if keyRaw == "" {
		keyRaw = strings.TrimSpace(os.Getenv("TEMPEST_RELEASE_KEY"))
	}
	if keyRaw == "" && *sign {
		log.Fatal("bundle: --sign requires TEMPEST_BUILD_RELEASE_KEY or TEMPEST_RELEASE_KEY")
	}
	var signingKey ed25519.PrivateKey
	if keyRaw != "" {
		key, err := update.ParsePrivateKey(keyRaw)
		chkfatal(err)
		signingKey = key
	}

	entries, err := bundleEntries()
	chkfatal(err)

	res, err := bundle.Build(bundle.BuildOptions{
		OutDir:      "_build",
		Version:     version,
		Channel:     channel,
		PublishedAt: time.Now().UTC(),
		Entries:     entries,
		SigningKey:  signingKey,
	})
	chkfatal(err)
	log.Printf("wrote %s", res.ArchivePath)
	log.Printf("wrote %s", res.ManifestPath)
	if signingKey != nil {
		log.Printf("wrote %s", res.SignaturePath)
	} else {
		log.Printf("warning: bundle manifest is unsigned (set TEMPEST_BUILD_RELEASE_KEY or TEMPEST_RELEASE_KEY to sign it, or pass --sign to require a key)")
	}
}

func bundleEntries() ([]bundle.Entry, error) {
	var entries []bundle.Entry
	for _, b := range bundle.Binaries {
		data, err := os.ReadFile(filepath.Join("_build", b.Name))
		if err != nil {
			return nil, err
		}
		entries = append(entries, bundle.Entry{Name: b.Name, Data: data, Mode: 0750})
	}
	envSrc, err := os.ReadFile("env.sh.example")
	if err != nil {
		return nil, err
	}
	entries = append(entries,
		bundle.Entry{Name: bundle.ServiceTemplateName, Data: []byte(bundle.ServiceUnitTemplate()), Mode: 0644},
		bundle.Entry{Name: bundle.EnvExampleName, Data: []byte(bundle.EnvExampleTemplate(string(envSrc))), Mode: 0644},
	)
	license, err := os.ReadFile("license.txt")
	if err != nil {
		return nil, err
	}
	entries = append(entries, bundle.Entry{Name: bundle.LicenseName, Data: license, Mode: 0644})

	docEntries, err := docTreeEntries("doc")
	if err != nil {
		return nil, err
	}
	entries = append(entries, docEntries...)
	return entries, nil
}

// docTreeEntries reads the documentation tree into bundle entries with
// slash-separated "doc/..." names. The historical doc/plan-steps directory is
// excluded from release bundles.
func docTreeEntries(root string) ([]bundle.Entry, error) {
	var out []bundle.Entry
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "plan-steps" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(".", p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, bundle.Entry{Name: filepath.ToSlash(rel), Data: data, Mode: 0644})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
