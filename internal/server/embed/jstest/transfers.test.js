// M17-09: grain transfers page (shell) tests.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/transfers.js");
const {
  dispatch,
  getRouteView,
  resetState,
  state,
  TRANSFER_POLL_MS,
} = await import("../shell/state.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

const TOKEN = "ab".repeat(32);

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body === undefined ? {} : body),
  };
}

function transferRow(extra = {}) {
  return {
    id: "tfail",
    direction: "incoming",
    status: "completed",
    source: "https://peer.example",
    createdAt: "2026-01-02T03:04:05Z",
    expiresAt: "2026-01-03T03:04:05Z",
    grains: [],
    ...extra,
  };
}

// makeBridge fakes the /transfers API family, records calls and lets a test
// override any endpoint or payload.
function makeBridge() {
  const calls = [];
  const handlers = {};
  let listPayload = {
    transfers: [],
    enabled: true,
    offline: false,
    maxActive: 1,
    allowPrivate: false,
  };
  let ownedPayload = {
    grains: [
      { id: "grain123", title: "Alpha", appId: "app123", appVersion: 7, packageId: "pkg1", size: 10 },
    ],
  };
  let previewPayload = {
    grains: [
      { id: "g1", title: "Good", appId: "app123", appVersion: 7, size: 10 },
      { id: "g2", title: "Missing", appId: "appMissing", appVersion: 1, size: 10 },
    ],
  };

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const headers = init.headers || {};
    let jsonBody;
    if (typeof init.body === "string" && init.body !== "") {
      try {
        jsonBody = JSON.parse(init.body);
      } catch {
        jsonBody = undefined;
      }
    }
    const call = {
      method,
      path,
      headers,
      jsonBody,
      name: "",
      param: "",
    };
    calls.push(call);

    if (method === "GET" && path === "/transfers") {
      call.name = "list";
    } else if (method === "GET" && path === "/transfers/outgoing/grains") {
      call.name = "ownedGrains";
    } else if (method === "POST" && path === "/transfers/outgoing") {
      call.name = "createOutgoing";
    } else if (method === "POST" && path === "/transfers/incoming") {
      call.name = jsonBody && Array.isArray(jsonBody.grains) ? "startIncoming" : "previewIncoming";
    } else if (method === "POST" && /^\/transfers\/incoming\/([^/]+)\/cancel$/.test(path)) {
      call.name = "cancelIncoming";
      call.param = decodeURIComponent(path.match(/\/incoming\/([^/]+)\//)[1]);
    } else if (method === "POST" && /^\/transfers\/outgoing\/([^/]+)\/cancel$/.test(path)) {
      call.name = "cancelOutgoing";
      call.param = decodeURIComponent(path.match(/\/outgoing\/([^/]+)\//)[1]);
    } else if (method === "POST" && /^\/transfers\/incoming\/([^/]+)\/retry$/.test(path)) {
      call.name = "retry";
      call.param = decodeURIComponent(path.match(/\/incoming\/([^/]+)\//)[1]);
    }
    if (call.name === "") {
      return response(404, { error: "not found" });
    }
    if (handlers[call.name]) {
      return handlers[call.name](call);
    }
    switch (call.name) {
      case "list":
        return response(200, listPayload);
      case "ownedGrains":
        return response(200, ownedPayload);
      case "createOutgoing":
        return response(200, {
          id: "tout",
          token: TOKEN,
          listUrl: "http://example.com/transfers/list",
          backupUrl: "http://example.com/transfers/backup/{grainId}",
          expiresAt: "2026-01-03T03:04:05Z",
        });
      case "previewIncoming":
        return response(200, previewPayload);
      case "startIncoming":
        return response(202, transferRow({ id: "tnew", status: "pending" }));
      case "cancelIncoming":
      case "cancelOutgoing":
      case "retry":
        return response(200, transferRow());
      default:
        return response(404, { error: "not found" });
    }
  }

  return {
    calls,
    fetch: fetchImpl,
    setHandler(name, fn) {
      handlers[name] = fn;
    },
    setList(payload) {
      listPayload = payload;
    },
    setOwned(payload) {
      ownedPayload = payload;
    },
    setPreview(payload) {
      previewPayload = payload;
    },
    callsFor(name) {
      return calls.filter((call) => call.name === name);
    },
  };
}

function setup(bridge) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  if (bridge) {
    configureAPI({ csrf: "csrf-token", fetch: bridge.fetch });
  }
  return dom;
}

function renderRoute() {
  const routeView = getRouteView("transfers");
  assert.ok(routeView, "transfers route is registered");
  return routeView(state, {}, {
    dispatch,
    t: state.l10n.t,
    actions: {},
  });
}

async function settle(ticks = 8) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

test("TestTransfersShellOutgoingTokenShownOnceAndCopied", async () => {
  const bridge = makeBridge();
  const dom = setup(bridge);
  const copied = [];
  dom.window.navigator = {
    clipboard: {
      writeText: async (text) => {
        copied.push(text);
      },
    },
  };

  dispatch({ type: "Navigate", hash: "#/transfers" });
  await settle();
  assert.equal(bridge.callsFor("list").length, 1);
  assert.equal(bridge.callsFor("ownedGrains").length, 1);

  let node = renderRoute();
  assert.match(node.textContent, /Transfers/);
  const ownedBox = node.querySelector(".transfers__owned-grain");
  assert.ok(ownedBox, "owned grain picker is rendered");
  ownedBox.dispatchEvent({ type: "change" });
  const dest = node.querySelector("#transfers-destination");
  dest.value = "https://peer.example";
  dest.dispatchEvent({ type: "input" });
  node = renderRoute();

  node.querySelector(".transfers__create").click();
  await settle();

  const create = bridge.callsFor("createOutgoing")[0];
  assert.ok(create);
  assert.equal(create.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(create.jsonBody, {
    destination: "https://peer.example",
    grainIds: ["grain123"],
  });

  node = renderRoute();
  const shown = node.querySelector(".transfers__shown");
  assert.ok(shown);
  assert.equal(shown.hasAttribute("hidden"), false, "token box is visible");
  assert.equal(node.querySelector(".transfers__token").textContent, TOKEN);
  assert.equal(
    node.querySelector(".transfers__url").textContent,
    "http://example.com/transfers/list"
  );

  node.querySelector(".transfers__copy-token").click();
  assert.deepEqual(copied, [TOKEN]);
  assert.equal(
    node.querySelector(".transfers__copy-status").textContent,
    "Copied to the clipboard."
  );

  // Dismissing clears the once-only box; history never carries the token.
  node.querySelector(".transfers__dismiss").click();
  await settle();
  node = renderRoute();
  assert.equal(node.querySelector(".transfers__shown").hasAttribute("hidden"), true);
  assert.equal(state.transferShown, null);
  assert.equal(node.textContent.includes(TOKEN), false);
  assert.equal(
    bridge.callsFor("list").some((call) => JSON.stringify(call.jsonBody || {}).includes(TOKEN)),
    false
  );

  // History shows the outgoing token as active with expiry, without a token.
  dispatch({
    type: "TransfersLoaded",
    transfers: [
      transferRow({
        id: "tout",
        direction: "outgoing",
        destination: "https://peer.example",
        status: "active",
        grains: [
          { grainId: "grain123", title: "Alpha", status: "available" },
        ],
      }),
    ],
    policy: { enabled: true, offline: false, maxActive: 1, allowPrivate: false },
  });
  node = renderRoute();
  assert.match(node.querySelector(".transfers__list").textContent, /active/);
  assert.match(node.querySelector(".transfers__list").textContent, /Alpha/);
  assert.equal(node.querySelector(".transfers__list").textContent.includes(TOKEN), false);
});

test("TestTransfersShellIncomingPerGrainFailureAndRetry", async () => {
  const bridge = makeBridge();
  setup(bridge);
  bridge.setList({
    transfers: [
      transferRow({
        id: "tfail",
        status: "completed",
        grains: [
          { grainId: "remoteGood", title: "Good", status: "done", localGrainId: "local1" },
          {
            grainId: "remoteMissing",
            title: "Missing",
            status: "failed",
            reason: "appMissing is not installed on this server",
          },
        ],
      }),
    ],
    enabled: true,
    offline: false,
    maxActive: 1,
    allowPrivate: false,
  });

  dispatch({ type: "Navigate", hash: "#/transfers" });
  await settle();
  let node = renderRoute();

  const progress = node.querySelector(".transfers__progress");
  assert.equal(progress.getAttribute("role"), "status");
  assert.equal(progress.getAttribute("aria-live"), "polite");
  assert.equal(progress.textContent, "No transfers in progress.");

  const list = node.querySelector(".transfers__list");
  assert.match(list.textContent, /restored/);
  assert.match(list.textContent, /failed/);
  assert.match(list.textContent, /appMissing is not installed on this server/);

  const retry = node.querySelector(".transfers__retry");
  assert.ok(retry, "failed grain has a retry control");
  retry.click();
  await settle();
  const retryCall = bridge.callsFor("retry")[0];
  assert.ok(retryCall);
  assert.equal(retryCall.param, "tfail");
  assert.equal(retryCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(retryCall.jsonBody, { grainIds: ["remoteMissing"] });

  // An in-progress incoming transfer shows per-grain progress and a cancel
  // control in a live region. The bridge returns the running transfer when
  // the cancel reloads the list, so polling continues.
  bridge.setList({
    transfers: [
      transferRow({
        id: "trun",
        status: "running",
        grains: [
          { grainId: "a", title: "One", status: "downloading" },
          { grainId: "b", title: "Two", status: "pending" },
        ],
      }),
    ],
    enabled: true,
    offline: false,
    maxActive: 1,
    allowPrivate: false,
  });
  dispatch({
    type: "TransfersLoaded",
    transfers: [
      transferRow({
        id: "trun",
        status: "running",
        grains: [
          { grainId: "a", title: "One", status: "downloading" },
          { grainId: "b", title: "Two", status: "pending" },
        ],
      }),
    ],
    policy: { enabled: true, offline: false, maxActive: 1, allowPrivate: false },
  });
  node = renderRoute();
  assert.equal(
    node.querySelector(".transfers__progress").textContent,
    "1 transfer(s) in progress."
  );
  const text = node.querySelector(".transfers__list").textContent;
  assert.match(text, /downloading/);
  assert.match(text, /pending/);
  node.querySelector(".transfers__cancel").click();
  await settle();
  const cancelCall = bridge.callsFor("cancelIncoming")[0];
  assert.ok(cancelCall);
  assert.equal(cancelCall.param, "trun");
  assert.equal(state.transferPolling, true, "active transfers keep polling");

  // Once the transfer finishes the poll chain stops.
  dispatch({
    type: "TransfersLoaded",
    transfers: [transferRow({ id: "trun", status: "completed", grains: [] })],
    policy: { enabled: true, offline: false, maxActive: 1, allowPrivate: false },
  });
  assert.equal(state.transferPolling, false);
  assert.ok(TRANSFER_POLL_MS > 0);
});

test("TestTransfersShellDisabledHidesControls", async () => {
  const bridge = makeBridge();
  setup(bridge);
  bridge.setList({
    transfers: [],
    enabled: false,
    offline: false,
    maxActive: 1,
    allowPrivate: false,
  });

  dispatch({ type: "Navigate", hash: "#/transfers" });
  await settle();
  // The grain picker is not even requested while transfers are disabled.
  assert.equal(bridge.callsFor("ownedGrains").length, 0);

  let node = renderRoute();
  const disabled = node.querySelector(".transfers__disabled");
  assert.equal(disabled.hasAttribute("hidden"), false);
  assert.match(disabled.textContent, /disabled by the server administrator/);
  assert.equal(node.querySelector(".transfers__outgoing-form").hasAttribute("hidden"), true);
  assert.equal(node.querySelector(".transfers__incoming-form").hasAttribute("hidden"), true);
  assert.equal(node.querySelector(".transfers__create").hasAttribute("disabled"), true);
  assert.equal(node.querySelector(".transfers__preview").hasAttribute("disabled"), true);

  // Offline mode hides only the incoming controls and explains why.
  dispatch({
    type: "TransfersLoaded",
    transfers: [],
    policy: { enabled: true, offline: true, maxActive: 1, allowPrivate: false },
  });
  node = renderRoute();
  assert.equal(node.querySelector(".transfers__disabled").hasAttribute("hidden"), true);
  assert.equal(node.querySelector(".transfers__outgoing-form").hasAttribute("hidden"), false);
  assert.equal(node.querySelector(".transfers__incoming-form").hasAttribute("hidden"), true);
  const offline = node.querySelector(".transfers__offline");
  assert.equal(offline.hasAttribute("hidden"), false);
  assert.match(offline.textContent, /offline mode/);
});

test("TestTransfersShellIncomingPreviewAndConfirm", async () => {
  const bridge = makeBridge();
  setup(bridge);

  dispatch({ type: "Navigate", hash: "#/transfers" });
  await settle();
  let node = renderRoute();

  const source = node.querySelector("#transfers-source");
  source.value = "https://peer.example";
  source.dispatchEvent({ type: "input" });
  const tokenInput = node.querySelector("#transfers-token");
  tokenInput.value = "short";
  tokenInput.dispatchEvent({ type: "input" });
  node = renderRoute();
  node.querySelector(".transfers__preview").click();
  await settle();
  assert.equal(bridge.callsFor("previewIncoming").length, 0);
  node = renderRoute();
  const error = node.querySelector(".transfers__incoming-error");
  assert.equal(error.hasAttribute("hidden"), false);
  assert.match(error.textContent, /64 lowercase hexadecimal/);

  tokenInput.value = TOKEN;
  tokenInput.dispatchEvent({ type: "input" });
  node = renderRoute();
  node.querySelector(".transfers__preview").click();
  await settle();
  const preview = bridge.callsFor("previewIncoming")[0];
  assert.ok(preview);
  assert.deepEqual(preview.jsonBody, { source: "https://peer.example", token: TOKEN });
  assert.equal(preview.headers["X-Tempest-CSRF"], "csrf-token");

  node = renderRoute();
  assert.equal(node.querySelector(".transfers__incoming-form").hasAttribute("hidden"), true);
  const boxes = node.querySelectorAll(".transfers__preview-grain");
  assert.equal(boxes.length, 2);
  assert.equal(boxes.every((box) => box.checked), true);
  assert.match(node.textContent, /will be restored into your account/);

  // Uncheck the second grain and confirm.
  boxes[1].dispatchEvent({ type: "change" });
  node = renderRoute();
  node.querySelector(".transfers__confirm").click();
  await settle();
  const started = bridge.callsFor("startIncoming")[0];
  assert.ok(started);
  assert.equal(started.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(started.jsonBody, {
    source: "https://peer.example",
    token: TOKEN,
    grains: ["g1"],
  });
  node = renderRoute();
  assert.equal(state.transferIncomingPreviewed, false);
  assert.equal(node.querySelector(".transfers__preview-box").hasAttribute("hidden"), true);
  assert.equal(node.querySelector(".transfers__incoming-form").hasAttribute("hidden"), false);
});
