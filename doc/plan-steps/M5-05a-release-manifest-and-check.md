# M5-05a - Release manifest, check-update, and health endpoint

Milestone: M5 - Deployment and operations
Plan item: M5.5 (part a of two; part b is `M5-05b`)
Depends on: M5-02, M5-03
Blocks: M5-05b, M5-08
Size: 2 days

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
