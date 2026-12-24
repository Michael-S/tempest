import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/grains.js");
const {
  createGrain,
  deleteGrain,
  dispatch,
  getRouteView,
  loadGrains,
  renameGrain,
  resetState,
  restartGrain,
  restoreGrain,
  state,
  trashGrain,
  updateGrainApp,
} = await import("../shell/state.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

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

// makeFakeServer is a tiny in-memory bridge: GET returns the current
// snapshot, lifecycle POSTs mutate it and answer like the real endpoints.
function makeFakeServer(initial = {}) {
  const snapshot = {
    grains: (initial.grains || []).map((g) => ({ ...g })),
    trashed: (initial.trashed || []).map((g) => ({ ...g })),
  };
  const calls = [];
  const failures = new Map();
  const opts = { updateResponse: { ok: true, message: "updated" } };

  function response(status, body) {
    return {
      ok: status >= 200 && status < 300,
      status,
      text: async () => JSON.stringify(body),
    };
  }

  function find(id) {
    const live = snapshot.grains.findIndex((g) => g.id === id);
    if (live >= 0) return { list: snapshot.grains, index: live };
    const dead = snapshot.trashed.findIndex((g) => g.id === id);
    if (dead >= 0) return { list: snapshot.trashed, index: dead };
    return null;
  }

  async function fetchImpl(path, init) {
    const method = (init && init.method) || "GET";
    const body =
      init && typeof init.body === "string" && init.body !== ""
        ? JSON.parse(init.body)
        : undefined;
    calls.push({ method, path, headers: init ? init.headers : {}, body });

    const key = `${method} ${path}`;
    if (failures.has(key)) {
      const f = failures.get(key);
      return response(f.status, { error: f.error });
    }
    if (method === "GET" && path === "/shell/api/grains") {
      return response(200, snapshot);
    }
    if (method === "POST" && path === "/shell/api/grains") {
      const created = grain("newgrain", "New Grain", {
        appVersion: 1,
        updateAvailable: false,
      });
      snapshot.grains.push(created);
      return response(200, created);
    }
    const match = path.match(/^\/shell\/api\/grains\/([^/]+)\/([a-z-]+)$/);
    if (method === "POST" && match) {
      const id = decodeURIComponent(match[1]);
      const action = match[2];
      const found = find(id);
      if (!found) {
        return response(404, { error: "no such grain" });
      }
      const item = found.list[found.index];
      switch (action) {
        case "rename": {
          const title = String((body && body.title) || "").trim();
          item.title = title;
          return response(200, { id, title });
        }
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
        case "restart":
          return response(200, { ok: true });
        case "update-app":
          if (opts.updateResponse.ok) {
            item.appVersion = item.updateAppVersion;
            item.updateAvailable = false;
            item.updateUpgradable = false;
          }
          return response(200, { ...opts.updateResponse });
        default:
          return response(404, { error: "unknown action" });
      }
    }
    return response(404, { error: "not found" });
  }

  return { snapshot, calls, failures, opts, fetch: fetchImpl };
}

function setup(server) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  dom.document.body.appendChild(root);
  return { ...dom, root, server };
}

function renderRoute(name) {
  const view = getRouteView(name);
  assert.ok(view, `route ${name} is registered`);
  return view(state, {}, {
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

test("grain snapshot renders a sorted list with badges and loading state", async () => {
  const server = makeFakeServer({
    grains: [
      grain("b", "Beta"),
      grain("c", "Charlie", {
        updateAvailable: true,
        updateUpgradable: false,
        appVersion: 1,
        updateAppVersion: 5,
      }),
      grain("a", "Alpha", {
        updateAvailable: true,
        updateUpgradable: true,
        appVersion: 1,
        updateAppVersion: 2,
      }),
    ],
  });
  const { window } = setup(server);

  const before = renderRoute("grains");
  assert.equal(before.querySelector("h2").textContent, "Grains");
  assert.equal(before.querySelector("nav").getAttribute("aria-label"), "Grains");
  assert.equal(before.textContent, "GrainsLoading...");
  assert.equal(before.querySelector(".grain-list-loading").hasAttribute("hidden"), false);
  assert.equal(
    before.querySelector(".grain-list-loading").getAttribute("role"),
    "status"
  );
  assert.equal(before.querySelector("nav").hasAttribute("hidden"), true);

  await loadGrains();
  const list = renderRoute("grains");
  assert.equal(list, before, "page node identity is stable across renders");
  assert.equal(list.querySelector(".grain-list-loading").hasAttribute("hidden"), true);

  const items = list.querySelectorAll(".grain-list-item");
  assert.equal(items.length, 3);
  assert.deepEqual(
    items.map((item) => item.querySelector("a").textContent),
    ["Alpha", "Beta", "Charlie"]
  );
  assert.deepEqual(
    items.map((item) => item.querySelector("a").getAttribute("href")),
    ["#/grain/a", "#/grain/b", "#/grain/c"]
  );

  const alphaBadge = items[0].querySelector(".grain-update-badge");
  assert.ok(alphaBadge);
  assert.equal(alphaBadge.tagName, "BUTTON");
  assert.ok(alphaBadge.classList.contains("grain-update-badge--available"));
  assert.equal(alphaBadge.textContent, "Update app to v2");

  assert.equal(items[1].querySelector(".grain-update-badge"), null);

  const charlieBadge = items[2].querySelector(".grain-update-badge");
  assert.ok(charlieBadge);
  assert.equal(charlieBadge.tagName, "SPAN");
  assert.ok(charlieBadge.classList.contains("grain-update-badge--unavailable"));
  assert.equal(charlieBadge.textContent, "Cannot update from v1 to v5");

  // Clicking an available badge asks for confirmation and dispatches the
  // update only when the browser confirms.
  const confirmations = [];
  window.confirm = (msg) => {
    confirmations.push(msg);
    return false;
  };
  alphaBadge.click();
  await settle();
  assert.deepEqual(confirmations, [
    "Update Alpha from v1 to v2? The app will restart and its data is kept.",
  ]);
  assert.equal(
    server.calls.filter((c) => c.method !== "GET").length,
    0,
    "cancelled confirmation must not call the server"
  );
});

test("trash page shows the empty message and populated row buttons", async () => {
  const server = makeFakeServer({});
  const { window } = setup(server);

  const loadingTrash = renderRoute("trash");
  assert.equal(
    loadingTrash.querySelector(".trash-loading").getAttribute("role"),
    "status"
  );
  await loadGrains();
  const first = renderRoute("trash");
  assert.equal(first.querySelector("h2").textContent, "Trash");
  assert.match(first.textContent, /The trash is empty\./);
  assert.equal(first.querySelectorAll(".trashed-grain").length, 0);
  assert.equal(first.querySelector("ul").hasAttribute("hidden"), true);

  server.snapshot.trashed = [
    grain("z", "Zed"),
    grain("a", "Alpha"),
  ];
  await loadGrains();
  const trash = renderRoute("trash");
  assert.equal(trash, first, "trash node identity is stable across renders");
  assert.equal(trash.querySelector("ul").hasAttribute("hidden"), false);
  assert.match(trash.textContent, /Trashed grains stay here/);
  assert.equal(
    trash.querySelector(".trash-empty").hasAttribute("hidden"),
    true,
    "empty message is hidden when trash has grains"
  );
  assert.equal(
    trash.querySelector(".trash-help").hasAttribute("hidden"),
    false
  );

  const rows = trash.querySelectorAll(".trashed-grain");
  assert.equal(rows.length, 2);
  assert.deepEqual(
    rows.map((row) => row.querySelector(".trashed-grain__title").textContent),
    ["Alpha", "Zed"]
  );
  const restoreButton = rows[0].querySelectorAll("button")[0];
  assert.equal(restoreButton.textContent, "Restore");
  assert.equal(restoreButton.getAttribute("type"), "button");
  const deleteButton = rows[0].querySelector(".trashed-grain__delete");
  assert.ok(deleteButton);
  assert.equal(deleteButton.textContent, "Delete forever");

  // Delete asks for confirmation; a refusal sends nothing.
  const confirmations = [];
  window.confirm = (msg) => {
    confirmations.push(msg);
    return false;
  };
  deleteButton.click();
  await settle();
  assert.deepEqual(confirmations, [
    "Delete Alpha forever? Its data cannot be recovered.",
  ]);
  assert.equal(server.calls.filter((c) => c.method !== "GET").length, 0);
});

test("rename trims, clears the draft and does not reload the snapshot", async () => {
  const server = makeFakeServer({ grains: [grain("g1", "Old title")] });
  setup(server);
  await loadGrains();

  const list = renderRoute("grains");
  const linkBefore = list.querySelector(".grain-list-item a");
  assert.equal(linkBefore.textContent, "Old title");

  state.grains.g1.renameInput = "  New title  ";
  // Simulate a server response that still has surrounding whitespace, so the
  // client-side trim is exercised.
  const baseFetch = server.fetch;
  configureAPI({
    csrf: "csrf-token",
    fetch: async (path, init) => {
      if (path.endsWith("/rename")) {
        const res = await baseFetch(path, init);
        const data = JSON.parse(await res.text());
        data.title = "  New title  ";
        return { ok: true, status: 200, text: async () => JSON.stringify(data) };
      }
      return baseFetch(path, init);
    },
  });

  const beforeCalls = server.calls.length;
  await renameGrain("g1", "  New title  ");
  assert.equal(state.grains.g1.title, "New title");
  assert.equal(state.grains.g1.renameInput, "");

  const newCalls = server.calls.slice(beforeCalls);
  assert.equal(newCalls.length, 1, "rename must not reload the snapshot");
  assert.equal(newCalls[0].method, "POST");
  assert.equal(newCalls[0].path, "/shell/api/grains/g1/rename");
  assert.deepEqual(newCalls[0].body, { title: "  New title  " });
  assert.equal(newCalls[0].headers["X-Tempest-CSRF"], "csrf-token");

  const listAfter = renderRoute("grains");
  assert.equal(listAfter.querySelector(".grain-list-item a"), linkBefore);
  assert.equal(linkBefore.textContent, "New title");
});

test("trash, restore and delete hit their endpoints and refresh", async () => {
  const server = makeFakeServer({ grains: [grain("g1", "Alpha")] });
  setup(server);
  await loadGrains();
  state.openGrains.g1 = { domIndex: 0, path: "", reloadCount: 0 };
  state.focusedGrain = "g1";
  state.focus = { name: "grain", params: { id: "g1", path: "" } };

  await trashGrain("g1");
  assert.equal(state.grains.g1, undefined);
  assert.ok(state.trashedGrains.g1);
  assert.equal(state.openGrains.g1, undefined, "trash closes the open tab");
  assert.deepEqual(state.focus, { name: "grains", params: {} });
  assert.equal(state.focusedGrain, "");
  let tail = server.calls.slice(-2);
  assert.equal(tail[0].method, "POST");
  assert.equal(tail[0].path, "/shell/api/grains/g1/trash");
  assert.equal(tail[1].method, "GET");
  assert.equal(tail[1].path, "/shell/api/grains");

  await restoreGrain("g1");
  assert.ok(state.grains.g1);
  assert.equal(state.trashedGrains.g1, undefined);
  tail = server.calls.slice(-2);
  assert.equal(tail[0].path, "/shell/api/grains/g1/restore");
  assert.equal(tail[1].method, "GET");

  await trashGrain("g1");
  await deleteGrain("g1");
  assert.equal(state.trashedGrains.g1, undefined);
  tail = server.calls.slice(-2);
  assert.equal(tail[0].path, "/shell/api/grains/g1/delete");
  assert.equal(tail[1].method, "GET");
});

test("restart bumps reload count without refreshing; update refreshes and clears the badge", async () => {
  const server = makeFakeServer({
    grains: [
      grain("g1", "Alpha", {
        appVersion: 1,
        updateAvailable: true,
        updateUpgradable: true,
        updateAppVersion: 2,
      }),
    ],
  });
  setup(server);
  await loadGrains();
  state.openGrains.g1 = { domIndex: 0, path: "", reloadCount: 0 };

  await restartGrain("g1");
  assert.equal(state.openGrains.g1.reloadCount, 1);
  assert.equal(server.calls[server.calls.length - 1].path, "/shell/api/grains/g1/restart");
  assert.equal(server.calls.filter((c) => c.method === "GET").length, 1);

  await updateGrainApp("g1");
  assert.equal(state.grains.g1.updateAvailable, false);
  assert.equal(state.grains.g1.updateUpgradable, false);
  assert.equal(state.grains.g1.appVersion, 2);
  assert.equal(state.openGrains.g1.reloadCount, 2);
  const tail = server.calls.slice(-2);
  assert.equal(tail[0].path, "/shell/api/grains/g1/update-app");
  assert.equal(tail[1].path, "/shell/api/grains");
  assert.equal(tail[1].method, "GET");
});

test("update-app ok:false appends the server message without refreshing", async () => {
  const server = makeFakeServer({
    grains: [
      grain("g1", "Alpha", {
        appVersion: 1,
        updateAvailable: true,
        updateUpgradable: true,
        updateAppVersion: 2,
      }),
    ],
  });
  setup(server);
  await loadGrains();
  server.opts.updateResponse = { ok: false, message: "already up to date" };
  const getsBefore = server.calls.filter((c) => c.method === "GET").length;

  const result = await updateGrainApp("g1");
  assert.equal(result, false);
  assert.ok(state.errors.includes("already up to date"));
  assert.equal(state.grains.g1.updateAvailable, true, "no optimistic clear on refusal");
  assert.equal(
    server.calls.filter((c) => c.method === "GET").length,
    getsBefore,
    "refusal does not refresh the snapshot"
  );
});

test("failed requests append the server error and keep the current list", async () => {
  const server = makeFakeServer({ grains: [grain("g1", "Alpha")] });
  setup(server);
  await loadGrains();
  server.failures.set("POST /shell/api/grains/g1/trash", {
    status: 403,
    error: "not allowed",
  });
  const getsBefore = server.calls.filter((c) => c.method === "GET").length;

  const result = await trashGrain("g1");
  assert.equal(result, false);
  assert.ok(state.errors.includes("not allowed"));
  assert.ok(state.grains.g1, "refused trash leaves the grain visible");
  assert.equal(state.trashedGrains.g1, undefined);
  assert.equal(server.calls.filter((c) => c.method === "GET").length, getsBefore);

  // A failed snapshot keeps the prior grains and appends the error.
  server.failures.set("GET /shell/api/grains", {
    status: 500,
    error: "could not list grains",
  });
  const loaded = await loadGrains();
  assert.equal(loaded, false);
  assert.ok(state.errors.includes("could not list grains"));
  assert.ok(state.grains.g1);
});

test("createGrain merges the returned DTO into the grain map", async () => {
  const server = makeFakeServer({});
  setup(server);
  await loadGrains();

  const created = await createGrain("pkg-1", 0);
  assert.ok(created);
  assert.equal(created.id, "newgrain");
  assert.ok(state.grains.newgrain);
  assert.equal(state.grains.newgrain.title, "New Grain");
  assert.equal(state.grains.newgrain.renameInput, "");
  // The new grain is opened immediately: the grain route is handled by the
  // shell view itself, not a registered route view.
  assert.equal(state.focus.name, "grain");
  assert.deepEqual(state.focus.params, { id: "newgrain", path: "" });

  const post = server.calls.find(
    (c) => c.method === "POST" && c.path === "/shell/api/grains"
  );
  assert.ok(post);
  assert.deepEqual(post.body, { pkgId: "pkg-1", actionIndex: 0 });
  assert.equal(post.headers["X-Tempest-CSRF"], "csrf-token");
});

test("bootstrap loads the first grain snapshot", async () => {
  const server = makeFakeServer({ grains: [grain("g1", "Alpha")] });
  setup(server);
  assert.equal(state.grainListLoaded, false);
  dispatch({ type: "BootstrapLoaded", session: { hasUser: true } });
  await settle();
  assert.equal(state.grainListLoaded, true);
  assert.ok(state.grains.g1);
  assert.equal(server.calls[0].path, "/shell/api/grains");
});
