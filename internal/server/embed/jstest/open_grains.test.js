import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/grains.js");
const { createShellView } = await import("../shell/views/shell.js");
const {
  closeGrain,
  dispatch,
  getRouteView,
  installWindowListeners,
  loadGrains,
  resetState,
  state,
} = await import("../shell/state.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");
const { StorageKey, encode, decode } = await import("../shell/tabs.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

const BASE64URL =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
function grainID(n) {
  const buf = new Array(16).fill(0);
  for (let i = 0; i < 16; i++) buf[i] = i;
  buf[15] = n & 0xff;
  let out = "";
  for (let i = 0; i < buf.length; i += 3) {
    const a = buf[i];
    const b = i + 1 < buf.length ? buf[i + 1] : 0;
    const c = i + 2 < buf.length ? buf[i + 2] : 0;
    const t = (a << 16) | (b << 8) | c;
    out += BASE64URL[(t >> 18) & 0x3f];
    out += BASE64URL[(t >> 12) & 0x3f];
    if (i + 1 < buf.length) out += BASE64URL[(t >> 6) & 0x3f];
    if (i + 2 < buf.length) out += BASE64URL[t & 0x3f];
  }
  return out;
}

const ID_A = grainID(1);
const ID_B = grainID(2);
const ID_C = grainID(3);
const TAB_ID = "AAAAAAAAAAAAAAAAAAAAAA";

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

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

function textResponse(status, text) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => text,
  };
}

function makeFakeServer(initial = {}) {
  const snapshot = {
    grains: (initial.grains || []).map((g) => ({ ...g })),
    trashed: (initial.trashed || []).map((g) => ({ ...g })),
    ...(Array.isArray(initial.views)
      ? { views: initial.views.map((v) => ({ ...v })) }
      : {}),
  };
  const calls = [];
  const failures = new Map();
  const opts = {
    restoreResponse: null,
    restoreThrow: false,
  };

  async function fetchImpl(path, init) {
    const method = (init && init.method) || "GET";
    const body = init ? init.body : undefined;
    let parsedBody;
    if (typeof body === "string" && body !== "") {
      try {
        parsedBody = JSON.parse(body);
      } catch {
        parsedBody = undefined;
      }
    } else if (body && typeof body === "object") {
      parsedBody = body;
    }
    calls.push({
      method,
      path,
      headers: init ? init.headers || {} : {},
      credentials: init ? init.credentials : undefined,
      body,
    });
    const key = `${method} ${path}`;
    if (failures.has(key)) {
      const f = failures.get(key);
      return response(f.status, { error: f.error });
    }
    if (method === "POST" && path === "/grain/restore") {
      if (opts.restoreThrow) {
        throw new Error("network down");
      }
      if (opts.restoreResponse) {
        return opts.restoreResponse;
      }
      return textResponse(200, "ok");
    }
    if (method === "GET" && path === "/shell/api/grains") {
      return response(200, snapshot);
    }
    const match = path.match(/^\/shell\/api\/grains\/([^/]+)\/([a-z-]+)$/);
    if (method === "POST" && match) {
      const id = decodeURIComponent(match[1]);
      const action = match[2];
      const live = snapshot.grains.findIndex((g) => g.id === id);
      const trashed = snapshot.trashed.findIndex((g) => g.id === id);
      const list = live >= 0 ? snapshot.grains : snapshot.trashed;
      const index = live >= 0 ? live : trashed;
      if (index < 0) {
        return response(404, { error: "no such grain" });
      }
      const item = list[index];
      switch (action) {
        case "rename": {
          const title = String((parsedBody && parsedBody.title) || "").trim();
          item.title = title;
          return response(200, { id, title });
        }
        case "restart":
          return response(200, { ok: true });
        case "trash":
          snapshot.grains = snapshot.grains.filter((g) => g.id !== id);
          snapshot.trashed.push(item);
          return response(200, { ok: true });
        case "restore":
          snapshot.trashed = snapshot.trashed.filter((g) => g.id !== id);
          snapshot.grains.push(item);
          return response(200, { ok: true });
        case "delete":
          snapshot.trashed = snapshot.trashed.filter((g) => g.id !== id);
          return response(200, { ok: true });
        default:
          return response(404, { error: "unknown action" });
      }
    }
    return response(404, { error: "not found" });
  }

  return { snapshot, calls, failures, opts, fetch: fetchImpl };
}

function setup(server, options = {}) {
  const dom = installDOM();
  dom.window.location.protocol = options.protocol || "http:";
  dom.window.location.host = options.host || "example.com";
  dom.window.sessionStorage.setItem("tempest-tab-id", TAB_ID);
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  if (options.hasUser !== false) {
    state.session = {
      hasUser: true,
      isAdmin: false,
      isAnonymous: false,
      locale: "en",
    };
  }
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  installWindowListeners(dom.window);
  return { ...dom, root, server, view };
}

function render(view) {
  view.update(state);
}

function renderRoute(name) {
  const routeView = getRouteView(name);
  assert.ok(routeView, `route ${name} is registered`);
  return routeView(state, {}, {
    dispatch,
    t: state.l10n.t,
    actions: {},
  });
}

async function settle(ticks = 6) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

// captureLongTimers replaces setTimeout for >= 1 s delays so a test can fire
// the deferred backup-download cleanup itself; short 0 ms settle timers still
// run normally.
function captureLongTimers() {
  const realSetTimeout = globalThis.setTimeout;
  const timers = [];
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (typeof ms === "number" && ms >= 1000) {
      timers.push({ fn, ms, fired: false });
      return timers.length;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  return {
    timers,
    restore() {
      globalThis.setTimeout = realSetTimeout;
    },
    async fire(ms) {
      const timer = timers.find(
        (candidate) => !candidate.fired && candidate.ms === ms
      );
      if (!timer) {
        throw new Error(`no pending ${ms} ms timer`);
      }
      timer.fired = true;
      timer.fn();
    },
  };
}

test("opening a grain creates a slot and closing/reopening reuses it without touching another iframe", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha"), grain(ID_B, "Beta")],
  });
  const { root, view } = setup(server);
  await loadGrains();

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  render(view);
  assert.equal(state.openGrains[ID_A].domIndex, 0);
  assert.deepEqual(state.grainDomOrder, [ID_A]);
  let iframes = root.querySelectorAll(".grain-iframe");
  assert.equal(iframes.length, 1);
  const iframeA = iframes[0];
  const content = root.querySelector(".main-ui__content");
  assert.equal(content.children[content.children.length - 1], iframeA);

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_B });
  render(view);
  assert.deepEqual(state.grainDomOrder, [ID_A, ID_B]);
  iframes = root.querySelectorAll(".grain-iframe");
  assert.equal(iframes.length, 2);
  assert.equal(iframes[0], iframeA, "first iframe node is never recreated");
  const iframeB = iframes[1];

  dispatch({ type: "CloseGrain", id: ID_A });
  render(view);
  assert.equal(state.openGrains[ID_A], undefined);
  assert.deepEqual(state.grainDomOrder, ["", ID_B]);
  iframes = root.querySelectorAll(".grain-iframe");
  assert.equal(iframes.length, 1);
  assert.equal(iframes[0], iframeB, "closing A leaves B's iframe node intact");
  assert.ok(
    content.children[content.children.length - 2].classList.contains("dummy-node"),
    "the freed slot renders as a dummy node"
  );

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  render(view);
  assert.equal(state.openGrains[ID_A].domIndex, 0, "reopening reuses slot 0");
  assert.deepEqual(state.grainDomOrder, [ID_A, ID_B]);
  iframes = root.querySelectorAll(".grain-iframe");
  assert.equal(iframes.length, 2);
  assert.equal(iframes[1], iframeB, "reopening A keeps B's iframe identity");
  assert.notEqual(iframes[0], iframeB);

  // Closing the focused grain leaves the grain page for the list.
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_B });
  render(view);
  dispatch({ type: "CloseGrain", id: ID_B });
  render(view);
  assert.deepEqual(state.focus, { name: "grains", params: {} });
  assert.equal(state.focusedGrain, "");
});

test("sidebar keeps the focused grain on top and sorts the rest case-insensitively", async () => {
  const server = makeFakeServer({
    grains: [
      grain(ID_A, "beta"),
      grain(ID_B, "Alpha"),
      grain(ID_C, "Gamma"),
    ],
  });
  const { root, view } = setup(server);
  await loadGrains();

  for (const id of [ID_A, ID_B, ID_C]) {
    dispatch({ type: "Navigate", hash: "#/grain/" + id });
  }
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  render(view);
  const titles = () =>
    root.querySelectorAll(".open-grain-tab__title").map((n) => n.textContent);
  assert.deepEqual(titles(), ["beta", "Alpha", "Gamma"]);

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_C });
  render(view);
  assert.deepEqual(titles(), ["Gamma", "Alpha", "beta"]);
});

test("iframe src matches the wasm formula, updates in place and tracks active class", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { sessionToken: "tok-a" })],
  });
  const { root, view } = setup(server, {
    protocol: "https:",
    host: "example.com",
  });
  await loadGrains();

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A + "/sub/page" });
  render(view);
  const iframe = root.querySelector(".grain-iframe");
  assert.ok(iframe);
  assert.equal(
    iframe.getAttribute("src"),
    `https://ui-${ID_A}.example.com/_sandstorm-init` +
      `?path=%2Fsub%2Fpage&sandstorm-sid=tok-a&sandstorm-tab=${TAB_ID}`
  );
  assert.equal(iframe.getAttribute("title"), "Alpha");
  assert.equal(iframe.className, "grain-iframe");

  // Restart bumps reloadCount and the same iframe node's src gains
  // sandstorm-reload in sorted key order.
  dispatch({ type: "RestartGrain", id: ID_A });
  await settle();
  assert.equal(state.openGrains[ID_A].reloadCount, 1);
  render(view);
  assert.equal(root.querySelector(".grain-iframe"), iframe, "node identity kept");
  assert.equal(
    iframe.getAttribute("src"),
    `https://ui-${ID_A}.example.com/_sandstorm-init` +
      `?path=%2Fsub%2Fpage&sandstorm-reload=1&sandstorm-sid=tok-a&sandstorm-tab=${TAB_ID}`
  );

  // Leaving the grain page hides the iframe with the inactive class.
  dispatch({ type: "Navigate", hash: "#/grains" });
  render(view);
  assert.equal(root.querySelector(".grain-iframe"), iframe);
  assert.ok(iframe.classList.contains("grain-iframe--inactive"));

  // Opening at the root path uses "/" and shows it again.
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  render(view);
  assert.equal(
    iframe.getAttribute("src"),
    `https://ui-${ID_A}.example.com/_sandstorm-init` +
      `?path=%2F&sandstorm-reload=1&sandstorm-sid=tok-a&sandstorm-tab=${TAB_ID}`
  );
  assert.equal(iframe.className, "grain-iframe");

  // share-grain displays the iframe; grain-settings hides it (Focus.HasGrain).
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  render(view);
  assert.equal(iframe.className, "grain-iframe");

  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  render(view);
  assert.ok(iframe.classList.contains("grain-iframe--inactive"));
});

test("a grain deep link focuses the grain and sets its path", async () => {
  const server = makeFakeServer({ grains: [grain(ID_A, "Alpha")] });
  const { view } = setup(server);
  await loadGrains();

  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A + "/sub/page" });
  assert.deepEqual(state.focus, {
    name: "grain",
    params: { id: ID_A, path: "sub/page" },
  });
  assert.equal(state.focusedGrain, ID_A);
  assert.equal(state.openGrains[ID_A].path, "sub/page");
  assert.equal(state.openGrains[ID_A].domIndex, 0);
  render(view);
  assert.equal(
    state.grainDomOrder[0],
    ID_A,
    "the deep-linked grain occupies slot 0"
  );
});

test("tab restore keeps old grain-id tabs and saved view-id tabs", async () => {
  const VIEW_A = "AAAAAAAAAAAAAAAAAAAAAB";
  const viewRow = (viewId, grainId, title, extra = {}) => ({
    viewId,
    grainId,
    title,
    isRoot: false,
    appId: "app1",
    iconUrl: "/app-icon/app1/grain",
    permissions: [true],
    sharingScope: "grain",
    sessionToken: "vtok-" + viewId,
    ...extra,
  });
  const server = makeFakeServer({
    grains: [
      grain(ID_A, "Alpha", { sessionToken: "tok-root" }),
      grain(ID_B, "Beta", { sessionToken: "tok-b" }),
    ],
    views: [
      viewRow(ID_A, ID_A, "Alpha", { isRoot: true, sessionToken: "tok-root" }),
      viewRow(ID_B, ID_B, "Beta", { isRoot: true, sessionToken: "tok-b" }),
      viewRow(VIEW_A, ID_A, "Saved doc", { sessionToken: "vtok-view" }),
    ],
  });
  const { root, view, window } = setup(server);
  window.localStorage.setItem(
    StorageKey,
    encode(VIEW_A, [
      { id: ID_A, path: "" },
      { id: VIEW_A, path: "doc/1" },
      { id: ID_B, path: "" },
    ])
  );
  await loadGrains();

  assert.ok(state.openGrains[ID_A], "old grain-id tab restores");
  assert.ok(state.openGrains[ID_B], "old grain-id tab restores");
  assert.ok(state.openGrains[VIEW_A], "view-id tab restores");
  assert.equal(state.openGrains[VIEW_A].grainId, ID_A);
  assert.equal(state.openGrains[VIEW_A].path, "doc/1");
  assert.equal(state.focusedView, VIEW_A);
  assert.equal(state.focus.name, "view");
  assert.deepEqual(state.focus.params, { id: VIEW_A, path: "doc/1" });

  render(view);
  let frames = root.querySelectorAll(".grain-iframe");
  assert.equal(frames.length, 3);
  const byTitle = (node) => node.getAttribute("title");
  const rootFrame = frames.find((f) => byTitle(f) === "Alpha");
  const viewFrame = frames.find((f) => byTitle(f) === "Saved doc");
  assert.ok(rootFrame);
  assert.ok(viewFrame);
  assert.match(rootFrame.getAttribute("src"), /sandstorm-sid=tok-root/);
  assert.match(viewFrame.getAttribute("src"), /sandstorm-sid=vtok-view/);
  assert.match(viewFrame.getAttribute("src"), /ui-/);
  assert.match(viewFrame.getAttribute("src"), new RegExp("ui-" + ID_A));
  assert.equal(viewFrame.className, "grain-iframe");
  assert.ok(rootFrame.className.includes("grain-iframe--inactive"));

  // A deep link to the view keeps its hash route and path.
  dispatch({ type: "Navigate", hash: "#/view/" + VIEW_A + "/other" });
  assert.deepEqual(state.focus, {
    name: "view",
    params: { id: VIEW_A, path: "other" },
  });
  render(view);
  frames = root.querySelectorAll(".grain-iframe");
  const moved = frames.find((f) => byTitle(f) === "Saved doc");
  assert.match(moved.getAttribute("src"), /path=%2Fother/);
  assert.equal(moved.className, "grain-iframe");

  // Closing the view tab leaves the parent grain's root tab open.
  dispatch({ type: "CloseGrain", id: VIEW_A });
  assert.equal(state.openGrains[VIEW_A], undefined);
  assert.ok(state.openGrains[ID_A]);
});

test("tab restore after the first snapshot drops unknown ids and persists focus", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha"), grain(ID_C, "Charlie")],
  });
  const { window } = setup(server);
  window.localStorage.setItem(
    StorageKey,
    encode(ID_C, [
      { id: ID_A, path: "a" },
      { id: ID_B, path: "b" },
      { id: ID_C, path: "c" },
    ])
  );
  await loadGrains();

  assert.equal(state.openGrains[ID_A].path, "a");
  assert.equal(state.openGrains[ID_C].path, "c");
  assert.equal(state.openGrains[ID_B], undefined, "missing grain dropped");
  assert.deepEqual(state.focus, {
    name: "grain",
    params: { id: ID_C, path: "c" },
  });
  assert.equal(state.focusedGrain, ID_C);
  const stored = decode(window.localStorage.getItem(StorageKey));
  assert.deepEqual(
    stored.tabs.map((t) => t.id).sort(),
    [ID_A, ID_C].sort()
  );
  assert.equal(stored.focused, ID_C);
});

test("tab restore does not override an explicit deep link's focus", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha"), grain(ID_B, "Beta")],
  });
  const { window } = setup(server);
  window.localStorage.setItem(
    StorageKey,
    encode(ID_B, [
      { id: ID_A, path: "saved-a" },
      { id: ID_B, path: "saved-b" },
    ])
  );
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A + "/deep/path" });
  await loadGrains();

  assert.deepEqual(state.focus, {
    name: "grain",
    params: { id: ID_A, path: "deep/path" },
  });
  assert.equal(state.focusedGrain, ID_A);
  assert.equal(state.openGrains[ID_A].path, "deep/path");
  assert.equal(state.openGrains[ID_B].path, "saved-b");
  const stored = decode(window.localStorage.getItem(StorageKey));
  assert.equal(stored.focused, ID_A);
});

test("pagehide flushes tab state only after the first snapshot", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha"), grain(ID_B, "Beta")],
  });
  const { window } = setup(server);
  const saved = encode(ID_A, [
    { id: ID_A, path: "keep" },
    { id: ID_B, path: "saved-b" },
  ]);
  window.localStorage.setItem(StorageKey, saved);

  // Before the first snapshot, pagehide must not erase the saved list.
  window.dispatchEvent({ type: "pagehide" });
  assert.equal(window.localStorage.getItem(StorageKey), saved);

  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_B + "/new/path" });
  window.localStorage.removeItem(StorageKey);
  window.dispatchEvent({ type: "pagehide" });
  const stored = decode(window.localStorage.getItem(StorageKey));
  const tabB = stored.tabs.find((tab) => tab.id === ID_B);
  assert.ok(tabB);
  assert.equal(tabB.path, "new/path");
  assert.equal(stored.focused, ID_B);
});

test("restore backup upload posts the raw file and maps success and failures", async () => {
  const server = makeFakeServer({ grains: [grain(ID_A, "Alpha")] });
  const { view } = setup(server);
  await loadGrains();
  render(view); // render the shell so the grain list route is exercised via state
  const list = renderRoute("grains");

  const input = list.querySelector("input[name='grain-backup']");
  assert.ok(input, "restore input shown for a user");
  assert.equal(input.getAttribute("type"), "file");
  assert.equal(input.getAttribute("accept"), ".zip,application/zip");
  const label = list.querySelector("label[for='grain-backup']");
  assert.equal(label.textContent, "Restore a grain from a backup file");

  const file = { name: "backup.zip" };
  const getsBefore = server.calls.filter(
    (c) => c.method === "GET" && c.path === "/shell/api/grains"
  ).length;
  input.files = [file];
  input.dispatchEvent({ type: "change" });
  await settle();
  const restoreCall = server.calls.find((c) => c.path === "/grain/restore");
  assert.ok(restoreCall);
  assert.equal(restoreCall.method, "POST");
  assert.equal(restoreCall.credentials, "same-origin");
  assert.equal(restoreCall.headers["Content-Type"], "application/zip");
  assert.equal(restoreCall.body, file);
  assert.equal(
    server.calls.filter(
      (c) => c.method === "GET" && c.path === "/shell/api/grains"
    ).length,
    getsBefore + 1,
    "successful restore reloads the grain snapshot"
  );
  assert.equal(input.value, "", "input is cleared so the same file re-fires");

  // Non-2xx with a text body shows the trimmed body as the error reason.
  state.errors = [];
  server.opts.restoreResponse = textResponse(400, "  bad zip contents \n");
  input.files = [{ name: "bad.zip" }];
  input.dispatchEvent({ type: "change" });
  await settle();
  assert.ok(state.errors.includes("bad zip contents"));

  // Empty error body uses the fallback restore-failed message.
  state.errors = [];
  server.opts.restoreResponse = textResponse(500, "   ");
  input.files = [{ name: "bad2.zip" }];
  input.dispatchEvent({ type: "change" });
  await settle();
  assert.ok(state.errors.includes("restore failed"));

  // Network failure uses the request-failed message.
  state.errors = [];
  server.opts.restoreResponse = null;
  server.opts.restoreThrow = true;
  input.files = [{ name: "bad3.zip" }];
  input.dispatchEvent({ type: "change" });
  await settle();
  assert.ok(state.errors.includes("restore request failed"));

  // Guests do not get the restore control.
  state.session = { hasUser: false, isAnonymous: true, locale: "en" };
  const guestList = renderRoute("grains");
  assert.equal(guestList.querySelector("input[name='grain-backup']"), null);
});

test("focused open-grain tab renders the menu and rename form and renames in place", async () => {
  const server = makeFakeServer({ grains: [grain(ID_A, "Old title")] });
  const { root, view, window, document } = setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  render(view);

  const tabs = root.querySelectorAll(".open-grain-tab");
  assert.equal(tabs.length, 1);
  assert.ok(tabs[0].classList.contains("open-grain-tab--focused"));
  const titleLink = tabs[0].querySelector(".open-grain-tab__title");
  assert.equal(titleLink.getAttribute("href"), "#/grain/" + ID_A);
  assert.equal(titleLink.textContent, "Old title");
  const close = tabs[0].querySelector(".close-button");
  assert.equal(close.getAttribute("aria-label"), "Close Grain");
  assert.equal(close.textContent, "Close Grain");
  assert.equal(
    tabs[0].querySelector("nav").getAttribute("aria-label"),
    "Actions for Old title"
  );

  const share = tabs[0].querySelector(".open-grain-menu-share-item");
  assert.equal(share.getAttribute("href"), "#/share-grain/" + ID_A);
  assert.equal(share.textContent, "Share access");
  const settings = tabs[0].querySelector(".open-grain-menu-settings-item");
  assert.equal(settings.getAttribute("href"), "#/grain-settings/" + ID_A);
  const download = tabs[0].querySelector(".open-grain-menu-download-item");
  assert.equal(download.tagName, "BUTTON");
  assert.equal(download.getAttribute("type"), "button");
  assert.equal(download.getAttribute("href"), null);
  assert.equal(download.textContent, "Download backup");

  state.errors = [];
  const created = [];
  const realCreateElement = document.createElement;
  document.createElement = (tag) => {
    const node = realCreateElement(tag);
    created.push(node);
    return node;
  };
  const timers = captureLongTimers();
  try {
    download.click();
    await settle();
    assert.equal(
      server.calls.some((c) => c.path.endsWith("/backup")),
      false,
      "the download must not be fetched into a JS Blob"
    );
    assert.equal(state.errors.includes("backup download failed"), false);

    const form = created.find((node) => node.tagName === "FORM");
    const frame = created.find((node) => node.tagName === "IFRAME");
    assert.ok(form, "a hidden form is created for the download");
    assert.ok(frame, "a hidden iframe is created as the form target");
    assert.equal(form.getAttribute("method"), "post");
    assert.equal(form.getAttribute("action"), "/grain/" + ID_A + "/backup");
    const frameName = frame.getAttribute("name");
    assert.ok(frameName && frameName.length > 0, "iframe has a unique name");
    assert.equal(form.getAttribute("target"), frameName);
    assert.equal(frame.getAttribute("aria-hidden"), "true");
    assert.equal(frame.style.display, "none");
    assert.equal(form.submitted, true, "the form is submitted");
    const csrfInput = form.querySelector("input[name='csrf']");
    assert.ok(csrfInput, "form carries a csrf field");
    assert.equal(csrfInput.getAttribute("type"), "hidden");
    assert.equal(csrfInput.getAttribute("value"), "csrf-token");
    const formatInput = form.querySelector("input[name='format']");
    assert.ok(formatInput, "form carries a format field");
    assert.equal(formatInput.getAttribute("value"), "tempest");
    assert.equal(form.parentNode, null, "the form is removed after submit");
    assert.ok(frame.parentNode, "the iframe stays attached while the download starts");

    await timers.fire(60000);
    assert.equal(frame.parentNode, null, "the iframe is removed by cleanup");
  } finally {
    document.createElement = realCreateElement;
    timers.restore();
  }

  // A missing CSRF token cannot build the form; the user sees the failure.
  state.errors = [];
  configureAPI({ csrf: "", fetch: server.fetch });
  download.click();
  await settle();
  assert.ok(state.errors.includes("backup download failed"));
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  assert.ok(tabs[0].querySelector(".open-grain-menu-restart-item"));
  assert.ok(tabs[0].querySelector(".open-grain-menu-debug-log-item"));
  assert.ok(tabs[0].querySelector(".open-grain-menu-trash-item"));

  const renameInput = tabs[0].querySelector("input[name='title']");
  const renameButton = tabs[0].querySelector(".rename-grain-form button");
  assert.equal(renameInput.getAttribute("placeholder"), "New title");
  assert.equal(renameInput.getAttribute("aria-label"), "Rename Old title");
  assert.equal(renameButton.hasAttribute("disabled"), true);

  renameInput.value = "Renamed ";
  renameInput.dispatchEvent({ type: "input" });
  render(view);
  const tabsAfter = root.querySelectorAll(".open-grain-tab");
  assert.equal(tabsAfter[0], tabs[0], "row node identity is stable");
  assert.equal(
    tabsAfter[0].querySelector("input[name='title']"),
    renameInput,
    "input node identity is stable"
  );
  assert.equal(renameButton.hasAttribute("disabled"), false);

  const getsBefore = server.calls.filter(
    (c) => c.method === "GET" && c.path === "/shell/api/grains"
  ).length;
  renameButton.click();
  await settle();
  assert.equal(state.grains[ID_A].title, "Renamed");
  assert.equal(state.grains[ID_A].renameInput, "");
  render(view);
  assert.equal(
    tabs[0].querySelector("input[name='title']").getAttribute("aria-label"),
    "Rename Renamed",
    "the rename label follows the grain title"
  );
  assert.equal(
    server.calls.filter(
      (c) => c.method === "GET" && c.path === "/shell/api/grains"
    ).length,
    getsBefore,
    "rename does not reload the snapshot"
  );
  const renameCall = server.calls.find((c) => c.path.endsWith("/rename"));
  assert.ok(renameCall);
  assert.deepEqual(JSON.parse(renameCall.body), { title: "Renamed " });

  // Destructive menu actions confirm before calling the server.
  const confirms = [];
  window.confirm = (msg) => {
    confirms.push(msg);
    return false;
  };
  tabs[0].querySelector(".open-grain-menu-trash-item").click();
  assert.deepEqual(confirms, ["Move Renamed to the trash? You can restore it later."]);
  assert.equal(
    server.calls.filter((c) => c.path.endsWith("/trash")).length,
    0
  );

  // Toggling the debug log flips the per-tab flag.
  assert.equal(state.openGrains[ID_A].debugLogOpen, false);
  tabs[0].querySelector(".open-grain-menu-debug-log-item").click();
  assert.equal(state.openGrains[ID_A].debugLogOpen, true);

  // Closing through the close button removes the tab row.
  tabs[0].querySelector(".close-button").click();
  render(view);
  assert.equal(state.openGrains[ID_A], undefined);
  assert.equal(root.querySelectorAll(".open-grain-tab").length, 0);
});

test("closeGrain helper updates state and persistence", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha"), grain(ID_B, "Beta")],
  });
  const { window } = setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
  dispatch({ type: "Navigate", hash: "#/grain/" + ID_B });
  closeGrain(ID_A);
  assert.equal(state.openGrains[ID_A], undefined);
  assert.deepEqual(state.grainDomOrder, ["", ID_B]);
  // With only one open grain the stored key is removed.
  assert.equal(window.localStorage.getItem(StorageKey), null);
});
