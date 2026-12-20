# M12-17 - Build the JS powerbox offer dialog, request picker and postMessage protocol

Milestone: M12 - JavaScript web client migration
Plan item: M12.17
Depends on: M12-03, M12-06, M12-16
Blocks: M12-20
Size: one to two days
Status: planned

## Context

M12-16 provides:
`GET /shell/api/events` (SSE `event: offer`), `GET /shell/api/powerbox/offers`,
`POST /shell/api/powerbox/offers/{token}/accept`,
`POST /shell/api/powerbox/requests/match`,
`POST /shell/api/powerbox/requests/begin`,
`POST /shell/api/powerbox/requests/network`.
M12-06 provides grain open tabs/iframes and the subdomain -> grain mapping;
M12-03 provides the modal focus trap and global Escape handler.

The Go shell's client-side powerbox code is:

- `internal/browser/main/offer.go`: `eventSink` receives offers, `eventSink`
  converts with `powerbox.OfferFromInfo`; `loadPendingOffers` fetches on load
  and merges by token with pushed offers; `messages_powerbox.go`:
  `OfferReceived`/`OffersLoaded` merge by token, `AcceptOffer` calls
  `ExternalApi.acceptOffer`, `OfferResolved` removes the offer regardless of
  outcome; `add`/`save` resync grains, `open` navigates to
  `#/grain/<grainId>`.
- `internal/browser/main/view_dialogs.go`: `viewOfferDialog` shows the oldest
  offer as a modal with title (offer title, else grain title, else
  `offer.default_title`), optional verb phrase/description, buttons
  `.offer-dialog__add` (`offer.add`, action `add`), `.offer-dialog__open`
  (`offer.open`, action `open`) only when `grainId != ""`,
  `.offer-dialog__save` (`offer.save`), `.offer-dialog__dismiss`
  (`common.dismiss`); close button `.close-button` aria-label
  `offer.dismiss_close`. No autofocus (the iframe owns focus).
- `internal/browser/main/powerbox.go`:
  * `powerboxMessageListener` forwards every `window` `message` event into the
    app loop;
  * `powerboxRequestFromEvent` accepts only a plain-object `data.powerboxRequest`,
    validates `event.origin` with `powerbox.OriginSubdomain(origin,
    ServerAddr.Host, ServerAddr.TLS)` and a known grain subdomain
    (`grain.Subdomain == subdomain`), requires `event.source` object,
    `rpcId` string/number, reads `saveLabel.defaultText`, reads `query` as an
    array of strings; malformed query replies `powerbox.malformed_query` and
    rejects; returns a request;
  * `PowerboxRequestReceived` rejects empty query (`powerbox.no_capability_kind`),
    rejects when a request is already on screen (`powerbox.busy`) by replying
    an error, otherwise matches candidates (network via `WantsIpNetwork`;
    keyring grains via `MatchQuery` on `ViewInfo.matchRequests`, sorted by
    title then grainId), opens the picker;
  * `PowerboxSelectRequest` calls `beginPowerboxRequest` with the picked
    grain's controller and query descriptor, replies `{rpcId, token}` on
    success or `{rpcId, error: <message>}` on failure;
  * `PowerboxGrantNetworkRequest` parses hosts with `powerbox.ParseHostList`,
    refuses empty (`powerbox.no_hosts`), calls
    `beginNetworkCapabilityRequest`, replies token/error;
  * `PowerboxCancelRequest` clears the request and replies
    `{rpcId, error: powerbox.cancelled}`;
  * replies use `source.postMessage(reply, origin)` with the exact validated
    origin, never `"*"`;
  * `viewPowerboxRequestDialog`/`viewNetworkCandidate` markup: modal with
    heading `powerbox.select_capability`,
    `.powerbox-request__from` (`share.requesting_capability` with requesting
    grain title), error/empty/`powerbox.no_candidates`, candidate buttons
    `.powerbox-request__pick`, network candidate
    `.powerbox-request__candidate--network` with title/explain, input
    `.powerbox-request__hosts` name `hosts` placeholder
    `powerbox.network_placeholder`, Grant button
    `.powerbox-request__grant` labelled `powerbox.grant_network` disabled
    when parsed hosts empty, Cancel `.powerbox-request__cancel`
    (`common.cancel`), close button `.close-button` aria-label
    `powerbox.cancel_request`; no autofocus.

## Goal

With `WEBUI_SHELL=js`, the shell subscribes to offers via SSE, fetches
pending offers on load, shows one offer modal at a time with add/open/save/
dismiss actions, validates app iframe `postMessage` powerbox requests, shows
the picker (grain candidates and the network candidate with host field),
mints request tokens through the bridge, and replies to the exact iframe origin
with `{rpcId, token}` or `{rpcId, error}`.

## Requirements

R1. Offers:
   - After bootstrap, open `EventSource("/shell/api/events")` (same-origin
     cookies are sent by default; do not set `withCredentials` cross-origin).
     On `offer` events parse the JSON DTO and merge into the `offers` queue by
     token (dedupe; preserve arrival/oldest order as the old server order).
     Fetch `GET /shell/api/powerbox/offers` on load and merge the same way
     (push + fetch race must show one dialog). On SSE error/reconnect, the
     browser reconnects; if the connection was replaced, re-fetch pending
     offers and merge (dedupe by token) rather than clearing the queue.
   - State: `offers` queue, show only `offers[0]`. Accept action posts
     `POST /shell/api/powerbox/offers/<encodeURIComponent(token)>/accept` with
     `{action}`; on completion (success or failure) remove the token from the
     queue and append an error on failure; on `add`/`save` call the grain
     snapshot reload; on `open` navigate to `#/grain/<grainId>`. Ignore a
     click for a token no longer queued (double-click guard).
   - Offer dialog view with the exact classes/labels/fallbacks above; close
     button and `common.dismiss` both send `dismiss`; Escape closes the top
     offer through the M12-03 Escape handler (M12-03's `EscapeKey` should
     dismiss an offer first, then close a powerbox request, then the revoke
     confirm, then share — mirror `message.go`'s order). No autofocus.

R2. Request listener and validation:
   - Register a `window` `message` listener with `addWindowListener("message",
     ...)` from `state.js` (installed once by `main.js`) that forwards events
     to `handlePowerboxMessage(event)`; ignore non-object data or missing
     `powerboxRequest`.
   - Implement pure origin parsing in `powerbox.js` matching
     `internal/common/powerbox/origin.go`: `grainOrigin(root, tls, subdomain)`
     and `originSubdomain(origin, root, tls)` (accept only
     `<scheme>://ui-<subdomain>.<root>` with non-empty subdomain and no
     `/?#`); reject any other origin or a subdomain not mapping to a known
     grain in `state.grains`. Never learn from `event.data` before origin
     validation.
   - Validate `rpcId` is a string or number, `source` is an object; read
     `query` as an array of strings (anything else -> reply error
     `powerbox.malformed_query` and return); read `saveLabel.defaultText`
     (accepted and unused, as the old shell).
   - If a request is already on screen, reply `{rpcId, error:
     t("powerbox.busy")}` to the new source/origin and leave the current one.
   - If query is empty, reply `t("powerbox.no_capability_kind")`.
   - Otherwise call `POST /shell/api/powerbox/requests/match` with
     `{query}`; on 400/error reply the matching localized error
     (`powerbox.malformed_query` for malformed; otherwise server message) and
     do not open the picker; on success store the request state
     `{grainId, origin, source, rpcId, query, saveLabel, candidates, hosts:"",
     error:""}` and render the picker. Candidates keep the server order;
     `network` candidates use `powerbox` title/explain; no candidates shows
     `powerbox.no_candidates`.

R3. Picker actions:
   - Grain candidate click: post
     `/shell/api/powerbox/requests/begin` with
     `{requestingGrainId, pickedGrainId, query, queryIndex}`; on success
     `postMessage({rpcId, token}, origin)` to the exact origin and clear the
     request; on failure reply `{rpcId, error: message}` and clear; clear the
     picker as soon as the call starts (old code clears before the async call
     and replies directly from it). Missing grain candidate reply
     `powerbox.grain_gone`.
   - Network candidate: host input updates `hosts`; Grant button disabled when
     `parseHostList(hosts)` is empty (port `ParseHostList`: split on comma,
     semicolon, whitespace/newlines; trim; case-insensitive dedupe); click
     with empty hosts appends `powerbox.no_hosts` and does not call; otherwise
     post `/shell/api/powerbox/requests/network` with
     `{requestingGrainId, hosts: parsed}`; success replies token, failure
     replies error; clear picker.
   - Cancel button/close button: post `{rpcId, error: t("powerbox.cancelled")}`
     to the exact origin and clear.
   - Use `source.postMessage(reply, origin)`; never `"*"`, never log the token.
   - Picker modal markup/classes/aria labels above; use the M12-03 focus trap
     with modal key `powerbox:<grainId>`; no autofocus.

R4. Tests in `internal/server/embed/jstest/powerbox.test.js` with DOM stub and
   fake API/EventSource:
   - origin parsing accepts exact `http/https://ui-<id>.<root>` and rejects
     lookalikes/schemes/missing ui prefix/extra chars; grain lookup by
     subdomain;
   - offer merge dedupe, pending+push race, dialog actions and endpoints,
     queue advance, open navigation, failure removes offer;
   - message validation rejects wrong origin/bad rpcId/non-string query,
     malformed query reply, busy reply, empty query reply;
   - match request payload and candidate rendering (grain/network/empty);
   - begin/network payloads, exact-origin postMessage shape, cancel/error
     replies, host list parsing/disabled Grant;
   - never posts to `"*"`.

## Design

`powerbox.js` holds pure helpers (origin parsing, host list parsing, message
validation/candidate shaping) and the state-driven handlers. The `EventSource`
is injectable for tests (a fake object with `addEventListener`), and `main.js`
creates the real one after bootstrap. The picker state lives on the shell
state, not in a module global, so navigation/reset clears it and the Escape
handler can see it.

The descriptor query strings are opaque: the JS only checks they are strings
and forwards them. Decoding/matching is server-side, which keeps capnp out of
the browser and avoids reimplementing the tag matching rules.

## Steps

1. Add `powerbox.js` pure helpers and the offer SSE/pending/accept state and
   dialog.
2. Add the message listener/validation, match call and picker modal with
   begin/network/cancel.
3. Add `powerbox.test.js`; run the JS suite.
4. Manually test (if a real app/test-app and dev server are available): trigger
   an offer and a powerbox request and confirm the dialog/reply; record it or
   note it as not run.
5. Run the Definition of done, commit on
   `step/M12-17-js-powerbox`, flip the index row, merge to `main`.

## Tests

JS: `powerbox.test.js`.

## Definition of done

- `./scripts/run-js-tests.sh` passes.
- `./scripts/run-tests.sh -count=1` passes.
- `make build` passes.
- `./scripts/doc-check.sh` passes.
- Manual check recorded or noted as not run (covered by JS tests).
- Commit `M12-17: add JS powerbox offer dialog, picker and postMessage protocol`
  on branch `step/M12-17-js-powerbox`, flip the index row, merge to `main`.
- No schema change, no legacy-import parity mapping.

## Pitfalls

- The reply token is a bearer capability; only post it to the exact validated
  origin of an iframe the shell knows. Never use `"*"`, and do not use
  `event.origin` from an unvalidated event. Check origin before reading
  `event.data`.
- Only one picker at a time; a second request gets an error reply, not silence
  (the app is waiting).
- Do not autofocus the offer or picker modal; the grain iframe has focus and
  the old shell deliberately leaves it there.
- Offers can arrive before the pending-offers fetch resolves (reload race);
  merge by token so one dialog appears. Removing on failure must still drop
  the local entry, matching `OfferResolved`.
- SSE reconnects can replay or miss events; keep pending-offers refetch/dedupe
  and do not treat `EventSource` `onerror` as fatal (browser retries).
- `saveLabel` is accepted and intentionally unused in release 1; do not invent
  persisted labels.
- The picker's requesting grain title lookup uses the grain map; a deep link
  can arrive before the snapshot, so retry/refresh the title when the grain
  arrives rather than rendering an empty name (old view falls back to id).
