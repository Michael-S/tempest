import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
const {
  grainOrigin,
  originSubdomain,
  grainIDForSubdomain,
  parseHostList,
  parsePowerboxMessage,
  postPowerboxReply,
  handlePowerboxMessage,
  startPowerboxEvents,
} = await import("../shell/powerbox.js");
const {
  dispatch,
  flushRender,
  installWindowListeners,
  resetState,
  state,
} = await import("../shell/state.js");
const { createShellView } = await import("../shell/views/shell.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");
const { modalKey } = await import("../shell/a11y.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);
const tr = makeL10N(enCatalog).t;

const ROOT = "example.com";
const ORIGIN_G2 = "http://ui-g2.example.com";

function grain(id, title, extra = {}) {
  return {
    id,
    title,
    sessionToken: "tok-" + id,
    subdomain: id,
    viewInfoKnown: false,
    viewInfo: { permissions: [], roles: [] },
    appVersion: 1,
    updateAvailable: false,
    updateAppVersion: 0,
    updateUpgradable: false,
    ...extra,
  };
}

function grains() {
  return {
    g1: grain("g1", "Grain One"),
    g2: grain("g2", "Grain Two"),
  };
}

function offer(token, extra = {}) {
  return {
    token,
    grainId: "g1",
    title: "Offer " + token,
    verbPhrase: "",
    description: "",
    tags: [],
    ...extra,
  };
}

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

function userSession() {
  return { hasUser: true, isAdmin: false, isAnonymous: false, locale: "en" };
}

function makeSource() {
  const replies = [];
  return {
    replies,
    postMessage(msg, origin) {
      replies.push({ msg, origin });
    },
  };
}

function messageEvent({
  origin = ORIGIN_G2,
  source,
  rpcId = "r1",
  query = ["q1"],
  saveLabel,
  data,
  extra = {},
}) {
  if (data === undefined) {
    data = { powerboxRequest: { rpcId, query } };
    if (saveLabel !== undefined) {
      data.powerboxRequest.saveLabel = { defaultText: saveLabel };
    }
  }
  return { type: "message", origin, source, data, ...extra };
}

function assertReplyShape(reply, rpcId, key, value) {
  const keys = Object.keys(reply.msg).sort();
  assert.deepEqual(keys, ["rpcId", key].sort());
  assert.equal(reply.msg.rpcId, rpcId);
  assert.equal(reply.msg[key], value);
}

function makeBridge() {
  const calls = [];
  const impls = {
    pendingOffers: () => response(200, { offers: [] }),
    accept: () => response(200, {}),
    match: () => response(200, { candidates: [] }),
    begin: () => response(200, { token: "req-token" }),
    network: () => response(200, { token: "net-token" }),
    grains: () => response(200, { grains: [], trashed: [] }),
    providersSession: () =>
      response(200, { sessionId: "prov-s1", sessionUrl: "http://ui-g1.example.com/s" }),
    providerClose: () => response(200, { ok: true }),
    offerChoices: () => response(200, { candidates: [] }),
  };

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const rawBody =
      typeof init.body === "string" && init.body !== "" ? init.body : "";
    const body = rawBody !== "" ? JSON.parse(rawBody) : undefined;
    const call = {
      name: "",
      method,
      path,
      headers: init.headers || {},
      credentials: init.credentials,
      rawBody,
      body,
      offerToken: "",
    };
    calls.push(call);

    let match;
    if (method === "GET" && path === "/shell/api/powerbox/offers") {
      call.name = "pendingOffers";
    } else if (
      method === "POST" &&
      (match = path.match(/^\/shell\/api\/powerbox\/offers\/([^/]+)\/accept$/))
    ) {
      call.name = "accept";
      call.offerToken = decodeURIComponent(match[1]);
    } else if (
      method === "POST" &&
      path === "/shell/api/powerbox/requests/match"
    ) {
      call.name = "match";
    } else if (
      method === "POST" &&
      path === "/shell/api/powerbox/requests/begin"
    ) {
      call.name = "begin";
    } else if (
      method === "POST" &&
      path === "/shell/api/powerbox/requests/network"
    ) {
      call.name = "network";
    } else if (method === "GET" && path === "/shell/api/grains") {
      call.name = "grains";
    } else if (
      method === "POST" &&
      path === "/shell/api/powerbox/providers/session"
    ) {
      call.name = "providersSession";
    } else if (
      method === "POST" &&
      (match = path.match(/^\/shell\/api\/powerbox\/providers\/([^/]+)\/close$/))
    ) {
      call.name = "providerClose";
      call.sessionId = decodeURIComponent(match[1]);
    } else if (
      method === "GET" &&
      (match = path.match(/^\/shell\/api\/powerbox\/offers\/([^/]+)\/choices$/))
    ) {
      call.name = "offerChoices";
      call.offerToken = decodeURIComponent(match[1]);
    } else {
      call.name = "unknown";
      return response(404, { error: "not found" });
    }
    return impls[call.name](call);
  }

  return {
    calls,
    fetchImpl,
    setImpl(name, fn) {
      impls[name] = fn;
    },
    callsFor(name) {
      return calls.filter((call) => call.name === name);
    },
  };
}

function setup(options = {}) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  state.session = userSession();
  dom.window.location.protocol = options.protocol || "http:";
  dom.window.location.host = options.host || ROOT;
  dom.window.location.hash = "";
  if (options.grains !== null) {
    state.grains = options.grains || grains();
  }
  const bridge = options.bridge || makeBridge();
  configureAPI({ csrf: "csrf-token", fetch: bridge.fetchImpl });
  installWindowListeners(dom.window);
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  const render = () => view.update(state);
  render();
  return { ...dom, root, bridge, view, render };
}

async function settle(ticks = 4) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  flushRender();
}

class FakeEventSource {
  constructor(url) {
    this.url = url;
    this.listeners = new Map();
    this.closed = false;
    FakeEventSource.instances.push(this);
  }
  addEventListener(type, fn) {
    if (!this.listeners.has(type)) {
      this.listeners.set(type, []);
    }
    this.listeners.get(type).push(fn);
  }
  close() {
    this.closed = true;
  }
  emit(type, event = {}) {
    for (const fn of this.listeners.get(type) || []) {
      fn(event);
    }
  }
}
FakeEventSource.instances = [];

async function openPicker(overrides = {}) {
  const source = overrides.source || makeSource();
  const bridge = overrides.bridge || makeBridge();
  bridge.setImpl(
    "match",
    overrides.match ||
      (() =>
        response(200, {
          candidates: [
            { grainId: "g1", title: "Grain One", network: false, queryIndex: 1 },
          ],
        }))
  );
  const env = setup({ bridge, grains: overrides.grains || grains() });
  await handlePowerboxMessage(
    messageEvent({
      source,
      origin: overrides.origin || ORIGIN_G2,
      rpcId: overrides.rpcId || "r1",
      query: overrides.query || ["q1", "q2"],
      saveLabel: "petname",
    })
  );
  env.render();
  return { ...env, source };
}

// --- Pure helpers ---------------------------------------------------------

test("origin parsing mirrors powerbox.OriginSubdomain and grain lookup", () => {
  assert.equal(grainOrigin(ROOT, false, "abc"), "http://ui-abc.example.com");
  assert.equal(
    grainOrigin("localhost:8000", true, "g1"),
    "https://ui-g1.localhost:8000"
  );
  assert.equal(originSubdomain("http://ui-abc.example.com", ROOT, false), "abc");
  assert.equal(
    originSubdomain("https://ui-abc.example.com", ROOT, true),
    "abc"
  );

  const rejected = [
    ["https://ui-abc.example.com", ROOT, false],
    ["http://ui-abc.example.com", ROOT, true],
    ["http://abc.example.com", ROOT, false],
    ["http://ui-.example.com", ROOT, false],
    ["http://ui-abc.example.com/", ROOT, false],
    ["http://ui-abc.example.com/path", ROOT, false],
    ["http://ui-abc.example.com?x", ROOT, false],
    ["http://ui-abc.example.com#x", ROOT, false],
    ["http://ui-abc.evil.com", ROOT, false],
    ["http://evil.example.com", ROOT, false],
    ["http://ui-abc.example.com.evil.com", ROOT, false],
    ["http://ui-abc.example.com:8080", ROOT, false],
    ["http://ui-abc?x.example.com", ROOT, false],
    ["http://ui-abc#x.example.com", ROOT, false],
    ["http://ui-abc/x.example.com", ROOT, false],
    ["", ROOT, false],
    [null, ROOT, false],
  ];
  for (const [origin, root, tls] of rejected) {
    assert.equal(
      originSubdomain(origin, root, tls),
      "",
      `origin ${String(origin)} must be rejected`
    );
  }

  const list = { a: grain("a", "A"), b: grain("b", "B", { subdomain: "" }) };
  assert.equal(grainIDForSubdomain(list, "a"), "a");
  // An empty subdomain falls back to the grain id, matching the iframe URL.
  assert.equal(grainIDForSubdomain(list, "b"), "b");
  assert.equal(grainIDForSubdomain(list, "missing"), "");
  assert.equal(grainIDForSubdomain(list, ""), "");
  assert.equal(grainIDForSubdomain(null, "a"), "");
});

test("host list parsing mirrors powerbox.ParseHostList", () => {
  assert.deepEqual(parseHostList(""), []);
  assert.deepEqual(parseHostList("  \n\t "), []);
  assert.deepEqual(parseHostList("example.com"), ["example.com"]);
  assert.deepEqual(parseHostList("a.example, b.example  c.example"), [
    "a.example",
    "b.example",
    "c.example",
  ]);
  assert.deepEqual(parseHostList("a.example\nb.example;c.example"), [
    "a.example",
    "b.example",
    "c.example",
  ]);
  assert.deepEqual(parseHostList("Example.com, example.com"), ["Example.com"]);
  assert.deepEqual(parseHostList("93.184.216.34, 2001:db8::1"), [
    "93.184.216.34",
    "2001:db8::1",
  ]);
});

// --- Offers ---------------------------------------------------------------

test("offers merge by token, preserve order and dedupe", () => {
  setup();
  dispatch({
    type: "OffersLoaded",
    offers: [offer("a"), offer("b")],
  });
  dispatch({
    type: "OffersLoaded",
    offers: [offer("b"), offer("c")],
  });
  assert.deepEqual(
    state.offers.map((entry) => entry.token),
    ["a", "b", "c"]
  );
});

test("pending offers and pushed offers race without duplicating the dialog", async () => {
  let resolvePending = null;
  const bridge = makeBridge();
  bridge.setImpl(
    "pendingOffers",
    () =>
      new Promise((resolve) => {
        resolvePending = resolve;
      })
  );
  const { root, render } = setup({ bridge });
  FakeEventSource.instances = [];
  const source = startPowerboxEvents({ EventSource: FakeEventSource });
  assert.equal(source.url, "/shell/api/events");
  assert.equal(FakeEventSource.instances.length, 1);
  assert.equal(bridge.callsFor("pendingOffers").length, 1);

  // The pushed offer arrives before the pending fetch resolves.
  source.emit("offer", { data: JSON.stringify(offer("b")) });
  render();
  assert.deepEqual(
    state.offers.map((entry) => entry.token),
    ["b"]
  );
  assert.ok(root.querySelector(".offer-dialog"));

  resolvePending(response(200, { offers: [offer("a"), offer("b")] }));
  await settle();
  render();
  assert.deepEqual(
    state.offers.map((entry) => entry.token),
    ["b", "a"]
  );
  assert.equal(root.querySelectorAll(".offer-dialog").length, 1);

  // An SSE error triggers a pending-offers refetch and merge, not a clear.
  bridge.setImpl("pendingOffers", () =>
    response(200, { offers: [offer("c"), offer("b")] })
  );
  const before = bridge.callsFor("pendingOffers").length;
  source.emit("error", {});
  await settle();
  render();
  assert.equal(bridge.callsFor("pendingOffers").length, before + 1);
  assert.deepEqual(
    state.offers.map((entry) => entry.token),
    ["b", "a", "c"]
  );
  assert.equal(root.querySelectorAll(".offer-dialog").length, 1);
});

test("startPowerboxEvents subscribes to SSE before fetching pending offers", async () => {
  let pendingAtConstruct = -1;
  const bridge = makeBridge();
  bridge.setImpl("pendingOffers", () => response(200, { offers: [] }));
  setup({ bridge });
  class RecordingEventSource extends FakeEventSource {
    constructor(url) {
      super(url);
      pendingAtConstruct = bridge.callsFor("pendingOffers").length;
    }
  }
  startPowerboxEvents({ EventSource: RecordingEventSource });
  assert.equal(pendingAtConstruct, 0, "SSE is created before the pending fetch");
  await settle();
  assert.equal(bridge.callsFor("pendingOffers").length, 1);
});

test("offer dialog shows the oldest offer, actions, fallbacks and close button", async () => {
  const bridge = makeBridge();
  const { root, render } = setup({ bridge });
  state.offers = [
    offer("a", {
      grainId: "g1",
      title: "",
      verbPhrase: "wants to share",
      description: "Shared with you",
    }),
    offer("b", { grainId: "", title: "Second offer" }),
  ];
  render();

  let dialog = root.querySelector(".offer-dialog");
  assert.ok(dialog);
  assert.equal(dialog.querySelector("h2").textContent, "Grain One");
  assert.equal(
    dialog.querySelector(".offer-dialog__verb").textContent,
    "wants to share"
  );
  assert.equal(
    dialog.querySelector(".offer-dialog__description").textContent,
    "Shared with you"
  );
  assert.ok(dialog.querySelector(".offer-dialog__add"));
  assert.ok(dialog.querySelector(".offer-dialog__open"));
  assert.ok(dialog.querySelector(".offer-dialog__save"));
  assert.ok(dialog.querySelector(".offer-dialog__dismiss"));
  const modal = root.querySelector(".modal-dialog");
  assert.equal(modal.getAttribute("role"), "dialog");
  assert.equal(modal.getAttribute("aria-modal"), "true");
  assert.equal(modal.getAttribute("aria-label"), "Grain One");
  const close = modal.querySelector(".close-button");
  assert.equal(close.getAttribute("aria-label"), tr("offer.dismiss_close"));
  assert.equal(modalKey(state), "offer:a");

  // Clicking add posts the accept endpoint, removes the offer, reloads the
  // grain snapshot and advances the queue.
  dialog.querySelector(".offer-dialog__add").click();
  await settle();
  render();
  const acceptCall = bridge.callsFor("accept")[0];
  assert.equal(
    acceptCall.path,
    "/shell/api/powerbox/offers/a/accept"
  );
  assert.deepEqual(acceptCall.body, { action: "add" });
  assert.equal(acceptCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(
    state.offers.map((entry) => entry.token),
    ["b"]
  );
  assert.equal(bridge.callsFor("grains").length, 1);
  assert.equal(
    root.querySelector(".offer-dialog h2").textContent,
    "Second offer"
  );
  // No grainId means no open button.
  assert.equal(root.querySelector(".offer-dialog__open"), null);
});

test("offer dialog default title, dismiss close button and failure removal", async () => {
  const bridge = makeBridge();
  bridge.setImpl("accept", () =>
    response(404, { error: "this offer has expired" })
  );
  const { root, render } = setup({ bridge });
  state.offers = [offer("x", { title: "", grainId: "" })];
  render();
  const dialog = root.querySelector(".offer-dialog");
  assert.ok(dialog);
  assert.equal(dialog.querySelector("h2").textContent, tr("offer.default_title"));

  // The close button sends dismiss.
  root.querySelector(".modal-dialog .close-button").click();
  await settle();
  render();
  const call = bridge.callsFor("accept")[0];
  assert.equal(call.path, "/shell/api/powerbox/offers/x/accept");
  assert.deepEqual(call.body, { action: "dismiss" });
  // A failed accept still drops the queued entry and appends the error.
  assert.equal(state.offers.length, 0);
  assert.ok(state.errors.includes("this offer has expired"));
  assert.equal(root.querySelector(".offer-dialog"), null);
});

test("offer open action navigates to the offering grain and dismiss does not", async () => {
  const bridge = makeBridge();
  const { root, render } = setup({ bridge });
  state.offers = [offer("open-me", { grainId: "g1", title: "Offered" })];
  render();
  root.querySelector(".offer-dialog__open").click();
  await settle();
  render();
  assert.equal(bridge.callsFor("accept")[0].body.action, "open");
  assert.equal(state.offers.length, 0);
  assert.equal(bridge.callsFor("grains").length, 0);
  assert.equal(state.focus.name, "grain");
  assert.equal(state.focus.params.id, "g1");

  // Dismiss (and Escape on an offer) sends action dismiss.
  state.offers = [offer("dismiss-me", { grainId: "g1" })];
  render();
  dispatch({ type: "EscapeKey" });
  await settle();
  render();
  assert.equal(bridge.callsFor("accept")[1].body.action, "dismiss");
  assert.equal(state.offers.length, 0);
});

test("offer accept ignores a token no longer queued and double clicks", async () => {
  let resolveAccept = null;
  const bridge = makeBridge();
  bridge.setImpl(
    "accept",
    () =>
      new Promise((resolve) => {
        resolveAccept = resolve;
      })
  );
  const { root, render } = setup({ bridge });
  state.offers = [offer("a")];
  render();
  const button = root.querySelector(".offer-dialog__add");
  button.click();
  button.click();
  assert.equal(bridge.callsFor("accept").length, 1);

  // A token not in the queue is ignored.
  dispatch({ type: "AcceptOffer", token: "gone", grainId: "g1", action: "add" });
  await settle();
  assert.equal(bridge.callsFor("accept").length, 1);

  resolveAccept(response(200, {}));
  await settle();
  render();
  assert.equal(state.offers.length, 0);
});

// --- Message validation and matching --------------------------------------

test("message validation rejects untrusted origins, bad rpcId and non-object data", async () => {
  const bridge = makeBridge();
  const { window, bridge: b } = setup({ bridge });
  const source = makeSource();
  const matchCalls = () => b.callsFor("match").length;

  // Wrong scheme, wrong host, lookalike, unknown subdomain, bare root.
  for (const origin of [
    "https://ui-g2.example.com",
    "http://ui-g2.evil.com",
    "http://ui-unknown.example.com",
    "http://example.com",
    "http://ui-g2.example.com.evil.com",
    "*",
  ]) {
    await handlePowerboxMessage(messageEvent({ origin, source }));
  }
  assert.equal(source.replies.length, 0);
  assert.equal(matchCalls(), 0);

  // The origin is checked before event.data is read.
  const trap = {
    origin: "http://evil.example.com",
    source,
  };
  Object.defineProperty(trap, "data", {
    get() {
      throw new Error("data must not be read for an untrusted origin");
    },
  });
  await handlePowerboxMessage(trap);
  assert.equal(source.replies.length, 0);

  // Non-object data, missing powerboxRequest, bad rpcId, non-object source.
  for (const event of [
    { origin: ORIGIN_G2, source, data: "hello" },
    { origin: ORIGIN_G2, source, data: null },
    { origin: ORIGIN_G2, source, data: {} },
    messageEvent({ source, data: { powerboxRequest: { rpcId: {}, query: [] } } }),
    messageEvent({ source, extra: { source: null } }),
    messageEvent({ source, extra: { source: "not-object" } }),
  ]) {
    await handlePowerboxMessage(event);
  }
  assert.equal(source.replies.length, 0);
  assert.equal(matchCalls(), 0);

  // The window listener installed through addWindowListener forwards events.
  window.dispatchEvent(
    messageEvent({ source, query: ["q1"] })
  );
  await settle();
  assert.equal(matchCalls(), 1);
});

test("malformed and empty queries reply errors without opening the picker", async () => {
  const bridge = makeBridge();
  const { bridge: b } = setup({ bridge });
  const source = makeSource();

  // Non-array and non-string query entries are malformed.
  for (const badQuery of ["abc", ["q1", 7], { 0: "q" }]) {
    await handlePowerboxMessage(
      messageEvent({ source, query: badQuery, rpcId: "bad" })
    );
  }
  assert.equal(b.callsFor("match").length, 0);
  assert.equal(source.replies.length, 3);
  for (const reply of source.replies) {
    assert.deepEqual(reply.msg, {
      rpcId: "bad",
      error: tr("powerbox.malformed_query"),
    });
    assert.equal(reply.origin, ORIGIN_G2);
  }
  source.replies.length = 0;

  // An empty or omitted query asks the app for no capability kind.
  await handlePowerboxMessage(messageEvent({ source, query: [] }));
  await handlePowerboxMessage(
    messageEvent({
      source,
      data: { powerboxRequest: { rpcId: "missing" } },
    })
  );
  assert.equal(b.callsFor("match").length, 0);
  assert.equal(source.replies.length, 2);
  assert.deepEqual(source.replies[0].msg, {
    rpcId: "r1",
    error: tr("powerbox.no_capability_kind"),
  });
  assert.deepEqual(source.replies[1].msg, {
    rpcId: "missing",
    error: tr("powerbox.no_capability_kind"),
  });
});

test("match errors reply locally and do not open the picker", async () => {
  const bridge = makeBridge();
  const { bridge: b } = setup({ bridge });
  const source = makeSource();

  bridge.setImpl("match", () => response(400, { error: "malformed query" }));
  await handlePowerboxMessage(messageEvent({ source }));
  assert.deepEqual(source.replies[0].msg, {
    rpcId: "r1",
    error: tr("powerbox.malformed_query"),
  });
  assert.equal(state.powerboxRequest, null);

  bridge.setImpl("match", () => response(403, { error: "no access" }));
  await handlePowerboxMessage(messageEvent({ source, rpcId: "r2" }));
  assert.deepEqual(source.replies[1].msg, { rpcId: "r2", error: "no access" });
  assert.equal(state.powerboxRequest, null);
  assert.equal(b.callsFor("match").length, 2);
});

test("a second request while one is on screen gets a busy reply", async () => {
  const bridge = makeBridge();
  const { render } = await openPicker({
    bridge,
    match: () =>
      response(200, {
        candidates: [
          { grainId: "g1", title: "Grain One", network: false, queryIndex: 0 },
        ],
      }),
  });
  const first = state.powerboxRequest;
  assert.ok(first);
  assert.equal(modalKey(state), "powerbox:g2");

  const second = makeSource();
  await handlePowerboxMessage(messageEvent({ source: second, rpcId: "r2" }));
  assert.equal(second.replies.length, 1);
  assert.deepEqual(second.replies[0].msg, {
    rpcId: "r2",
    error: tr("powerbox.busy"),
  });
  assert.equal(second.replies[0].origin, ORIGIN_G2);
  assert.equal(state.powerboxRequest, first);
  assert.equal(bridge.callsFor("match").length, 1);
  render();
});

test("match sends the opaque query and renders grain, network and empty candidates", async () => {
  const bridge = makeBridge();
  bridge.setImpl("match", () =>
    response(200, {
      candidates: [
        { grainId: "g1", title: "Grain One", network: false, queryIndex: 1 },
        { grainId: "", title: "", network: true, queryIndex: 0 },
      ],
    })
  );
  const { document, root, window, render } = setup({ bridge, grains: grains() });
  const source = makeSource();
  window.dispatchEvent(
    messageEvent({
      source,
      rpcId: "r1",
      query: ["q1", "q2"],
      saveLabel: "petname",
    })
  );
  await settle();
  render();

  const matchCall = bridge.callsFor("match")[0];
  assert.deepEqual(matchCall.body, { query: ["q1", "q2"] });
  assert.equal(matchCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.powerboxRequest.grainId, "g2");
  assert.equal(state.powerboxRequest.origin, ORIGIN_G2);
  assert.equal(state.powerboxRequest.source, source);
  assert.equal(state.powerboxRequest.rpcId, "r1");
  assert.deepEqual(state.powerboxRequest.query, ["q1", "q2"]);
  assert.equal(state.powerboxRequest.saveLabel, "petname");
  assert.equal(state.powerboxRequest.hosts, "");
  assert.equal(state.powerboxRequest.error, "");
  assert.equal(state.powerboxRequest.candidates.length, 2);

  const modal = root.querySelector(".modal-dialog");
  assert.ok(modal);
  assert.equal(modal.getAttribute("aria-label"), tr("powerbox.select_capability"));
  const request = root.querySelector(".powerbox-request");
  assert.ok(request);
  assert.equal(request.querySelector("h2").textContent, tr("powerbox.select_capability"));
  assert.equal(
    request.querySelector(".powerbox-request__from").textContent,
    tr("share.requesting_capability", "Grain Two")
  );
  const candidates = request.querySelectorAll(".powerbox-request__candidate");
  assert.equal(candidates.length, 2);
  // Server order is preserved: the grain candidate comes before the network
  // candidate in this fixture.
  assert.equal(
    request.querySelector(".powerbox-request__pick").textContent,
    "Grain One"
  );
  const network = request.querySelector(".powerbox-request__candidate--network");
  assert.ok(network);
  assert.equal(
    network.querySelector(".powerbox-request__network-title").textContent,
    tr("powerbox.network_title")
  );
  assert.equal(
    network.querySelector(".powerbox-request__network-explain").textContent,
    tr("powerbox.network_explain")
  );
  const hostsInput = network.querySelector(".powerbox-request__hosts");
  assert.equal(hostsInput.getAttribute("name"), "hosts");
  assert.equal(
    hostsInput.getAttribute("placeholder"),
    tr("powerbox.network_placeholder")
  );
  assert.equal(
    hostsInput.getAttribute("aria-label"),
    tr("powerbox.network_hosts_label")
  );
  const hostsHelpId = hostsInput.getAttribute("aria-describedby");
  assert.equal(hostsHelpId, "powerbox-network-explain");
  assert.equal(
    document.getElementById(hostsHelpId),
    network.querySelector(".powerbox-request__network-explain"),
    "aria-describedby points at the explanation in the rendered dialog"
  );
  const grant = network.querySelector(".powerbox-request__grant");
  assert.equal(grant.textContent, tr("powerbox.grant_network"));
  assert.equal(grant.hasAttribute("disabled"), true);
  const cancel = request.querySelector(".powerbox-request__cancel");
  assert.equal(cancel.textContent, tr("common.cancel"));
  const close = modal.querySelector(".close-button");
  assert.equal(close.getAttribute("aria-label"), tr("powerbox.cancel_request"));

  // The requesting grain title refreshes when the snapshot arrives later.
  state.grains = { g1: grain("g1", "Grain One") };
  render();
  assert.equal(
    root.querySelector(".powerbox-request__from").textContent,
    tr("share.requesting_capability", "g2")
  );
  state.grains = grains();
  render();
  assert.equal(
    root.querySelector(".powerbox-request__from").textContent,
    tr("share.requesting_capability", "Grain Two")
  );

  // Empty candidates render the no-candidates explanation.
  state.powerboxRequest = {
    ...state.powerboxRequest,
    candidates: [],
  };
  render();
  assert.equal(
    root.querySelector(".powerbox-request__empty").textContent,
    tr("powerbox.no_candidates")
  );
  // An explicit error renders instead of the candidate list.
  state.powerboxRequest = {
    ...state.powerboxRequest,
    error: "could not match",
  };
  render();
  assert.equal(
    root.querySelector(".powerbox-request__error").textContent,
    "could not match"
  );
});

// --- Picker actions -------------------------------------------------------

test("grain pick posts the begin payload, clears the picker and replies to the exact origin", async () => {
  const { root, bridge, source, render } = await openPicker();
  const pick = root.querySelector(".powerbox-request__pick");
  assert.ok(pick);
  pick.click();
  // The picker clears as soon as the call starts.
  assert.equal(state.powerboxRequest, null);
  await settle();
  render();

  const call = bridge.callsFor("begin")[0];
  assert.ok(call);
  assert.deepEqual(call.body, {
    requestingGrainId: "g2",
    pickedGrainId: "g1",
    query: ["q1", "q2"],
    queryIndex: 1,
  });
  assert.equal(call.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(source.replies.length, 1);
  assert.deepEqual(source.replies[0], {
    msg: { rpcId: "r1", token: "req-token" },
    origin: ORIGIN_G2,
  });
  assert.notEqual(source.replies[0].origin, "*");
  assert.equal(root.querySelector(".powerbox-request"), null);
});

test("begin failure replies the server message and appends a shell error", async () => {
  const bridge = makeBridge();
  bridge.setImpl("begin", () =>
    response(403, { error: "you no longer have access to the requesting grain" })
  );
  const { root, source, render } = await openPicker({ bridge });
  root.querySelector(".powerbox-request__pick").click();
  await settle();
  render();
  assert.deepEqual(source.replies[0], {
    msg: {
      rpcId: "r1",
      error: "you no longer have access to the requesting grain",
    },
    origin: ORIGIN_G2,
  });
  assert.ok(
    state.errors.includes("you no longer have access to the requesting grain")
  );
  assert.equal(state.powerboxRequest, null);
});

test("a missing grain candidate replies grain_gone and does not call begin", async () => {
  const { bridge, source, render } = await openPicker();
  dispatch({ type: "PowerboxSelectRequest", grainId: "missing" });
  await settle();
  render();
  assert.equal(bridge.callsFor("begin").length, 0);
  assert.equal(source.replies.length, 1);
  assert.deepEqual(source.replies[0], {
    msg: { rpcId: "r1", error: tr("powerbox.grain_gone") },
    origin: ORIGIN_G2,
  });
  assert.equal(state.powerboxRequest, null);
});

test("network candidate host parsing enables Grant and posts parsed hosts", async () => {
  const { root, bridge, source, render } = await openPicker({
    match: () =>
      response(200, {
        candidates: [{ grainId: "", title: "", network: true, queryIndex: 0 }],
      }),
  });
  const input = root.querySelector(".powerbox-request__hosts");
  const grant = root.querySelector(".powerbox-request__grant");
  assert.ok(input);
  assert.equal(grant.hasAttribute("disabled"), true);

  input.value = "example.com, Example.com; 10.0.0.1\nfoo";
  input.dispatchEvent({ type: "input" });
  assert.equal(
    state.powerboxRequest.hosts,
    "example.com, Example.com; 10.0.0.1\nfoo"
  );
  render();
  assert.equal(grant.hasAttribute("disabled"), false);

  grant.click();
  assert.equal(state.powerboxRequest, null);
  await settle();
  render();
  const call = bridge.callsFor("network")[0];
  assert.ok(call);
  assert.deepEqual(call.body, {
    requestingGrainId: "g2",
    hosts: ["example.com", "10.0.0.1", "foo"],
  });
  assert.equal(call.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(source.replies[0], {
    msg: { rpcId: "r1", token: "net-token" },
    origin: ORIGIN_G2,
  });
  assert.equal(root.querySelector(".powerbox-request"), null);
});

test("empty network hosts append no_hosts without calling the bridge", async () => {
  const { root, bridge, render } = await openPicker({
    match: () =>
      response(200, {
        candidates: [{ grainId: "", title: "", network: true, queryIndex: 0 }],
      }),
  });
  const input = root.querySelector(".powerbox-request__hosts");
  input.value = "  , ;\n";
  input.dispatchEvent({ type: "input" });
  render();
  assert.equal(
    root.querySelector(".powerbox-request__grant").hasAttribute("disabled"),
    true
  );
  dispatch({ type: "PowerboxGrantNetworkRequest" });
  await settle();
  render();
  assert.equal(bridge.callsFor("network").length, 0);
  assert.ok(state.errors.includes(tr("powerbox.no_hosts")));
  assert.ok(state.powerboxRequest);
});

test("network failure replies the error and clears the picker", async () => {
  const bridge = makeBridge();
  bridge.setImpl("network", () =>
    response(400, { error: "host 127.0.0.1 is not allowed" })
  );
  const { root, source, render } = await openPicker({
    bridge,
    match: () =>
      response(200, {
        candidates: [{ grainId: "", title: "", network: true, queryIndex: 0 }],
      }),
  });
  const input = root.querySelector(".powerbox-request__hosts");
  input.value = "127.0.0.1";
  input.dispatchEvent({ type: "input" });
  render();
  root.querySelector(".powerbox-request__grant").click();
  await settle();
  render();
  assert.deepEqual(source.replies[0], {
    msg: { rpcId: "r1", error: "host 127.0.0.1 is not allowed" },
    origin: ORIGIN_G2,
  });
  assert.ok(state.errors.includes("host 127.0.0.1 is not allowed"));
  assert.equal(state.powerboxRequest, null);
});

test("cancel buttons, Escape and close reply cancelled to the exact origin", async () => {
  const first = await openPicker();
  first.root.querySelector(".powerbox-request__cancel").click();
  await settle();
  first.render();
  assert.equal(first.source.replies.length, 1);
  assert.deepEqual(first.source.replies[0], {
    msg: { rpcId: "r1", error: tr("powerbox.cancelled") },
    origin: ORIGIN_G2,
  });
  assert.equal(state.powerboxRequest, null);
  assert.equal(first.root.querySelector(".powerbox-request"), null);

  // Escape goes through the core EscapeKey handler.
  const second = await openPicker();
  dispatch({ type: "EscapeKey" });
  await settle();
  second.render();
  assert.equal(second.source.replies.length, 1);
  assert.deepEqual(second.source.replies[0].msg, {
    rpcId: "r1",
    error: tr("powerbox.cancelled"),
  });
  assert.equal(second.source.replies[0].origin, ORIGIN_G2);
  assert.equal(state.powerboxRequest, null);

  // The picker close button cancels too.
  const third = await openPicker();
  const close = third.root.querySelector(".modal-dialog .close-button");
  assert.ok(close);
  close.click();
  await settle();
  third.render();
  assert.equal(third.source.replies.length, 1);
  assert.equal(third.source.replies[0].msg.error, tr("powerbox.cancelled"));
  assert.equal(third.source.replies[0].origin, ORIGIN_G2);
});

test("replies are never posted to the wildcard origin", async () => {
  const { source } = await openPicker();
  assert.equal(source.replies.length, 0);
  await handlePowerboxMessage(
    messageEvent({
      source,
      origin: "*",
    })
  );
  assert.equal(source.replies.length, 0);
  source.replies.length = 0;

  // A valid request that fails to match still replies to its exact origin.
  const bridge = makeBridge();
  bridge.setImpl("match", () => response(400, { error: "malformed query" }));
  const env = setup({ bridge, grains: grains() });
  const failedSource = makeSource();
  await handlePowerboxMessage(
    messageEvent({
      source: failedSource,
      origin: ORIGIN_G2,
    })
  );
  for (const reply of failedSource.replies) {
    assert.equal(reply.origin, ORIGIN_G2);
    assert.notEqual(reply.origin, "*");
  }
  assert.equal(env.bridge.callsFor("match").length, 1);
});

test("postPowerboxReply refuses the wildcard and empty target origins", () => {
  const source = makeSource();
  assert.equal(postPowerboxReply(source, "*", "r1", { token: "secret" }), false);
  assert.equal(postPowerboxReply(source, "", "r1", { token: "secret" }), false);
  assert.equal(source.replies.length, 0);
  assert.equal(
    postPowerboxReply(source, ORIGIN_G2, "r1", { token: "secret" }),
    true
  );
  assertReplyShape(source.replies[0], "r1", "token", "secret");
  assert.equal(source.replies[0].origin, ORIGIN_G2);
});

test("parsePowerboxMessage returns the validated request fields", () => {
  const source = makeSource();
  const parsed = parsePowerboxMessage(
    messageEvent({
      source,
      rpcId: 42,
      query: ["q1", "q2"],
      saveLabel: "label",
    }),
    { root: ROOT, tls: false, grains: grains() }
  );
  assert.equal(parsed.ignore, undefined);
  assert.equal(parsed.origin, ORIGIN_G2);
  assert.equal(parsed.grainId, "g2");
  assert.equal(parsed.source, source);
  assert.equal(parsed.rpcId, 42);
  assert.deepEqual(parsed.query, ["q1", "q2"]);
  assert.equal(parsed.saveLabel, "label");

  const malformed = parsePowerboxMessage(
    messageEvent({ source, query: [{}] }),
    { root: ROOT, tls: false, grains: grains() }
  );
  assert.equal(malformed.malformed, true);
  assert.equal(malformed.rpcId, "r1");
});

test("provider-grain candidate opens the provider modal, delivers the fulfilled token and closes", async () => {
  const { root, bridge, source, render } = await openPicker({
    match: () =>
      response(200, {
        candidates: [
          {
            kind: "provider-grain",
            providerId: "grain:g1",
            grainId: "g1",
            title: "Grain One",
            label: "Grain One",
            quality: "preferred",
            network: false,
            queryIndex: 1,
          },
          {
            kind: "create-new",
            providerId: "pkg:p1:0",
            packageId: "p1",
            title: "Test App",
            label: "Test App",
            actionLabel: "New document",
            quality: "unacceptable",
            network: false,
            queryIndex: 0,
          },
        ],
      }),
  });
  const buttons = root.querySelectorAll(".powerbox-request__pick");
  assert.equal(buttons.length, 1, "unacceptable matches are filtered out");
  assert.ok(buttons[0].textContent.includes("Grain One"));
  assert.ok(buttons[0].textContent.includes(tr("powerbox.quality_preferred")));
  buttons[0].click();
  assert.equal(state.powerboxRequest, null);
  await settle();
  render();

  const sessionCall = bridge.callsFor("providersSession")[0];
  assert.ok(sessionCall);
  assert.equal(sessionCall.body.kind, "request");
  assert.equal(sessionCall.body.providerId, "grain:g1");
  assert.equal(sessionCall.body.requestingGrainId, "g2");
  const providerModal = root.querySelector(".powerbox-provider");
  assert.ok(providerModal);
  const iframe = providerModal.querySelector(".powerbox-provider__frame");
  assert.equal(iframe.getAttribute("src"), "http://ui-g1.example.com/s");

  dispatch({
    type: "PowerboxFulfilled",
    event: { sessionId: "prov-s1", token: "prov-token", done: false },
  });
  await settle();
  render();
  assert.deepEqual(source.replies[0], {
    msg: { rpcId: "r1", token: "prov-token" },
    origin: ORIGIN_G2,
  });
  // The provider modal stays open until closed.
  assert.ok(root.querySelector(".powerbox-provider"));

  root.querySelector(".modal-dialog .close-button").click();
  await settle();
  render();
  assert.equal(root.querySelector(".powerbox-provider"), null);
  assert.equal(bridge.callsFor("providerClose")[0].sessionId, "prov-s1");
});

test("offer modal lists Use with provider choices and opens the offer provider session", async () => {
  const bridge = makeBridge();
  bridge.setImpl("pendingOffers", () =>
    response(200, { offers: [offer("tok1")] })
  );
  bridge.setImpl("offerChoices", () =>
    response(200, {
      candidates: [
        {
          kind: "provider-grain",
          providerId: "grain:g2",
          grainId: "g2",
          label: "Grain Two",
          quality: "acceptable",
          network: false,
          queryIndex: 0,
        },
      ],
    })
  );
  const { root, render } = setup({ bridge });
  dispatch({ type: "OffersLoaded", offers: [offer("tok1")] });
  await settle();
  render();
  const useWith = root.querySelector(".offer-dialog__use-with");
  assert.ok(useWith, "Use with choice rendered in the offer modal");
  assert.equal(useWith.textContent, "Grain Two");
  useWith.click();
  await settle();
  render();
  const call = bridge.callsFor("providersSession")[0];
  assert.ok(call);
  assert.equal(call.body.kind, "offer");
  assert.equal(call.body.offerToken, "tok1");
  assert.equal(call.body.providerId, "grain:g2");
  assert.ok(root.querySelector(".powerbox-provider__frame"));
});

test("offer dialog target picker lists owned live grains and sends targetGrainId", async () => {
  const bridge = makeBridge();
  const targetGrains = {
    g1: grain("g1", "Grain One", { owned: true }),
    g2: grain("g2", "Grain Two", { owned: true }),
    g3: grain("g3", "Shared Grain", { owned: false }),
  };
  const { root, render } = setup({
    bridge,
    grains: targetGrains,
  });

  // Only owned grains are offered, and the offering grain itself is excluded.
  state.offers = [offer("a", { grainId: "g1" })];
  render();
  let dialog = root.querySelector(".offer-dialog");
  const select = dialog.querySelector(".offer-dialog__target");
  assert.ok(select, "the target select is rendered");
  const options = select.querySelectorAll("option");
  assert.deepEqual(
    options.map((option) => option.getAttribute("value")),
    ["", "g2"]
  );
  assert.equal(options[0].textContent, tr("offer.target_none"));
  assert.equal(options[1].textContent, "Grain Two");
  const label = dialog.querySelector(".offer-dialog__target-label");
  assert.equal(label.getAttribute("for"), "offer-target");
  assert.equal(label.textContent, tr("offer.target_label"));

  // add carries the selected target.
  select.value = "g2";
  dialog.querySelector(".offer-dialog__add").click();
  await settle();
  assert.deepEqual(bridge.callsFor("accept")[0].body, {
    action: "add",
    targetGrainId: "g2",
  });

  // save carries it too.
  state.grains = targetGrains; // the post-accept grains reload replaced it
  state.offers = [offer("b", { grainId: "g1" })];
  render();
  dialog = root.querySelector(".offer-dialog");
  dialog.querySelector(".offer-dialog__target").value = "g2";
  dialog.querySelector(".offer-dialog__save").click();
  await settle();
  assert.deepEqual(bridge.callsFor("accept")[1].body, {
    action: "save",
    targetGrainId: "g2",
  });

  // open never sends a target even when one is selected.
  state.grains = targetGrains;
  state.offers = [offer("c", { grainId: "g1" })];
  render();
  dialog = root.querySelector(".offer-dialog");
  dialog.querySelector(".offer-dialog__target").value = "g2";
  dialog.querySelector(".offer-dialog__open").click();
  await settle();
  assert.deepEqual(bridge.callsFor("accept")[2].body, { action: "open" });

  // dismiss never sends a target either.
  state.grains = targetGrains;
  state.offers = [offer("d", { grainId: "g1" })];
  render();
  dialog = root.querySelector(".offer-dialog");
  dialog.querySelector(".offer-dialog__target").value = "g2";
  dialog.querySelector(".offer-dialog__dismiss").click();
  await settle();
  assert.deepEqual(bridge.callsFor("accept")[3].body, { action: "dismiss" });
});

test("offer dialog target picker keeps the add body unchanged with no owned grains", async () => {
  const bridge = makeBridge();
  const { root, render } = setup({
    bridge,
    grains: {
      g1: grain("g1", "Grain One", { owned: true }),
      g2: grain("g2", "Shared Grain", { owned: false }),
    },
  });
  state.offers = [offer("a", { grainId: "g1" })];
  render();
  const dialog = root.querySelector(".offer-dialog");
  assert.equal(dialog.querySelector(".offer-dialog__target"), null);
  dialog.querySelector(".offer-dialog__add").click();
  await settle();
  assert.deepEqual(bridge.callsFor("accept")[0].body, { action: "add" });
});
