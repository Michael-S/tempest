# Powerbox design

Status: implemented foundation (M4-04a), offer path (M4-04b), request path
(M4-04c) and the platform's own `IpNetwork` source (M4-09b, below). The request
sections describe shipped code.

The powerbox is the platform's capability-introduction service. An app either
*offers* a capability to the user ("here is a document, do something with it")
or *requests* one ("open a file"). The user picks in the shell; the app never
sees a capability it was not granted.

## Two flows

Request: the app posts a query to the shell; the shell lists the user's
capabilities that can satisfy it (their keyring, plus "create new" options from
installed apps); the user picks one; the app exchanges a one-time token for the
capability with `SessionContext.claimRequest`.

Offer: the app calls `SessionContext.offer` with a capability, a descriptor and
display info; the server pushes the offer to the user's shell; the user
accepts (adding it to the grain list, opening it, or saving it) or dismisses
it; every path releases the server-side registration.

The server never talks to the app iframe. All app/shell traffic is
`postMessage`; the shell is the trusted relay and the server only trusts its
own databases, session cookies and registries.

## Tokens

Both flows use opaque bearer tokens minted with `tokenutil.Gen128Base64()`:
16 cryptographically random bytes, base64url without padding (22 characters).
They are URL-safe by construction, so the app can pass a request token through
`encodeURIComponent` unchanged (the schema promises this).

- A token is a bearer secret. It is never written to a log, never written to
  the database, and never echoed in an error message. Registry lookup failures
  report "this powerbox request has expired or was already used" regardless of
  whether the token was unknown, expired, replayed, or bound to someone else:
  distinguishing those cases tells an attacker which guess was close.
- Registry keys are the tokens themselves, and the registries are in memory
  only. A server restart invalidates every outstanding token, which is
  acceptable because tokens live ten minutes and the shell can re-begin a
  request. When a later part persists a powerbox grant, it stores
  `tokenutil.HashToken` output, never the token.
- Ten-minute lifetime for both kinds. Request tokens are single use; offer
  tokens are single use too (accept or dismiss removes the entry). A lookup
  whose bindings do not match is refused without consuming the entry, so a
  guessed token cannot cancel the offer or request its owner is still using;
  only expiry removes an entry nobody was entitled to. Expiry is checked both
  on access and by a sweeper, so an abandoned entry releases its capability
  within a minute of expiry even if nobody touches it again.

## Registries

`internal/server/main/powerbox.go` owns two registries, one per server:

```go
type offerEntry struct {
    bindings   powerboxBindings  // {accountID, grainID, sessionID}
    perms      []bool            // requiredPermissions from the offering session
    descriptor powerbox.PowerboxDescriptor (copied into its own message)
    display    powerbox.PowerboxDisplayInfo (copied)
    cap        capnp.Client
    expires    time.Time
}
```

The token is not a field: it is the map key, so a lookup never has to scan
entries. `requestEntry` is the same shape minus display info and permissions,
with the capability to be delivered and the query the shell matched. Entries are
looked up by token under one mutex; the binding check is `(accountID, grainID,
sessionID)` and all three must match the claiming session.

Cap'n Proto structs point into the message that delivered them, so an entry
stores a *copy* of its descriptor and display info in a message the registry
owns. Holding the caller's message would be a use-after-free.

Every removal path (claim, accept, dismiss, expiry, server shutdown) takes the
entry out of the map and calls `cap.Release()`. A forgotten release keeps the
capability's container alive. `sweepLocked(now)` is the single expiry
implementation: lookups call it before reading, and a goroutine calls it once a
minute through `sweep()`, so tests and single-threaded users see expiry
immediately.

## Cap'n Proto surface

`capnp/external.capnp` gains, append-only:

- `ExternalApi.events @3 (events :ServerEvents)` – the shell passes a
  capability that implements `ServerEvents`; the server pushes offers to it
  (part b). The direction is caller-passes-capability, not
  `-> (events :ServerEvents)`: a capability returned to the caller cannot also
  be called by the server, so a push has to travel over a capability the shell
  owns. `M4-04a` declared the return-value form and shipped it as an
  `Unimplemented` stub; part b changed the parameter list, which is safe
  because nothing had ever been serialized under it and no ordinal moved.
- `ExternalApi.acceptOffer @4 (token :Text, action :Text) -> (viewId :Data)` –
  part b.
- `ExternalApi.beginPowerboxRequest @5 (cap :Capability, descriptor :
  Powerbox.PowerboxDescriptor, grainId :Text) -> (token :Text)` – part c. The
  shell passes the selected capability, the query descriptor it matched, and
  the grain whose iframe asked; the server returns a request token bound to the
  caller's account, that grain, and the caller's session.
- `ExternalApi.pendingOffers @6 () -> (offers :List(OfferInfo))` – the catch-up
  path for a shell reload (part b). A push that happened while no shell was
  subscribed cannot be replayed, so the shell calls this once per page load.
- `ServerEvents.offer @0 (offer :OfferInfo)` and
  `OfferInfo{token, grainId, title, verbPhrase, description, tags}`. `title`,
  `verbPhrase` and `description` are `Util.LocalizedText`, like every other
  user-facing string on the shell API; `tags` is the descriptor's tag list, so
  the shell can render the offer without re-encoding the descriptor. `grainId`
  is the offering grain, which is what "open in new tab" opens.

The app-facing methods are already declared in `capnp/grain.capnp`
(`SessionContext.offer @2`, `request @3`, `claimRequest @7`). `request @3`
stays unimplemented with a message naming `claimRequest`, as in Sandstorm:
its direct form cannot carry a token and would be a half-working path.

## Descriptor matching

A `PowerboxDescriptor` is a conjunction of tags; a query descriptor matches a
provision descriptor when **every query tag matches at least one provision
tag**. `powerbox.DescriptorMatches(query, candidate)` implements exactly this
boolean. It deliberately ignores `quality`: quality orders and filters the
*list of candidates* in the picker, but it does not change whether a pair
matches, so a table-driven test can assert the pairing rule on its own.

Tag matching: same `id`, and the `value` pointers match:

- a null query value is a wildcard and matches any provision value;
- a non-null query value against a null provision value does not match;
- pointers of different kinds (struct vs list vs capability) do not match;
- two structs match when their data sections agree word for word (a missing
  trailing word reads as zero) and their pointer fields match recursively;
- lists of non-struct elements match exactly, element for element, in order;
- lists of structs are sets: every query element must match some provision
  element, and order is irrelevant.

Values are canonicalised before comparison. A struct value is compared with
`capnp.Canonicalize`-style recursive field comparison (data words then pointer
fields) rather than with raw bytes, because a struct's padding bytes are not
part of its value. Primitive lists are compared through their canonical
encoding; struct lists are compared element by element so the set rule applies
at any depth.

Capability-valued tags never match a different non-null capability: capability
ids are only meaningful inside one connection, so treating them as equal would
be a guess. Two null capability values match as the null wildcard.

## iframe message schema

The app posts to `window.parent` and the shell replies to the exact origin of
the iframe that sent the message. **The shell never calls
`postMessage(..., "*")`**; the grain iframe is a different origin and `"*"`
would hand a live token to whatever page happens to be there.

Request (app → shell):

```json
{"powerboxRequest": {
   "rpcId": "abc",
   "query": ["<base64 packed PowerboxDescriptor>"],
   "saveLabel": {"defaultText": "Linked grain"}
}}
```

Response (shell → app iframe, exact origin):

```json
{"powerboxResponse": {"rpcId": "abc", "token": "<request token>"}}
{"powerboxError":    {"rpcId": "abc", "message": "..."}}
```

The query is the canonical `List(PowerboxDescriptor)` encoding — capnp-packed,
then base64 — that Sandstorm's reference tooling emits for a powerbox query.
The shell validates `event.origin` against the
iframe's registered grain origin (`https://ui-<grainID>.<rootDomain>`) before
acting on any field; `event.source` is checked as a second signal but is not
sufficient on its own. Anything else is ignored, not answered.

Offer dialog (shell → server) uses the capnp surface, not postMessage: the
offer originates in the app's `SessionContext.offer` call, and the shell learns
of it through `ServerEvents.offer`.

## Picker capability sources

In order:

1. The user's keyring: every grain and view they hold, filtered by
   `DescriptorMatches`. A pick attaches the offered view to the keyring for the
   requesting grain (the same `AddView` path `openView` uses).
2. The platform's own `IpNetwork` (M4-09b, below): offered when the query asks
   for that interface, with a host allowlist the user types. The server serves
   the capability, so the pick names a host list rather than a capability.
3. Identity capabilities (e.g. "my email address"), when `Identity` exposes
   them. Not implemented for release 1; the picker reports that no identity
   capabilities are available.
4. "Create new" options: installed packages whose app can satisfy the query.
   A grain advertises what it can satisfy in `UiView.ViewInfo.matchRequests`,
   which filters these options; a grain with no `matchRequests` cannot fulfil
   anything.

The picker shows the best matches first using `quality`, but quality never
removes a candidate that matches.

## Failure modes

- Unknown, expired, replayed or wrongly bound token: one message, no
  distinction, no token in it.
- Wrong origin on a `postMessage`: ignore silently; do not echo the rpcId.
- Shell reload: the `ServerEvents` subscription dies with its connection;
  pending offers are fetched with `pendingOffers` on the next load (part b).
  The shell merges pushes and the fetched list by token, so a race between the
  two still shows one dialog.
- Capability revoked between offer and accept: accepting re-resolves the
  grant; a revoked capability is not attached to the keyring.
- App crashes or the grain is stopped while an entry is live: expiry releases
  the reference; an accept on a disconnected capability fails at call time.
- Guest identities may receive capabilities through links, but may not mint
  sharing links (`M2-05`); powerbox paths apply the same account rules as the
  rest of the platform.
- Token collision: 128 bits make one negligible; if a duplicate ever appears,
  mint again rather than overwrite.

## Offer path (M4-04b)

An offer exists only as its registry entry plus the capability the registry
holds. Three properties follow from that:

- **Delivery is best effort; the entry is the offer.** `SessionContext.offer`
  registers first and returns to the app, then a goroutine pushes
  `ServerEvents.offer` to every shell connection subscribed under the offering
  user session. A push that fails, or that happens while no shell is connected,
  changes nothing: `pendingOffers` lists the entry for ten minutes.
- **A subscription is per connection, and the registry holds the reference.**
  A capability served by this process never sees its own last reference go
  away, so the `Shutdown` hook cannot be the cleanup path. `server.go` creates
  a `connSubs` tracker per `_capnp-api` connection and calls `close()` when
  that connection ends; that is what releases the sink and removes the entry.
- **Acceptance is bound to account and user session, not grain.** The shell's
  connection carries no grain id, so `acceptOffer` matches the caller's account
  and session against the entry and takes the grain from the entry itself. A
  mismatch leaves the registration in place, so a guessed token cannot cancel
  the offer its owner is looking at; the rightful session can still accept it.

Actions are `add`, `open`, `save` and `dismiss`. `add` and `open` both attach
the offered view to the caller's keyring through the same helper
`SessionContext.openView` uses (`attachView`), require the grain to have saved
the object (the id comes from `AppPersistent.save`), and return the keyring id;
`open` additionally navigates the shell to the offering grain. `save` attaches
it too and returns no id: it is "keep it for later", and a plain keyring entry
is the only saved state the platform has, so it stays visible and revocable
rather than becoming an invisible row. `dismiss` only releases. Every outcome
releases the registration and its capability.

An offer of a view that belongs to a *different* grain than the offering one is
refused with the same "has not been saved by the grain" message as an unsaved
view: part b derives the owning grain from the offering session, and provenance
for cross-grain offers needs a rule it does not have. The same applies to an
offer whose capability does not implement `AppPersistent.save`.

## shareCap and shareView (M4-05)

`SandstormApi.shareCap` remains unsupported on purpose. A correct implementation
is a capability membrane: every call through the returned capability must be
re-exported, permissions checked per method, and revocation propagated to every
holder. That is a large sub-project, and almost no app in the compatibility
matrix uses it. The method therefore returns a *documented* refusal rather than
a fake capability:

```
exc.New(exc.Unimplemented, "SandstormApi.shareCap",
    "shareCap is not supported; use SessionContext.offer or shareView")
```

An app that needs to hand a capability to another user should use
`SessionContext.offer` (the powerbox, above), which the user accepts in the
shell and which attaches to their keyring with the platform's own
authorization. An app that needs to share its own grain should use `shareView`.

`SandstormApi.shareView` is implemented without a membrane, which is what
`grain.capnp`'s design note calls for: permissions are enforced when a
recipient opens a session (`UiView.newSession`), and a filtering wrapper around
the view would enforce nothing because the app can always hand out the original
capability. The method mints an ordinary sharing token for the grain (the same
`NewSharingToken` row the shell's sharing UI writes, subject to the same org
policy), grants every permission the view advertises minus the view's own
`deniedPermissions`, and returns

- `sharedView`: the identical `UiView` capability the app passed in, and
- `link`: an in-memory `ViewSharingLink` that answers `getRoleAssignment`
  (`allAccess`, or `none` with the denied bits when the view is a sub-view) and
  `getPetname` (the view's `appTitle`, else the grain title).

Dropping the link's last reference revokes the token, matching the schema's
"the share is automatically revoked if `link` is discarded": the `Shutdown` hook
deletes the `sturdyRefs` row. The link is not persistent, and a server restart
leaves any token already handed out in place (the owner's sharing UI lists and
revokes tokens).

## Email from apps (M4-07)

An app that wants to send mail does **not** go through the powerbox in release
1. `capnp/hack-session.capnp` defines `HackSessionContext`, which extends
`Grain.SessionContext` and `Email.EmailSendPort`; every web session's
`SessionContext` is served as that interface (`server.getWebSession`), so an app
downcasts the context it was handed and calls `send()`:

```
sessionContext.castAs(EmailSendPort).send(message)
```

This is deliberate, not an oversight. The powerbox's manifest route cannot
express "this app wants an `EmailSendPort`": `capnp/package.capnp`'s
`PowerboxApi` describes an HTTP API the app *exports* to other apps, and a
`PowerboxDescriptor` query is answered by the user's keyring and identity
sources, not by a platform-provided mail port. Upstream Sandstorm does the same
thing (the interface is marked "pre-deprecated ... once the Powerbox is
available"), and it is the shape real apps were built against. If a later step
adds an email port to the picker as a capability source, it can layer on top of
this without changing `sessionCtxImpl.Send`.

The limits are enforced at the port, because there is no per-grain grant:
`From` is always the server's `SMTP_USERNAME` (the app's requested name becomes
its display name and its requested address only a `Reply-To`), volume is capped
at 20 messages per minute and 100 per hour per grain with in-memory counters,
every delivered message writes one `email.send` audit row (grain, account,
recipient count, truncated subject, never the body), and the message shape is
restricted (no CR/LF in any app-supplied header value, 5 MiB per attachment,
10 MiB per message). An unconfigured relay answers "email is not configured on
this server".

`hintAddress` is accepted and discarded, and the schema's `obsolete*` methods
answer `Unimplemented` with the step that owns them; they exist only because
the session context must implement the whole `HackSessionContext` interface.
`getPublicId` is implemented by M6-02: it allocates the grain's public id and
the public host serves `/var/www` (static files only); see
`doc/develop/api-compat.md`.

## IP network from the picker (M4-09b)

An app that needs the internet asks for an `IpNetwork`
(`capnp/ip.capnp`) the same way it asks for anything else: a `postMessage` query
whose descriptor has a tag whose id is `IpNetwork`'s interface id
(`0xa982576b7a2a2040`). Sandboxes have no route off the box, so this is the only
way out.

The picker answers it from a source that is not a grain. For a query that asks
for `IpNetwork` (every tag in the descriptor names that interface;
`powerbox.WantsIpNetwork`), the shell adds one candidate, "this server's
network", with a host field. The user types the hosts the app may reach (one
name or IP literal per entry, separated by commas or spaces) and presses Grant;
the Grant button is disabled while the field is empty. There is no prefill: the
`IpNetwork.PowerboxTag` value has an `encryption` field only, so a query cannot
carry its own host list.

Granting cannot use `beginPowerboxRequest`: that method carries the capability
the user picked, and the shell never holds a host-implemented `IpNetwork` to
pass. So `ExternalApi.beginNetworkCapabilityRequest @8 (grainId, hosts) ->
(token)` names the requesting grain and the approved hosts, and the server
serves the capability itself. The token is an ordinary request token: bound to
the caller's account, grain and session, ten minutes, single use, exchanged with
`SessionContext.claimRequest`, and wrapped in M4-02a's tie membrane so losing
the grain grant revokes it.

At approval time the server refuses an empty host list, more than 32 entries, a
syntactically invalid entry, a caller who no longer holds the grain, and any
host M4-09a's policy denies — loopback, link-local, multicast, the server's own
addresses, and private ranges unless `ALLOW_PRIVATE_NETWORK` is on. Names are
resolved at approval so an unusable host fails there rather than on every later
call. The capability then re-runs the policy on **every** call, because DNS can
change between approval and use:

- `getRemoteHostByName(name)` — the name must be one the user approved;
- `getRemoteHost(IpAddress)` — the literal must itself be approved (an address
  cannot be mapped back to a name, so a name grant does not imply its
  addresses);
- `IpRemoteHost.getTcpPort(port)` — port 0 is refused; `getUdpPort` answers
  `Unimplemented` (release 1 proxies TCP only);
- `TcpPort.connect(downstream)` — dials one policy-checked address, never the
  hostname, and wires the socket to the app's byte-stream pair. 100 connections
  a minute and 20 open at once per grain; exceeding either returns `Failed`.

Every attempt writes one `network.connect` audit row against the grain: the
reason on failure (including a limit refusal, which never dials), and on close
the resolved address, up/down byte counts and duration. A connection that never
closes is finished at server shutdown so its row is written. The capability is
not persistable (no `AppPersistent`), and `IpInterface` — inbound listeners — is
not served at all.

## Grain settings: offered and saved capabilities (M8-02)

The grain settings page (`#/grain-settings/<id>`, reachable from the open-grain
menu's **Settings** item) shows two lists for the grain's owner or an admin:

- **Offered capabilities.** The shell calls
  `UiView.Controller.listCapabilities @14`; the server decodes the grain's
  cached `ViewInfo.matchRequests` (the same cache the request picker matches
  against) with `powerbox.OfferedFromDescriptors`. Descriptors whose quality is
  `unacceptable` are omitted. Each tag is summarized by its hex id and, when
  Tempest knows the interface type id, its name (`ApiSession`, `IpNetwork`);
  an `ApiSession` tag's value is decoded as `ApiSession.PowerboxTag`
  (`canonicalUrl`, `authentication`, `oauthScopes`). Tag values are arbitrary
  app-supplied `AnyPointer`s: only those known fields are copied into the
  response, and a value that cannot be decoded is shown with an "unreadable"
  note instead of being dropped or passed through. A missing or corrupt
  `cachedViewInfo` produces an empty offered list, not an error.
- **Saved capabilities.** The server lists the grain's own `sturdyRefs` rows
  (`ownerType='grain'`, `GrainSavedCapabilities`) with a token **hash
  prefix**, label, kind, creation time and provider grain id. The label is
  folded to one line and capped at 200 bytes. Kinds are `grainObject` (a
  canonical app object saved through `SandstormApi.save`; any row with an
  object id), `grainView` (a row pointing at a grain with no object id), and
  `unknown`. Rows belonging to a user's keyring (`ownerType='userkeyring'`, the
  open views written by `openView`) are never listed here: they are the user's,
  not the grain's. No full token and no object id is sent to the browser.

Each saved row has a **Revoke** button. The shell asks for confirmation in an
in-shell modal (a `viewModal`, so it gets the shared focus trap and Escape
handling), then calls `UiView.Controller.revokeCapability @15` with the 8-byte
hash prefix.

Revocation semantics, in `RevokeCapability`:

- The prefix must resolve to **exactly one** `ownerType='grain'` row scoped to
  this grain. Two or more matches are refused with a clear message rather than
  revoking the wrong row; no match is an idempotent success ("already gone").
  Another grain's rows (and every keyring row) are unreachable by construction.
- The row is deleted in a transaction that also writes a `capability.revoke`
  audit row (target = grain id; detail = hash prefix and folded label, never a
  token). A trashed grain is refused with `ErrGrainTrashed`, like the other
  write actions.
- After commit the server calls `MainView.drop` **only when**
  `CountRefsToObject` (which counts keyring open views as well as grain refs)
  reaches zero, and only if the grain is running. This is M4-03b's
  last-reference rule; the call runs outside the transaction and is advisory.
- The app's object and its data are not deleted. Revocation removes only the
  stored reference.

Known gap, unchanged from M4-03b: a capnp connection that is **already open**
keeps capabilities it was handed until it closes. Revocation stops future
restores of the saved reference; it does not reach into a live session.

## Non-goals for M4-04a

No delivery to the shell, no `SessionContext` methods, no picker UI, no
database rows, and no user-visible change. This part ships the design, the
schema, the registries and the matcher; parts b and c consume them.
