package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"zenhack.net/go/tempest/pkg/exp/spk"
)

const (
	envAppIndexURL       = "SPK_APP_INDEX_URL"
	envAppIndexToken     = "SPK_APP_INDEX_TOKEN"
	envAppIndexPublicKey = "SPK_APP_INDEX_PUBLIC_KEY"
)

// publishHTTPClient is a test hook; production leaves it nil so spk.Publish
// builds its policy-backed client.
var publishHTTPClient *http.Client

func publishCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	var importPaths []string
	pkgDefFile := "sandstorm-pkgdef.capnp"
	pkgDefVar := "pkgdef"
	var indexURL string
	tokenFile := ""
	yes := false
	dryRun := false
	allowPrivate := false
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, publishHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" || matchFlag(arg, "-q", "--quiet") {
			continue
		}
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if matchFlag(arg, "", "--yes") || matchFlag(arg, "-y", "") {
			yes = true
			continue
		}
		if matchFlag(arg, "", "--dry-run") {
			dryRun = true
			continue
		}
		if matchFlag(arg, "", "--allow-private-network") {
			allowPrivate = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "publish", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "publish", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if v, ok, err := matchValue(args, &i, "-I", "--import-path"); ok {
			if err != nil {
				return usageError(stderr, "publish", err.Error())
			}
			importPaths = append(importPaths, v)
			continue
		}
		if v, ok, err := matchValue(args, &i, "-p", "--pkg-def"); ok {
			if err != nil {
				return usageError(stderr, "publish", err.Error())
			}
			idx := strings.IndexByte(v, ':')
			if idx < 0 {
				return usageError(stderr, "publish", "argument missing constant name")
			}
			pkgDefFile = v[:idx]
			pkgDefVar = v[idx+1:]
			if _, err := os.Stat(pkgDefFile); err != nil {
				return usageError(stderr, "publish", fmt.Sprintf("%s: not found", pkgDefFile))
			}
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--index-url"); ok {
			if err != nil {
				return usageError(stderr, "publish", err.Error())
			}
			indexURL = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--token-file"); ok {
			if err != nil {
				return usageError(stderr, "publish", err.Error())
			}
			tokenFile = v
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "publish", fmt.Sprintf("unrecognized option: %s", arg))
		}
		positional = append(positional, arg)
	}
	if len(positional) > 1 {
		return usageError(stderr, "publish", fmt.Sprintf("unexpected argument: %s", positional[1]))
	}
	if indexURL == "" {
		indexURL = os.Getenv(envAppIndexURL)
	}
	token := os.Getenv(envAppIndexToken)
	if tokenFile != "" {
		var err error
		token, err = readTokenFile(tokenFile)
		if err != nil {
			return runtimeError(stderr, err)
		}
	}
	keyring, code, ok := resolveKeyring(keyringPath, stderr)
	if !ok {
		return code
	}
	var outputPath string
	if len(positional) == 1 {
		outputPath = positional[0]
	}
	_, err := spk.Publish(ctx, spk.PublishOptions{
		Pack: spk.PackOptions{
			PkgDefFile:  pkgDefFile,
			PkgDefVar:   pkgDefVar,
			ImportPaths: importPaths,
			KeyringPath: keyring,
			Stderr:      stderr,
		},
		OutputPath:          outputPath,
		IndexURL:            indexURL,
		Token:               token,
		Yes:                 yes,
		DryRun:              dryRun,
		AllowPrivateNetwork: allowPrivate,
		Client:              publishHTTPClient,
		Stdout:              stdout,
	})
	if err != nil {
		return runtimeError(stderr, err)
	}
	return 0
}

func readTokenFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("token file %s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("token file %s has permissions %03o; it must not be accessible by group or others (chmod 600)", path, perm)
	}
	if info.Size() > 64<<10 {
		return "", errors.New("token file is too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("token file %s: %w", path, err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("token file %s is empty", path)
	}
	if strings.ContainsAny(token, "\r\n") {
		return "", fmt.Errorf("token file %s must contain a single token", path)
	}
	return token, nil
}
