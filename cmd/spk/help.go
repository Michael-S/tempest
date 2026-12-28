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
  dev       Run a locally built app behind a mock Sandstorm bridge proxy.
  getkey    Get a single key from your keyring, e.g. to send to someone.
  init      Create a sample package definition for a new app.
  keygen    Generate a new app ID and private key.
  listkeys  List all keys on your keyring.
  pack      Create an spk from a directory tree and a signing key.
  publish   Upload a signed package to a configured app index.
  query     Read app metadata from an app-index JSON document.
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

const devHelp = `Usage: spk dev [<option>...]

Run the app defined by ./sandstorm-pkgdef.capnp directly on this machine for
development, without a sandbox. The app's action or continueCommand is started
with the manifest's environment, and a loopback-only HTTP proxy emulates the
headers sandstorm-http-bridge adds (a mock identity and context). The proxy URL
is printed; Ctrl+C shuts the app down.

The proxy reproduces the X-Sandstorm-* request headers and the WebSession
header whitelists, but not the rest of the Sandstorm API (Powerbox,
SandstormApi, cookies or the sandbox filesystem). The manifest command must be
wrapped in sandstorm-http-bridge, and the app executable must resolve inside
the package definition's directory.

Options:
    --action=<index>
        Start the numbered manifest action's command instead of
        continueCommand (the default falls back to action 0 if there is no
        continueCommand).
    --identity=<name>
        Mock display name for X-Sandstorm-Username (default "Dev User").
    -I<path>, --import-path=<path>
        Additionally search for Cap'n Proto schemas in <path>.
    -k<path>, --keyring=<path>
        Accepted for consistency with the other commands; unused by dev.
    -p<def-file>:<name>, --pkg-def=<def-file>:<name>
        Read the package definition from <def-file>, expecting the constant
        <name>. Default is ./sandstorm-pkgdef.capnp:pkgdef.
    --port=<port>
        Listen for browser requests on 127.0.0.1:<port>. 0 (the default) picks
        an ephemeral port; the actual URL is printed.
    --verbose
        Print additional diagnostics to stderr.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const publishHelp = `Usage: spk publish [<option>...] [<output>]

Pack and sign the app defined by ./sandstorm-pkgdef.capnp and upload the signed
.spk to a configured app-index endpoint. Without --yes and without a token this
is a dry run that prints what would be published; with --yes or an explicitly
configured token it POSTs the raw .spk to <index-url>/upload with
Authorization: Bearer <token>. The endpoint uses the Sandstorm-compatible
upload protocol; there is no default host. --dry-run forces the dry run.

The token must come from SPK_APP_INDEX_TOKEN or a 0600 file named with
--token-file, never from command-line arguments. It is never logged.

Options:
    -I<path>, --import-path=<path>
        Additionally search for Cap'n Proto schemas in <path>.
    --index-url=<url>
        Base URL of the app-index endpoint (https). Falls back to
        SPK_APP_INDEX_URL; a host must always be configured explicitly.
    -k<path>, --keyring=<path>
        Use <path> as the keyring file, rather than $HOME/.sandstorm-keyring.
    -p<def-file>:<name>, --pkg-def=<def-file>:<name>
        Don't read the package definition from ./sandstorm-pkgdef.capnp.
        Instead, read from <def-file>, and expect the constant to be named
        <name>.
    --token-file=<path>
        Read the bearer token from this file (must not be accessible by group
        or others; chmod 600). Overrides SPK_APP_INDEX_TOKEN.
    --yes
        Confirm the upload. Requiring --yes is not necessary when a token is
        configured, but an upload always requires a token.
    --dry-run
        Pack and print the publish summary without uploading, even with --yes
        or a configured token.
    --allow-private-network
        Permit loopback and private IP addresses in --index-url (for a local
        index during development). Link-local and non-routable targets are
        always refused.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

const queryHelp = `Usage: spk query [<option>...] [<appid>]

Read app metadata from an app-index JSON document (or a local mirror directory)
without modifying anything. No credentials are sent. The default format is
Tempest's signed index, verified with the configured Ed25519 public key.

Options:
    --index-url=<url>
        HTTPS URL of the app-index JSON document. Falls back to
        SPK_APP_INDEX_URL. Not used with --mirror-dir.
    --mirror-dir=<dir>
        Read <dir>/index.json and verify/parse it locally instead of fetching.
    --format=<format>
        Index format: "signed" (default) or "sandstorm-market" (the legacy
        unsigned Sandstorm App Market index).
    --public-key=<key>
        Ed25519 public key (hex or base64) for a signed index. Falls back to
        SPK_APP_INDEX_PUBLIC_KEY or --public-key-file.
    --public-key-file=<path>
        Read the Ed25519 public key from a file.
    --allow-private-network
        Permit loopback and private IP addresses in --index-url (for a local
        index during development).
    --json
        Print the index entries as a JSON document.
    -k<path>, --keyring=<path>
        Accepted for consistency with the other commands; unused by query.
    --verbose
        Log informational messages to stderr; useful for debugging.
    --version
        Print version information and exit.
    --help
        Display this help text and exit.
`

var commandHelp = map[string]string{
	"dev":      devHelp,
	"getkey":   getkeyHelp,
	"init":     initHelp,
	"keygen":   keygenHelp,
	"listkeys": listkeysHelp,
	"pack":     packHelp,
	"publish":  publishHelp,
	"query":    queryHelp,
	"unpack":   unpackHelp,
	"verify":   verifyHelp,
}
