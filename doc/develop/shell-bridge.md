# Shell bridge API

The JavaScript web shell talks to the server through a session-authenticated
JSON bridge under `/shell/api/` on the root host. The general contract
(bootstrap, session cookie, CSRF header, error shape and status mapping) is
implemented in `internal/server/main/shell_bridge.go` and shared by every
bridge step; the grain endpoints below live in
`internal/server/main/shell_bridge_grains.go`.

Every mutating endpoint requires a live session (`requireShellSession`) and
the per-session `X-Tempest-CSRF` header (`requireShellCSRF`); a guest identity
is a live session for reads, but creating a grain requires the user role.

## Grain snapshot

`GET /shell/api/grains` returns the caller's keyring in one read:

```json
{
  "grains": [grainDTO...],
  "trashed": [grainDTO...]
}
```

`grainDTO` is:

```json
{
  "id": "grain id",
  "title": "grain title",
  "sessionToken": "sealed grain session token",
  "subdomain": "grain id",
  "viewInfoKnown": true,
  "viewInfo": {
    "permissions": [
      {"name": "editor", "title": "Editor", "description": "Can edit", "obsolete": false}
    ],
    "roles": [
      {
        "title": "Editor role",
        "verbPhrase": "edits",
        "description": "Can edit the grain",
        "permissions": [true],
        "default": true,
        "obsolete": false
      }
    ]
  },
  "appVersion": 1,
  "updateAvailable": true,
  "updateAppVersion": 2,
  "updateUpgradable": true
}
```

- Both lists are sorted by title then id, so the snapshot is deterministic.
- `sessionToken` is a fresh `session.GrainSession` for the caller, the same
  token the capnp keyring sync mints. It is a bearer credential for the grain
  iframe: never log it and never expose it from any other endpoint.
- `viewInfoKnown` is false when the grain has no cached ViewInfo; `viewInfo`
  then carries empty (never null) `permissions` and `roles` arrays.
  Localized text is the app's default text (`DefaultText()`), matching the
  wasm shell's `viewInfoToModel`; `matchRequests` are intentionally omitted
  because powerbox matching stays server-side.
- Update state comes from one `UpdatableGrains` query keyed by grain id; a
  trashed grain has no update flags.

## Grain lifecycle

| Endpoint | Body | Success response |
|---|---|---|
| `POST /shell/api/grains` | `{"pkgId":"...","actionIndex":0}` | the created `grainDTO` |
| `POST /shell/api/grains/{id}/rename` | `{"title":"..."}` | `{"id":"...","title":"<trimmed>"}` |
| `POST /shell/api/grains/{id}/trash` | none | `{"ok":true}` |
| `POST /shell/api/grains/{id}/restore` | none | `{"ok":true}` |
| `POST /shell/api/grains/{id}/delete` | none | `{"ok":true}` |
| `POST /shell/api/grains/{id}/restart` | none | `{"ok":true}` |
| `POST /shell/api/grains/{id}/update-app` | none | `{"ok":bool,"message":"..."}` |

- **Create** resolves the package by id, requires the user role and
  `packageAccessibleTo`, rejects an unknown package (404), an inaccessible
  package or role failure (403), a package that is not ready (409) and an
  out-of-range `actionIndex` (400). The title is computed server-side with the
  request locale from `grains.untitled` and the manifest's app title and
  action noun phrase. The shared `createGrainFromPackage` helper runs the same
  database row, sandbox directory, project quota, container start and
  ViewInfo caching as the capnp `Package.Controller.create`.
- **Rename** shares `renameGrain` with the capnp controller: the title is
  trimmed and validated (empty or over 255 bytes is 400), a non-owner
  non-admin is 403, an unknown grain is 404. It mints no new session token and
  stops no container, so the iframe does not reload; the shell must not refresh
  the snapshot after a rename.
- **Trash/restore/delete/restart** call the same controller methods the capnp
  `UiView.Controller` exposes, with the same post-commit side effects (trash
  stops the runtime and drops the debug log; delete authorizes in a read
  transaction then runs `purgeGrain`; restart drops the runtime and waits for
  the killed process). Restarting a trashed grain is refused with 409.
- **Update-app** returns 200 with `ok:false` and a user-facing `message` for
  the intentional refusals (`already up to date`, no recorded app identity,
  `minUpgradableAppVersion` too high). Authorization, missing-grain and I/O
  failures are JSON errors (403/404/409/500); a success returns `ok:true` and
  the `updated from vN to vM` message after the pre-update backup and package
  switch.

The backup download (`GET /grain/{id}/backup`) and restore
(`POST /grain/restore`) endpoints predate the bridge and are used as-is.

Errors use the bridge contract `{"error":"message"}` with status 400 for
validation, 401 without a live session, 403 for role, authorization or CSRF
failures, 404 for an unknown or invisible grain/package, 409 for state
conflicts (a trashed grain, an unready package) and 500 for internal failures,
which are logged and reported generically.
