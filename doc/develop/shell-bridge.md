# Shell bridge API

The JavaScript web shell talks to the server through a session-authenticated
JSON bridge under `/shell/api/` on the root host. The general contract
(bootstrap, session cookie, CSRF header, error shape and status mapping) is
implemented in `internal/server/main/shell_bridge.go` and shared by every
bridge step; the grain endpoints below live in
`internal/server/main/shell_bridge_grains.go`.

Every route except `GET /shell/api/bootstrap` is registered through
`shellRoute`/`shellRouteOpts`, which wrap the handler in `shellHandler`
(`internal/server/main/shell_bridge.go`). The wrapper resolves the live session
with `requireShellSession`, requires the per-session `X-Tempest-CSRF` header
(`requireShellCSRF`) on unsafe methods, and bounds request bodies with
`MaxBytesReader`: 64 KiB by default for JSON endpoints, 1 MiB for the two
powerbox query endpoints (`/shell/api/powerbox/requests/match` and `/begin`),
and no wrapper cap for `POST /shell/api/packages/install`, which enforces its
own 200 MiB limit. Handlers read the resolved session from the request context
via `shellSession(req)` instead of calling the guards themselves. Bootstrap is
the one public route: it mints a guest identity and checks Origin itself. A
guest identity is a live session for reads, but creating a grain requires the
user role.

## Grain snapshot

`GET /shell/api/grains` returns the caller's keyring in one read:

```json
{
  "grains": [grainDTO...],
  "trashed": [grainDTO...],
  "views": [viewDTO...]
}
```

`grainDTO` is:

```json
{
  "id": "grain id",
  "title": "grain title",
  "sessionToken": "sealed grain session token",
  "subdomain": "grain id",
  "owned": true,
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
- `views` (M17-18) is the live per-view list: one entry per root and saved
  view, built from `Keyring.ViewsForAccount` plus a synthetic root view for a
  grain the caller sees only through a named grant. Order is parent grain title
  then grain id, the root row first, then saved views by title then view id.
  `views` is live-only; trashed grains stay in `trashed`. `viewDTO` is:

```json
{
  "viewId": "grain id for the root view, keyring view id for a saved view",
  "grainId": "parent grain id",
  "title": "view title or grain title fallback",
  "isRoot": true,
  "appId": "app id or empty",
  "iconUrl": "/app-icon/<appId or packageId>/grain, or empty",
  "permissions": [true],
  "sharingScope": "grain",
  "sessionToken": "sealed GrainSession for this view"
}
```

  `permissions` is never null (the stored keyring permission set, or the live
  grant set for a synthetic root). `sharingScope` is always `"grain"`:
  sharing remains grain-level. A root view's token has an empty
  `GrainSession.viewId`; a saved view's token carries its view id and the grain
  UI path restores that saved `UiView` (fail closed with 403 if the view is
  unknown, foreign, dropped, trashed or mismatched).
- `sessionToken` is a fresh `session.GrainSession` for the caller, the same
  token the capnp keyring sync mints. It is a bearer credential for the grain
  iframe: never log it and never expose it from any other endpoint.
- `viewInfoKnown` is false when the grain has no cached ViewInfo; `viewInfo`
  then carries empty (never null) `permissions` and `roles` arrays.
  Localized text is the app's default text (`DefaultText()`);
  `matchRequests` are intentionally omitted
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
| `POST /shell/api/views/{id}/rename` | `{"title":"..."}` | `{"viewId":"...","title":"<trimmed>"}` |
| `POST /shell/api/views/{id}/drop` | none | `{"ok":true}` |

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

## Saved-view endpoints and shell routes (M17-18)

`POST /shell/api/views/{id}/rename` and `POST /shell/api/views/{id}/drop`
operate only on the caller's keyring rows (M17-18 R2):

- `id` is a `types.ViewID`: the grain id for a root view or the keyring entry
  id for a saved view. The handlers re-resolve the view in the caller's
  keyring and re-check live grain access; unknown, foreign, dropped and
  trashed views are 404 `"no such view"`, the root view is 400
  (`database.ErrCannotRenameRootView` / `ErrCannotRemoveRootView`), and a lost
  grain grant is 403.
- Rename trims and validates the title with the same helper as grain rename
  (empty or over 255 bytes is 400). It changes only the keyring row's title
  and answers `{"viewId","title"}`; the shell updates the row locally with no
  snapshot refetch so open iframes keep their session tokens.
- Drop removes the caller's keyring row and its `userkeyring` sturdyRef
  (`Keyring.RemoveView`), revokes M17-16 tracked capabilities for the saved
  object id, and notifies `MainView.drop` only when `CountRefsToObject` reaches
  zero in the same transaction. It never touches the grain row, container or
  another account's views. The shell refreshes the snapshot after a drop.
- The shell keeps sharing grain-level: every `viewDTO` carries
  `sharingScope: "grain"`, and a saved view's share link is
  `#/share-grain/<grainId>?view=<viewId>`. The dialog reads `st.share.viewId`
  (validated against the caller's views for that grain) and shows a
  `share.view_grain_scope` note (`role="note"`); all grant and token calls
  stay on `/shell/api/grains/<grainId>/...`.
- Shell routes: `#/grain/<grainId>` remains the root view; saved views use
  `#/view/<viewId>[/path]`. Open tabs and tab persistence are keyed by the
  tab's view id (root view id == grain id) while iframe hosts and API calls
  resolve the parent `grainId`. `GET /shell/api/grains` `views[].sessionToken`
  is used for the iframe; root sessions keep an empty `GrainSession.viewId`.

The backup download (`POST /grain/{id}/backup`, with either the session's
`X-Tempest-CSRF` header or a `csrf` field in an
`application/x-www-form-urlencoded` body so the shell can submit a hidden form
and let the browser stream the zip to disk; a GET returns 405) and restore
(`POST /grain/restore`) endpoints predate the bridge and are used as-is.

Errors use the bridge contract `{"error":"message"}` with status 400 for
validation, 401 without a live session, 403 for role, authorization or CSRF
failures, 404 for an unknown or invisible grain/package, 409 for state
conflicts (a trashed grain, an unready package) and 500 for internal failures,
which are logged and reported generically.

## Apps and packages

`GET /shell/api/apps` returns the caller's visible packages grouped for the
Apps page, sorted by title with unknown apps last:

```json
{
  "apps": [
    {
      "key": "app id or package id",
      "unknown": false,
      "title": "App title",
      "description": "Marketing description",
      "marketingVersion": "1.2",
      "website": "https://example.org",
      "packages": [{"id": "package id", "version": 2}],
      "actions": [
        {"index": 0, "title": "", "nounPhrase": "document", "description": "..."}
      ]
    }
  ],
  "warnings": ["package <id> has no readable manifest; skipped"]
}
```

- Requires the user role (visitors get 403). It reads
  `CredentialPackages` — the same visibility as `UserSession.listPackages` —
  and groups with `appinfo.Group`; `packages` are newest first and `actions`
  come from the newest package's manifest.
- `key` is the canonical app ID (with Sandstorm app-ID replacements resolved),
  or the package ID with `unknown: true` for legacy rows with no `appId`.
- `warnings` are the plain strings `Group` returns; the shell shows each as
  `.error-notice.app-warning`.

`POST /shell/api/packages/install` uploads an `.spk` as the raw request body
(`Content-Type: application/octet-stream`). Optional `global` and `force`
booleans are query parameters (`?global=true&force=true`):

```json
{"packageId": "package id", "appId": "base32 app id", "appVersion": 3, "unchanged": false}
```

- Requires a session, CSRF header and the user role; `global=true` also
  requires the admin role.
- The body is capped at 200 MiB (`MaxBytesReader`; oversize is 413) and runs
  through the shared `installPackageFromReader` pipeline used by the capnp
  `Package.InstallStream` (signature verification, API-version check,
  duplicate guard and filesystem move). `unchanged` is true when the
  post-unpack duplicate guard skipped mutation; `force=true` bypasses it.
- An unreadable or unsigned upload is 400 `invalid or unreadable package` (the
  detailed error is logged server-side, never returned); an unsupported API
  version is 400 with the version range.

`POST /shell/api/packages/{id}/uninstall` requires a session and CSRF header.
It runs the same `uninstallPackage` rules as `UserSession.uninstallPackage`
and always answers 200 for an intentional refusal so the Apps page can show
the reason inline:

```json
{"ok": true, "reason": ""}
```

- A refusal (`ok: false`) covers a visitor, an inaccessible package, a global
  package for a non-admin, grains still using the package, and an unknown
  package id. Only internal errors are 500.
- On success the package row is committed as deleted and its directory is
  removed; a failed directory removal is logged and the row stays deleted.

The Apps page uses the existing `GET /app-icon/{appId}/{context}` route for
icons and reuses the Market routes (`/account/apps/index*`,
`/account/apps/install-url`) unchanged.

## Grain panels and capabilities

These endpoints mirror `UiView.Controller`'s `getDebugLog`, `getUsage`,
`listCapabilities` and `revokeCapability` methods; the handlers call the same
extracted controller helpers, so authorization (owner or admin only, never a
plain collaborator) and side effects match. Handlers live in
`internal/server/main/shell_bridge_grain_panels.go`.

| Endpoint | Query/body | Success response |
|---|---|---|
| `GET /shell/api/grains/{id}/debug-log` | `?sinceSeq=N` (optional, default 0) | `{"lines":[...],"nextSeq":N}` |
| `GET /shell/api/grains/{id}/usage` | none | `shellUsageDTO` |
| `GET /shell/api/grains/{id}/capabilities` | none | `{"offered":[...],"saved":[...]}` |
| `POST /shell/api/grains/{id}/capabilities/revoke` | `{"tokenHashPrefix":"<unpadded base64url>"}` | `{"ok":bool,"message":"..."}` |

- **Debug log** returns the retained ring lines with `seq`, `stream`, `time`
  (Unix milliseconds, 0 when absent) and `text`. Lines are oldest first; a
  caller that passes the returned `nextSeq` as the next `sinceSeq` receives
  only newer lines. A non-integer, negative or overflowing `sinceSeq` is 400.
  An unknown grain is 404 and a shared non-owner is 403.
- **Usage** mirrors `GrainUsage` with camelCase fields: `available`,
  `memoryCurrent`, `memoryMax`, `cpuUsageUsec`, `cpuMaxQuota`, `cpuMaxPeriod`,
  `pidsCurrent`, `pidsMax`, `diskUsedBytes`, `diskQuotaBytes`,
  `diskOverQuota`, `diskQuotaEnforced`, `memoryPeak`, `memoryAnon`,
  `memoryFile`, `memoryKernel`, `memorySlab`, `memorySock`, `memoryShmem`,
  `memoryEventsHigh`, `memoryEventsMax`, `memoryEventsOom`,
  `memoryEventsOomKill` and `sampledAt` (RFC3339, or empty when no sample
  exists). When cgroup v2 data is unavailable `available` is false, the
  counters are zero and the limit fields carry the effective configured
  limits. Reading usage never starts a container.
- **Capabilities** returns the offered powerbox descriptors with their tags
  (`id` as a lowercase `0x...` 16-digit hex string because JSON numbers lose
  64-bit precision, `interfaceName`, `canonicalUrl`, `authentication`,
  `oauthRequired`, `oauthScopes`, `unreadable`) and the grain's saved
  capability rows (`tokenHashPrefix` as unpadded base64url, folded `label`,
  `kind` of `grainObject`/`grainView`/`unknown`, `created` in Unix seconds,
  `providerGrainId`, `providerRole`). Neither the full token nor an object id
  is ever returned.
- **Revoke** decodes `tokenHashPrefix` strictly as unpadded base64url (empty,
  invalid, padded or longer than 32 bytes is 400) and runs the same delete,
  `capability.revoke` audit and last-reference `MainView.drop` sequence as the
  capnp method. Intentional refusals are 200: an ambiguous prefix is
  `ok:false` with a message and deletes nothing, and a prefix that matches
  nothing is `ok:true` with `"the capability was already gone"`. A trashed
  grain is 409; authorization and I/O failures are 403/404/500. The mutation
  requires the `X-Tempest-CSRF` header.

## Sharing, grants and share-link redemption

These endpoints live in `internal/server/main/shell_bridge_sharing.go` and are
thin adapters over the same server operations the capnp methods use: sharing
tokens call `makeSharingToken`/`requireGrainOwner`, grants call
`addNamedGrant`/`listNamedGrants`/`removeNamedGrant`, the cross-grain link list
calls `listSharingLinkGroups`, account lookup calls `lookupAccounts`, and
redemption calls `redeemShareLink` (the sharing-token branch of
`ExternalApi.Restore`). No SQL or duplicated authorization lives in the bridge.

| Endpoint | Query/body | Success response |
|---|---|---|
| `POST /shell/api/grains/{id}/sharing-tokens` | `{"permissions":[bool],"note":"...","expiresInSeconds":0}` | `{"token":"<token>"}` |
| `GET /shell/api/grains/{id}/sharing-tokens` | none | `{"tokens":[tokenDTO...]}` |
| `POST /shell/api/grains/{id}/sharing-tokens/revoke` | `{"id":"<unpadded base64url>"}` | `{}` |
| `GET /shell/api/sharing-links` | none | `{"grains":[{"grainId":"...","grainTitle":"...","tokens":[tokenDTO...]}]}` |
| `GET /shell/api/grains/{id}/grants` | none | `{"grants":[grantDTO...]}` |
| `POST /shell/api/grains/{id}/grants` | `{"grantee":"<account id>","permissions":[bool],"note":"..."}` | `{}` |
| `POST /shell/api/grains/{id}/grants/remove` | `{"grantee":"<account id>"}` | `{}` |
| `GET /shell/api/accounts?query=<text>` | `query` (optional) | `{"accounts":[{"id","displayName","handle","email"}]}` |
| `POST /shell/api/share-links/redeem` | `{"sturdyRef":"<token text>"}` | `{"grain": grainDTO}` |

- `tokenDTO` is `{"id":"<unpadded base64url sha256>","note":"...",
  "permissions":[bool],"created":<unix seconds, 0 unknown>}`. A minted token
  string is returned only once; listings carry the hash id, never the token.
- **Create link** requires a session and CSRF header and runs
  `makeSharingToken`: the requested permissions are clamped to what the caller
  holds, an empty request from a caller holding permissions is 400
  (`sharing token request has no permissions, but the caller holds some`), a
  visitor minting outside its own grain is 403, an org policy that disallows
  outside collaboration is 403, and a non-owner without access is 403. The
  note is stored exactly as sent; the 255-rune `maxShareNoteLen` cap is
  client-side (the capnp method never truncated it either).
- **List/revoke links** are owner-only (`requireGrainOwner`): a non-owner is
  403 and an unknown grain is 404. Revoke decodes `id` strictly as unpadded
  base64url naming exactly 32 bytes; anything else (empty, padded, malformed
  or wrong length) is 400.
- **Sharing links** requires the user role (visitor 403). It returns the same
  grouped snapshot as `UserSession.listSharingTokens`: only owned grains with
  live links, groups sorted by grain title then id, tokens newest first, and a
  grain the caller merely holds a grant on is omitted.
- **Grants** use the `ListGrants`/`AddGrant`/`RemoveGrant` authorization (owner
  or admin; a non-owner non-admin is 403). `grantDTO` is
  `{"accountId","displayName","handle","permissions":[bool],"note","created":
  <unix seconds>,"grantorId"}`. Add stores the requested permission bits
  exactly (M2-04 decision 4; resolution clamps to the app's current permission
  count), refuses an unknown grantee with 404 (`no such account`), refuses an
  empty grantee with 400, and enforces the owner organization's
  outside-collaboration policy (403). Remove deletes only the caller's own
  grant row, so two grantors revoke independently; it is idempotent and
  answers `{}`.
- **Account lookup** requires the user role (visitor 403) and uses
  `findAccountsLimit` (10). Prefix matching uses display name or handle; email
  is revealed only to an admin or when the query is the exact email address.
  An empty or whitespace-only query returns `{"accounts":[]}` without a query.
- **Redeem** accepts a guest session (like `ExternalApi.Restore`): it resolves
  the token, enforces the outside-collaboration policy (403; a guest gets
  "; log in to continue"), attaches the token's permission set to the caller's
  keyring and commits before returning. The response's `grain` is the
  `grainDTO` from the grain snapshot (fresh `sessionToken`, `subdomain`, cached
  `ViewInfo` and update fields), so the next `GET /shell/api/grains` contains
  the grain. An unknown, expired or revoked link is 404 with `"this link has
  expired or been revoked"`; an empty `sturdyRef` is 400.
- The bridge returns only the token; the shell builds the share URL
  (`.../#/shared/<token>`). The JS shell uses `location.origin` (falling back
  to `location.protocol` + `location.host`), which is the same root the wasm
  shell's `ServerAddr.Root()` used: `initModel` built `ServerAddr` from
  `window.location`, not from server configuration, so links behind a proxy
  stay correct on the public host either way.

## Activity and ongoing notifications

These endpoints live in `internal/server/main/shell_bridge_activity.go` and
adapt the capnp `UserSession` activity and ongoing-notification methods. They
require the user role (a visitor or guest is 403 JSON, not an empty list).
Account ids come from the session credential; mutations require the
`X-Tempest-CSRF` header. The activity page and cursor come from
`listActivityPage` (shared with `UserSession.activity`), mark-read uses
`MarkActivityRead` + `UnreadActivityCount`, and dismissal delegates to
`dismissOngoingNotification` (the helper `ExternalApi.dismissNotification`
uses). No SQL lives in the bridge.

| Endpoint | Query/body | Success response |
|---|---|---|
| `GET /shell/api/activity` | `since=<uint64>` (default 0) | `{"events":[eventDTO...],"next":N,"unread":N}` |
| `POST /shell/api/activity/read` | `{"ids":[0,1]}` | `{"unread":N}` |
| `GET /shell/api/notifications` | none | `{"notifications":[notificationDTO...]}` |
| `POST /shell/api/notifications/{id}/dismiss` | none | `{}` |

- `eventDTO` is `{"id":N,"grainId":"...","grainTitle":"...","path":"...",
  "threadPath":"...","typeId":N,"title":"...","body":"...","created":
  <unix seconds>,"read":bool}`. Events are newest first and only the caller's
  rows are visible. `next` is the highest id returned (or `since` when the page
  is empty), matching `UserSession.activity`; a malformed, negative or
  out-of-range `since` is 400. A failure of the unread count query fails the
  whole request rather than returning a zero badge (the old shell kept the
  previous badge on a count error).
- `notificationDTO` is `{"id":"...","grainId":"...","grainTitle":"...",
  "caption":"...","created":<unix seconds, 0 unknown>}`; the order is the
  database's (oldest first).
- **Mark read** marks only ids owned by the caller's account and returns the
  recomputed unread count; an empty or missing `ids` list is a no-op returning
  the current count, and a repeated call is idempotent.
- **Dismiss** is account-scoped and returns 200 `{}` for owned, unknown,
  foreign and already-ended ids alike. Only when a row actually owned by the
  caller was deleted is `stayAwakes.cancel` called, so another grain's
  keepalive is not released.
- `created` is Unix seconds; a zero timestamp stays 0. No database schema
  change, so no legacy-import parity mapping.

## Powerbox offers, events and requests

These endpoints live in `internal/server/main/shell_bridge_powerbox.go` and
adapt the capnp powerbox surface (`ExternalApi.events`/`pendingOffers`/
`acceptOffer`/`beginPowerboxRequest`/`beginNetworkCapabilityRequest`) to the
JSON/SSE bridge. All are session-gated (a guest session is valid) and every
non-GET requires the `X-Tempest-CSRF` header. Offer and request tokens are
bearer secrets: they are never logged and never echoed in an error message.

| Endpoint | Query/body | Success response |
|---|---|---|
| `GET /shell/api/events` | none (SSE stream) | `event: offer` and `event: powerboxFulfilled` frames; `: keepalive` every 25 s |
| `GET /shell/api/powerbox/offers` | none | `{"offers":[offerDTO...]}` |
| `POST /shell/api/powerbox/offers/{token}/accept` | `{"action":"add"\|"open"\|"save"\|"dismiss","targetGrainId"?}` | `{"viewId":"<unpadded base64url>"}` or `{}` |
| `GET /shell/api/powerbox/offers/{token}/choices` | none | `{"candidates":[candidateDTO...]}` ("Use with..." provider choices) |
| `POST /shell/api/powerbox/requests/match` | `{"query":["<entry>",...]}` | `{"candidates":[candidateDTO...]}` |
| `POST /shell/api/powerbox/requests/begin` | `{"requestingGrainId","pickedGrainId","query":[...],"queryIndex":N}` | `{"token":"..."}` |
| `POST /shell/api/powerbox/requests/network` | `{"requestingGrainId","hosts":["..."]}` | `{"token":"..."}` |
| `POST /shell/api/powerbox/providers/session` | `{"requestingGrainId","providerId","kind","queryIndex","tabId","offerToken"?,"query":[...]}` | `{"sessionId","sessionUrl"}` or `{"token","done":true}` |
| `POST /shell/api/powerbox/providers/{sessionId}/close` | none | `{"ok":true}` |

`candidateDTO` carries `kind` (`keyring`/`provider-grain`/`create-new`/
`manifest-api`/`network`), `providerId`, `label`, `actionLabel`, `quality`
(`preferred`/`acceptable`/`unacceptable`, never the numeric enum), plus the
older `grainId`, `title`, `network` and `queryIndex`. `powerboxFulfilled`
frames are `{"type":"powerboxFulfilled","sessionId","token"?,"queryIndex",
"done"}`; the token is delivered only to the owning account/session's SSE
stream and the shell posts it to the requesting iframe as the flat
`{rpcId, token}` reply.

- `offerDTO` is `{"token":"...","grainId":"...","title":"...","verbPhrase":
  "...","description":"...","tags":["0x0000000000000000",...]}`. Tags are
  the descriptor tag ids as lowercase `0x` plus 16 hex digits (uint64
  precision; a JSON number would lose values above 2^53). Display text is the
  default text. `offers` is oldest first and an empty list is `[]`, never
  null.
- **Events (SSE).** Headers are `Content-Type: text/event-stream`,
  `Cache-Control: no-cache` and `X-Accel-Buffering: no`; each frame is
  flushed immediately. The stream subscribes a `ServerEvents` sink through
  `powerboxRegistries` bound to the caller's account and user session, the
  same subscription mechanism the capnp `ExternalApi.events` uses, and
  unsubscribes (releasing the sink) when the request context ends. Offers
  queued faster than the client reads are dropped; the reconnect catch-up is
  `GET /shell/api/powerbox/offers`.
- **Pending offers** lists the offers still waiting for this account and user
  session, from `powerboxRegistries.pendingOffers`.
- **Accept** runs the shared `resolveShellOffer` helper (`ExternalApi.
  acceptOffer` calls it too): the offer is consumed and its capability
  released on every outcome, a wrong account or user session gets 404 with
  the invalid-token message and leaves the registration in place, and an
  unknown token is 404 with that same message. `add` and `open` attach the
  view to the keyring (via `attachView`) and return the new view id; `save`
  attaches without returning a view id (`{}`); `dismiss` only releases. An
  invalid `action` is 400 and does not consume the offer. An optional
  `"targetGrainId"` on `add`/`save` attaches the view to that grain as a
  grain-owned attachment instead (M17-13): the target must be owned by the
  caller, live and different from the offering grain, and the response is `{}`
  (the shell does not navigate). A target with `open`/`dismiss` is 400 and
  leaves the offer unconsumed; the capnp equivalent is
  `ExternalApi.acceptOfferInto @9`.
- **Match** decodes the app's opaque query entries server-side with
  `powerbox.DecodeQuery`; a malformed entry is 400 `{"error":"malformed
  query"}` and an empty query is `{"candidates":[]}`. It returns at most one
  platform network candidate (`{"grainId":"","title":"","network":true,
  "queryIndex":N}`) when a query entry wants `IpNetwork`, plus one candidate
  per keyring grain whose cached `ViewInfo.matchRequests` fulfil a query
  entry (first matching query index). Candidates are sorted by title then
  grain id, so the network candidate (empty title) sorts first. A grain with
  no cached ViewInfo matches nothing, and a malformed cached descriptor is
  skipped. The JS shell never parses descriptor bytes.
- **Begin** decodes the query, takes descriptor `query[queryIndex]` (an
  out-of-range index or malformed query is 400) and runs the shared
  `beginPowerboxRequestForGrain` helper. The caller must have live access
  (owner, keyring or grant) to the requesting and picked grains (403
  otherwise), the picked grain is started lazily with the container's
  `MainView`, and the returned token is single-use and claimable only by the
  requesting grain's session (`SessionContext.claimRequest`). The caller must
  still hold the requesting grain at claim time as well.
- **Network** runs the shared `beginNetworkCapabilityRequestForGrain` helper:
  the host list is validated with `newIPHostAllowlist` (an empty list is 400),
  the caller must have live access to the requesting grain (403), and
  `checkWithPolicy` refuses loopback, private (unless `ALLOW_PRIVATE_NETWORK`
  is on), link-local, multicast and the server's own addresses at approval
  time (400 with the reason). The registered `IpNetwork` capability re-checks
  the policy on every call.
- No database schema change, so no legacy-import parity mapping.

## Guest conversion and merge (M17-21)

These root-host JSON routes live in `internal/server/main/conversion.go` (all
SQL is in `internal/server/database/convert.go`). They are session-gated with
`requireShellSession`; every POST also verifies the per-session
`X-Tempest-CSRF` header with `requireShellCSRF`.

Sealed 15-minute cookies carry the flow (Path `/`, HttpOnly, SameSite=Strict,
Secure on HTTPS; the server always checks `issuedAt`):

- `tempest-convert-intent` (`session.ConvertIntent`: `guestAccountId`,
  `issuedAt`) records a live guest's request. It never comes from a request
  body or query parameter.
- `tempest-conversion-pending` (`session.PendingConversion`: `guestAccountId`,
  `targetAccountId`, `targetCreated`, `issuedAt`) is written after a login
  completes with guest intent and is bound to the target account's session.
- Redirect providers carry the guest id in the sealed provider state cookie's
  `AuthState.guestAccountId @6` field (the Strict guest cookie is not sent on a
  cross-site callback).

| Endpoint | Session | Success response |
|---|---|---|
| `POST /account/convert-intent` | live anonymous guest only (others 403 `{"error":"only guest sessions can be converted"}`) | sets the intent cookie, `{"ok":true}` |
| `GET /account/conversion` | live target session + matching pending cookie | `{"mode":"convert"\|"merge","counts":{...},"conflicts":[{"grainId","title","kinds":[...]}]}` |
| `POST /account/conversion/confirm` | live target session + CSRF + matching pending cookie | `{"ok":true,"mode":"convert"\|"merge","counts":{...}}` |
| `POST /account/conversion/cancel` | live target session + CSRF | clears the pending cookie, `{"ok":true}` |

- `mode` is `convert` when the login created the target account and `merge`
  otherwise. `counts` uses the `MergeSummary` JSON names: `grains`,
  `keyringEntries`, `grants`, `orgMembers`, `packages`, `apiTokens`,
  `activity`, `ongoingNotifications`, `publishedSites`, `transfers`.
  `conflicts` carries the sorted conflict kinds (`keyring`, `grant`, `org`,
  `published`, `notification`) per affected grain; an organization conflict
  has an empty `grainId` and the organization name as `title`.
- A missing, expired, mismatched (wrong target account) or already-converted
  pending cookie is 404 `{"error":"no pending conversion"}` for GET and 404
  for POST; a confirm whose guest ceased to be anonymous is 409
  `{"error":"guest account can no longer be converted"}`. A disabled target is
  403. A confirm database failure rolls the whole transaction back and returns
  500 `{"error":"could not convert your guest account"}`.
- Confirm commits the moves, the guest deletion and one audit row
  (`account.convert` or `account.merge`, actor = target account, target = guest
  account id, detail `grains=N keyring=N grants=N orgs=N packages=N
  conflicts=N`) in one transaction, then revokes every guest session id in
  `session.Validator` and the capability registry, clears the pending cookie
  and keeps the target session cookie. Cancel clears the pending cookie only.
- The shell adds the `guest-banner__keep` **Save your progress** button to the
  guest banner and guest notices; it posts the intent and shows the login
  form. `#/account/convert` renders the preview with Convert/Merge and Cancel,
  reloads `/` on confirm, and navigates `#/` on cancel or a missing preview.
