// Powerbox offers and app requests for the JavaScript shell (M12-17).
//
// Offers arrive over GET /shell/api/events (SSE) and are fetched on load from
// GET /shell/api/powerbox/offers; both are merged by token so a reload race
// shows one dialog. App requests arrive as window `message` events from grain
// iframes. The origin is validated before event.data is read, and every reply
// is posted back to that exact validated origin, never "*", because the reply
// carries a bearer token.
//
// Descriptor query strings are opaque here: matching and decoding stay on the
// server (internal/common/powerbox), and this module only forwards the strings.

import { apiFetch } from "./api.js";
import { translateKey } from "./i18n.js";
import { currentLocation } from "./dom.js";
import { navigate } from "./router.js";
import { tabID } from "./tabs.js";
import {
  addWindowListener,
  appendError,
  dispatch,
  loadGrains,
  registerMessage,
  state,
} from "./state.js";

// --- Pure helpers (mirroring internal/common/powerbox) ---------------------

export function grainOrigin(root, tls, subdomain) {
  const scheme = tls ? "https" : "http";
  return scheme + "://ui-" + subdomain + "." + root;
}

// originSubdomain is the inverse of grainOrigin: it returns the grain
// subdomain for an exact `scheme://ui-<subdomain>.<root>` origin, or "" when
// the origin belongs to anything else (another scheme or host, a bare root
// URL, or a lookalike).
export function originSubdomain(origin, root, tls) {
  if (typeof origin !== "string" || typeof root !== "string") {
    return "";
  }
  const scheme = tls ? "https://" : "http://";
  const prefix = scheme + "ui-";
  if (!origin.startsWith(prefix)) {
    return "";
  }
  const rest = origin.slice(prefix.length);
  const suffix = "." + root;
  if (!rest.endsWith(suffix)) {
    return "";
  }
  const subdomain = rest.slice(0, rest.length - suffix.length);
  if (subdomain === "" || /[/?#]/.test(subdomain)) {
    return "";
  }
  return subdomain;
}

// grainIDForSubdomain maps a validated iframe subdomain back to the keyring
// grain it belongs to. It returns "" when no known grain has that subdomain.
export function grainIDForSubdomain(grains, subdomain) {
  if (!grains || typeof subdomain !== "string" || subdomain === "") {
    return "";
  }
  for (const [id, grain] of Object.entries(grains)) {
    if (!grain || typeof grain !== "object") {
      continue;
    }
    const effective =
      typeof grain.subdomain === "string" && grain.subdomain !== ""
        ? grain.subdomain
        : String(id);
    if (effective === subdomain) {
      return String(id);
    }
  }
  return "";
}

// parseHostList mirrors powerbox.ParseHostList: hosts may be separated by
// commas, semicolons, whitespace or newlines, and case-insensitive duplicates
// keep the first spelling.
export function parseHostList(text) {
  const raw = text === null || text === undefined ? "" : String(text);
  const fields = raw.split(/[,; \t\n\r]+/);
  const seen = new Set();
  const out = [];
  for (const field of fields) {
    const trimmed = field.trim();
    if (trimmed === "") {
      continue;
    }
    const key = trimmed.toLowerCase();
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    out.push(trimmed);
  }
  return out;
}

// parsePowerboxMessage validates one window message event. The origin is
// checked before event.data is touched, and the subdomain must map to a known
// grain in context.grains. It returns either {ignore:true} (untrusted, never
// answered), {malformed:true,...} (valid sender, malformed query), or the
// validated request fields.
export function parsePowerboxMessage(event, context = {}) {
  if (!event || typeof event !== "object") {
    return { ignore: true };
  }
  const root = typeof context.root === "string" ? context.root : "";
  const tls = !!context.tls;
  const origin = typeof event.origin === "string" ? event.origin : "";
  const subdomain = originSubdomain(origin, root, tls);
  if (subdomain === "") {
    return { ignore: true };
  }
  const grainId = grainIDForSubdomain(context.grains, subdomain);
  if (grainId === "") {
    return { ignore: true };
  }

  const data = event.data;
  if (!data || typeof data !== "object") {
    return { ignore: true };
  }
  const request = data.powerboxRequest;
  if (!request || typeof request !== "object") {
    return { ignore: true };
  }
  const source = event.source;
  if (!source || typeof source !== "object") {
    return { ignore: true };
  }
  const rpcId = request.rpcId;
  if (typeof rpcId !== "string" && typeof rpcId !== "number") {
    return { ignore: true };
  }

  const base = { origin, grainId, source, rpcId };
  let query = [];
  if (request.query !== undefined && request.query !== null) {
    if (
      !Array.isArray(request.query) ||
      request.query.some((entry) => typeof entry !== "string")
    ) {
      return { ...base, malformed: true };
    }
    query = request.query.slice();
  }
  let saveLabel = "";
  if (
    request.saveLabel &&
    typeof request.saveLabel === "object" &&
    typeof request.saveLabel.defaultText === "string"
  ) {
    saveLabel = request.saveLabel.defaultText;
  }
  return { ...base, query, saveLabel };
}

// postPowerboxReply sends the flat `{rpcId, token}` or `{rpcId, error}` reply
// apps expect, to the exact validated origin. It refuses an empty or wildcard
// target origin.
export function postPowerboxReply(source, origin, rpcId, payload = {}) {
  if (!source || typeof source.postMessage !== "function") {
    return false;
  }
  if (typeof origin !== "string" || origin === "" || origin === "*") {
    return false;
  }
  const reply = { rpcId };
  if (Object.prototype.hasOwnProperty.call(payload, "error")) {
    reply.error = String(payload.error);
  } else {
    reply.token = String(payload.token ?? "");
  }
  source.postMessage(reply, origin);
  return true;
}

// --- Local state helpers ---------------------------------------------------

function translate(key, ...args) {
  const l10n = state.l10n;
  return translateKey(l10n && l10n.t, key, ...args);
}


function offerList() {
  if (!Array.isArray(state.offers)) {
    state.offers = [];
  }
  return state.offers;
}

function mergeOffers(offers) {
  if (!Array.isArray(offers)) {
    return;
  }
  const list = offerList();
  const known = new Set(list.map((offer) => offer && offer.token));
  for (const offer of offers) {
    if (
      !offer ||
      typeof offer !== "object" ||
      typeof offer.token !== "string" ||
      offer.token === ""
    ) {
      continue;
    }
    if (known.has(offer.token)) {
      continue;
    }
    known.add(offer.token);
    list.push(offer);
  }
}

// --- Offers ---------------------------------------------------------------

export async function loadPendingOffers() {
  try {
    const data = await apiFetch("/shell/api/powerbox/offers");
    const offers = data && Array.isArray(data.offers) ? data.offers : [];
    dispatch({ type: "OffersLoaded", offers });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

let activeEventSource = null;

// startPowerboxEvents subscribes to the SSE offer stream and fetches the
// pending offers on load. EventSource is injectable for tests; a browser
// without EventSource still gets the pending-offers catch-up. The SSE
// subscription is created before the pending fetch (matching the wasm shell)
// so an offer registered between the two cannot fall through the gap.
export function startPowerboxEvents(options = {}) {
  const Impl =
    options.EventSource !== undefined
      ? options.EventSource
      : globalThis.EventSource;
  if (typeof Impl !== "function") {
    void loadPendingOffers();
    return null;
  }
  if (
    activeEventSource &&
    typeof activeEventSource.close === "function"
  ) {
    try {
      activeEventSource.close();
    } catch {
      // A stale connection is already gone; nothing to clean up.
    }
  }
  const source = new Impl("/shell/api/events");
  activeEventSource = source;
  if (typeof source.addEventListener === "function") {
    source.addEventListener("offer", (event) => {
      let offer = null;
      try {
        offer = JSON.parse(
          event && typeof event.data === "string" ? event.data : ""
        );
      } catch {
        return;
      }
      if (offer && typeof offer === "object") {
        dispatch({ type: "OffersLoaded", offers: [offer] });
      }
    });
    source.addEventListener("error", () => {
      // The browser reconnects EventSource itself. Refetch pending offers so
      // a connection that was replaced cannot miss an offer; the merge is by
      // token so nothing is duplicated or cleared.
      void loadPendingOffers();
    });
    source.addEventListener("powerboxFulfilled", (event) => {
      let payload = null;
      try {
        payload = JSON.parse(
          event && typeof event.data === "string" ? event.data : ""
        );
      } catch {
        return;
      }
      if (payload && typeof payload === "object") {
        dispatch({ type: "PowerboxFulfilled", event: payload });
      }
    });
  }
  void loadPendingOffers();
  return source;
}

const offersInFlight = new Set();

export async function acceptOffer(token, grainId, action, targetGrainId) {
  const offerToken = typeof token === "string" ? token : String(token ?? "");
  if (offerToken === "") {
    return false;
  }
  const queued = offerList().find((offer) => offer && offer.token === offerToken);
  if (!queued) {
    // Already resolved (double click, or the queue moved on).
    return false;
  }
  if (offersInFlight.has(offerToken)) {
    return false;
  }
  offersInFlight.add(offerToken);
  const resolvedGrainId =
    typeof grainId === "string" && grainId !== ""
      ? grainId
      : typeof queued.grainId === "string"
        ? queued.grainId
        : "";
  const body = { action };
  // A target is only valid for add/save (M17-13); open/dismiss never carry
  // one.
  if (
    (action === "add" || action === "save") &&
    typeof targetGrainId === "string" &&
    targetGrainId !== ""
  ) {
    body.targetGrainId = targetGrainId;
  }
  try {
    const result = await apiFetch(
      "/shell/api/powerbox/offers/" + encodeURIComponent(offerToken) + "/accept",
      { method: "POST", body }
    );
    dispatch({
      type: "OfferResolved",
      token: offerToken,
      grainId: resolvedGrainId,
      action,
      viewId: result && typeof result.viewId === "string" ? result.viewId : "",
    });
    return true;
  } catch (err) {
    dispatch({
      type: "OfferResolved",
      token: offerToken,
      grainId: resolvedGrainId,
      action,
      error: err,
    });
    return false;
  } finally {
    offersInFlight.delete(offerToken);
  }
}

registerMessage("OffersLoaded", (st, msg) => {
  mergeOffers(msg && msg.offers);
  for (const offer of (msg && Array.isArray(msg.offers) ? msg.offers : [])) {
    if (offer && typeof offer.token === "string" && offer.token !== "") {
      void fetchOfferChoices(offer.token);
    }
  }
});

// fetchOfferChoices loads the "Use with..." provider list for an offer.
export async function fetchOfferChoices(token) {
  if (typeof token !== "string" || token === "") {
    return false;
  }
  try {
    const data = await apiFetch(
      "/shell/api/powerbox/offers/" + encodeURIComponent(token) + "/choices"
    );
    dispatch({
      type: "OfferChoicesLoaded",
      token,
      choices: data && Array.isArray(data.candidates) ? data.candidates : [],
    });
    return true;
  } catch {
    return false;
  }
}

registerMessage("OfferChoicesLoaded", (st, msg) => {
  if (!msg || typeof msg.token !== "string") {
    return;
  }
  if (!st.offerChoices || typeof st.offerChoices !== "object") {
    st.offerChoices = {};
  }
  st.offerChoices[msg.token] = Array.isArray(msg.choices) ? msg.choices : [];
});

registerMessage("AcceptOffer", (st, msg) => {
  if (!msg) {
    return;
  }
  void acceptOffer(msg.token, msg.grainId, msg.action, msg.targetGrainId);
});

registerMessage("OfferResolved", (st, msg) => {
  if (!msg) {
    return;
  }
  const list = offerList();
  const idx = list.findIndex((offer) => offer && offer.token === msg.token);
  if (idx >= 0) {
    list.splice(idx, 1);
  }
  if (msg.error) {
    appendError(msg.error);
    return;
  }
  if (msg.action === "add" || msg.action === "save") {
    void loadGrains();
    return;
  }
  if (msg.action === "open") {
    const grainId = typeof msg.grainId === "string" ? msg.grainId : "";
    if (grainId !== "") {
      const hash = "#/grain/" + grainId;
      navigate(hash);
      dispatch({ type: "Navigate", hash });
    }
  }
});

// --- App requests (window message -> picker -> postMessage reply) ----------

let pendingMatch = false;

function matchErrorMessage(err) {
  const message =
    err && typeof err.message === "string" && err.message !== ""
      ? err.message
      : "";
  if (err && err.status === 400 && message === "malformed query") {
    return translate("powerbox.malformed_query");
  }
  return message !== "" ? message : translate("powerbox.malformed_query");
}

// handlePowerboxMessage handles one window `message` event. It always replies
// to a validated requesting iframe (success, error, busy or cancellation);
// untrusted events get no reply.
export async function handlePowerboxMessage(event, options = {}) {
  const loc = options.location || currentLocation();
  const parsed = parsePowerboxMessage(event, {
    root: typeof loc.host === "string" ? loc.host : "",
    tls: loc.protocol === "https:",
    grains: options.grains || state.grains,
  });
  if (parsed.ignore) {
    return;
  }
  if (parsed.malformed) {
    postPowerboxReply(parsed.source, parsed.origin, parsed.rpcId, {
      error: translate("powerbox.malformed_query"),
    });
    return;
  }
  if (state.powerboxRequest || pendingMatch) {
    postPowerboxReply(parsed.source, parsed.origin, parsed.rpcId, {
      error: translate("powerbox.busy"),
    });
    return;
  }
  if (parsed.query.length === 0) {
    postPowerboxReply(parsed.source, parsed.origin, parsed.rpcId, {
      error: translate("powerbox.no_capability_kind"),
    });
    return;
  }

  pendingMatch = true;
  let response = null;
  try {
    response = await apiFetch("/shell/api/powerbox/requests/match", {
      method: "POST",
      body: { query: parsed.query },
    });
  } catch (err) {
    pendingMatch = false;
    postPowerboxReply(parsed.source, parsed.origin, parsed.rpcId, {
      error: matchErrorMessage(err),
    });
    return;
  }
  pendingMatch = false;

  if (state.powerboxRequest) {
    // Another request arrived while matching; keep the one on screen.
    postPowerboxReply(parsed.source, parsed.origin, parsed.rpcId, {
      error: translate("powerbox.busy"),
    });
    return;
  }
  const candidates =
    response && Array.isArray(response.candidates)
      ? response.candidates
      : [];
  dispatch({
    type: "PowerboxRequestOpened",
    request: {
      grainId: parsed.grainId,
      origin: parsed.origin,
      source: parsed.source,
      rpcId: parsed.rpcId,
      query: parsed.query,
      saveLabel: parsed.saveLabel,
      candidates,
      hosts: "",
      error: "",
    },
  });
}

registerMessage("PowerboxRequestOpened", (st, msg) => {
  st.powerboxRequest = msg && msg.request ? msg.request : null;
});

registerMessage("PowerboxRequestCleared", (st) => {
  st.powerboxRequest = null;
});

registerMessage("EditPowerboxHosts", (st, msg) => {
  if (st.powerboxRequest) {
    st.powerboxRequest.hosts = String(msg && msg.value ? msg.value : "");
  }
});

registerMessage("PowerboxSelectRequest", (st, msg) => {
  if (!msg) {
    return;
  }
  void selectPowerboxRequest(msg.grainId);
});

registerMessage("PowerboxSelectCandidate", (st, msg) => {
  if (!msg) {
    return;
  }
  void selectPowerboxCandidateAt(Number(msg.index));
});

registerMessage("PowerboxProviderOpened", (st, msg) => {
  st.powerboxProvider = msg && msg.provider ? msg.provider : null;
});

registerMessage("PowerboxProviderClosed", (st) => {
  st.powerboxProvider = null;
});

registerMessage("PowerboxFulfilled", (st, msg) => {
  handlePowerboxFulfilled(st, msg && msg.event ? msg.event : msg);
});

registerMessage("PowerboxSelectOfferProvider", (st, msg) => {
  if (!msg) {
    return;
  }
  void selectOfferProvider(msg.token, msg.providerId);
});

registerMessage("ClosePowerboxProvider", () => {
  void closePowerboxProvider();
});

registerMessage("PowerboxGrantNetworkRequest", () => {
  void grantPowerboxNetwork();
});

registerMessage("PowerboxCancelRequest", () => {
  cancelPowerboxRequest();
});

export async function selectPowerboxRequest(grainId) {
  const req = state.powerboxRequest;
  if (!req) {
    return false;
  }
  const candidates = Array.isArray(req.candidates) ? req.candidates : [];
  const index = candidates.findIndex(
    (entry) =>
      entry &&
      !entry.network &&
      (entry.kind === undefined || entry.kind === "keyring") &&
      entry.grainId === grainId
  );
  if (index >= 0) {
    return beginKeyringRequest(candidates[index]);
  }
  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  dispatch({ type: "PowerboxRequestCleared" });
  postPowerboxReply(source, origin, rpcId, {
    error: translate("powerbox.grain_gone"),
  });
  return false;
}

// beginKeyringRequest is the existing direct keyring -> claimRequest path: the
// server hands over the picked grain's MainView as the request capability.
async function beginKeyringRequest(candidate) {
  const req = state.powerboxRequest;
  if (!req) {
    return false;
  }
  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  const body = {
    requestingGrainId: req.grainId,
    pickedGrainId: String(candidate.grainId ?? ""),
    query: Array.isArray(req.query) ? req.query.slice() : [],
    queryIndex: Number(candidate.queryIndex) || 0,
  };
  dispatch({ type: "PowerboxRequestCleared" });
  try {
    const response = await apiFetch("/shell/api/powerbox/requests/begin", {
      method: "POST",
      body,
    });
    const token =
      response && typeof response.token === "string" ? response.token : "";
    if (token === "") {
      throw new Error(translate("powerbox.mint_failed"));
    }
    postPowerboxReply(source, origin, rpcId, { token });
    return true;
  } catch (err) {
    const message =
      err && typeof err.message === "string" && err.message !== ""
        ? err.message
        : translate("powerbox.mint_failed");
    postPowerboxReply(source, origin, rpcId, { error: message });
    dispatch({ type: "AddError", error: message });
    return false;
  }
}

// providerSessionRequest starts a provider UI session through the bridge. The
// server returns either a synchronous single-use token (create-new and
// manifest-API providers) or an embedded iframe URL (provider grain).
async function providerSessionRequest(body) {
  return apiFetch("/shell/api/powerbox/providers/session", {
    method: "POST",
    body,
  });
}

export async function selectPowerboxCandidateAt(index) {
  const req = state.powerboxRequest;
  if (!req) {
    return false;
  }
  const candidates = Array.isArray(req.candidates) ? req.candidates : [];
  const candidate = Number.isInteger(index) ? candidates[index] : null;
  if (!candidate) {
    return false;
  }
  if (candidate.network) {
    return grantPowerboxNetwork();
  }
  const kind = typeof candidate.kind === "string" ? candidate.kind : "keyring";
  if (kind === "keyring") {
    return beginKeyringRequest(candidate);
  }

  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  const requestCtx = { source, origin, rpcId };
  const body = {
    requestingGrainId: req.grainId,
    providerId: candidate.providerId || "",
    kind: "request",
    queryIndex: Number(candidate.queryIndex) || 0,
    tabId: tabID(),
    query: Array.isArray(req.query) ? req.query.slice() : [],
  };
  dispatch({ type: "PowerboxRequestCleared" });
  try {
    const response = await providerSessionRequest(body);
    if (response && typeof response.token === "string" && response.token !== "") {
      postPowerboxReply(source, origin, rpcId, { token: response.token });
      void loadGrains();
      return true;
    }
    if (response && typeof response.sessionUrl === "string" && response.sessionUrl !== "") {
      dispatch({
        type: "PowerboxProviderOpened",
        provider: {
          sessionId: response.sessionId || "",
          sessionUrl: response.sessionUrl,
          request: requestCtx,
          kind: "request",
          offerToken: "",
          replied: false,
        },
      });
      return true;
    }
    throw new Error(translate("powerbox.mint_failed"));
  } catch (err) {
    const message =
      err && typeof err.message === "string" && err.message !== ""
        ? err.message
        : translate("powerbox.mint_failed");
    postPowerboxReply(source, origin, rpcId, { error: message });
    dispatch({ type: "AddError", error: message });
    return false;
  }
}

// selectOfferProvider opens a provider session for an offer ("Use with...").
export async function selectOfferProvider(token, providerId) {
  if (typeof token !== "string" || token === "") {
    return false;
  }
  const offers = offerList();
  const offer = offers.find((entry) => entry && entry.token === token);
  const grainId =
    offer && typeof offer.grainId === "string" ? offer.grainId : "";
  try {
    const response = await providerSessionRequest({
      requestingGrainId: grainId,
      providerId: providerId || "",
      kind: "offer",
      offerToken: token,
      tabId: tabID(),
    });
    if (response && typeof response.sessionUrl === "string" && response.sessionUrl !== "") {
      dispatch({
        type: "PowerboxProviderOpened",
        provider: {
          sessionId: response.sessionId || "",
          sessionUrl: response.sessionUrl,
          request: null,
          kind: "offer",
          offerToken: token,
          replied: false,
        },
      });
      return true;
    }
    throw new Error(translate("powerbox.mint_failed"));
  } catch (err) {
    const message =
      err && typeof err.message === "string" && err.message !== ""
        ? err.message
        : translate("powerbox.mint_failed");
    dispatch({ type: "AddError", error: message });
    return false;
  }
}

// handlePowerboxFulfilled delivers a fulfilled provider capability's token to
// the requesting iframe (flat {rpcId, token} shape). The provider modal stays
// open so the provider may fulfill again or be closed by the user.
function handlePowerboxFulfilled(st, event) {
  const provider = st.powerboxProvider;
  if (!provider || !event || event.sessionId !== provider.sessionId) {
    return;
  }
  if (typeof event.token === "string" && event.token !== "") {
    if (provider.request && typeof provider.request.source === "object") {
      postPowerboxReply(
        provider.request.source,
        provider.request.origin,
        provider.request.rpcId,
        { token: event.token }
      );
    }
    provider.replied = true;
    void loadGrains();
  }
}

// closePowerboxProvider closes the provider modal: posts a cancelled error to
// the requesting app when no token was delivered yet and tells the server to
// release the provider session and any unclaimed request entries.
export async function closePowerboxProvider() {
  const provider = state.powerboxProvider;
  if (!provider) {
    return false;
  }
  if (
    provider.request &&
    !provider.replied &&
    typeof provider.request.source === "object"
  ) {
    postPowerboxReply(
      provider.request.source,
      provider.request.origin,
      provider.request.rpcId,
      { error: translate("powerbox.cancelled") }
    );
  }
  dispatch({ type: "PowerboxProviderClosed" });
  if (typeof provider.sessionId === "string" && provider.sessionId !== "") {
    try {
      await apiFetch(
        "/shell/api/powerbox/providers/" +
          encodeURIComponent(provider.sessionId) +
          "/close",
        { method: "POST" }
      );
    } catch {
      // The server sweeps expired sessions; a failed close must not block the
      // UI from dismissing the modal.
    }
  }
  if (provider.kind === "offer" && typeof provider.offerToken === "string") {
    void loadPendingOffers();
  }
  return true;
}

export async function grantPowerboxNetwork() {
  const req = state.powerboxRequest;
  if (!req) {
    return false;
  }
  const hosts = parseHostList(req.hosts || "");
  if (hosts.length === 0) {
    dispatch({ type: "AddError", error: translate("powerbox.no_hosts") });
    return false;
  }
  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  const body = {
    requestingGrainId: req.grainId,
    hosts,
  };
  dispatch({ type: "PowerboxRequestCleared" });

  try {
    const response = await apiFetch("/shell/api/powerbox/requests/network", {
      method: "POST",
      body,
    });
    const token =
      response && typeof response.token === "string" ? response.token : "";
    if (token === "") {
      throw new Error(translate("powerbox.mint_failed"));
    }
    postPowerboxReply(source, origin, rpcId, { token });
    return true;
  } catch (err) {
    const message =
      err && typeof err.message === "string" && err.message !== ""
        ? err.message
        : translate("powerbox.mint_failed");
    postPowerboxReply(source, origin, rpcId, { error: message });
    dispatch({ type: "AddError", error: message });
    return false;
  }
}

export function cancelPowerboxRequest() {
  const req = state.powerboxRequest;
  if (!req) {
    return false;
  }
  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  dispatch({ type: "PowerboxRequestCleared" });
  postPowerboxReply(source, origin, rpcId, {
    error: translate("powerbox.cancelled"),
  });
  return true;
}

// Every event is forwarded; handlePowerboxMessage decides whether it is a
// powerbox request from one of our grain iframes. The listener is installed
// once by main.js through installWindowListeners.
addWindowListener("message", (event) => {
  void handlePowerboxMessage(event);
});
