package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"zenhack.net/go/tempest/internal/server/market"
	"zenhack.net/go/tempest/internal/server/update"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

// queryHTTPClient is a test hook; production leaves it nil so spk.QueryIndex
// builds its policy-backed client.
var queryHTTPClient *http.Client

func queryCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var indexURL string
	var mirrorDir string
	format := ""
	var publicKeyText string
	publicKeyFile := ""
	allowPrivate := false
	asJSON := false
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, queryHelp)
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
		if matchFlag(arg, "", "--allow-private-network") {
			allowPrivate = true
			continue
		}
		if matchFlag(arg, "", "--json") {
			asJSON = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			_ = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--index-url"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			indexURL = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--mirror-dir"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			mirrorDir = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--format"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			format = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--public-key"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			publicKeyText = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--public-key-file"); ok {
			if err != nil {
				return usageError(stderr, "query", err.Error())
			}
			publicKeyFile = v
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "query", fmt.Sprintf("unrecognized option: %s", arg))
		}
		positional = append(positional, arg)
	}
	if len(positional) > 1 {
		return usageError(stderr, "query", fmt.Sprintf("unexpected argument: %s", positional[1]))
	}
	if indexURL == "" {
		indexURL = os.Getenv(envAppIndexURL)
	}
	if publicKeyText == "" && publicKeyFile == "" {
		publicKeyText = os.Getenv(envAppIndexPublicKey)
	}
	if publicKeyFile != "" {
		data, err := os.ReadFile(publicKeyFile)
		if err != nil {
			return runtimeError(stderr, fmt.Errorf("public key file: %w", err))
		}
		if len(data) > 4096 {
			return runtimeError(stderr, errors.New("public key file is too large"))
		}
		publicKeyText = strings.TrimSpace(string(data))
	}
	formatValue, err := normalizeQueryFormat(format)
	if err != nil {
		return usageError(stderr, "query", err.Error())
	}
	var publicKey ed25519.PublicKey
	if formatValue == spk.IndexFormatSigned {
		if publicKeyText == "" {
			return runtimeError(stderr, errors.New("signed app index requires a public key: use --public-key, --public-key-file, or SPK_APP_INDEX_PUBLIC_KEY"))
		}
		key, err := update.ParsePublicKey(publicKeyText)
		if err != nil {
			return runtimeError(stderr, fmt.Errorf("invalid app-index public key: %w", err))
		}
		publicKey = key
	}
	var appID string
	if len(positional) == 1 {
		appID = positional[0]
	}
	apps, err := spk.QueryIndex(ctx, spk.QueryOptions{
		IndexURL:            indexURL,
		MirrorDir:           mirrorDir,
		Format:              formatValue,
		PublicKey:           publicKey,
		AllowPrivateNetwork: allowPrivate,
		Client:              queryHTTPClient,
		AppID:               appID,
	})
	if err != nil {
		return runtimeError(stderr, err)
	}
	if asJSON {
		doc := struct {
			Apps []market.IndexApp `json:"apps"`
		}{Apps: apps}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			return runtimeError(stderr, err)
		}
		return 0
	}
	for _, app := range apps {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\n", app.AppID, app.Name, app.Version, app.PackageURL)
	}
	return 0
}

func normalizeQueryFormat(format string) (string, error) {
	switch strings.TrimSpace(format) {
	case "", spk.IndexFormatSigned:
		return spk.IndexFormatSigned, nil
	case spk.IndexFormatSandstormMarket:
		return spk.IndexFormatSandstormMarket, nil
	default:
		return "", fmt.Errorf("unknown app-index format %q (want %q or %q)",
			format, spk.IndexFormatSigned, spk.IndexFormatSandstormMarket)
	}
}
