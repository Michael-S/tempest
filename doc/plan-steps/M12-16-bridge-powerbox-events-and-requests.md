# M12-16 - Add the powerbox events, offers and request bridge

Milestone: M12 - JavaScript web client migration
Plan item: M12.16
Depends on: M12-02, M12-04
Blocks: M12-17
Size: two days
Status: implemented

## Context

Powerbox has two directions:

- **Offers (grain -> shell).** A grain's `SessionContext.offer` registers an
  offer in `internal/server/main/powerbox.go` (`powerboxRegistries.addOffer`,
  `deliverOffer`). A shell connection subscribes with a `ServerEvents`
  capability (`ExternalApi.events`), and `deliverOffer` pushes
  `ServerEvents.offer` to every subscription matching account + user session
  (`powerboxEventSub`). `ExternalApi.pendingOffers` is the reload catch-up
  listing `powerboxRegistries.pendingOffers(accountID, sessionID)`; each offer
  has token, offering grain id, display title/verb/description and descriptor
  tag ids. `ExternalApi.acceptOffer(token, action)` consumes the offer
  (`takeOfferForShell`), releases its capability, and for `add`/`open`/`save`
  runs `attachView` after `AppPersistent.save`; `dismiss` just releases.
- **Requests (app iframe -> shell).** `Internal/browser/main/powerbox.go`
  validates an iframe `postMessage` (`{powerboxRequest:{query:[base64...],
  rpcId, saveLabel}}`) using `powerbox.OriginSubdomain` and the grain
  subdomain map, decodes the query with `powerbox.DecodeQuery`, matches
  candidates (`powerbox.WantsIpNetwork` for the platform network candidate;
  `powerbox.MatchQuery` against each keyring grain's cached
  `ViewInfo.matchRequests`), shows a picker, and calls
  `ExternalApi.beginPowerboxRequest(cap=controller, descriptor, grainId)` or
  `ExternalApi.beginNetworkCapabilityRequest(grainId, hosts)`. The server
  implementation (`powerbox.go`) registers a request in
  `powerboxRegistries.addRequest` bound to `(account, requesting grain,
  session)` and returns a single-use token the app claims with
  `claimRequest`. The reply to the iframe is `{rpcId, token}` or
  `{rpcId, error}` posted to the exact origin.
- `internal/common/powerbox` has `DecodeQuery`, `MatchQuery`,
  `WantsIpNetwork`, `OriginSubdomain`, `ParseHostList`,
  `OfferFromInfo`; these stay server-side in the bridge design (no capnp
  decoding in JS).

## Goal

The bridge provides an SSE event stream for offers, a pending-offers fetch,
offer resolution, candidate matching, and request-token minting for both a
picked grain and the platform IP network capability; all authorization and
registry rules match the capnp paths, and the JS shell never sends or parses
powerbox descriptor bytes.

## Requirements

R1. Add `internal/server/main/shell_bridge_powerbox.go` (all endpoints
   session-gated; non-GET endpoints require CSRF; guest sessions are valid):

   - `GET /shell/api/events` SSE (contract in `00-index.md`):
     * register a `ServerEvents` sink implementation whose `Offer` method
       converts the offered `external.OfferInfo` with `powerbox.OfferFromInfo`
       (or a snapshot helper) into the offer DTO below and delivers it to a
       buffered channel;
     * resolve the account from the session credential and subscribe with
       `s.powerbox.subscribe(accountID, session.IDKey(sess.SessionID), sink)`
       (the registry takes ownership of the sink); on exit unsubscribe and
       release;
     * write `Content-Type: text/event-stream`, `Cache-Control: no-cache`,
       `X-Accel-Buffering: no`; flush after every event; write
       `event: offer\ndata: <json>\n\n`; every 25 s write `: keepalive\n\n`;
       stop on `req.Context().Done()`; never log a token.
     * The offer DTO is:
       `{"token":"...","grainId":"...","title":"...","verbPhrase":"...",
       "description":"...","tags":["0x0000000000000000",...]}` — tags are
       lowercase `0x` 16-hex-digit strings (uint64 precision).

   - `GET /shell/api/powerbox/offers`: return
     `{"offers":[<offerDTO>...]}` from
     `s.powerbox.pendingOffers(accountID, sessionKey)` (oldest first), using
     the same DTO conversion.

   - `POST /shell/api/powerbox/offers/{token}/accept` body
     `{"action":"add"|"open"|"save"|"dismiss"}`: run the same code as
     `externalApiImpl.AcceptOffer` (extract a helper taking account id,
     session key, token, action and returning the attached view id bytes),
     release the offer on every outcome, keep `takeOfferForShell` binding
     (wrong session leaves the offer in place; unknown token -> 404 with the
     existing invalid-token message). Return 200 `{"viewId":"<base64url>"}`
     when a view id was produced, else `{}`. `save` attaches but returns no
     view id.

   - `POST /shell/api/powerbox/requests/match` body
     `{"query":["<entry>",...]}`: decode all entries with
     `powerbox.DecodeQuery` (malformed -> 400 `{"error":"malformed query"}`,
     no entries -> 200 `{"candidates":[]}`); for each decoded descriptor:
     `DecodeDescriptor`; if `WantsIpNetwork(desc)` add one network candidate
     `{grainId:"",title:"",network:true,queryIndex:i}` and stop scanning that
     query entry; otherwise iterate the caller's keyring views
     (`AccountKeyring(accountID).AllUiViews()`), read each grain's cached
     `GrainViewInfo`, encode its `MatchRequests` with
     `powerbox.EncodeDescriptor`, use `powerbox.MatchQuery` (one query entry
     vs the grain's provisions) and add `{grainId,title,network:false,
     queryIndex:i}` on a match (one candidate per grain, first matching
     query index). Sort candidates by title then grainId with network
     candidates included in the same sort (title empty sorts first, as the old
     `matchPowerboxCandidates` does with `sort.Slice` by Title then GrainID).
     Return `{"candidates":[...]}`. A grain with no cached ViewInfo matches
     nothing; a malformed cached descriptor is skipped (the old shell
     ignores decode errors per grain), while a malformed query entry is 400.

   - `POST /shell/api/powerbox/requests/begin` body
     `{"requestingGrainId":"...","pickedGrainId":"...",
     "query":["<entry>",...],"queryIndex":0}`: decode the query entries,
     validate `queryIndex` in range, take descriptor `query[i]`; then run the
     same logic as `BeginPowerboxRequest` with the picked grain resolved by id
     (not by a controller capability): validate non-empty ids and descriptor,
     resolve account, `lookupPermissions` for both requesting and picked grain
     (fail 403 if either is inaccessible), start the picked grain lazily with
     `s.currentGrainView(ctx, pickedGrain)`, and call
     `s.powerbox.addRequest(powerboxBindings{accountID, grainID:
     requestingGrain, sessionID: sessionKey}, []pb.PowerboxDescriptor{desc},
     capnp.Client(view))`; release the view on error. Return
     `{"token":"..."}` 200. Refusals use the existing messages (e.g. "you no
     longer have access to the requesting grain").

   - `POST /shell/api/powerbox/requests/network` body
     `{"requestingGrainId":"...","hosts":["..."]}`: run the same logic as
     `BeginNetworkCapabilityRequest` (`newIPHostAllowlist`, `lookupPermissions`
     on the requesting grain, `checkWithPolicy` with `dialTimeout`,
     `ipNetworkImpl`, `addRequest` with `sessionID`), releasing the capability
     on error; return `{"token":"..."}`.

R2. Extract shared logic from `externalApiImpl.AcceptOffer`,
`ExternalApi.BeginPowerboxRequest`/`BeginNetworkCapabilityRequest` where
possible; the capnp methods and bridge handlers must share the registry and
resource-release behavior. Do not change the capnp schema or existing
`ServerEvents` semantics.

R3. Tests in `internal/server/main/shell_bridge_powerbox_test.go` (reuse
   `powerbox_test.go`/`powerbox_request_test.go` fixtures like
   `registerTestRequest`, fake offer registrations, `newClaimSession`):
   - `TestShellPendingOffers` (DTO fields, order, account/session isolation);
   - `TestShellAcceptOffer` (add/open/save/dismiss, viewId, wrong session
     leaves the offer, unknown token 404, token not logged);
   - `TestShellEventStream`: an offer delivered to a subscribed shell arrives
     as an `event: offer` SSE frame with the right JSON (use a short-lived
     request context; if direct SSE testing is awkward, test the sink + a
     registry subscribe through the real handler with `httptest.Server`);
   - `TestShellPowerboxMatch` (network candidate, grain matches by cached
     matchRequests, empty/malformed query, sorted order);
   - `TestShellPowerboxBegin` (mints token, claimable via `claimRequest` with
     the requesting grain's session, refused for inaccessible grain or bad
     queryIndex/descriptor);
   - `TestShellPowerboxNetwork` (valid host list mints token, policy refusal
     for loopback/private host, empty hosts refused).

R4. Document endpoints in `doc/develop/shell-bridge.md`.

## Design

The JS client treats powerbox descriptors as opaque strings: it forwards the
app's query entries to `/requests/match` and `/requests/begin`, and receives
candidate metadata/tokens. All capnp decoding and matching stays in Go using
`internal/common/powerbox`, which is already unit-tested. Offers reuse the
existing registry subscription mechanism by adapting it with an SSE sink
implementing `ServerEvents`; `deliverOffer` already matches account+session
and handles the capability reference counting. This avoids adding a second
event bus and keeps `pendingOffers` as the reconnect catch-up.

Request tokens are bearer credentials claimable only by the requesting grain's
session (existing `SessionContext.claimRequest` enforcement). The bridge does
not return a descriptor or capability to JS, only the token string to post back
to the requesting iframe.

## Steps

1. Add the SSE endpoint and the pot/pending/accept endpoints; add tests.
2. Add the match/begin/network endpoints; add tests.
3. Add the doc section.
4. Run the Definition of done, commit on
   `step/M12-16-bridge-powerbox`, flip the index row, merge to `main`.

## Tests

Named in R3: `TestShellPendingOffers`, `TestShellAcceptOffer`,
`TestShellEventStream`, `TestShellPowerboxMatch`, `TestShellPowerboxBegin`,
`TestShellPowerboxNetwork`.

## Definition of done

- `go test ./internal/server/main -run 'TestShell(PendingOffers|AcceptOffer|EventStream|PowerboxMatch|PowerboxBegin|PowerboxNetwork)' -count=1` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Commit `M12-16: add shell bridge powerbox events, offers and request endpoints`
  on branch `step/M12-16-bridge-powerbox`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- Offer/request tokens are bearer secrets: never log them, never include them
  in an error message or metric label, and never accept an offer for the wrong
  user session (`takeOfferForShell` leaves the row in place).
- `powerboxRegistries.subscribe` takes ownership of the sink and
  `unsubscribe` releases it; do not double-release or leak the subscription on
  a disconnected SSE client. The SSE handler must not write from the delivery
  goroutine directly (channel to handler).
- SSE behind a buffering proxy needs `X-Accel-Buffering: no` and a flush after
  each frame; missing flush makes offers appear only when the stream closes.
- Tag ids are uint64; use lowercase `0x%016x`, not a JSON number. Test a value
  above 2^53.
- `BeginPowerboxRequest` on the capnp path recovered the picked grain from a
  controller capability; the bridge takes an id. Re-check that the caller has
  live access to *both* grains and that the picked grain really is in the
  caller's keyring; do not trust the id alone. (Requesting grain's permission
  is also checked by `claimRequest` later.)
- The network path validates hosts with the policy at approval time *and* the
  capability re-checks per call; keep `checkWithPolicy` and
  `newIPHostAllowlist`; do not skip the policy because the UI disables an
  empty field.
- `AddRequest` takes ownership of the capability only on success; release the
  view/ip network client on an error path or it leaks.

## Implementation notes

Implemented on `step/M12-16-bridge-powerbox`. No database schema change, so no
legacy-import parity mapping.

- **Files.** New `internal/server/main/shell_bridge_powerbox.go` (all six
  endpoints and the SSE sink) and
  `internal/server/main/shell_bridge_powerbox_test.go`; routes registered in
  `shell_bridge.go`'s `registerShellBridge`; shared helpers extracted in
  `powerbox.go`: `resolveShellOffer` (used by `ExternalApi.acceptOffer` and
  the accept endpoint), `beginPowerboxRequestForGrain` (used by
  `ExternalApi.beginPowerboxRequest` and `/requests/begin`),
  `beginNetworkCapabilityRequestForGrain` (used by
  `ExternalApi.beginNetworkCapabilityRequest` and `/requests/network`).
- **DTOs and matching.** `offerDTO` is `{token,grainId,title,verbPhrase,
  description,tags}` with tags formatted `fmt.Sprintf("0x%016x", id)` and an
  empty tags array (never null). Pending offers are built from the registry's
  `offerSnapshot` (the SSE sink converts the pushed `OfferInfo` with
  `powerbox.OfferFromInfo`); both go through one DTO conversion. `/requests/
  match` decodes query entries with `powerbox.DecodeQuery`, re-encodes the
  grain's cached `matchRequests` with `powerbox.EncodeDescriptor`, calls
  `powerbox.MatchQuery` per query entry, adds at most one network candidate,
  and sorts by title then grainId (`sort.Slice`, network candidate's empty
  title first). A grain with no cached ViewInfo matches nothing; a malformed
  cached descriptor (or one that fails to re-encode) is skipped. A malformed
  query entry is 400 `{"error":"malformed query"}`; an empty query is
  `{"candidates":[]}`.
- **Accept.** `resolveShellOffer` validates the action before consuming the
  token, then calls `takeOfferForShell`, defers `entry.release()`, runs
  `AppPersistent.save` and `attachView` (for add/open/save) and returns the
  view id only for `add`/`open`. The bridge response is
  `{"viewId":"<unpadded base64url>"}` or `{}`. Wrong account/session and
  unknown tokens both answer 404 with `ErrPowerboxTokenInvalid`'s message and
  leave the registration in place; malformed body or unknown action is 400;
  an unexpected error is logged generically and 500.
- **Begin and network.** `/requests/begin` validates `queryIndex` before
  indexing (`400 queryIndex is out of range`), decodes the picked descriptor
  with `powerbox.DecodeDescriptor`, and calls the shared helper, which checks
  live access to both grains with `lookupPermissions` (403 with the capnp
  path's messages), starts the picked grain lazily with
  `s.currentGrainView`, and registers it with `addRequest` (releasing the
  view on error). `/requests/network` calls the shared network helper, which
  validates hosts with `newIPHostAllowlist` and `checkWithPolicy` inside
  `powerboxValidationError` (400 with the reason), checks the requesting
  grain's access (403), builds `ipNetworkImpl` and registers it with
  `addRequest` (releasing the client on error). Capnp validation/policy errors
  and bridge validation errors share the same messages (the capnp path throws
  them, the bridge maps them to statuses).
- **SSE.** `handleShellEvents` sets `Content-Type: text/event-stream`,
  `Cache-Control: no-cache`, `X-Accel-Buffering: no`, subscribes a
  `shellPowerboxEventSink` (an `external.ServerEvents` server) through
  `s.powerbox.subscribe(accountID, session.IDKey(sess.SessionID), events)`,
  defers `unsubscribe` (which releases the sink), flushes headers and every
  frame, writes `event: offer\ndata: <json>\n\n` on offers and
  `: keepalive\n\n` every 25 s, and returns on `req.Context().Done()` or a
  write error. The sink's `Offer` method converts with
  `powerbox.OfferFromInfo` and does a non-blocking channel send to a
  32-entry buffer; a full buffer drops the push (the reconnect catch-up is
  `GET /shell/api/powerbox/offers`). The response body is written only by the
  handler goroutine.
- **Token redaction.** `requireShellSession`'s debug logs previously logged
  `req.URL` (the path names the offer token for `/offers/{token}/accept`);
  they now log `shellBridgeLogPath(req.URL.Path)`, which replaces the token
  segment with `{token}`. Neither the handlers nor the helpers log a token.
- **Deviations / choices.**
  1. The shared accept helper validates `action` before `takeOfferForShell`,
     so the capnp `acceptOffer` path now also leaves the offer in place for an
     unknown action instead of consuming it (the step's own "release the offer
     on every outcome" still holds for every valid action).
  2. `/requests/begin` verifies the picked grain with `lookupPermissions`
     (the same predicate the capnp path uses, which resolves owners, keyring
     entries and named grants), not a keyring-only query; `/requests/match`
     lists the same visibility through `AllUiViews`, so the UI's candidate
     set and the begin check agree.
  3. Bridge status mapping: validation and IP-policy refusals are 400,
     access refusals 403, unknown/expired/wrong-session offer tokens 404,
     malformed query 400. The policy refusal message is echoed (it names the
     host the user typed); unexpected errors are logged and reported
     generically.
- **Tests.** `shell_bridge_powerbox_test.go` has `TestShellPendingOffers`,
  `TestShellAcceptOffer`, `TestShellEventStream` (real `httptest.Server` SSE
  read), `TestShellPowerboxMatch`, `TestShellPowerboxBegin` (claim through
  `newClaimSession`/`callClaimRequest`) and `TestShellPowerboxNetwork`.
  RED proven by six compiling mutations (pending session filter, offer
  `release` removal, SSE send disabled, candidate sort reversed,
  `queryIndex` guard disabled, network policy check disabled), each failing
  the expected named test. The manual browser/world checks were not run (no
  installed launcher/browser); the bridge seams are test-covered.
- **Verification.** Named DoD tests pass, `make build` passes,
  `./scripts/doc-check.sh` passes (67 commands, 301 references). The full
  `./scripts/run-tests.sh -count=1` run hit the since-fixed
  `TestConnectProxiesBytes` `TempDir RemoveAll cleanup: directory not empty`
  flake (documented in M5-05b/M6-01b/M7-04/M10-03/M10-09/M12-02/M12-03), which
  passes standalone; no other test failed.
- `M12-17` has since been implemented; `M12-18` has since been implemented;
  `M12-19a` and `M12-19b` have since been implemented; `M12-21` and `M12-22`
  followed and closed the M12 plan.
