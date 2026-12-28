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

	"golang.org/x/sys/unix"

	"zenhack.net/go/tempest/pkg/exp/spk"
)

const spkVersion = "Tempest spk"

func run(args []string, stdout, stderr io.Writer) int {
	return runContext(context.Background(), args, stdout, stderr)
}

func runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var prefix []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		switch {
		case args[0] == "--help":
			fmt.Fprint(stdout, rootHelp)
			return 0
		case args[0] == "--version":
			fmt.Fprintln(stdout, spkVersion)
			return 0
		case args[0] == "--verbose":
			args = args[1:]
		case args[0] == "-q" || args[0] == "--quiet":
			prefix = append(prefix, args[0])
			args = args[1:]
		case args[0] == "-k" || args[0] == "--keyring":
			if len(args) < 2 {
				return rootError(stderr, fmt.Sprintf("%s: missing argument", args[0]))
			}
			prefix = append(prefix, args[0], args[1])
			args = args[2:]
		case strings.HasPrefix(args[0], "--keyring=") || (strings.HasPrefix(args[0], "-k") && len(args[0]) > 2):
			prefix = append(prefix, args[0])
			args = args[1:]
		default:
			return rootError(stderr, fmt.Sprintf("%s: unknown option", args[0]))
		}
	}
	if len(args) == 0 {
		return rootError(stderr, "missing command")
	}
	cmd := args[0]
	rest := append(append([]string{}, prefix...), args[1:]...)
	if cmd == "help" {
		if len(args) == 1 {
			fmt.Fprint(stdout, rootHelp)
			return 0
		}
		help, ok := commandHelp[args[1]]
		if !ok {
			return rootError(stderr, fmt.Sprintf("%s: unknown command", args[1]))
		}
		fmt.Fprint(stdout, help)
		return 0
	}
	switch cmd {
	case "keygen":
		return keygenCommand(rest, stdout, stderr)
	case "listkeys":
		return listkeysCommand(rest, stdout, stderr)
	case "getkey":
		return getkeyCommand(rest, stdout, stderr)
	case "init":
		return initCommand(rest, stdout, stderr)
	case "pack":
		return packCommand(rest, stdout, stderr)
	case "publish":
		return publishCommand(ctx, rest, stdout, stderr)
	case "query":
		return queryCommand(ctx, rest, stdout, stderr)
	case "dev":
		return devCommand(ctx, rest, stdout, stderr)
	case "verify":
		return verifyCommand(rest, stdout, stderr)
	case "unpack":
		return unpackCommand(rest, stdout, stderr)
	default:
		return rootError(stderr, fmt.Sprintf("%s: unknown command", cmd))
	}
}

func rootError(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "spk: %s\nTry 'spk --help' for more information.\n", msg)
	return 1
}

func usageError(stderr io.Writer, cmd, msg string) int {
	fmt.Fprintf(stderr, "spk %s: %s\nTry 'spk %s --help' for more information.\n", cmd, msg, cmd)
	return 1
}

func runtimeError(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, err)
	return 1
}

// matchValue matches a value-taking option in any of the forms the reference
// CLI accepts: -Xvalue, -X value, --long=value, --long value.
func matchValue(args []string, i *int, short, long string) (string, bool, error) {
	arg := args[*i]
	if arg == short || (long != "" && arg == long) {
		if *i+1 >= len(args) {
			return "", true, fmt.Errorf("missing argument for %s", arg)
		}
		*i++
		return args[*i], true, nil
	}
	if long != "" && strings.HasPrefix(arg, long+"=") {
		return strings.TrimPrefix(arg, long+"="), true, nil
	}
	if short != "" && strings.HasPrefix(arg, short) && len(arg) > len(short) && !strings.HasPrefix(arg, "--") {
		return arg[len(short):], true, nil
	}
	return "", false, nil
}

func matchFlag(arg, short, long string) bool {
	return arg == short || (long != "" && arg == long)
}

func resolveKeyring(flagValue string, stderr io.Writer) (string, int, bool) {
	if flagValue != "" {
		if _, err := os.Stat(flagValue); err != nil {
			return "", 1, false
		}
		return flagValue, 0, true
	}
	home := os.Getenv("HOME")
	if home == "" {
		fmt.Fprintln(stderr, "$HOME is not set!")
		return "", 1, false
	}
	return filepath.Join(home, ".sandstorm-keyring"), 0, true
}

func keyringWriteWarning(stderr io.Writer, path string) {
	fmt.Fprintf(stderr,
		"** WARNING: Keys are being added to:\n"+
			"**   %s\n"+
			"** Please make a backup of this file and keep it safe. If you lose your keys,\n"+
			"** you won't be able to update your app. If someone steals your keys, they\n"+
			"** will be able to post updates for your app. (Use -q to quiet this warning.)\n",
		path)
}

func keygenCommand(args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	var quiet bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, keygenHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if matchFlag(arg, "-q", "--quiet") {
			quiet = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "keygen", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "keygen", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "keygen", fmt.Sprintf("unrecognized option: %s", arg))
		}
		return usageError(stderr, "keygen", fmt.Sprintf("unexpected argument: %s", arg))
	}
	path, code, ok := resolveKeyring(keyringPath, stderr)
	if !ok {
		return code
	}
	key, err := spk.GenerateKey(nil)
	if err != nil {
		return runtimeError(stderr, err)
	}
	if !quiet {
		keyringWriteWarning(stderr, path)
	}
	if err := key.AddToFile(path); err != nil {
		return runtimeError(stderr, err)
	}
	appID, err := key.AppID()
	if err != nil {
		return runtimeError(stderr, err)
	}
	fmt.Fprintln(stdout, appID.String())
	return 0
}

func listkeysCommand(args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, listkeysHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "listkeys", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "listkeys", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "listkeys", fmt.Sprintf("unrecognized option: %s", arg))
		}
		return usageError(stderr, "listkeys", fmt.Sprintf("unexpected argument: %s", arg))
	}
	path, code, ok := resolveKeyring(keyringPath, stderr)
	if !ok {
		return code
	}
	keyring, err := spk.LoadKeyring(path)
	if err != nil {
		return runtimeError(stderr, err)
	}
	ids, err := keyring.AppIDs()
	if err != nil {
		return runtimeError(stderr, err)
	}
	for _, id := range ids {
		fmt.Fprintln(stdout, id.String())
	}
	return 0
}

func getkeyCommand(args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	var ids []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, getkeyHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "getkey", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "getkey", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "getkey", fmt.Sprintf("unrecognized option: %s", arg))
		}
		ids = append(ids, arg)
	}
	if len(ids) == 0 {
		return usageError(stderr, "getkey", "missing argument <appid>")
	}
	if f, ok := stdout.(*os.File); ok && isTerminal(f) {
		return usageError(stderr, "getkey", "The output is binary. You want to redirect it to a file. Pipe through cat if you really intended to write it to your terminal. :)")
	}
	path, code, ok := resolveKeyring(keyringPath, stderr)
	if !ok {
		return code
	}
	keyring, err := spk.LoadKeyring(path)
	if err != nil {
		return runtimeError(stderr, err)
	}
	for _, idText := range ids {
		var appID spk.AppID
		if err := appID.UnmarshalText([]byte(idText)); err != nil {
			return runtimeError(stderr, fmt.Errorf("invalid appid: %s", idText))
		}
		key, err := keyring.GetKey(appID)
		if err != nil {
			if errors.Is(err, spk.ErrKeyNotFound) {
				return runtimeError(stderr, fmt.Errorf("%s: key not found in keyring", idText))
			}
			return runtimeError(stderr, err)
		}
		if err := key.WriteMessage(stdout); err != nil {
			return runtimeError(stderr, err)
		}
	}
	return 0
}

func initCommand(args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	var quiet bool
	var output string
	outputSet := false
	var appID string
	var port int
	portSet := false
	var raw bool
	var includeAll bool
	var sourcePaths []string
	var command []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, initHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if arg == "--" {
			command = append(command, args[i+1:]...)
			break
		}
		if matchFlag(arg, "-q", "--quiet") {
			quiet = true
			continue
		}
		if matchFlag(arg, "-r", "--raw") {
			if portSet {
				return usageError(stderr, "init", "-r: You can't specify both -p and -r.")
			}
			raw = true
			continue
		}
		if matchFlag(arg, "-A", "--include-all") {
			includeAll = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "init", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "init", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if v, ok, err := matchValue(args, &i, "-o", "--output"); ok {
			if err != nil {
				return usageError(stderr, "init", err.Error())
			}
			output = v
			outputSet = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-i", "--app-id"); ok {
			if err != nil {
				return usageError(stderr, "init", err.Error())
			}
			for _, r := range v {
				if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
					return usageError(stderr, "init", "invalid app ID")
				}
			}
			appID = v
			continue
		}
		if v, ok, err := matchValue(args, &i, "-p", "--port"); ok {
			if err != nil {
				return usageError(stderr, "init", err.Error())
			}
			if raw {
				return usageError(stderr, "init", "-p: You can't specify both -p and -r.")
			}
			n, err := strconv.Atoi(v)
			if err != nil {
				return usageError(stderr, "init", "invalid port")
			}
			if n < 1 || n > 65535 {
				return usageError(stderr, "init", "port out-of-range")
			}
			if n < 1024 {
				return usageError(stderr, "init", "Ports under 1024 are priveleged and cannot be used by a Sandstorm app.")
			}
			port = n
			portSet = true
			continue
		}
		if v, ok, err := matchValue(args, &i, "-I", "--source-path"); ok {
			if err != nil {
				return usageError(stderr, "init", err.Error())
			}
			sourcePaths = append(sourcePaths, v)
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "init", fmt.Sprintf("unrecognized option: %s", arg))
		}
		command = append(command, arg)
	}
	if !portSet && !raw {
		return usageError(stderr, "init", "You must specify at least one of -p or -r.")
	}
	if includeAll && len(sourcePaths) == 0 {
		return usageError(stderr, "init", "When using -A you must specify at least one -I.")
	}
	if len(command) == 0 {
		return usageError(stderr, "init", "missing argument -- <command>")
	}
	if !outputSet {
		output = "sandstorm-pkgdef.capnp"
		if _, err := os.Stat(output); err == nil {
			return usageError(stderr, "init", "`sandstorm-pkgdef.capnp` already exists")
		}
	}
	var keyringFilePath string
	if appID == "" {
		var code int
		var ok bool
		keyringFilePath, code, ok = resolveKeyring(keyringPath, stderr)
		if !ok {
			return code
		}
		key, err := spk.GenerateKey(nil)
		if err != nil {
			return runtimeError(stderr, err)
		}
		if !quiet {
			keyringWriteWarning(stderr, keyringFilePath)
		}
		if err := key.AddToFile(keyringFilePath); err != nil {
			return runtimeError(stderr, err)
		}
		id, err := key.AppID()
		if err != nil {
			return runtimeError(stderr, err)
		}
		appID = id.String()
	}
	schemaID, err := spk.GenerateSchemaID()
	if err != nil {
		return runtimeError(stderr, err)
	}
	content, err := spk.RenderPkgDef(spk.InitOptions{
		AppID:       appID,
		Port:        uint16(port),
		Raw:         raw,
		SourcePaths: sourcePaths,
		IncludeAll:  includeAll,
		Command:     command,
		SchemaID:    schemaID,
	})
	if err != nil {
		return runtimeError(stderr, err)
	}
	if output == "-" {
		if _, err := stdout.Write(content); err != nil {
			return runtimeError(stderr, err)
		}
	} else {
		if err := os.WriteFile(output, content, 0666); err != nil {
			return runtimeError(stderr, err)
		}
	}
	fmt.Fprintf(stdout, "wrote: %s\n", output)
	return 0
}

func packCommand(args []string, stdout, stderr io.Writer) int {
	var keyringPath string
	var importPaths []string
	var pkgDefFile, pkgDefVar string
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, packHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if v, ok, err := matchValue(args, &i, "-k", "--keyring"); ok {
			if err != nil {
				return usageError(stderr, "pack", err.Error())
			}
			keyringPath = v
			if _, err := os.Stat(keyringPath); err != nil {
				return usageError(stderr, "pack", fmt.Sprintf("-k %s: not found", keyringPath))
			}
			continue
		}
		if v, ok, err := matchValue(args, &i, "-I", "--import-path"); ok {
			if err != nil {
				return usageError(stderr, "pack", err.Error())
			}
			importPaths = append(importPaths, v)
			continue
		}
		if v, ok, err := matchValue(args, &i, "-p", "--pkg-def"); ok {
			if err != nil {
				return usageError(stderr, "pack", err.Error())
			}
			idx := strings.IndexByte(v, ':')
			if idx < 0 {
				return usageError(stderr, "pack", "argument missing constant name")
			}
			pkgDefFile = v[:idx]
			pkgDefVar = v[idx+1:]
			if _, err := os.Stat(pkgDefFile); err != nil {
				return usageError(stderr, "pack", fmt.Sprintf("%s: not found", pkgDefFile))
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "pack", fmt.Sprintf("unrecognized option: %s", arg))
		}
		positional = append(positional, arg)
	}
	if len(positional) == 0 {
		return usageError(stderr, "pack", "missing argument <output>")
	}
	if len(positional) > 1 {
		return usageError(stderr, "pack", fmt.Sprintf("unexpected argument: %s", positional[1]))
	}
	path, code, ok := resolveKeyring(keyringPath, stderr)
	if !ok {
		return code
	}
	appID, data, err := spk.BuildPackage(spk.PackOptions{
		PkgDefFile:  pkgDefFile,
		PkgDefVar:   pkgDefVar,
		ImportPaths: importPaths,
		KeyringPath: path,
		Stderr:      stderr,
	})
	if err != nil {
		if errors.Is(err, spk.ErrFileListMissing) {
			fmt.Fprintln(stdout, err)
			return 0
		}
		return runtimeError(stderr, err)
	}
	if err := os.WriteFile(positional[0], data, 0666); err != nil {
		return runtimeError(stderr, err)
	}
	fmt.Fprintln(stdout, appID.String())
	return 0
}

func verifyError(file string, err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, spk.ErrNoMagicNumber):
		msg = "Does not appear to be an .spk (bad magic number)."
	case errors.Is(err, spk.ErrVerificationFailed):
		msg = "Invalid signature."
	case strings.Contains(msg, "package verification failed"):
		msg = "Signature didn't match package contents."
	case strings.Contains(msg, "package is missing manifest"):
		msg = "SPK contains no manifest file."
	case errors.Is(err, spk.ErrArchiveTooLarge):
		msg = "App too big after decompress."
	}
	return fmt.Sprintf("*** %s: %s", file, msg)
}

func verifyCommand(args []string, stdout, stderr io.Writer) int {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, verifyHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" || matchFlag(arg, "-d", "--details") {
			continue
		}
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "verify", fmt.Sprintf("unrecognized option: %s", arg))
		}
		positional = append(positional, arg)
	}
	if len(positional) == 0 {
		return usageError(stderr, "verify", "missing argument <spkfile>")
	}
	if len(positional) > 1 {
		return usageError(stderr, "verify", fmt.Sprintf("unexpected argument: %s", positional[1]))
	}
	name := positional[0]
	var r io.Reader
	var f *os.File
	if name == "-" {
		r = os.Stdin
	} else {
		if _, err := os.Stat(name); err != nil {
			return usageError(stderr, "verify", fmt.Sprintf("%s: Not found.", name))
		}
		var err error
		f, err = os.Open(name)
		if err != nil {
			return usageError(stderr, "verify", fmt.Sprintf("%s: Not found.", name))
		}
		defer f.Close()
		r = f
	}
	meta, err := spk.Verify(os.TempDir(), r)
	if err != nil {
		fmt.Fprintln(stderr, verifyError(name, err))
		return 1
	}
	out, err := renderVerifiedInfo(meta)
	if err != nil {
		return runtimeError(stderr, err)
	}
	fmt.Fprintln(stdout, string(out))
	return 0
}

func unpackCommand(args []string, stdout, stderr io.Writer) int {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" {
			fmt.Fprint(stdout, unpackHelp)
			return 0
		}
		if arg == "--version" {
			fmt.Fprintln(stdout, spkVersion)
			return 0
		}
		if arg == "--verbose" {
			continue
		}
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			return usageError(stderr, "unpack", fmt.Sprintf("unrecognized option: %s", arg))
		}
		positional = append(positional, arg)
	}
	if len(positional) == 0 {
		return usageError(stderr, "unpack", "missing argument <spkfile>")
	}
	if len(positional) > 2 {
		return usageError(stderr, "unpack", fmt.Sprintf("unexpected argument: %s", positional[2]))
	}
	spkfile := positional[0]
	var outdir string
	if len(positional) == 2 {
		outdir = positional[1]
	} else {
		if strings.HasSuffix(spkfile, ".spk") {
			outdir = strings.TrimSuffix(spkfile, ".spk")
		} else {
			return usageError(stderr, "unpack", "must specify directory name when filename doesn't end with \".spk\"")
		}
	}
	if _, err := os.Stat(outdir); err == nil {
		return usageError(stderr, "unpack", fmt.Sprintf("%s: Already exists.", outdir))
	}
	var r io.Reader
	var f *os.File
	if spkfile == "-" {
		r = os.Stdin
	} else {
		if _, err := os.Stat(spkfile); err != nil {
			return usageError(stderr, "unpack", fmt.Sprintf("%s: Not found.", spkfile))
		}
		var err error
		f, err = os.Open(spkfile)
		if err != nil {
			return usageError(stderr, "unpack", fmt.Sprintf("%s: Not found.", spkfile))
		}
		defer f.Close()
		r = f
	}
	parent := filepath.Dir(outdir)
	tmpRoot, err := os.MkdirTemp(parent, ".spk-unpack-*")
	if err != nil {
		return runtimeError(stderr, err)
	}
	defer os.RemoveAll(tmpRoot)
	meta, err := spk.Unpack(tmpRoot, r)
	if err != nil {
		fmt.Fprintln(stderr, verifyError(spkfile, err))
		return 1
	}
	if err := os.Rename(meta.Dir, outdir); err != nil {
		return runtimeError(stderr, err)
	}
	fmt.Fprintln(stdout, meta.AppID.String())
	return 0
}

// isTerminal reports whether f is an interactive terminal (/dev/null is not).
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	return err == nil
}
