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
import { navigate } from "./router.js";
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
  if (state.l10n && typeof state.l10n.t === "function") {
    return state.l10n.t(key, ...args);
  }
  return key;
}

function currentLocation() {
  if (globalThis.window && globalThis.window.location) {
    return globalThis.window.location;
  }
  if (typeof globalThis.location !== "undefined") {
    return globalThis.location;
  }
  return { host: "", protocol: "http:" };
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
  }
  void loadPendingOffers();
  return source;
}

const offersInFlight = new Set();

export async function acceptOffer(token, grainId, action) {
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
  try {
    const result = await apiFetch(
      "/shell/api/powerbox/offers/" + encodeURIComponent(offerToken) + "/accept",
      { method: "POST", body: { action } }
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
});

registerMessage("AcceptOffer", (st, msg) => {
  if (!msg) {
    return;
  }
  void acceptOffer(msg.token, msg.grainId, msg.action);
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
  let candidate = null;
  for (const entry of candidates) {
    if (
      entry &&
      !entry.network &&
      entry.grainId === grainId
    ) {
      candidate = entry;
      break;
    }
  }
  const source = req.source;
  const origin = req.origin;
  const rpcId = req.rpcId;
  if (!candidate) {
    dispatch({ type: "PowerboxRequestCleared" });
    postPowerboxReply(source, origin, rpcId, {
      error: translate("powerbox.grain_gone"),
    });
    return false;
  }

  const body = {
    requestingGrainId: req.grainId,
    pickedGrainId: grainId,
    query: Array.isArray(req.query) ? req.query.slice() : [],
    queryIndex: Number(candidate.queryIndex) || 0,
  };
  // Clear the picker as soon as the call starts; the reply comes from the
  // captured request, not from whatever state holds while the call is in
  // flight.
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
