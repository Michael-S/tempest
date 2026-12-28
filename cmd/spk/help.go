package main

const rootHelp = `Usage: spk [<option>...] <command> [<arg>...]

Tool for building and checking Sandstorm package files.

Sandstorm packages are compressed archives cryptographically signed in order to
prove that upgrades came from the same source. This tool will help you create
and sign packages.

This tool should be run inside your app's source directory. It expects to find
a file in the current directory called ` + "`sandstorm-pkgdef.capnp`" + ` which should define a
constant named ` + "`pkgdef`" + ` of type ` + "`PackageDefinition`" + ` as defined in
` + "`/sandstorm/package.capnp`" + `.

App signing keys are not stored in your source directory; they are instead placed
on a keyring, currently stored at ` + "`~/.sandstorm-keyring`" + `. It is important that you
protect this file. If you lose it, you won't be able to update your app. If someone
else steals it, they will be able to publish updates to your app. Keep a backup!
(In the future, we plan to add features to better protect your keyring.)

Note that you may combine two keyring files by simply concatenating them.

Commands:
  getkey    Get a single key from your keyring, e.g. to send to someone.
  init      Create a sample package definition for a new app.
  keygen    Generate a new app ID and private key.
  listkeys  List all keys on your keyring.
  pack      Create an spk from a directory tree and a signing key.
  unpack    Unpack an spk to a directory, verifying its signature.
  verify    Verify signature on an spk and output the app ID (without unpacking).

See 'spk help <command>' for more information on a specific command.

Options:
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    -q, --quiet
        Don't write the keyring warning to stderr.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const keygenHelp = `Usage: spk keygen [<option>...]

Create a new app ID and signing key and store it to your keyring. It will then
be used by the ` + "`pack`" + ` command to sign your app package. Note that when starting
a new app, it's better to use ` + "`spk init`" + `. Only use ` + "`keygen`" + ` when you need to
replace the key on an existing app, e.g. because you're forking it. See ` + "`spk" + `
help` + "`" + ` for more info about keyrings.

Options:
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    -q, --quiet
        Don't write the keyring warning to stderr.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const listkeysHelp = `Usage: spk listkeys [<option>...]

List the app IDs corresponding to each key on your keyring.

Options:
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const getkeyHelp = `Usage: spk getkey [<option>...] <appid>...

Get the the keys with the given app IDs from your keyring and write them as
Cap'n Proto message to stdout. The output is a valid keyring containing only the
IDs requested. Note that keyrings can be combined via concatenation, so someone
else can add these keys to their own keyring using a command like:
    cat keys >> ~/.sandstorm-keyring

Options:
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const initHelp = `Usage: spk init [<option>...] -- <command>...

Initialize the current directory as a Sandstorm package source directory by
writing a ` + "`sandstorm-pkgdef.capnp`" + ` with a newly-created app ID. <command>
specifies the command used to start your app.

Options:
    -A, --include-all
        Arrange to include all contents of the directories specified with -I
        rather than determine needed files dynamically while running in dev
        mode.
    -I<path>, --source-path=<path>
        Add <path> to the path from which files are pulled into the binary. You
        may specify this multiple times to set up a search path. If no paths are
        given, the default is to seach '.' (current directory) followed by '/'
        (root), with some sensitive directories hidden from '/'.
    -i<app-id>, --app-id=<app-id>
        Use <app-id> as the application ID rather than generate a new one.
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    -o<filename>, --output=<filename>
        Write to <filename> instead of ` + "`sandstorm-pkgdef.capnp`" + `. Use ` + "`-o -`" + ` to
        write to standard output.
    -p<port>, --port=<port>
        Set the HTTP port on which your server runs -- that is, the port which
        <command> will bind to. Your app will be set up to use Sandstorm's HTTP
        bridge instead of using the raw Sandstorm APIs.
    -q, --quiet
        Don't write the keyring warning to stderr.
    -r, --raw
        Specifies that your app directly implements the raw Sandstorm API and
        does not require the HTTP bridge.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const packHelp = `Usage: spk pack [<option>...] <output>

Package the app as an spk, writing it to <output>.

Options:
    -I<path>, --import-path=<path>
        Additionally search for Cap'n Proto schemas in <path>. (This allows your
        package definition file to import files from that directory -- this is
        rarely useful.)
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    -p<def-file>:<name>, --pkg-def=<def-file>:<name>
        Don't read the package definition from ./sandstorm-pkgdef.capnp.
        Instead, read from <def-file>, and expect the constant to be named
        <name>.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const unpackHelp = `Usage: spk unpack [<option>...] <spkfile> [<outdir>]

Check that <spkfile>'s signature is valid.  If so, unpack it to <outdir> and
print the app ID.  If <outdir> is not specified, it will be chosen by removing
the suffix ".spk" from the input file name.

Options:
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const verifyHelp = `Usage: spk verify [<option>...] <spkfile>

Check that <spkfile>'s signature is valid. If so, print the app ID to stdout.

Options:
    -d, --details
        Print detailed metadata extracted from the app manifest. The output is
        intended to be machine-parseable.  This flag is now enabled by default.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

var commandHelp = map[string]string{
	"getkey":   getkeyHelp,
	"init":     initHelp,
	"keygen":   keygenHelp,
	"listkeys": listkeysHelp,
	"pack":     packHelp,
	"unpack":   unpackHelp,
	"verify":   verifyHelp,
}
