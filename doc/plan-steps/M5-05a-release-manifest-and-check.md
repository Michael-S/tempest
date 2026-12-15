# M5-05a - Release manifest, check-update, and health endpoint

Milestone: M5 - Deployment and operations
Plan item: M5.5 (part a of two; part b is `M5-05b`)
Depends on: M5-02, M5-03
Blocks: M5-05b, M5-08
Size: 2 days
Status: implemented (2026-12-14); see Implementation notes.

## Context

There is no updater. Upgrading means `git pull && make && make install` and a
service restart, with no signature verification and no rollback.

`pkg/exp/spk` already has Ed25519 signing/verification
(`sign.go:142-200`, `VerifySignature`) used for app packages - the same
primitive fits release manifests. This part adds the signed manifest, a safe
check command, and the health endpoint the rollback path will use.

## Goal

An operator can run `tempest check-update` and get a verified answer without
changing anything; the server exposes a health/version check. Applying the
update and rolling back is `M5-05b`.

## Requirements

R1. Release manifest (JSON, detached signature):

```json
{"version":"1.2.3","channel":"stable","minFromVersion":"1.0.0",
 "url":"https://.../tempest-1.2.3-linux-amd64.tar.zst",
 "sha256":"...","notesUrl":"...","publishedAt":"..."}
```

   Signature: Ed25519 over the canonical JSON bytes, `signature` field appended
   or a `.sig` sibling. Pin the public key at build time (`internal/make`
   embeds it via `-ldflags`), and allow `TEMPEST_RELEASE_KEY` to override for
   private deployments.
R2. `tempest check-update [--channel stable|beta] [--manifest-url URL]`:
   fetches, verifies, compares versions (semver), prints "up to date" or the
   new version and notes URL. Exit 0 unless the fetch/verify fails (exit 1), so
   it is safe in cron.
R3. `tempest version --json` prints the running version, commit, and build date.
R4. HTTP `GET /health`: 200 when the DB is open and the server is accepting;
   503 otherwise. `M5-08` documents it.
R5. `minFromVersion` and major-version jumps are reported by `check-update`
   (e.g. "requires intermediate 1.1.0", "major update needs --allow-major");
   enforcing them is `M5-05b`.
R6. Never write to the install directory in `check-update`; no staging, no
   service restart.

## Design

```go
type Manifest struct {
    Version        string `json:"version"`
    Channel        string `json:"channel"`
    MinFromVersion string `json:"minFromVersion"`
    URL            string `json:"url"`
    SHA256         string `json:"sha256"`
    NotesURL       string `json:"notesUrl"`
    PublishedAt    string `json:"publishedAt"`
}
func FetchAndVerify(url string, key ed25519.PublicKey) (Manifest, error)
```

Verification is over the exact bytes fetched (canonical JSON is a producer
rule); a mismatch is a hard error, never a warning.

## Steps

1. `internal/server/update/` (new): manifest fetch/verify, semver compare.
2. `cmd/tempest`: `check-update`, `version --json`.
3. `server.go`: `/health`.
4. Tests.
5. `make build`.

## Tests

- `TestManifestSignatureVerified` (bad signature -> refused).
- `TestManifestKeyOverride`.
- `TestMinFromVersionReported`.
- `TestMajorVersionReported`.
- `TestCheckUpdateWritesNothing`.
- `TestHealthEndpoint`: 200 when serving, 503 when the DB is closed.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: point `check-update` at a local signed manifest; it prints the new
  version and never touches the install dir.

## Pitfalls

- The release key must not be replaceable by the manifest (no key id unless you
  also pin a keyring). One key, pinned at build time, is the simplest safe
  design.
- `minFromVersion` exists because DB migrations are forward-only (`M5-03`);
  report it here and enforce it in `M5-05b`.
- `check-update` must be safe from cron: no prompts, no writes, exit 0 on
  "up to date".
- Do not make `/health` depend on optional subsystems (SMTP, cgroups); it is a
  liveness check, not a readiness audit.

## Implementation notes

Implemented 2026-12-14 on top of `d24ebf4`; committed as `611ee01` (code) and
this docs commit. No database schema change: `database.DB.Ping(ctx)` was added
(a thin `sql.DB.PingContext` wrapper), so no **Legacy import parity** mapping is
needed.

What shipped:

- `internal/server/update/` (new, host-buildable):
  - `manifest.go`: `Manifest` (fields as R1), `Manifest.Validate`,
    `FetchAndVerify(url, key)`, `ReleaseKey()`, `ParsePublicKey`,
    `ResolveManifestURL(flagValue, channel)`, `ValidateChannel`,
    `GenerateKey`, `SignManifest`, `ParsePrivateKey`. Verification is over the
    exact bytes fetched.
  - `semver.go`: `Version`, `ParseVersion`, `Compare` (semver precedence;
    leading `v` and `+build` accepted, build metadata ignored).
  - `check.go`: `Report`, `Check(current, manifest)`, `Report.Notices`,
    `Report.Summary`/`String`.
- `cmd/tempest`:
  - `check_update.go`: `checkUpdateCommand` (`check-update [--channel
    stable|beta] [--manifest-url URL]`); `cliDeps.checkUpdate` seam;
    `check-update` no longer the reserved stub (`update` was then still a stub;
    `M5-05b` implemented it).
  - `main.go`: `version [--json]`; `versionInfo{Version, Commit, BuildDate,
    Dirty}` with `readVersionInfo()` replacing `buildVersion()`;
    `backup.go` now calls `readVersionInfo().String()`; package-level
    `var buildDate = "unknown"` is the `-ldflags -X` target.
- `cmd/tempest-release-key/` (new): `keygen` and `sign [--key KEY] MANIFEST`.
  Added to `internal/make`'s `buildGo` list and `scripts/run-tests.sh`, but
  not to `make install` (release tooling, not server layout).
- `internal/make/make.go`: `goBuildArgs` + `ldflagsFor`; `tempest` gets
  `-X main.buildDate=<RFC3339 UTC>` and, only when set,
  `-X .../update.pinnedReleaseKey=$TEMPEST_BUILD_RELEASE_KEY` and
  `-X .../update.pinnedManifestURL=$TEMPEST_BUILD_MANIFEST_URL`. `-ldflags`
  is placed before `./cmd/tempest` (the go command rejects flags after the
  package path — found by `make build`).
- `internal/server/main`: `health.go` (`handleHealth`, JSON body) and the
  root-host `GET /health` route in `server.go`'s `Handler`, before the other
  root routes; `database.DB.Ping(ctx)` in `internal/server/database/database.go`.

Decisions, all taken with the user (asked before coding; each answered with
the recommended option):

1. **No default manifest URL is baked in.** `ResolveManifestURL` resolves
   `--manifest-url` > `TEMPEST_MANIFEST_URL` > build-time pinned default; if
   none is set, `check-update` prints the error as a usage error and exits 2.
   `--channel` is validated (`stable`|`beta`, default `stable`), is
   substituted into a `{channel}` placeholder in the resolved URL if present,
   and a manifest whose `channel` differs from the requested one is refused
   (exit 1). The URL must be http(s).
2. **Both signature placements are accepted.** The detached `<url>.sig`
   sibling is preferred when the GET returns 200; on 404 an appended inline
   `"signature"` member is used. Signature bytes may be raw 64 bytes, hex or
   base64 (std/url, padded/raw). An inline signature must be the **last**
   member: the signed bytes are the body before that member (minus the
   separating comma, right-trimmed) closed by `}` — i.e. R1's "signature field
   appended" over canonical JSON. Non-200 (other than the 404 probe), a
   missing signature, a malformed signature, a channel mismatch or a body over
   1 MiB are hard errors. There is no key id; the manifest cannot supply the
   key (a manifest with its own `publicKey` field is still verified against the
   pinned/overridden key only).
3. **No release key is pinned yet.** `pinnedReleaseKey` and
   `pinnedManifestURL` start empty; key resolution is `TEMPEST_RELEASE_KEY`
   (hex or base64, 32 bytes) over the build-time pin, and having neither is an
   error (exit 1) rather than trusting an unverified manifest. `internal/make`
   only emits the pins when `TEMPEST_BUILD_RELEASE_KEY` /
   `TEMPEST_BUILD_MANIFEST_URL` are set at build time; ldflags values must not
   contain whitespace (the go command splits `-ldflags` on spaces).
   `cmd/tempest-release-key` is the keygen/sign helper for local testing and
   release tooling (`sign` reads a 32-byte seed or 64-byte key, hex/base64).
4. **`/health` is root-host-only JSON** (`{"status":"ok"}` 200,
   `{"status":"unavailable"}` 503, `Content-Type: application/json`). It
   checks only `db.Ping(req.Context())` — no SMTP, cgroups, auth or grain
   state. R4's "the server is accepting" is not a separate flag: the handler
   only runs while the HTTP servers are serving; after `Release()` closes the
   database the ping fails and the endpoint answers 503. The M5-01 carve-out
   (plain-HTTP `/health` not redirected) now reaches a handler;
   `TestHealthNotRedirected` still passes.
5. **Reported, not enforced** (R5): `Check` sets `RequiresIntermediate` when
   current < `minFromVersion` (notice text `requires intermediate <version>`)
   and `MajorJump` when the manifest's major is higher (notice text
   `major update needs --allow-major`). A running version that is not semver
   (a `dev` build) sets `CurrentKnown=false`, prints `running version "<v>"
   is not a release; latest is <version>`, and exits 0: the fetch and
   verification succeeded.
6. **Exit codes**: 0 when fetch and verification succeed (up to date or not),
   1 for fetch/verify/key/channel-mismatch failures, 2 for usage errors
   (unknown flag, unknown channel, no manifest URL configured). No prompts,
   no staging, no writes. `check-update` prints the notes URL only when an
   update is available (or the running version is uncomparable).
7. **`version --json`** prints one line
   `{"version":"...","commit":"...","buildDate":"..."}`; the plain
   `tempest version` output is unchanged (`tempest <version> (<rev>[, dirty])`).
   `version` rejects extra arguments with usage on stderr and exit 2.

Tests added:

- `internal/server/update/update_test.go`: the step's
  `TestManifestSignatureVerified` (detached raw/hex/base64, bad signature,
  tampered body, wrong key, unsigned, inline accepted, sibling preferred,
  inline tampered, inline-not-last, manifest-supplied key ignored),
  `TestManifestKeyOverride`, `TestMinFromVersionReported`,
  `TestMajorVersionReported`, plus `TestCheckUnknownCurrentVersion`,
  `TestCompareVersions`, `TestParseVersionRejects`,
  `TestResolveManifestURL`, `TestManifestValidate`,
  `TestFetchRejectsBadStatusAndOversize`.
- `cmd/tempest/check_update_test.go`: `TestCheckUpdateWritesNothing` (snapshot
  of a temp tree the command's HOME/TMPDIR point at, before/after; request log
  is exactly `GET /manifest.json`, `GET /manifest.json.sig`),
  `TestCheckUpdateRefusesChannelMismatch`, `TestCheckUpdateNeedsManifestURL`,
  `TestCheckUpdateNeedsReleaseKey`.
- `cmd/tempest/main_test.go`: `TestCLICheckUpdateDelegates`,
  `TestCLIVersionJSON`, `TestVersionInfoString`;
  `TestCLIReservedSubcommandsReportNotImplemented` then only covered `update`
  (replaced by `TestCLIUpdateDelegates` in `M5-05b`).
- `cmd/tempest-release-key/main_test.go`: `TestKeygenAndSignRoundTrip`,
  `TestReleaseKeyCLIErrors`.
- `internal/server/main/health_test.go`: `TestHealthEndpoint` (200 + JSON
  body, then 503 after `db.Close()`).
- `internal/make/make_test.go`: `TestLdflagsForTempest` (build date always,
  pins only from env, other executables get none, `-ldflags` precedes the
  package path).

RED proven by mutation (the plan-step skill's `mutation_red.py` harness, adapted
in a scratch copy to target several files): removing the
`ed25519.Verify` guard (`if false && ...`) fails
`TestManifestSignatureVerified`; forcing `raw := ""` in `ReleaseKey` fails
`TestManifestKeyOverride`; dropping the `RequiresIntermediate` assignment or
fixing `MajorJump = false` fails the two report tests; `if false && ...` around
`db.Ping` fails `TestHealthEndpoint`; `if false` around the channel comparison
fails `TestCheckUpdateRefusesChannelMismatch`. `TestCheckUpdateWritesNothing`
has no meaningful mutation (the command has no write path to disable); it
asserts the absence via the snapshot and the request log.

Verification: `./scripts/run-tests.sh` and `make build` pass. Manual DoD was
run: `_build/tempest-release-key keygen` + `sign` produced a local manifest and
`.sig` served by `python3 -m http.server`; `TEMPEST_RELEASE_KEY=<pub>
_build/tempest check-update --manifest-url http://127.0.0.1:<port>/manifest.json`
printed `update available: 1.2.4`, the two notices (the dev build's VCS
version `v0.0.0-...+dirty` is below 1.0.0, hence both) and the notes URL, exit
0; the install paths (`/usr/local/bin/tempest`, `/usr/local/lib/tempest`,
`/usr/local/libexec/tempest`) were unchanged; a wrong key exited 1 with
"manifest signature verification failed"; `--channel beta` against the stable
manifest exited 1; `_build/tempest version --json` printed
`{"version":"v0.0.0-...+dirty","commit":"d24ebf4c...","buildDate":
"2026-12-15T02:08:56Z"}`.

For `M5-05b` (now implemented; see that step's Implementation notes): the
verified manifest carries **one** `sha256` for the archive and no per-file hash
list, so `M5-05b` R2's "verify the binaries' hashes against the manifest" added
a manifest field: `Manifest.Files map[string]string` (`json:"files"`), mapping
each archive-relative clean slash path to the hex SHA-256 of its contents.
`Validate` now requires a non-empty `files` map with valid paths and 64-hex
digests, so `check-update` also refuses a manifest without it. "Fails `M5-05a`'s
health check" is `GET /health` on the root host returning 200.
`update --check-only` calls `checkUpdateCommand` directly (shared
`fetchVerifiedRelease`). The `Manifest` value now holds a map, so
`update_test.go`'s equality checks use `reflect.DeepEqual`.
`TestCLIReservedSubcommandsReportNotImplemented` was replaced by
`TestCLIUpdateDelegates`. `M5-06` followed it in plan order.
