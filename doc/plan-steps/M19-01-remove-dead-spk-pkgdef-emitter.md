# M19-01 - Remove the dead spk pkgdef emitter

Milestone: M19 - Best-practices review follow-ups (2027-01-01)
Plan item: M19.1
Depends on: nothing
Blocks: nothing
Size: 1-2 hours
Status: implemented

## Context

The 2027-01-01 best-practices review
(`~/Documents/projects/tempest-best-practices-review-2027-01-01.md`, findings
2 and 3) flagged `pkg/exp/spk/newApp.go` as a code defect. Re-reading the tree
shows the file is **unreferenced dead code** left behind when `spk init` was
rewritten in M17-22:

- `pkg/exp/spk/newApp.go` (70 lines, as of commit `a52f064`) defines
  `PkgDefParams` (lines 11-25), `(*PkgDefParams).Emit` (lines 28-53) and
  `NewApp` (lines 56-70). `git grep -n 'PkgDefParams\\|NewApp(\\|Emit('`
  matches only this file's own declarations and comments; nothing in `cmd/`,
  `internal/` or `pkg/` calls them.
- `pkg/exp/spk/template.go` (13 lines) embeds
  `pkg/exp/spk/sandstorm-pkgdef.capnp.template` (218 lines) into
  `pkgdefTemplate`, which is used only by `Emit` (`newApp.go:52`).
- The live `spk init` path is `cmd/spk/cli.go:328` `initCommand`, which calls
  `spk.RenderPkgDef(spk.InitOptions{...})` (`cmd/spk/cli.go:478`,
  implemented in `pkg/exp/spk/init.go:172`) and writes the rendered bytes with
  `os.WriteFile(output, content, 0666)` (`cmd/spk/cli.go:495`). It never
  creates a parent directory; the default output is in the current directory.
  `InitOptions` / `RenderPkgDef` / `GenerateSchemaID` in `init.go` are the
  supported API and are covered by `TestSpkInitWritesPkgdefAndKeyring`
  (`cmd/spk/main_test.go:211`).

The dead code carries two latent defects:

- `newApp.go:42-43` calls `os.MkdirAll(dir, 0644)` before
  `os.Create(pkgDefPath)` (line 47). A directory needs the execute bit to be
  searched, so with mode `0644` (minus umask) the `MkdirAll` succeeds and the
  following `Create` fails with `permission denied` on a fresh tree. Every
  other `os.MkdirAll` in the repo uses `0755` or `0700`; this is the only
  `0644` call site.
- `newApp.go:51-52` defers `_ = pkgDefFile.Close()` and returns only the
  `template.Execute` error, dropping the final flush/close error.

Line numbers are as of commit `a52f064`.

## Goal

`pkg/exp/spk` contains only the supported `spk` library surface: the legacy
`PkgDefParams`/`Emit`/`NewApp` emitter and its private template are gone, so
the `0644` directory bug and unchecked close disappear with the unreachable
code. Behavior of `spk init`, `spk pack` and every other command is unchanged,
and the package builds and tests cleanly without the removed symbols or
embedded template.

## Requirements

R1. Delete the dead emitter and its private template:
   - remove `pkg/exp/spk/newApp.go`;
   - remove `pkg/exp/spk/template.go`;
   - remove `pkg/exp/spk/sandstorm-pkgdef.capnp.template`.
   Before deleting, confirm no reference exists outside those files
   (`git grep -n 'PkgDefParams\\|NewApp(\\|pkgdefTemplate\\|sandstorm-pkgdef.capnp.template'`),
   and after deleting confirm `git grep` reports nothing. Do not rename or
   move anything else in `pkg/exp/spk`.

R2. Keep the supported `spk init` API exactly as it is: `InitOptions`,
   `RenderPkgDef`, `GenerateSchemaID` in `pkg/exp/spk/init.go` and
   `init-pkgdef.template` stay untouched, and `cmd/spk` is not edited. No
   new exported helper is added; if a library-level pkgdef emitter is ever
   needed again, it is a separate change built on `internal/common/atomicfile`
   with mode `0755` or `0700` and its own tests.

R3. Add a small static guard in `pkg/exp/spk` (e.g.
   `pkg/exp/spk/legacy_emitter_test.go`, `TestLegacyPkgDefEmitterRemoved`)
   that walks the package directory and fails if `newApp.go`,
   `template.go` or `sandstorm-pkgdef.capnp.template` reappears, or if any
   non-test `.go` file in the package calls `os.MkdirAll` with mode `0644`.
   Keep the test tiny and self-contained (no build tags, no external tools);
   it complements `TestSpkInitWritesPkgdefAndKeyring` (`cmd/spk/main_test.go:211`),
   which already proves the live render-and-write path.

R4. No behavior, schema, CLI, documentation or script change. `doc/develop/`
   and `doc/plan-steps/` need no edit for this step beyond its own
   Implementation notes and the index status when it is implemented.

## Design

Pure deletion plus one guard test. The reason to delete rather than patch the
`0644` mode is that the emitter is not reachable from any binary or test, and
its template duplicates the role of `init.go`'s `init-pkgdef.template` (the
supported renderer). Patching dead code leaves two pkgdef renderers to drift;
deleting it removes both defects and the maintenance burden.

The guard test reads the directory with `os.ReadDir` relative to the package
source directory (use `runtime.Caller` or run from the package directory, as
`go test` does), and scans each `*.go` file's text for `MkdirAll(` combined
with `0644`. It must not fail on the legitimate `0755`/`0700` calls in
`pkg/exp/spk` (there are none today; the check is about reintroducing the
bug). RED is proven by restoring a temporary copy of the three files and
seeing the test fail.

## Steps

1. Run the baseline checks in the Definition of done (`go test ./pkg/exp/spk/...
   ./cmd/spk/...`, `gofmt -l .`, `go vet ./pkg/exp/spk/... ./cmd/spk/...`).
2. `git grep -n 'PkgDefParams\\|NewApp(\\|pkgdefTemplate\\|sandstorm-pkgdef.capnp.template'`
   to confirm the only hits are in `newApp.go` and `template.go` (and this
   step file / the review if the review is inside the tree).
3. Delete the three files with `git rm`:
   `pkg/exp/spk/newApp.go`, `pkg/exp/spk/template.go`,
   `pkg/exp/spk/sandstorm-pkgdef.capnp.template`.
4. Add `pkg/exp/spk/legacy_emitter_test.go` with
   `TestLegacyPkgDefEmitterRemoved` per R3.
5. Prove RED: copy the three deleted files back from `HEAD`
   (`git show HEAD:pkg/exp/spk/newApp.go > ...`), run
   `go test ./pkg/exp/spk/ -run TestLegacyPkgDefEmitterRemoved -count=1`
   and confirm it fails on the `os.MkdirAll(dir, 0644)` / file-presence
   assertions, then remove the copies again and rerun to see it pass.
6. Run the full Definition of done.

## Tests

- `TestLegacyPkgDefEmitterRemoved` in `pkg/exp/spk/legacy_emitter_test.go`:
  asserts the three removed files do not exist in the package directory and
  that no non-test `.go` file in `pkg/exp/spk` contains a `0644` `MkdirAll`
  call. Fails (RED) when any of the three files is restored or a `0644` call
  is added.
- Existing `TestSpkInitWritesPkgdefAndKeyring` (`cmd/spk/main_test.go:211`):
  must still pass unchanged; it exercises the live `spk init` path end to end
  (renders pkgdef through `RenderPkgDef`, writes it, writes the keyring).
- Existing `pkg/exp/spk` tests (`dev_test.go`, `unpack_test.go`) must still
  pass.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

```sh
gofmt -l .
go vet ./pkg/exp/spk/... ./cmd/spk/...
go test ./pkg/exp/spk/... ./cmd/spk/... -count=1
./scripts/run-tests.sh -count=1 -timeout 30m
go run ./internal/make build
./scripts/doc-check.sh
```

Checklist:

- [ ] The three files are deleted; `git grep` for `PkgDefParams`,
  `pkgdefTemplate`, `sandstorm-pkgdef.capnp.template` has no hits outside
  docs/plan mentions.
- [ ] `git grep -n 'os.MkdirAll(dir, 0644)'` has no hits.
- [ ] `TestLegacyPkgDefEmitterRemoved` exists, was RED when the files were
  restored, and passes now.
- [ ] `TestSpkInitWritesPkgdefAndKeyring` passes unchanged.
- [ ] `gofmt -l .` is empty; `go vet` and `make build` pass; `doc-check.sh`
  passes.
- [ ] Step file `Status:` set to `implemented`, Implementation notes added,
  and the `00-index.md` Progress row flipped to `implemented` in the doc
  commit.

## Implementation notes

- `git rm` removed `pkg/exp/spk/newApp.go`, `pkg/exp/spk/template.go` and
  `pkg/exp/spk/sandstorm-pkgdef.capnp.template`; `git grep` outside
  `doc/plan-steps/` found only `doc/roadmap.md` naming `pkg/exp/spk/newApp.go`.
- Added `pkg/exp/spk/legacy_emitter_test.go` with
  `TestLegacyPkgDefEmitterRemoved` (file-presence checks plus a scan of non-test
  `pkg/exp/spk/*.go` for `os.MkdirAll(...0644`). RED proven by restoring all
  three files from `HEAD` and running the test (failed on all three file names
  and the `newApp.go` `0644` call); copies removed and the test passed.
- `init.go`, `init-pkgdef.template`, `cmd/spk`, `keyring.go` and
  `GenerateKey`/`AddToFile` are untouched. `TestSpkInitWritesPkgdefAndKeyring`
  and the existing `pkg/exp/spk` tests pass.
- Deviation from R4: `doc/roadmap.md` had to be updated (M19-01 status and the
  removed path reference) because `./scripts/doc-check.sh` validates
  backticked paths and failed on the deleted `pkg/exp/spk/newApp.go`. The
  roadmap fix and the plan-status edits are in the docs commit.
- Final checks: `gofmt -l .` empty, `go vet ./pkg/exp/spk/... ./cmd/spk/...`
  clean, `go test ./pkg/exp/spk/... ./cmd/spk/... -count=1` pass,
  `go run ./internal/make build` and `./scripts/doc-check.sh` pass.
  `./scripts/run-tests.sh -count=1 -timeout 30m` passed everywhere except four
  pre-existing `internal/server/main` failures caused by host state: a live
  `tempest` service is active and `/opt/tempest/var/sandstorm/mail` is owned by
  `sandstorm` (`permission denied` in `TestPermanentDeleteStopsContainer`,
  `TestDeletePermanentlyController`, and the 500s in
  `TestDeleteUserDeletesGrains` / `TestShellTrashRestoreDelete`). All four
  reproduce standalone on the unchanged host and are unrelated to `pkg/exp/spk`.

## Pitfalls

- **`pkg/exp/spk/template.go` embeds by file name relative to the package
  directory.** Removing `template.go` and `sandstorm-pkgdef.capnp.template`
  together is required; deleting only the Go file or only the template leaves
  either an unused file or a compile error (`pattern sandstorm-pkgdef.capnp.template:
  no matching files found`).
- **Do not touch `init-pkgdef.template` or `init.go`.** That is the live
  `spk init` implementation; `RenderPkgDef` reads `initPkgDefFS` from it.
- **Do not delete `Key.AddToFile`, `GenerateKey` or `keyring.go`.** They are
  used by `cmd/spk` (`init`, `pack`, `getkey`); only `newApp.go` is dead.
- **The guard test must not depend on the current working directory being the
  repo root.** `go test ./pkg/exp/spk/` runs with the package directory as the
  working directory, but derive the path from `runtime.Caller` (or an
  equivalent) so the test also works if invoked from elsewhere.
- **A temporary restored file would make the guard test fail by design.**
  Restore it only for the RED proof, remove the copies before the final DoD
  run, and re-check `git status --short` so no stray template or `.go` file
  is left behind.
- **The `gosec`/`errcheck` gates do not flag unreferenced exported functions**
  in `pkg/exp`; that is why this dead code survived earlier lint passes. Do
  not add a linter exclusion or an allowlist entry for this file — delete it.
