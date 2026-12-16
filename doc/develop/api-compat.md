# API compatibility and known gaps

Tempest implements Sandstorm app API version **0**. This page tracks the
compatibility target (decision 1 in `doc/plan-steps/00-index.md`) and the known
gaps. Update the date/commit line when you re-measure the matrix.

Status as of the M5-08 documentation step (2026-12-14, on top of `2af7137`).
`M7-01b` added opt-in real-app smoke tests (`internal/e2e/apps_test.go`,
`scripts/run-e2e.sh -apps`), gated on `TEMPEST_APPS_DIR` and a privileged
sandbox install; they were not run on the authoring host. The privileged CI
runner is `M7-02`. Entries below say whether a target is exercised by
automated tests or only built/tested at the platform seam.

## Compatibility matrix

| App | What it needs from the platform | Status in this tree |
|---|---|---|
| `test-app` (`cmd/test-app`) | HTTP/WebSession, response header whitelist, `X-Sandstorm-*` headers via `sandstorm-http-bridge`, one permission `editor` | **Covered by automated tests.** Install/create/open, permission sharing and redemption, header/identity, backup/restore, app update, and sandbox tests use this package. `/whoami`, `/sandbox-probe`, `/sandbox-fs` are diagnostics. |
| EtherCalc | Basic HTTP app UI over `WebSession`, sharing permissions, grains persisting to `/var`, `sandstorm-http-bridge` headers, restored grains | **Platform pieces implemented; opt-in smoke test exists, not run here.** HTTP proxying, WebSession methods, permission enforcement, grain storage, and sharing are implemented. Run the manual compatibility check on an installed server. |
| Davros | WebDAV: `GET`/`PUT`/`DELETE`, `PROPFIND`, `PROPPATCH`, `MKCOL`, `COPY`, `MOVE`, `OPTIONS`, `LOCK`, `UNLOCK`, `ACL`, plus WebSession and basic auth/permissions; `sandstorm-http-bridge` | **Platform pieces implemented; opt-in smoke test exists, not run here.** All `web-session.capnp` HTTP methods are routed (`M4-08`); `OPTIONS` advertises `DAV` classes/extensions, `Allow`, and `MS-Author-Via: DAV`; `Lock-Token` is forwarded and whitelisted; `Depth` maps to `shallow`. |
| Wekan | HTTP app UI over `WebSession`, `sandstorm-http-bridge` headers, many files/data under `/var`, sharing, background activity, saved capabilities / powerbox flows | **Platform pieces implemented; opt-in smoke test exists, not run here.** HTTP, identity headers, sharing/grants, backup/restore, `save`/`restore`/`drop`/`deleted`, `shareView`, `stayAwake`, `schedule`, activity, and email-from-apps are implemented. Remaining gaps: powerbox create-new/publish and `shareCap` (below), per-view row limitations. |
| ttrss | HTTP app UI, `sandstorm-http-bridge` headers, outbound network access to fetch feeds, email sending from the app, sharing | **Platform pieces implemented; opt-in smoke test exists, not run here.** Email sending from apps is implemented (`EmailSendPort`), outbound network goes through the IP network capability and host allowlist (`M4-09a`/`M4-09b`), and sharing/identity are implemented. DNS answers are policy-checked; loopback/private targets are refused unless `ALLOW_PRIVATE_NETWORK` is enabled. |

"Platform pieces implemented" means the relevant unit/integration tests pass
and the seam the app uses exists; it is not a claim that the third-party
package has been run end to end on this host in this step.

## Platform APIs implemented

- **Grain lifecycle:** create, rename, trash, restore, permanent delete/purge,
  restart, app update (with `minUpgradableAppVersion` and pre-update backup),
  per-user package ownership and visibility, grain backup download/restore.
- **Sharing:** link sharing tokens (permissions, note, expiry, list/revoke),
  named account grants (`addGrant`, `listGrants`, `removeGrant`), permissions
  union and re-resolution, organization domain policy, guest/anonymous
  identities (no account conversion).
- **Identity/session:** `UserInfo` profile fields, `identityId = sha256(accountId)`
  (32 bytes), `SandstormApi.getIdentityId`, tab ids, `getSessionId`,
  `getSharedPermissions().subscribe` live permission updates, logout/session
  revocation.
- **Powerbox:** offer path (`SessionContext.offer`, `ServerEvents.offer`,
  `ExternalApi.pendingOffers`, `acceptOffer`: add/open/save/dismiss), request
  path (shell picker over keyring grains whose `ViewInfo.matchRequests` match,
  `ExternalApi.beginPowerboxRequest`, `SessionContext.claimRequest` with live
  permission re-check and tie membrane), platform network-capability request
  (`ExternalApi.beginNetworkCapabilityRequest`). Design note: `doc/powerbox.md`.
- **Capability lifecycle:** `openView` (attaches a saved view to the keyring),
  `close`, `save`/`restore` (`AppPersistent`), `drop`, `deleted` (deletes a
  grain's saved refs when no reference remains, including keyring open-views),
  `shareView` (mints a sharing token from the app's permissions minus
  `deniedPermissions`, revocable when the returned handle shuts down).
- **Scheduling/notifications:** `stayAwake` with ongoing notifications, `schedule`
  for one-shot/periodic jobs, `backgroundActivity`, `activity` activity feed,
  per-account email digest, `dismissNotification`, `ongoingNotifications`.
- **Email from apps:** `EmailSendPort` via `HackSessionContext` downcast:
  forced sender, Reply-To, Bcc envelope-only, MIME multipart/alternative +
  attachments, header-injection and size checks, per-grain rate limits, audit
  rows.
- **WebDAV:** `LOCK`, `UNLOCK`, `ACL`, `OPTIONS` added to existing
  `PROPFIND`/`PROPPATCH`/`MKCOL`/`COPY`/`MOVE`/`GET`/`PUT`/`DELETE`; LOCK/UNLOCK
  state is owned by the app, not the platform.
- **Network:** IP network capability (`IpNetwork`/`IpRemoteHost`/`TcpPort`)
  with per-grain connection rate/concurrency limits, policy re-checked per
  call, audit rows; denies loopback/link-local/multicast/unspecified/broadcast
  and the server's own addresses; private ranges only with
  `ALLOW_PRIVATE_NETWORK`; UDP is not proxied.
- **Organizations/admin:** `/admin` users, invites, apps, settings, SMTP test,
  organizations/branding, audit log; `AdminSession` capability with role
  re-checked per call.

## Known gaps and unimplemented surface

- `SessionContext.request` remains `Unimplemented`; apps use the powerbox claim
  path (`claimRequest`) instead. The shell's picker for a raw request works
  only for platform network-capability requests; generic `newRequestSession`
  and app-defined `powerboxApis` create-new sources are not implemented.
- `shareCap` returns the documented `Unimplemented` (see `doc/powerbox.md`);
  `shareView` is the implemented share surface.
- Powerbox candidates are keyring grains only; the identity persona in the
  picker answers with an explained empty result, and create-new is stubbed
  (`UiView.newRequestSession`).
- The powerbox claim does not attenuate a raw `UiView`'s `newSession` (no
  membrane exists for that path) and mints no `SturdyRef`; apps persist with
  `SandstormApi.save`.
- Cross-grain powerbox offers are refused until a provenance rule exists.
- `AccountGrainPermissions` counts root keyring entries; per-view rows from
  `openView` are not separately surfaced as second grain-list entries (the grain
  list joins `grains`).
- Capabilities already handed to an open capnp connection are not dropped when
  a stored sturdyRef is revoked; the connection keeps them until it closes
  (sessions/grants are re-checked on new sessions and through the tie membrane).
- Activity `users[].identity` mentions only resolve once an app is handed an
  `Identity` capability; nothing does today, so the owner and
  `backgroundActivity` paths work while direct identity mentions do not.
- A renamed grain's title is not visible to the app (matching upstream
  Sandstorm's open TODO).
- `getPublicId` is implemented (M6-02): it allocates a stable 22-character
  public id and the host `<publicId>.<root>` serves static files from the
  grain's `/var/www` (`sandbox/www`) after the owner publishes the grain.
  Serving is static only (no app process, no `WebSession` proxy); HTML is not
  parsed and scripts are blocked unless the owner enables them.
- API tokens are implemented (`M6-03a` management, `M6-03b` serving): a token
  is created on the shell's **API tokens** page with a grain or account-wide
  scope, a permission set, an optional expiry, and one delivery form — a
  host label (`<token>.<root>`) or `Authorization: Bearer <token>` on the root
  host. A grain token's stored permission set is the session authority; an
  account-wide token names its grain with `X-Tempest-Grain` and re-resolves the
  account's live grant. Token requests carry no cookies and cannot reach the
  shell's capnp API; `HackSessionContext.obsolete*` remain removal markers and
  `ApiSession` is still an unimplemented stub. Revoked, expired, wrong-form,
  disabled-account and trashed-grain requests all answer 403. See
  [Sharing](../sharing.md#api-tokens). Inbound email (`M6-04`) is not
  implemented. The signed app-index backend, the Market tab, and install-by-URL
  are implemented (`M6-01a`, `M6-01b`).
- Sandbox cgroup v2 resource limits are implemented (`M6-05a`), but disk
  quotas (`M6-05b`) and capnp connection memory limits (`M6-06`) are not yet
  implemented; see [Hardening](../hardening.md).
- LDAP/SAML login is not implemented (`M3-06` deferred); email, Google, and
  GitHub OAuth are available.

The compatibility matrix for release readiness is the five apps in the table
above; when you add or change an app-facing capability, update this page and the
parity/design notes in `doc/plan-steps/`.
