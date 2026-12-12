# M1-01 - Grain rename

Status: implemented

Milestone: M1 - Grain and app lifecycle
Plan item: M1.1
Depends on: M0-04 (extends `UiView.Controller`), M0-09
Blocks: M1-10
Size: half a day

## Context

`grains.title` is written once at creation
(`database.NewGrain` -> `AddGrain`, `queries.go:134-143`) and read by
`GrainInfo` (`queries.go:153-159`) and `AllUiViews` (`queries.go:357-401`).
There is no `UPDATE grains SET title` anywhere.

The shell renders the title from `external.UiView.title`, which the server fills
from `AllUiViews`/`Restore` (`external-api.go:240`, `:103`; `:237` before
M0-02). So a rename is:
update the row, and the next keyring sync shows it.

There is no shell->server call for this. `UiView.Controller` currently has
`makeSharingToken @0` (and, after `M0-04`, `listSharingTokens @1`,
`revokeSharingToken @2`). This step establishes the pattern for all later
lifecycle actions (`trash`, `restore`, `restart`, `getDebugLog`): **extend
`UiView.Controller` with a new method**, implemented by
`uiViewControllerImpl` in `internal/server/main/viewcontroller.go`, which
already carries `GrainID`, `Session` and `DB`.

## Goal

The owner (or an admin) can rename a grain from the shell; the new title
persists and appears in every list and share UI after the next sync.

## Requirements

R1. Append to `capnp/external.capnp`:
   `rename @3 (title :Text);` on `UiView.Controller`.
R2. New `database` method `RenameGrain(grainID types.GrainID, title string) error`
   that updates `grains.title` and returns `sql.ErrNoRows`-equivalent
   (`database.ErrNoSuchGrain`) when the row does not exist.
R3. `uiViewControllerImpl.Rename`:
   - trims whitespace; rejects empty after trim and length > 255 with a typed
     error (`ErrInvalidTitle`) that reaches the UI as a normal error, not an
     exception trace.
   - authorises: caller must be the grain owner or an admin. Use
     `tx.GrainOwner` (exported in `M0-02`) and `tx.CredentialRole`.
   - does not touch `cachedViewInfo` (it holds `ViewInfo`, not the title) and
     does not restart the container.
R4. Shell: a rename control on the grain page (`internal/browser/main/view.go`),
   wired through a `RenameGrain` message in `message.go` that calls
   `Controller.Rename` and then triggers a keyring resync so the list updates.
R5. Renaming must be visible to the app: the title is not passed to the app
   today (`capnp/grain.capnp` has a TODO on `SandstormApi`). Do **not** invent a
   mechanism here; record it as follow-up in `M4-01`.

## Design

```go
func (c uiViewControllerImpl) Rename(ctx context.Context, p external.UiView_Controller_rename) error {
    return exn.Try0(func(throw exn.Thrower) {
        title, err := p.Args().Title(); throw(err)
        title = strings.TrimSpace(title)
        if title == "" || len(title) > 255 { throw(ErrInvalidTitle) }
        tx, err := c.DB.Begin(); throw(err)
        defer tx.Rollback()
        if err := c.authorize(tx); err != nil { throw(err) }
        throw(tx.RenameGrain(c.GrainID, title))
        throw(tx.Commit())
    })
}
```

Factor `authorize(tx)` into a helper used by every lifecycle method added in
M1: owner, or `role.Encompasses(types.RoleAdmin)`.

## Steps

1. `capnp/external.capnp`: `rename @3`.
2. `internal/server/database/queries.go`: `ErrNoSuchGrain`, `RenameGrain`.
3. `internal/server/main/viewcontroller.go`: `Rename` + `authorize` helper.
4. `internal/browser/main/message.go`: `RenameGrain` msg/cmd; on success emit
   the existing resync message (whatever `Navigate`/`Sync` path the app list
   uses - see `message.go` for `LoadGrains`).
5. `internal/browser/main/view.go`: input + button; optimistic update of
   `m.Grains[id].Title` is optional, the resync is authoritative.
6. `make build`.

## Tests

- `TestRenameGrainPersists`: rename, read back via `GrainInfo`.
- `TestRenameGrainOwnerOnly`: a shared viewer gets `ErrNoAccess`.
- `TestRenameGrainAdminAllowed`: admin role succeeds on someone else's grain.
- `TestRenameGrainRejectsEmptyAndLong`: `""`, `"   "`, 256 chars.
- `TestRenameGrainMissingRow`: `ErrNoSuchGrain`.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: rename a grain in the UI, hard-refresh, title persists; open the
  grain and confirm the app still runs (no restart).

## Pitfalls

- `UiView.Controller` is implemented by value (`uiViewControllerImpl`), and
  `external.UiView_Controller_ServerToClient` is called in three places
  (`external-api.go:114`, `:249`, `:400`; before M0-02 these were `:111`,
  `:245`, `:395`). Adding a method needs no change at
  those sites, but the struct must keep satisfying the interface - build the
  whole module, not just `internal/server`.
- Titles are user input that ends up in the shell's HTML; the shell builds DOM
  via `zenhack.net/go/tea` vnodes which escape text. Do not use innerHTML.
- Do not rename the grain directory on disk. The directory is keyed by grain ID
  (`config.GrainsDir + "/" + grainID`), not title.

## Implementation notes

Post-step line numbers (tree after this step):

- `internal/server/database/queries.go`: `RenameGrain` `189-217`;
  `ErrNoSuchGrain` `324` (next to `ErrNoGrant`); everything after the new
  method shifted down by 33 lines, and everything after `ErrNoSuchGrain` by 38
  (`CredentialAccount` `529-558`, `AllUiViews` `559-605`,
  `Keyring.AttachGrain` `255-331`, `SharingTokensForGrain` `440-517`,
  `RevokeSharingToken` `518-528`, `GrainViewInfo` `705-744`,
  `SaveSturdyRef` `745-787`, `RestoreSturdyRef` `788-826`).
- `internal/server/main/viewcontroller.go`: `uiViewControllerImpl` `19-23`;
  `ErrInvalidTitle` `40-42`; `maxGrainTitleLen` `46`; `authorizeGrainWrite`
  `51-78`; `renameGrain` `79-95`; `Rename` `265-275`.
- Shell: `SetViews` `message.go:562`, `syncGrains` `:570`, `ResyncGrains`
  `:584`, `EditGrainTitle` `:592`, `RenameGrain` `:599`, `GrainRenamed`
  `:620`; `ClearGrains` controller release `:172-177`; `viewRenameForm`
  `view.go:400`; `Model.Views` `model.go:46`; `Grain.RenameInput`
  `model.go:102`.

Deviations:

1. **No `LoadGrains` resync message existed.** `message.go` had no such
   message: the grain list was populated by one one-shot `Sync` in
   `main.go`, and the model did not retain the keyring capability, so the
   shell had no way to refresh it. Resolved with the user by keeping the
   keyring in `Model.Views` (set by `SetViews` from `main.go`) and adding
   `ResyncGrains`, which re-runs the same `Sync`/`pusher` path
   (`syncGrains`). `GrainRenamed` also updates the title optimistically, then
   returns `ResyncGrains` so the server's (trimmed) title wins.
2. **`ErrNoAccess` already existed** (`permissions.go:14`) as the "no grant"
   authorization error; the rename path returns it for a non-owner,
   non-admin caller. `ErrNotGrainOwner` stays specific to the sharing-token
   methods. Admin rights are checked with `tx.CredentialRole` +
   `Role.Encompasses(RoleAdmin)`.
3. **Title bounds are bytes, not runes**, matching the design sketch
   (`len(title) > 255`). A 255-byte title is accepted; 256 is rejected.
   Titles are trimmed before validation and storage, so `"  New title  "`
   persists as `"New title"`.
4. **R5 follow-up recorded** in `M4-01` (grain title is not yet passed to the
   app). No mechanism was invented here.
5. **No legacy-import parity work was needed:** the step changes no database
   table or column, only `capnp/external.capnp` (`rename @3`) and a query that
   writes the existing `grains.title` column.
6. **`ClearGrains` now releases the replaced controllers.** It previously
   replaced the grain map outright, which was harmless when it ran once at
   startup. `ResyncGrains` makes it run on every rename, so it now releases
   each old `UiView.Controller` first; otherwise every refresh would leak one
   capability reference per grain.

Tests added in `internal/server/main/rename_test.go`: `TestRenameGrainPersists`,
`TestRenameGrainOwnerOnly`, `TestRenameGrainAdminAllowed`,
`TestRenameGrainRejectsEmptyAndLong`, `TestRenameGrainMissingRow`. The
owner-only test was verified to fail when `renameGrain` skips
`authorizeGrainWrite`.

Manual UI check not run (no installed dev server in this environment); the
equivalent assertions are the tests above plus `make build`, which
type-checks the wasm shell.
