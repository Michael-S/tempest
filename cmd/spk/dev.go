package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	pkgcapnp "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/pkg/exp/spk"
)

func devCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var importPaths []string
	pkgDefFile := "sandstorm-pkgdef.capnp"
	pkgDefVar := "pkgdef"
	port := 0
	identity := "Dev User"
	actionIndex := 0
	actionSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, devHelp)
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
			return usageError(stderr, "dev", "unexpected argument: "+strings.Join(args[i+1:], " "))
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			_ = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "-I", "--import-path"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			importPaths = append(importPaths, v)
			continue
		}
		if v, ok, err := matchValue(args, &i, "-p", "--pkg-def"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			idx := strings.IndexByte(v, ':')
			if idx < 0 {
				return usageError(stderr, "dev", "argument missing constant name")
			}
			pkgDefFile = v[:idx]
			pkgDefVar = v[idx+1:]
			if _, err := os.Stat(pkgDefFile); err != nil {
				return usageError(stderr, "dev", fmt.Sprintf("%s: not found", pkgDefFile))
			}
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--port"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return usageError(stderr, "dev", fmt.Sprintf("invalid port %q", v))
			}
			port = n
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--identity"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			if strings.ContainsAny(v, "\r\n") {
				return usageError(stderr, "dev", "invalid identity name")
			}
			identity = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "", "--action"); ok {
			if err != nil {
				return usageError(stderr, "dev", err.Error())
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return usageError(stderr, "dev", fmt.Sprintf("invalid action index %q", v))
			}
			actionIndex = n
			actionSet = true
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "dev", fmt.Sprintf("unrecognized option: %s", arg))
		}
		return usageError(stderr, "dev", fmt.Sprintf("unexpected argument: %s", arg))
	}

	if _, err := os.Stat(pkgDefFile); err != nil {
		if os.IsNotExist(err) {
			return runtimeError(stderr, fmt.Errorf("%s: not found", pkgDefFile))
		}
		return runtimeError(stderr, fmt.Errorf("%s: %w", pkgDefFile, err))
	}
	importPaths = append(importPaths, spk.DefaultImportPaths()...)
	pkgDef, err := spk.ReadPackageDefinitionWithStderr(pkgDefFile, pkgDefVar, importPaths, stderr)
	if err != nil {
		return runtimeError(stderr, fmt.Errorf("%s: %w", pkgDefFile, err))
	}
	manifest, err := pkgDef.Manifest()
	if err != nil {
		return runtimeError(stderr, fmt.Errorf("%s: %w", pkgDefFile, err))
	}
	manifestCmd, err := selectDevCommand(manifest, actionIndex, actionSet)
	if err != nil {
		return runtimeError(stderr, fmt.Errorf("%s: %w", pkgDefFile, err))
	}
	argv, env, err := spk.DecodeManifestCommand(manifestCmd)
	if err != nil {
		return runtimeError(stderr, fmt.Errorf("%s: %w", pkgDefFile, err))
	}
	if len(argv) == 0 {
		return runtimeError(stderr, fmt.Errorf("%s: manifest command has no argv", pkgDefFile))
	}
	workDir := filepath.Dir(pkgDefFile)
	if workDir == "" {
		workDir = "."
	}
	session, err := spk.StartDev(ctx, spk.DevOptions{
		WorkDir:     workDir,
		Argv:        argv,
		Env:         env,
		ProxyPort:   port,
		Identity:    identity,
		Permissions: manifestPermissions(pkgDef),
		Stdout:      stdout,
		Stderr:      stderr,
	})
	if err != nil {
		return runtimeError(stderr, err)
	}
	fmt.Fprintf(stdout, "listening on %s\n", session.URL)
	if err := session.Wait(); err != nil {
		return runtimeError(stderr, err)
	}
	return 0
}

func selectDevCommand(manifest pkgcapnp.Manifest, actionIndex int, actionSet bool) (pkgcapnp.Manifest_Command, error) {
	if actionSet {
		actions, err := manifest.Actions()
		if err != nil {
			return pkgcapnp.Manifest_Command{}, err
		}
		if actionIndex < 0 || actionIndex >= actions.Len() {
			return pkgcapnp.Manifest_Command{}, fmt.Errorf("action %d out of range (manifest has %d actions)", actionIndex, actions.Len())
		}
		return actions.At(actionIndex).Command()
	}
	if manifest.HasContinueCommand() {
		cmd, err := manifest.ContinueCommand()
		if err != nil {
			return pkgcapnp.Manifest_Command{}, err
		}
		if argv, _, err := spk.DecodeManifestCommand(cmd); err == nil && len(argv) > 0 {
			return cmd, nil
		}
	}
	actions, err := manifest.Actions()
	if err != nil {
		return pkgcapnp.Manifest_Command{}, err
	}
	if actions.Len() == 0 {
		return pkgcapnp.Manifest_Command{}, errors.New("manifest has no continueCommand or actions")
	}
	return actions.At(0).Command()
}

func manifestPermissions(pkgDef pkgcapnp.PackageDefinition) []string {
	if !pkgDef.HasBridgeConfig() {
		return nil
	}
	bridgeConfig, err := pkgDef.BridgeConfig()
	if err != nil {
		return nil
	}
	viewInfo, err := bridgeConfig.ViewInfo()
	if err != nil {
		return nil
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		return nil
	}
	var ret []string
	for i := 0; i < perms.Len(); i++ {
		name, err := perms.At(i).Name()
		if err == nil && name != "" {
			ret = append(ret, name)
		}
	}
	return ret
}
