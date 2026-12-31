# API compatibility and known gaps

Tempest implements Sandstorm app API version **0**. This page tracks the
compatibility target (decision 1 in `doc/plan-steps/00-index.md`: `cmd/test-app`,
EtherCalc, Davros, Wekan, ttrss) and the known gaps.

Status as of 2026-12-30, after the M17 parity completion series at Tempest
commit `e8a2b78`. Update the date and commit line whenever you re-measure the
matrix. The four real-app smoke tests
(`internal/e2e/apps_test.go`, `scripts/run-e2e.sh -apps`) need their `.spk`
files, `TEMPEST_PRIVILEGED_TESTS=1` and an installed sandbox launcher; they were
**not run** on the authoring host (`M7-01b` added them, `M7-02` added the
planned privileged CI runner, since postponed). "Platform pieces implemented"
below means the seam the app uses exists and is covered by unit/integration or
in-process journey tests;
it is not a claim that the third-party package was run end to end here.

## Compatibility matrix

| App | What it needs from the platform | Status in this tree |
|---|---|---|
| `test-app` (`cmd/test-app`) | HTTP/WebSession, response header whitelist, `X-Sandstorm-*` headers via `sandstorm-http-bridge`, one permission `editor`, persistence under `/var` | **Covered by automated tests.** Install/create/open, permission sharing and redemption, header/identity, backup/restore, app update, logout, anonymous redemption and the sandbox suite use this package. `/whoami`, `/sandbox-probe`, `/sandbox-fs`, `/allocate` are diagnostics. |
| EtherCalc | Basic HTTP app UI over `WebSession`, sharing permissions, grains persisting to `/var`, `sandstorm-http-bridge` headers, restored grains | **Platform pieces implemented; opt-in smoke test exists, not run here.** HTTP proxying, WebSession methods, permission enforcement, grain storage, backup/restore and sharing are implemented. |
| Davros | WebDAV: `GET`/`PUT`/`DELETE`, `PROPFIND`, `PROPPATCH`, `MKCOL`, `COPY`, `MOVE`, `OPTIONS`, `LOCK`, `UNLOCK`, `ACL`, plus WebSession and basic auth/permissions; `sandstorm-http-bridge` | **Platform pieces implemented; opt-in smoke test exists, not run here.** All `web-session.capnp` HTTP methods are routed (`M4-08`); `OPTIONS` advertises `DAV` classes/extensions, `Allow`, and `MS-Author-Via: DAV`; `Lock-Token` is forwarded and whitelisted; `Depth` maps to `shallow`. |
| Wekan | HTTP app UI over `WebSession`, `sandstorm-http-bridge` headers, many files/data under `/var`, sharing, background activity, saved capabilities / powerbox flows, scheduling, email | **Platform pieces implemented; opt-in smoke test exists, not run here.** HTTP, identity headers, sharing/grants, backup/restore, `save`/`restore`/`drop`/`deleted`, `shareView`, `shareCap`, `stayAwake`, `schedule`, activity and email-from-apps are implemented. Remaining gaps: generic powerbox requests (per-view sharing is a documented grain-level limitation). |
| ttrss | HTTP app UI, `sandstorm-http-bridge` headers, outbound network access to fetch feeds, email sending from the app, sharing | **Platform pieces implemented; opt-in smoke test exists, not run here.** Email sending from apps is implemented (`EmailSendPort`), outbound network goes through the IP network capability and host allowlist (`M4-09a`/`M4-09b`), and sharing/identity are implemented. DNS answers are policy-checked; loopback/private targets are refused unless `ALLOW_PRIVATE_NETWORK` is enabled; TCP and UDP are proxied. |

## Platform APIs implemented

- **Grain lifecycle:** create, rename, trash, restore, permanent delete/purge,
  restart, app update (with `minUpgradableAppVersion` and pre-update backup),
  per-user package ownership and visibility, grain backup download/restore.
- **Sharing:** link sharing tokens (permissions, note, expiry, list/revoke),
  named account grants (`addGrant`, `listGrants`, `removeGrant`), permissions
  union and re-resolution, organization domain policy, guest/anonymous
  identities with guest-to-account conversion and explicit merge (`M17-21`).
  The shell also surfaces per-view keyring
  rows: `GET /shell/api/grains` includes a `views` array (root and saved views
  with icons, permissions, `sharingScope: "grain"` and a freshly sealed
  `GrainSession`), saved views open at `#/view/<viewId>` from the saved
  `UiView` capability (`cookie.GrainSession.viewId @5`), and
  `POST /shell/api/views/{id}/rename` and `/drop` manage the caller's keyring
  row. Sharing remains grain-level; a saved view's share dialog labels that
  limitation.
- **Capability revocation:** capabilities handed to apps (session context,
  tied/claimed capabilities, restored saved views, `shareCap` membranes,
  session `Identity`) are tracked per server and revoked on their next call
  when a grant is removed, a session/account ends, a saved view is
  dropped/deleted or a grain is trashed/purged (`M17-16`); calls already in
  flight may complete and owned inner references are released at revocation.
- **Identity/session:** `UserInfo` profile fields, `UserInfo.identity`
  (session-scoped Identity capability for the acting user, revoked when the
  session ends and omitted for disabled accounts), `identityId = sha256(accountId)`
  (32 bytes), `SandstormApi.getIdentityId`, tab ids, `getSessionId`,
  `getSharedPermissions().subscribe` live permission updates (`M4-02b`), logout
  and session revocation.
- **Powerbox:** offer path (`SessionContext.offer`, `ServerEvents.offer`,
  `ExternalApi.pendingOffers`, `acceptOffer`: add/open/save/dismiss), the
  cross-grain target extension (`acceptOfferInto @9` + JSON `targetGrainId`,
  grain-owned attachment rows, `SandstormApi.listAttachedCapabilities @12` and
  cross-grain `restore` through the source grain's `MainView`), request path
  (shell picker over keyring grains whose `ViewInfo.matchRequests` match,
  `ExternalApi.beginPowerboxRequest`, `SessionContext.claimRequest` with live
  permission re-check and tie membrane, plus permission-mask attenuation for
  UiView claims), and the platform network-capability request
  (`ExternalApi.beginNetworkCapabilityRequest`). Design note:
  `doc/powerbox.md`.
- **Capability lifecycle:** `openView` (attaches a saved view to the keyring),
  `close`, `save`/`restore` (`AppPersistent`), `drop`, `deleted` (deletes a
  grain's saved refs when no reference remains, including keyring open-views),
  `shareCap` (revocable in-memory membrane plus a petname-bearing
  `SharingLink`; revokes on link drop, grain trash or owner change; applies
  the org link policy and audits `capability.share`; creates no grant/token
  row and is not persistent), `shareView` (mints a sharing token from the
  app's permissions minus `deniedPermissions`, revocable when the returned
  handle shuts down), and the
  owner's grain settings page (`#/grain-settings/<id>`) backed by
  `listCapabilities` (offered descriptors from cached `ViewInfo.matchRequests`
  plus saved sturdy refs by hash prefix/kind/label) and `revokeCapability`
  (owner/admin only; deletes the grain's stored row, audits
  `capability.revoke`, and calls `MainView.drop` only when the last reference
  is gone, counting user keyring views). No token is ever sent to the browser;
  an already-open connection is revoked on its next call by the M17-16
  revocation registry when a grant is removed, a session or account ends, a
  saved view is dropped/deleted or the grain is trashed/purged; a call already
  in flight when revocation lands may still complete (see the table below).
  See `doc/powerbox.md`.
- **Scheduling/notifications:** `stayAwake` with ongoing notifications, `schedule`
  for one-shot/periodic jobs, `backgroundActivity`, `activity` activity feed,
  per-account email digest, `dismissNotification`, `ongoingNotifications`.
- **Inbound email:** per-grain mailbox addresses with rotate/enable/disable
  (`M17-04`), an SMTP listener with STARTTLS and MIME parsing (`M17-05`),
  session-authenticated `/grain/{id}/mail` fetch/read/delete routes and
  `HackEmailSession` delivery, plus the shell mailbox panel and `/admin/mail`
  status/policy page (`M17-06`).
- **Email from apps:** `EmailSendPort` via `HackSessionContext` downcast:
  forced sender, Reply-To, Bcc envelope-only, MIME multipart/alternative +
  attachments, header-injection and size checks, per-grain rate limits, audit
  rows.
- **WebDAV:** `LOCK`, `UNLOCK`, `ACL`, `OPTIONS` added to existing
  `PROPFIND`/`PROPPATCH`/`MKCOL`/`COPY`/`MOVE`/`GET`/`PUT`/`DELETE`; LOCK/UNLOCK
  state is owned by the app, not the platform.
- **Network:** IP network capability (`IpNetwork`/`IpRemoteHost`/`TcpPort`/
  `UdpPort`) with per-grain connection/socket rate and concurrency limits,
  policy re-checked per call/datagram, audit rows; denies loopback/link-local/
  multicast/unspecified/broadcast and the server's own addresses; private
  ranges only with `ALLOW_PRIVATE_NETWORK`. UDP sends relay through a
  server-managed socket keyed by grain/session/destination, deliver replies
  only from the pinned approved destination to the app's `returnPort`
  callback, and close on idle timeout, capability release, revocation or
  shutdown.
- **Publishing and tokens:** `HackSessionContext.getPublicId` plus the owner's
  Published sites page (`#/published`) serve static files from the grain's
  `/var/www` at `<publicId>.<root>` (`M6-02`); API tokens are managed on the
  shell's API tokens page (`#/api-tokens`) and served on a token host or by
  bearer header (`M6-03a`/`M6-03b`), with a grain or account-wide scope,
  permission set, optional expiry and one delivery form. Token sessions ask the
  app for the `ApiSession` session type with `ApiSession.Params` (including
  `remoteAddress` on `X-Sandstorm-Passthrough: address`) and fall back to
  `WebSession` with base path `https://sandbox` when the app answers
  `Unimplemented`; a package's `BridgeConfig.apiPath` is used as the session
  base path. The legacy Sandstorm WebKey transports — HTTP `Basic` with the
  token as the password and the `/.sandstorm-token/<token>/<path>` prefix — are
  accepted on the token's own host only when `API_TOKEN_LEGACY_AUTH` is on
  (off by default); the root host never accepts them and no query-string token
  is supported. Denied token attempts are audited as `apitoken.denied` without
  the raw token. A claimed powerbox `ApiSession` can be saved with
  `SandstormApi.save` and restored with `SandstormApi.restore`, so the sandbox
  `sandstorm-http-bridge` proxy's `Authorization: Bearer` flow reaches the
  provider API.
- **Market:** signed app-index backend plus the opt-in
  `APP_INDEX_FORMAT=sandstorm-market` legacy Sandstorm App Market index
  (derived package/icon URLs, SVG/PNG icons), the shell's Market tab with
  search/category filter, install/update, and HTTPS install-by-URL on the
  user and admin routes (`M6-01a`/`M6-01b`/`M11-01`). `GET
  /account/apps/index` entries carry optional `packageId` and numeric
  `latestAppVersion` metadata from the legacy index (`versionNumber`, may be
  0) and `upToDate`, which the server sets when the caller's visible
  installed package matches the package ID or has an equal-or-higher
  `appVersion`; the shell shows an "Up to date" status with an explicit
  Reinstall button for those entries. `POST /account/apps/install-url` takes
  `url`, `global`, optional `appId` and `force`; the response includes
  `unchanged` when the server skipped a duplicate install. An already-current
  install is detected from the verified index when `appId` matches an entry
  whose `packageUrl` equals `url` (no package download), and otherwise after
  download/unpack when the exact package ID is already ready in the requested
  scope; `force: true` (the Reinstall control and the admin form) bypasses
  both guards. Signed index entries may optionally include `packageId` and
  numeric `appVersion` (the same metadata the legacy index supplies through
  `packageId`/`versionNumber`), covered by the inline signature; signed
  indexes without them leave `upToDate` false and rely on the post-unpack
  guard.
- **Organizations/admin:** `/admin` users, invites, apps, settings, SMTP test,
  organizations/branding, audit log, and single-use system-log download
  (`/admin/logs`); `AdminSession` capability with role re-checked per call.
- **Sandbox resources:** cgroup v2 memory/CPU/PID limits with per-grain
  overrides (`M6-05a`), per-grain disk quotas with a project-quota helper and a
  5-minute size-check fallback (`M6-05b`), and 16 MiB/64 MiB Cap'n Proto
  message/traversal limits on both the browser websocket and the grain RPC
  connection (`M6-06`).

## Known gaps and unimplemented surface

| Gap | Status | What it means for an app or operator |
|---|---|---|
| `SessionContext.request` (generic powerbox request) | not implemented | The method remains `Unimplemented` by design (as upstream); postMessage + `claimRequest`/`fulfillRequest` is the contract. |
| Powerbox create-new / publish sources | implemented | Provider grains (`newRequestSession`/`newOfferSession`), create-new actions (`input.none`/`input.capability`), manifest `powerboxApis` and the network source are implemented (M17-12). Identity, email and web-publishing sources are deliberately omitted. Provider metadata comes from stored/imported manifests and on-disk `sandstorm-http-bridge-config`; provider sessions and provider-side `ApiSession` are live-only. Consumer-side HTTP exposure of `ApiSession` is implemented (M17-19): a claimed `ApiSession` saved with `SandstormApi.save` restores by bearer token through the sandbox bridge proxy; the saved entry is live-only (not persistent across a server restart). |
| Powerbox claim attenuation | implemented | A non-zero `claimRequest` `requiredPermissions` mask returns a UiView membrane whose `newSession`/`newRequestSession`/`newOfferSession` forward `UserInfo.permissions` as live grant ∩ mask ∩ session cap, re-read on every call; over-broad masks are refused at claim time. Non-UiView capabilities get the tie gate with the mask intersected in. Empty/all-false masks keep the old behavior and mint no `SturdyRef`; apps persist with `SandstormApi.save`. |
| Cross-grain powerbox offers | implemented | `ExternalApi.acceptOfferInto @9` / the shell `targetGrainId` field attach an offered `UiView` to another grain the caller owns (grain-owned `sturdyRefs` row, live grant stored as the permission cap); `SandstormApi.listAttachedCapabilities @12` and cross-grain `restore` deliver it through an attenuation membrane (Tempest-only extension, no Sandstorm equivalent). |
| Per-view keyring rows | implemented | The shell grain list shows each saved view as its own row (`GET /shell/api/grains` `views` array, `#/view/<viewId>`), opens it from the saved `UiView` capability (`cookie.GrainSession.viewId @5`, restored with `MainView.restore`), and offers rename/drop through `POST /shell/api/views/{id}/rename` and `/drop` (dropping removes only the caller's keyring entry). Per-view sharing is not implemented: sharing stays grain-level and the share dialog opened from a saved view labels that scope. |
| Capabilities on an already-open connection | implemented | Capabilities the platform hands to an app (session context, tied/claimed capabilities, restored saved views, `shareCap` membranes, session `Identity`) are tracked in a per-server registry (`M17-16`). Removing a grant, revoking a session, disabling/deleting an account, dropping/deleting a saved view or trashing/purging a grain revokes the matching entries, so the app's next RPC on the already-open connection fails with a clear permission/revoked error and owned inner references are released. Calls already in flight when revocation lands may still complete; the capability is not physically torn out of the peer's table until the connection closes. |
| Activity `users[].identity` mentions | implemented | Apps receive the acting user's `Identity` capability in `UserInfo.identity` (M17-15); mentions of server-minted identities resolve to that account, while foreign, malformed or revoked identities are skipped. There is no contact picker/powerbox Identity source, so an app can only mention identities it was handed. |
| Renamed grain title in the app | not visible | Matches upstream Sandstorm's open TODO; the app keeps the title it was given at session start. |
| Inbound email (`M6-04`) | implemented | Per-grain mailbox addresses, SMTP delivery with STARTTLS/MIME parsing, the `/grain/{id}/mail` fetch/read/delete routes and `HackEmailSession` delivery (`M17-04`/`M17-05`), plus the grain mailbox panel and `/admin/mail` status/policy page (`M17-06`). Outbound email from apps and digests also work. |
| LDAP login (`M17-02`) | implemented | `/login/ldap` form login over `ldaps://`/StartTLS with `/admin/ldap` group-to-role mappings (admin mappings need confirmation; roles refresh each login). |
| SAML login (`M3-06`, `M17-03`) | implemented | SP-initiated SAML 2.0 at `/login/saml` with SP metadata at `/saml/metadata`, signed AuthnRequests, mandatory assertion signatures and one-time request IDs; groups share `/admin/ldap` role mappings (no auto-admin). |
| `ApiSession` capability | implemented | Provider-side dispatch over a grain's `WebSession` (M17-12): per-call permission intersection and `X-Sandstorm-Api`/`X-Sandstorm-Permissions` headers. Consumer-side HTTP exposure (M17-19): `SandstormApi.save` recognises a claimed `ApiSession`, records a `system.PlatformObjectId` sturdyRef and keeps the live capability in a per-server registry; `SandstormApi.restore` returns it through a revocable membrane so the sandbox `sandstorm-http-bridge` proxy's `Authorization: Bearer <token>` flow works, and `drop`/revocation/grain teardown releases it. The saved capability is live-only and does not survive a server restart. Token sessions open the app with the `ApiSession` session type and fall back to `WebSession` (`basePath` `https://sandbox`) when the app answers `Unimplemented`. Legacy WebKey delivery (`Basic`, `/.sandstorm-token/<token>/<path>`) is gated behind `API_TOKEN_LEGACY_AUTH` (off by default) on token hosts only; legacy share-link WebKeys and query-string tokens are unsupported. There is no capnp token-authenticated grain-list or session-creation RPC (upstream has none either); API tokens are managed over the shell's HTTP JSON routes. |
| `getUdpPort` on `IpNetwork` | implemented | A `UdpPort` relays datagrams through a server-managed socket keyed by grain/session/destination with per-grain packet/byte/socket limits and `network.udp` audit rows; replies are delivered only from the pinned approved destination, and the socket closes on release, revocation, idle timeout or shutdown. |
| Guest identity conversion | implemented | Guest accounts can convert to a named account and explicitly merge into an existing account preserving grains and shares (`M17-21`): CTA plus sealed intent/pending cookies, guest id carried in provider auth state, `#/account/convert` and `/account/conversion*` JSON routes, and target-wins permission-union merge helpers. |
| Payments / hosted market / Oasis (`M6-07`) | out of scope | Apps are installed from `.spk` files or an app index (signed, or the opt-in legacy Sandstorm market index); no purchase step, and Tempest does not host a market service. |

The compatibility matrix for release readiness is the five apps in the table
above; when you add or change an app-facing capability, update this page and the
parity/design notes in `doc/plan-steps/`.
