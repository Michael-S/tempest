import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/sharing.js");
await import("../shell/views/grains.js");
const {
  dispatch,
  getRouteView,
  installWindowListeners,
  loadGrains,
  resetState,
  state,
} = await import("../shell/state.js");
const { createShellView } = await import("../shell/views/shell.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");
const { modalKey } = await import("../shell/a11y.js");
const fmt = await import("../shell/views/sharing_format.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);
const tr = makeL10N(enCatalog).t;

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

function permissionDefs() {
  return [
    { name: "read", title: "Read", description: "Read the app", obsolete: false },
    { name: "", title: "", description: "", obsolete: false },
    { name: "", title: "Legacy", description: "", obsolete: true },
    { name: "write", title: "", description: "", obsolete: false },
  ];
}

function roleDefs() {
  return [
    {
      title: "Viewer",
      verbPhrase: "can view",
      description: "Viewer role",
      permissions: [true, false, true],
      default: true,
      obsolete: false,
    },
    {
      title: "OldRole",
      verbPhrase: "",
      description: "",
      permissions: [true],
      default: false,
      obsolete: true,
    },
    {
      title: "",
      verbPhrase: "",
      description: "",
      permissions: [true, true],
      default: false,
      obsolete: false,
    },
  ];
}

function viewInfo(overrides = {}) {
  return {
    permissions: permissionDefs(),
    roles: roleDefs(),
    ...overrides,
  };
}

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

function makeFakeServer(initial = {}) {
  const snapshot = {
    grains: (initial.grains || []).map((g) => ({ ...g })),
    trashed: (initial.trashed || []).map((g) => ({ ...g })),
    ...(Array.isArray(initial.views)
      ? { views: initial.views.map((v) => ({ ...v })) }
      : {}),
  };
  const accounts = (initial.accounts || []).map((a) => ({ ...a }));
  const grants = new Map();
  for (const [id, list] of Object.entries(initial.grants || {})) {
    grants.set(id, JSON.parse(JSON.stringify(list)));
  }
  const tokens = new Map();
  for (const [id, list] of Object.entries(initial.tokens || {})) {
    tokens.set(id, JSON.parse(JSON.stringify(list)));
  }
  const calls = [];
  const failures = new Map();
  const opts = {
    admin: !!initial.admin,
    makeToken: initial.makeToken || "secret-token",
    makeTokenFailure: initial.makeTokenFailure || null,
    deferMakeToken: false,
    deferAccounts: false,
    deferSharingLinks: false,
  };
  const pendingAccounts = [];
  let pendingMakeToken = null;
  let pendingSharingLinks = null;
  let tokenCounter = 0;

  function findAccount(id) {
    return accounts.find((a) => a.id === id) || null;
  }

  function lookupAccounts(query) {
    const q = query.toLowerCase();
    const list = accounts
      .filter((a) => {
        const d = (a.displayName || "").toLowerCase();
        const h = (a.handle || "").toLowerCase();
        const e = (a.email || "").toLowerCase();
        return q !== "" && (d.startsWith(q) || h.startsWith(q) || e === q);
      })
      .slice(0, 10);
    return list.map((a) => ({
      id: a.id,
      displayName: a.displayName || "",
      handle: a.handle || "",
      email:
        opts.admin || (a.email || "").toLowerCase() === q ? a.email || "" : "",
    }));
  }

  function buildSharingLinks() {
    const groups = [];
    for (const g of snapshot.grains) {
      const list = tokens.get(g.id) || [];
      if (list.length === 0) {
        continue;
      }
      groups.push({
        grainId: g.id,
        grainTitle: g.title,
        tokens: list.slice().sort((a, b) => (b.created || 0) - (a.created || 0)),
      });
    }
    groups.sort((a, b) => {
      if (a.grainTitle < b.grainTitle) return -1;
      if (a.grainTitle > b.grainTitle) return 1;
      if (a.grainId < b.grainId) return -1;
      if (a.grainId > b.grainId) return 1;
      return 0;
    });
    return { grains: groups };
  }

  function finishMakeToken(grainId, body) {
    const failure = opts.makeTokenFailure;
    if (failure) {
      if (failure.throw) {
        throw new Error(failure.throw);
      }
      return response(failure.status, { error: failure.error || "error" });
    }
    tokenCounter++;
    const tokenDTO = {
      id: `tok-${tokenCounter - 1}-hash`,
      note: body.note || "",
      permissions: body.permissions || [],
      created: 1700000000 + tokenCounter,
    };
    tokens.set(grainId, [tokenDTO, ...(tokens.get(grainId) || [])]);
    return response(200, { token: opts.makeToken });
  }

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const rawBody = init.body;
    let jsonBody;
    if (typeof rawBody === "string" && rawBody !== "") {
      jsonBody = JSON.parse(rawBody);
    }
    calls.push({
      method,
      path,
      headers: init.headers || {},
      credentials: init.credentials,
      body: rawBody,
      jsonBody,
    });
    const failKey = `${method} ${path}`;
    if (failures.has(failKey)) {
      const f = failures.get(failKey);
      return response(f.status, { error: f.error || "error" });
    }
    if (method === "GET" && path === "/shell/api/grains") {
      return response(200, snapshot);
    }
    let match = path.match(/^\/shell\/api\/grains\/([^/]+)\/usage$/);
    if (method === "GET" && match) {
      return response(200, { available: false });
    }
    match = path.match(/^\/shell\/api\/grains\/([^/]+)\/grants$/);
    if (match) {
      const id = decodeURIComponent(match[1]);
      if (method === "GET") {
        return response(200, { grants: grants.get(id) || [] });
      }
      if (method === "POST") {
        const account = findAccount(jsonBody.grantee);
        const list = grants.get(id) || [];
        list.push({
          accountId: jsonBody.grantee,
          displayName: account ? account.displayName || "" : "",
          handle: account ? account.handle || "" : "",
          permissions: jsonBody.permissions || [],
          note: jsonBody.note || "",
          created: 1700000000,
          grantorId: "me",
        });
        grants.set(id, list);
        return response(200, {});
      }
    }
    match = path.match(/^\/shell\/api\/grains\/([^/]+)\/grants\/remove$/);
    if (method === "POST" && match) {
      const id = decodeURIComponent(match[1]);
      grants.set(
        id,
        (grants.get(id) || []).filter((g) => g.accountId !== jsonBody.grantee)
      );
      return response(200, {});
    }
    match = path.match(/^\/shell\/api\/grains\/([^/]+)\/sharing-tokens$/);
    if (match) {
      const id = decodeURIComponent(match[1]);
      if (method === "GET") {
        return response(200, { tokens: tokens.get(id) || [] });
      }
      if (method === "POST") {
        if (opts.deferMakeToken) {
          return await new Promise((resolve) => {
            pendingMakeToken = { grainId: id, body: jsonBody, resolve };
          });
        }
        return finishMakeToken(id, jsonBody);
      }
    }
    match = path.match(
      /^\/shell\/api\/grains\/([^/]+)\/sharing-tokens\/revoke$/
    );
    if (method === "POST" && match) {
      const id = decodeURIComponent(match[1]);
      tokens.set(
        id,
        (tokens.get(id) || []).filter((t) => t.id !== jsonBody.id)
      );
      return response(200, {});
    }
    if (method === "GET" && path.startsWith("/shell/api/accounts?")) {
      const params = new URLSearchParams(path.slice(path.indexOf("?") + 1));
      const query = params.get("query") || "";
      if (opts.deferAccounts) {
        return await new Promise((resolve) => {
          pendingAccounts.push({
            query,
            resolve: () =>
              resolve(response(200, { accounts: lookupAccounts(query) })),
          });
        });
      }
      return response(200, { accounts: lookupAccounts(query) });
    }
    if (method === "GET" && path === "/shell/api/sharing-links") {
      if (opts.deferSharingLinks) {
        return await new Promise((resolve) => {
          pendingSharingLinks = {
            resolve: () => resolve(response(200, buildSharingLinks())),
          };
        });
      }
      return response(200, buildSharingLinks());
    }
    return response(404, { error: "not found" });
  }

  return {
    snapshot,
    calls,
    opts,
    failures,
    tokens,
    grants,
    fetch: fetchImpl,
    get pendingAccounts() {
      return pendingAccounts;
    },
    resolveAccounts(query) {
      const idx = pendingAccounts.findIndex((p) => p.query === query);
      if (idx < 0) {
        return false;
      }
      const [p] = pendingAccounts.splice(idx, 1);
      p.resolve();
      return true;
    },
    releaseMakeToken() {
      if (!pendingMakeToken) {
        return false;
      }
      const p = pendingMakeToken;
      pendingMakeToken = null;
      p.resolve(finishMakeToken(p.grainId, p.body));
      return true;
    },
    resolveSharingLinks() {
      if (!pendingSharingLinks) {
        return false;
      }
      const p = pendingSharingLinks;
      pendingSharingLinks = null;
      p.resolve();
      return true;
    },
  };
}

function setup(server, options = {}) {
  const dom = installDOM();
  dom.window.location.protocol = options.protocol || "http:";
  dom.window.location.host = options.host || "example.com";
  if (options.origin !== undefined) {
    dom.window.location.origin = options.origin;
  }
  dom.window.sessionStorage.setItem("tempest-tab-id", TAB_ID);
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  const hasUser = options.hasUser !== false;
  state.session = {
    hasUser,
    isAdmin: !!options.isAdmin,
    isAnonymous: !hasUser,
    locale: "en",
  };
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  installWindowListeners(dom.window);
  return { ...dom, root, view, server };
}

function render(view) {
  view.update(state);
}

function renderRoute(name, params = {}) {
  const routeView = getRouteView(name);
  assert.ok(routeView, `route ${name} is registered`);
  return routeView(state, params, {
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

test("sharing format helpers mirror the wasm shell logic", () => {
  assert.deepEqual(fmt.allPermissions(0), []);
  assert.deepEqual(fmt.allPermissions(3), [true, true, true]);
  assert.equal(fmt.SHARE_ROLE_FULL_ACCESS, -1);
  assert.equal(fmt.SHARE_ROLE_CUSTOM, -2);
  assert.equal(fmt.MAX_SHARE_NOTE_LEN, 255);

  assert.deepEqual(fmt.rolePermissions({ permissions: [true, false] }, 4), [
    true,
    false,
    false,
    false,
  ]);
  assert.deepEqual(fmt.rolePermissions({ permissions: [true, true, true] }, 2), [
    true,
    true,
  ]);
  assert.deepEqual(fmt.rolePermissions(null, 2), [false, false]);

  assert.equal(fmt.anyChecked([]), false);
  assert.equal(fmt.anyChecked([false, false]), false);
  assert.equal(fmt.anyChecked([false, true]), true);

  assert.equal(fmt.truncateRunes("abcdef", 3), "abc");
  assert.equal(fmt.truncateRunes("😀😀😀", 2), "😀😀");
  assert.equal(fmt.truncateRunes("short", 255), "short");
  assert.equal(Array.from(fmt.truncateRunes("x".repeat(300), 255)).length, 255);

  const defs = permissionDefs();
  assert.equal(fmt.permissionLabel(tr, defs[0], 0), "Read");
  assert.equal(fmt.permissionLabel(tr, defs[1], 1), "Permission 2");
  assert.equal(fmt.permissionLabel(tr, defs[3], 3), "write");
  const roles = roleDefs();
  assert.equal(fmt.roleLabel(tr, roles[0], 0), "can view");
  assert.equal(fmt.roleLabel(tr, { title: "OnlyTitle" }, 1), "OnlyTitle");
  assert.equal(fmt.roleLabel(tr, {}, 4), "Role 5");

  const known = { viewInfoKnown: true, viewInfo: viewInfo() };
  assert.equal(
    fmt.describeGrant(tr, { viewInfo: { permissions: [], roles: [] } }, [false]),
    "Full access"
  );
  assert.equal(
    fmt.describeGrant(tr, known, [false, false, false, false]),
    "No permissions"
  );
  assert.equal(
    fmt.describeGrant(tr, known, [true, true, false, true]),
    "Full access"
  );
  assert.equal(
    fmt.describeGrant(tr, known, [true, true, false, false]),
    "Read, Permission 2"
  );
  assert.equal(fmt.describeGrant(tr, known, [true, false, false, true]), "Read, write");
  assert.equal(fmt.describeGrant(tr, known, [false, false, true, false]), "");

  assert.equal(
    fmt.sharePermissionSummary(tr, known, [false, false, false, false]),
    "No permissions"
  );
  const unknown = { viewInfoKnown: false, viewInfo: { permissions: [] } };
  assert.equal(
    fmt.sharePermissionSummary(tr, unknown, [true, false, false]),
    "1 permission"
  );
  assert.equal(
    fmt.sharePermissionSummary(tr, unknown, [true, true, false]),
    "2 permissions"
  );
  assert.equal(
    fmt.sharePermissionSummary(tr, known, [true, true, false, true]),
    "Read, Permission 2, write"
  );
  assert.equal(
    fmt.sharePermissionSummary(
      tr,
      {
        viewInfoKnown: true,
        viewInfo: { permissions: permissionDefs().slice(0, 2), roles: [] },
      },
      [true, false, true]
    ),
    "Read, unknown permission"
  );
  assert.equal(
    fmt.sharePermissionSummary(tr, known, [false, false, true, false]),
    "Legacy"
  );

  assert.equal(fmt.grantLabel({ displayName: "N", handle: "h", accountId: "a" }), "N");
  assert.equal(fmt.grantLabel({ displayName: "", handle: "h", accountId: "a" }), "h");
  assert.equal(fmt.grantLabel({ displayName: "", handle: "", accountId: "a" }), "a");
  assert.equal(
    fmt.matchLabel({ displayName: "", handle: "", email: "e@x", id: "id" }),
    "e@x"
  );
  assert.equal(fmt.matchLabel({ displayName: "", handle: "", email: "", id: "id" }), "id");
});

test("share dialog initializes from ViewInfo and loads grants on route entry", async () => {
  const grant = {
    accountId: "acc-1",
    displayName: "Alice",
    handle: "alice",
    permissions: [true, false, false, false],
    note: "me",
    created: 1700000000,
    grantorId: "me",
  };
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    grants: { [ID_A]: [grant] },
  });
  const { view, root } = setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });

  assert.equal(state.focus.name, "share-grain");
  assert.equal(state.focusedGrain, ID_A);
  assert.ok(state.openGrains[ID_A], "route opens/focuses the grain tab");
  assert.equal(state.share.grainId, ID_A);
  assert.equal(state.share.inited, true);
  assert.deepEqual(state.share.checked, [true, true, true, true]);
  assert.equal(state.share.role, -1);
  assert.equal(state.share.link, "");
  assert.equal(modalKey(state), "share:" + ID_A);

  await settle();
  assert.equal(state.share.grantsLoaded, true);
  assert.equal(state.share.grants.length, 1);
  assert.equal(state.share.grants[0].displayName, "Alice");
  const grantGets = server.calls.filter(
    (c) => c.method === "GET" && c.path === `/shell/api/grains/${ID_A}/grants`
  );
  assert.equal(grantGets.length, 1);

  render(view);
  const modal = root.querySelector(".modal-dialog");
  assert.ok(modal);
  render(view);
  assert.equal(root.querySelector(".modal-dialog"), modal, "modal node identity kept");
  assert.equal(state.errors.length, 0);
});

test("a deep link to the share dialog initializes when the grain snapshot arrives", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    grants: { [ID_A]: [] },
  });
  const { view } = setup(server);
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  assert.equal(state.share.grainId, ID_A);
  assert.equal(state.share.inited, false);
  assert.deepEqual(state.share.checked, []);

  // A role edit before ViewInfo is known is ignored.
  dispatch({ type: "EditShareRole", role: 0 });
  assert.equal(state.share.role, -1);
  assert.deepEqual(state.share.checked, []);

  await loadGrains();
  assert.equal(state.share.inited, true);
  assert.deepEqual(state.share.checked, [true, true, true, true]);
  await settle();
  assert.equal(state.share.grantsLoaded, true);
  render(view);
  assert.equal(state.errors.length, 0);
});

test("share dialog opened from a saved view labels grain-level scope", async () => {
  const VIEW_ID = "AAAAAAAAAAAAAAAAAAAAAB";
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    views: [
      {
        viewId: ID_A,
        grainId: ID_A,
        title: "Alpha",
        isRoot: true,
        appId: "app1",
        iconUrl: "/app-icon/app1/grain",
        permissions: [],
        sharingScope: "grain",
        sessionToken: "tok-root",
      },
      {
        viewId: VIEW_ID,
        grainId: ID_A,
        title: "Saved doc",
        isRoot: false,
        appId: "app1",
        iconUrl: "/app-icon/app1/grain",
        permissions: [true],
        sharingScope: "grain",
        sessionToken: "tok-view",
      },
    ],
    grants: { [ID_A]: [] },
  });
  const { view, root } = setup(server);
  await loadGrains();

  dispatch({
    type: "Navigate",
    hash: "#/share-grain/" + ID_A + "?view=" + VIEW_ID,
  });
  assert.equal(state.share.grainId, ID_A);
  assert.equal(state.share.viewId, VIEW_ID);
  await settle();
  render(view);
  let note = root.querySelector(".share-view-scope-note");
  assert.ok(note, "the saved-view share dialog shows the grain-scope note");
  assert.equal(note.getAttribute("role"), "note");
  assert.equal(
    note.textContent,
    "Sharing applies to the whole grain, not just this saved view."
  );

  // Creating a link still calls the grain-id endpoint, not a per-view route.
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.ok(
    server.calls.find(
      (c) =>
        c.method === "POST" &&
        c.path === `/shell/api/grains/${ID_A}/sharing-tokens`
    ),
    "sharing stays on the grain-id endpoint"
  );
  render(view);
  note = root.querySelector(".share-view-scope-note");
  assert.ok(note, "the note remains in link mode");
  assert.equal(
    server.calls.some((c) => c.path.startsWith("/shell/api/views/")),
    false,
    "no per-view sharing endpoint is called"
  );

  // Opening the grain's own share dialog (no view) shows no scope note.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  assert.equal(state.share.viewId, "");
  render(view);
  assert.equal(root.querySelector(".share-view-scope-note"), null);

  // An unknown or foreign view id in the query is ignored.
  dispatch({
    type: "Navigate",
    hash: "#/share-grain/" + ID_A + "?view=missingview",
  });
  assert.equal(state.share.viewId, "");
  render(view);
  assert.equal(root.querySelector(".share-view-scope-note"), null);
});

test("share dialog permission, role, note and expiry edits", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
  });
  setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();

  dispatch({ type: "EditSharePermission", index: 0, checked: false });
  assert.deepEqual(state.share.checked, [false, true, true, true]);
  assert.equal(state.share.checked[2], true, "obsolete bit preserved");
  assert.equal(state.share.role, -2);

  dispatch({ type: "EditSharePermission", index: 9, checked: false });
  assert.deepEqual(state.share.checked, [false, true, true, true]);

  // Role 0 is [true, false, true]; padded to 4 keeps the obsolete bit at 2.
  dispatch({ type: "EditShareRole", role: 0 });
  assert.equal(state.share.role, 0);
  assert.deepEqual(state.share.checked, [true, false, true, false]);

  // Role 2 is [true, true]; padded to 4.
  dispatch({ type: "EditShareRole", role: 2 });
  assert.equal(state.share.role, 2);
  assert.deepEqual(state.share.checked, [true, true, false, false]);

  dispatch({ type: "EditShareRole", role: 99 });
  assert.equal(state.share.role, 2);
  assert.deepEqual(state.share.checked, [true, true, false, false]);

  dispatch({ type: "EditShareNote", note: "for the team" });
  assert.equal(state.share.note, "for the team");
  dispatch({ type: "EditShareExpiry", seconds: 604800 });
  assert.equal(state.share.expiry, 604800);

  dispatch({ type: "EditSharePermission", index: 1, checked: false });
  assert.equal(state.share.role, -2, "checkbox edit switches to custom");
  dispatch({ type: "EditShareRole", role: -2 });
  assert.deepEqual(state.share.checked, [true, false, false, false]);
  dispatch({ type: "EditShareRole", role: -1 });
  assert.equal(state.share.role, -1);
  assert.deepEqual(state.share.checked, [true, true, true, true]);
});

test("creating a link posts the clamped payload, builds the URL and guards duplicate clicks", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    tokens: { [ID_A]: [] },
  });
  server.opts.deferMakeToken = true;
  server.opts.makeToken = "secret-token-1";
  const { view } = setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();

  const longNote = "😀😀😀" + "b".repeat(260);
  dispatch({ type: "EditShareNote", note: longNote });
  dispatch({ type: "EditShareExpiry", seconds: 86400 });
  dispatch({ type: "EditSharePermission", index: 1, checked: false });

  dispatch({ type: "ConfirmShare", id: ID_A });
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  const posts = () =>
    server.calls.filter(
      (c) =>
        c.method === "POST" &&
        c.path === `/shell/api/grains/${ID_A}/sharing-tokens`
    );
  assert.equal(posts().length, 1, "a second click while in flight is ignored");
  const call = posts()[0];
  assert.equal(call.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(call.jsonBody.permissions, [true, false, true, true]);
  assert.equal(call.jsonBody.note, "😀😀😀" + "b".repeat(252));
  assert.equal(Array.from(call.jsonBody.note).length, 255);
  assert.equal(call.jsonBody.expiresInSeconds, 86400);

  server.releaseMakeToken();
  await settle();
  assert.equal(state.share.link, "http://example.com/#/shared/secret-token-1");
  assert.equal(state.openGrains[ID_A].sharingTokens[0].id, "tok-0-hash");

  // A click after the link is shown is ignored.
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(posts().length, 1);
  render(view);
  assert.equal(state.errors.length, 0);

  // A creation result for another dialog is ignored.
  dispatch({ type: "ShareLinkCreated", id: ID_B, token: "other" });
  assert.equal(state.share.link, "http://example.com/#/shared/secret-token-1");
});

test("share link origin uses location.origin, else scheme and host", async () => {
  let server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    tokens: { [ID_A]: [] },
  });
  server.opts.makeToken = "tok-origin";
  setup(server, { origin: "https://share.example" });
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(state.share.link, "https://share.example/#/shared/tok-origin");

  server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    tokens: { [ID_A]: [] },
  });
  server.opts.makeToken = "tok-scheme";
  setup(server, { protocol: "https:", host: "tempest.example:8443" });
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(
    state.share.link,
    "https://tempest.example:8443/#/shared/tok-scheme"
  );
});

test("a failed create appends the error and allows a retry", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    tokens: { [ID_A]: [] },
    makeTokenFailure: { status: 403, error: "outside collaboration is disabled" },
  });
  setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();

  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(state.share.link, "");
  assert.equal(state.share.creating, false);
  assert.ok(state.errors.includes("outside collaboration is disabled"));

  server.opts.makeTokenFailure = null;
  server.opts.makeToken = "tok-retry";
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(state.share.link, "http://example.com/#/shared/tok-retry");
  const posts = server.calls.filter(
    (c) =>
      c.method === "POST" &&
      c.path === `/shell/api/grains/${ID_A}/sharing-tokens`
  );
  assert.equal(posts.length, 2);

  // Confirming for a grain that is not loaded reports the localized error.
  dispatch({ type: "ConfirmShare", id: ID_C });
  await settle();
  assert.ok(state.errors.includes(tr("errors.grain_not_loaded_share")));
});

test("grants load, add and remove reload the list", async () => {
  const grantA = {
    accountId: "acc-1",
    displayName: "Alice",
    handle: "alice",
    permissions: [true, true, true, true],
    note: "kept",
    created: 0,
    grantorId: "me",
  };
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    grants: { [ID_A]: [grantA] },
    accounts: [
      { id: "acc-1", displayName: "Alice", handle: "alice", email: "alice@example.com" },
      { id: "acc-2", displayName: "Bob Builder", handle: "bob", email: "bob@example.com" },
      { id: "acc-3", displayName: "", handle: "", email: "carol@example.com" },
    ],
  });
  setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  assert.equal(state.share.grants[0].accountId, "acc-1");

  dispatch({ type: "EditGrantQuery", query: "  ali  " });
  assert.equal(state.share.addQuery, "  ali  ");
  await settle();
  const accountCalls = () =>
    server.calls.filter(
      (c) => c.method === "GET" && c.path.startsWith("/shell/api/accounts")
    );
  assert.equal(accountCalls().length, 1);
  assert.equal(accountCalls()[0].path, "/shell/api/accounts?query=ali");
  assert.equal(state.share.addMatches.length, 1);
  assert.equal(state.share.addMatches[0].displayName, "Alice");
  assert.equal(state.share.addMatches[0].email, "", "prefix query hides email");

  dispatch({ type: "EditGrantQuery", query: "carol@example.com" });
  await settle();
  assert.equal(state.share.addMatches[0].email, "carol@example.com");
  assert.equal(state.share.addMatches[0].id, "acc-3");

  const before = accountCalls().length;
  dispatch({ type: "EditGrantQuery", query: "   " });
  await settle();
  assert.deepEqual(state.share.addMatches, []);
  assert.equal(accountCalls().length, before);

  dispatch({ type: "EditSharePermission", index: 3, checked: false });
  dispatch({ type: "EditShareNote", note: "welcome" });
  dispatch({ type: "EditGrantQuery", query: "bob" });
  await settle();
  assert.equal(state.share.addMatches.length, 1);

  dispatch({ type: "AddGrant", id: ID_A, accountId: "acc-2" });
  await settle();
  const grantPosts = server.calls.filter(
    (c) =>
      c.method === "POST" && c.path === `/shell/api/grains/${ID_A}/grants`
  );
  assert.equal(grantPosts.length, 1);
  assert.deepEqual(grantPosts[0].jsonBody, {
    grantee: "acc-2",
    permissions: [true, true, true, false],
    note: "welcome",
  });
  assert.equal(grantPosts[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.share.addQuery, "");
  assert.deepEqual(state.share.addMatches, []);
  assert.equal(state.share.grants.length, 2);
  assert.ok(
    state.share.grants.some(
      (g) => g.accountId === "acc-2" && g.displayName === "Bob Builder"
    )
  );
  const grantGets = () =>
    server.calls.filter(
      (c) =>
        c.method === "GET" && c.path === `/shell/api/grains/${ID_A}/grants`
    );
  assert.equal(grantGets().length, 2, "grants reloaded after add");

  dispatch({ type: "RemoveGrant", id: ID_A, accountId: "acc-1" });
  await settle();
  const removePosts = server.calls.filter(
    (c) =>
      c.method === "POST" &&
      c.path === `/shell/api/grains/${ID_A}/grants/remove`
  );
  assert.equal(removePosts.length, 1);
  assert.deepEqual(removePosts[0].jsonBody, { grantee: "acc-1" });
  assert.equal(state.share.grants.length, 1);
  assert.equal(state.share.grants[0].accountId, "acc-2");
  assert.equal(grantGets().length, 3, "grants reloaded after remove");
});

test("stale autocomplete replies are ignored when the query changed", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    accounts: [
      { id: "acc-1", displayName: "Alice", handle: "alice", email: "alice@example.com" },
      { id: "acc-2", displayName: "Bob Builder", handle: "bob", email: "bob@example.com" },
    ],
  });
  server.opts.deferAccounts = true;
  setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();

  dispatch({ type: "EditGrantQuery", query: "ali" });
  await settle();
  dispatch({ type: "EditGrantQuery", query: "bob" });
  await settle();
  assert.equal(server.pendingAccounts.length, 2);

  server.resolveAccounts("bob");
  await settle();
  assert.equal(state.share.addMatches.length, 1);
  assert.equal(state.share.addMatches[0].displayName, "Bob Builder");

  server.resolveAccounts("ali");
  await settle();
  assert.equal(state.share.addMatches.length, 1, "stale reply ignored");
  assert.equal(state.share.addMatches[0].displayName, "Bob Builder");

  // Surrounding whitespace is trimmed before comparing queries.
  dispatch({ type: "EditGrantQuery", query: "  bob  " });
  await settle();
  server.resolveAccounts("bob");
  await settle();
  assert.equal(state.share.addMatches.length, 1);
  assert.equal(state.share.addMatches[0].displayName, "Bob Builder");
});

test("grant failures append an error and do not optimistically clear state", async () => {
  const grantA = {
    accountId: "acc-1",
    displayName: "Alice",
    handle: "alice",
    permissions: [true, true, true, true],
    note: "",
    created: 0,
    grantorId: "me",
  };
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() })],
    grants: { [ID_A]: [grantA] },
    accounts: [
      { id: "acc-2", displayName: "Bob Builder", handle: "bob", email: "bob@example.com" },
    ],
  });
  setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "EditGrantQuery", query: "bob" });
  await settle();
  assert.equal(state.share.addMatches.length, 1);

  server.failures.set(`POST /shell/api/grains/${ID_A}/grants`, {
    status: 403,
    error: "not allowed",
  });
  const grantsBefore = server.calls.filter(
    (c) => c.method === "GET" && c.path === `/shell/api/grains/${ID_A}/grants`
  ).length;
  dispatch({ type: "AddGrant", id: ID_A, accountId: "acc-2" });
  await settle();
  assert.ok(state.errors.includes("not allowed"));
  assert.equal(state.share.addQuery, "bob");
  assert.equal(state.share.addMatches.length, 1);
  assert.equal(
    server.calls.filter(
      (c) => c.method === "GET" && c.path === `/shell/api/grains/${ID_A}/grants`
    ).length,
    grantsBefore,
    "failed add does not reload grants"
  );

  server.failures.delete(`POST /shell/api/grains/${ID_A}/grants`);
  dispatch({ type: "AddGrant", id: ID_A, accountId: "acc-2" });
  await settle();
  assert.equal(state.share.addQuery, "");
  assert.equal(state.share.grants.length, 2);

  server.failures.set(`POST /shell/api/grains/${ID_A}/grants/remove`, {
    status: 404,
    error: "no such grant",
  });
  dispatch({ type: "RemoveGrant", id: ID_A, accountId: "acc-1" });
  await settle();
  assert.ok(state.errors.includes("no such grant"));
  assert.equal(state.share.grants.length, 2, "grant kept on failure");
});

test("share dialog view renders not-run, form, people and link states", async () => {
  // Closing returns to the grain page, which starts a 5 s usage poll; capture
  // long timers so they do not keep the test process alive.
  const realSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (typeof ms === "number" && ms >= 1000) {
      return 0;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  try {
  const createdGrants = [
    {
      accountId: "acc-1",
      displayName: "Alice",
      handle: "alice",
      permissions: [true, true, false, true],
      note: "",
      created: 0,
      grantorId: "me",
    },
    {
      accountId: "acc-2",
      displayName: "",
      handle: "bob",
      permissions: [false, false, false, false],
      note: "",
      created: 0,
      grantorId: "me",
    },
  ];
  const server = makeFakeServer({
    grains: [
      grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() }),
      grain(ID_B, "Beta"),
      grain(ID_C, "Gamma", {
        viewInfoKnown: true,
        viewInfo: { permissions: [], roles: [] },
      }),
    ],
    grants: { [ID_A]: createdGrants },
    accounts: [
      { id: "acc-9", displayName: "Alice", handle: "alice", email: "alice@example.com" },
    ],
    tokens: { [ID_A]: [] },
  });
  server.opts.makeToken = "secret-token";
  const { view } = setup(server);
  await loadGrains();

  // Not-run branch for a grain whose ViewInfo is unknown.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_B });
  await settle();
  let node = renderRoute("share-grain", { id: ID_B });
  assert.equal(node.className, "modal-dialog");
  assert.equal(node.getAttribute("role"), "dialog");
  assert.equal(node.getAttribute("aria-modal"), "true");
  assert.equal(node.getAttribute("aria-label"), tr("share.title", "Beta"));
  const closeButton = node.querySelector(".close-button");
  assert.equal(closeButton.getAttribute("aria-label"), tr("share.close"));
  assert.equal(closeButton.textContent, tr("share.close"));
  let dialog = node.querySelector(".share-dialog");
  assert.ok(dialog);
  assert.equal(dialog.querySelector("h2").textContent, tr("share.title", "Beta"));
  let paragraphs = dialog.querySelectorAll("p");
  assert.equal(paragraphs.length, 2);
  assert.equal(paragraphs[0].textContent, tr("share.not_run"));
  assert.equal(paragraphs[1].textContent, tr("share.not_run_help"));
  assert.equal(dialog.querySelector(".share-role"), null);

  // Form for a grain with known ViewInfo: rendered before the grants reply,
  // so the People section is still loading.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  node = renderRoute("share-grain", { id: ID_A });
  assert.equal(node.getAttribute("aria-label"), tr("share.title", "Alpha"));
  dialog = node.querySelector(".share-dialog");
  assert.equal(dialog.querySelector("h2").textContent, tr("share.title", "Alpha"));

  const roleSelect = dialog.querySelector("#share-role");
  assert.ok(roleSelect);
  const roleLabelEl = dialog.querySelector("label[for=share-role]");
  assert.equal(roleLabelEl.textContent, tr("share.role"));
  const roleOptions = roleSelect.querySelectorAll("option");
  assert.equal(roleOptions.length, 3, "obsolete role is skipped");
  assert.deepEqual(
    roleOptions.map((o) => [o.getAttribute("value"), o.textContent]),
    [
      ["-1", tr("share.role_full")],
      ["0", "can view"],
      ["2", "Role 3"],
    ]
  );
  assert.ok(roleOptions[0].hasAttribute("selected"));
  assert.ok(!roleOptions[1].hasAttribute("selected"));

  const permRows = dialog.querySelectorAll(".share-permission");
  assert.equal(permRows.length, 3, "obsolete permission is hidden");
  assert.deepEqual(
    permRows.map((row) => row.querySelector("input").getAttribute("name")),
    ["share-permission-0", "share-permission-1", "share-permission-3"]
  );
  assert.equal(permRows[0].textContent, "Read");
  assert.equal(permRows[1].textContent, "Permission 2");
  assert.equal(permRows[2].textContent, "write");
  assert.equal(permRows[0].getAttribute("title"), "Read the app");
  assert.equal(permRows[1].hasAttribute("title"), false);
  assert.equal(permRows[0].querySelector("input").checked, true);
  assert.equal(permRows[1].querySelector("input").checked, true);
  assert.equal(permRows[2].querySelector("input").checked, true);

  // People section: loading until the grants reply, then rows with fallbacks.
  assert.equal(
    dialog.querySelector(".share-people__heading").textContent,
    tr("share.people")
  );
  assert.ok(dialog.querySelector(".share-people__loading"));
  assert.equal(
    dialog.querySelector(".share-people__loading").getAttribute("role"),
    "status"
  );
  assert.equal(
    dialog.querySelector("#share-add-person").getAttribute("placeholder"),
    tr("share.add_placeholder"),
  );
  assert.equal(
    dialog.querySelector("#share-add-person").getAttribute("aria-label"),
    tr("share.add_label"),
  );

  await settle();
  node = renderRoute("share-grain", { id: ID_A });
  dialog = node.querySelector(".share-dialog");
  assert.equal(dialog.querySelector(".share-people__loading"), null);
  let peopleRows = dialog.querySelectorAll(".share-people__row");
  assert.equal(peopleRows.length, 2);
  assert.equal(peopleRows[0].querySelector(".share-people__name").textContent, "Alice");
  assert.equal(
    peopleRows[0].querySelector(".share-people__perms").textContent,
    "Full access"
  );
  assert.equal(peopleRows[1].querySelector(".share-people__name").textContent, "bob");
  assert.equal(
    peopleRows[1].querySelector(".share-people__perms").textContent,
    tr("share.no_permissions")
  );
  assert.equal(
    peopleRows[0].querySelector(".share-people__remove").textContent,
    tr("common.remove")
  );
  assert.equal(
    peopleRows[0].querySelector(".share-people__remove").getAttribute("aria-label"),
    tr("share.remove_label", "Alice")
  );
  assert.equal(
    peopleRows[1].querySelector(".share-people__remove").getAttribute("aria-label"),
    tr("share.remove_label", "bob")
  );

  // Removing the first grant posts its account id and reloads the list.
  peopleRows[0].querySelector(".share-people__remove").click();
  await settle();
  const removePosts = server.calls.filter(
    (c) =>
      c.method === "POST" &&
      c.path === `/shell/api/grains/${ID_A}/grants/remove`
  );
  assert.equal(removePosts.length, 1);
  assert.deepEqual(removePosts[0].jsonBody, { grantee: "acc-1" });
  node = renderRoute("share-grain", { id: ID_A });
  peopleRows = node.querySelectorAll(".share-people__row");
  assert.equal(peopleRows.length, 1);
  assert.equal(peopleRows[0].querySelector(".share-people__name").textContent, "bob");

  // Autocomplete match buttons use the app-provided fallbacks.
  dispatch({ type: "EditGrantQuery", query: "x" });
  await settle();
  dispatch({
    type: "GrantMatchesResult",
    query: "x",
    matches: [
      { id: "acc-9", displayName: "", handle: "", email: "dana@example.com" },
      { id: "acc-8", displayName: "", handle: "", email: "" },
    ],
  });
  node = renderRoute("share-grain", { id: ID_A });
  const matchButtons = node.querySelectorAll(".share-people__match");
  assert.equal(matchButtons.length, 2);
  assert.equal(matchButtons[0].textContent, "dana@example.com");
  assert.equal(matchButtons[1].textContent, "acc-8");
  matchButtons[0].click();
  await settle();
  const grantPosts = server.calls.filter(
    (c) =>
      c.method === "POST" && c.path === `/shell/api/grains/${ID_A}/grants`
  );
  assert.equal(grantPosts.length, 1);
  assert.equal(grantPosts[0].jsonBody.grantee, "acc-9");

  // Note and expiry inputs drive the dialog state.
  node = renderRoute("share-grain", { id: ID_A });
  const noteInput = node.querySelector("#share-note");
  assert.equal(noteInput.getAttribute("maxlength"), "255");
  assert.equal(noteInput.getAttribute("placeholder"), tr("share.note_placeholder"));
  noteInput.value = "design team";
  noteInput.dispatchEvent({ type: "input" });
  assert.equal(state.share.note, "design team");

  const expirySelect = node.querySelector("#share-expiry");
  const expiryOptions = expirySelect.querySelectorAll("option");
  assert.deepEqual(
    expiryOptions.map((o) => [o.getAttribute("value"), o.textContent]),
    [
      ["0", tr("share.expiry_never")],
      ["86400", tr("share.expiry_1day")],
      ["604800", tr("share.expiry_7days")],
      ["2592000", tr("share.expiry_30days")],
    ]
  );
  expirySelect.value = "604800";
  expirySelect.dispatchEvent({ type: "change" });
  assert.equal(state.share.expiry, 604800);
  node = renderRoute("share-grain", { id: ID_A });
  const selectedExpiry = node
    .querySelector("#share-expiry")
    .querySelectorAll("option")
    .find((o) => o.hasAttribute("selected"));
  assert.equal(selectedExpiry.getAttribute("value"), "604800");

  // The checkbox change event updates the underlying bit and role.
  node = renderRoute("share-grain", { id: ID_A });
  const firstCheckbox = node
    .querySelector(".share-permission")
    .querySelector("input");
  firstCheckbox.checked = false;
  firstCheckbox.dispatchEvent({ type: "change" });
  assert.equal(state.share.checked[0], false);
  assert.equal(state.share.role, -2);
  node = renderRoute("share-grain", { id: ID_A });
  const roleCustomOption = node
    .querySelector("#share-role")
    .querySelectorAll("option")
    .find((o) => o.getAttribute("value") === "-2");
  assert.ok(roleCustomOption, "custom role option appears");
  assert.equal(roleCustomOption.textContent, tr("share.role_custom"));

  // A grain with no permissions renders the no-permissions note and keeps
  // the create button enabled.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_C });
  await settle();
  node = renderRoute("share-grain", { id: ID_C });
  dialog = node.querySelector(".share-dialog");
  assert.ok(dialog.querySelector(".share-dialog__no-permissions"));
  assert.equal(
    dialog.querySelector(".share-dialog__no-permissions").textContent,
    tr("share.no_permissions_full")
  );
  assert.equal(dialog.querySelector(".share-role"), null);
  assert.equal(dialog.querySelector(".share-permissions"), null);
  const gammaCreate = dialog.querySelector(".share-create");
  assert.equal(gammaCreate.hasAttribute("disabled"), false);

  // Create button disabled when no permission is checked for an app that
  // declares permissions (and the preserved obsolete bit keeps it enabled).
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "EditSharePermission", index: 0, checked: false });
  dispatch({ type: "EditSharePermission", index: 1, checked: false });
  dispatch({ type: "EditSharePermission", index: 3, checked: false });
  node = renderRoute("share-grain", { id: ID_A });
  let createButton = node.querySelector(".share-create");
  assert.equal(
    createButton.hasAttribute("disabled"),
    false,
    "the preserved obsolete bit still counts as checked"
  );
  dispatch({ type: "EditSharePermission", index: 2, checked: false });
  node = renderRoute("share-grain", { id: ID_A });
  createButton = node.querySelector(".share-create");
  assert.ok(createButton.hasAttribute("disabled"));
  assert.equal(createButton.textContent, tr("share.create_link"));

  // Create a link and check the link view.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "EditShareNote", note: "team note" });
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.equal(state.share.link, "http://example.com/#/shared/secret-token");
  node = renderRoute("share-grain", { id: ID_A });
  dialog = node.querySelector(".share-dialog");
  assert.equal(dialog.querySelector("h2").textContent, tr("share.link_created"));
  assert.equal(
    dialog.querySelectorAll("p")[0].textContent,
    tr("share.copy_hint", "Alpha")
  );
  const linkInput = dialog.querySelector(".share-link__url");
  assert.equal(linkInput.getAttribute("value"), state.share.link);
  assert.equal(linkInput.getAttribute("aria-label"), tr("share.link_url_label"));
  assert.ok(linkInput.hasAttribute("readonly"));
  assert.equal(dialog.querySelector(".share-link__copy").textContent, tr("share.copy_link"));
  assert.equal(
    dialog.querySelector(".share-link__warning").textContent,
    tr("share.single_show_warning")
  );
  const linkParagraphs = dialog.querySelectorAll("p");
  assert.equal(
    linkParagraphs[linkParagraphs.length - 1].textContent,
    tr("share.note_value", "team note")
  );
  assert.equal(dialog.querySelector("#share-note"), null);

  // Copying does not throw even without a clipboard implementation.
  dialog.querySelector(".share-link__copy").click();

  // Closing resets the dialog, drops the link and returns to the grain page.
  node.querySelector(".close-button").click();
  assert.equal(state.share.link, "");
  assert.equal(state.share.grainId, "");
  assert.equal(state.focus.name, "grain");
  assert.equal(state.focusedGrain, ID_A);
  await settle();
  assert.equal(modalKey(state), "");

  // Escape does the same from the share dialog.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.notEqual(state.share.link, "");
  dispatch({ type: "EscapeKey" });
  assert.equal(state.share.link, "");
  assert.equal(state.share.grainId, "");
  assert.equal(state.focus.name, "grain");

  // Navigating away also drops the link.
  dispatch({ type: "Navigate", hash: "#/share-grain/" + ID_A });
  await settle();
  dispatch({ type: "ConfirmShare", id: ID_A });
  await settle();
  assert.notEqual(state.share.link, "");
  dispatch({ type: "Navigate", hash: "#/grains" });
  assert.equal(state.share.link, "");
  assert.equal(state.share.grainId, "");

  render(view);
  assert.equal(state.errors.length, 0);
  } finally {
    globalThis.setTimeout = realSetTimeout;
  }
});

test("shared links page shows the visitor notice without a request", async () => {
  const server = makeFakeServer({ grains: [grain(ID_A, "Alpha")] });
  setup(server, { hasUser: false });
  dispatch({ type: "Navigate", hash: "#/sharing" });
  await settle();
  assert.equal(
    server.calls.filter((c) => c.path === "/shell/api/sharing-links").length,
    0
  );
  const node = renderRoute("sharing");
  assert.ok(node.classList.contains("shared-links"));
  assert.equal(node.querySelector("h2").textContent, tr("nav.shared_links"));
  assert.ok(node.textContent.includes(tr("share.visitor_notice")));
  assert.equal(node.querySelector(".shared-links__help"), null);
  assert.equal(node.querySelector(".shared-links__list"), null);
});

test("shared links page shows loading and empty states with help text", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    tokens: {},
  });
  server.opts.deferSharingLinks = true;
  setup(server);
  dispatch({ type: "Navigate", hash: "#/sharing" });
  let node = renderRoute("sharing");
  assert.ok(node.textContent.includes(tr("common.loading")));
  assert.equal(node.querySelectorAll(".shared-links__help").length, 2);

  server.resolveSharingLinks();
  await settle();
  node = renderRoute("sharing");
  assert.ok(node.textContent.includes(tr("share.no_links")));
  assert.equal(node.querySelector(".shared-links__list"), null);
  assert.equal(node.querySelectorAll(".shared-links__help").length, 2);
});

test("shared links page groups links, summarizes permissions and revokes locally", async () => {
  const createdLocal = new Date(2024, 4, 6, 12, 0, 0).getTime() / 1000;
  const seedTokens = {
    [ID_A]: [
      { id: "tokA1", note: "", permissions: [true, false, false, false], created: 0 },
      {
        id: "tokA2",
        note: "Design team",
        permissions: [true, false, false, true],
        created: createdLocal,
      },
    ],
    [ID_B]: [
      { id: "tokB1", note: "Beta link", permissions: [true, true], created: 0 },
    ],
  };
  const server = makeFakeServer({
    grains: [
      grain(ID_A, "Alpha", { viewInfoKnown: true, viewInfo: viewInfo() }),
      grain(ID_B, "Beta"),
    ],
    tokens: seedTokens,
  });
  const dom = setup(server);
  await loadGrains();
  state.openGrains[ID_A] = {
    sharingTokens: JSON.parse(JSON.stringify(seedTokens[ID_A])),
  };

  dispatch({ type: "Navigate", hash: "#/sharing" });
  let node = renderRoute("sharing");
  assert.ok(node.textContent.includes(tr("common.loading")));
  await settle();
  node = renderRoute("sharing");

  const groups = node.querySelectorAll(".shared-links__grain");
  assert.equal(groups.length, 2);
  assert.equal(groups[0].querySelector("h3").textContent, "Alpha");
  assert.equal(groups[1].querySelector("h3").textContent, "Beta");
  const alphaRows = groups[0].querySelectorAll(".shared-link");
  assert.equal(alphaRows.length, 2);
  assert.equal(
    alphaRows[0].querySelector(".shared-link__note").textContent,
    "Design team"
  );
  assert.equal(
    alphaRows[0].querySelector(".shared-link__permissions").textContent,
    "Read, write"
  );
  assert.equal(
    alphaRows[0].querySelector(".shared-link__created").textContent,
    tr("share.created_at", "2024-05-06")
  );
  assert.equal(
    alphaRows[0].querySelector(".shared-link__revoke").getAttribute("aria-label"),
    tr("share.revoke_link_label", "Design team", "2024-05-06")
  );
  assert.equal(
    alphaRows[1].querySelector(".shared-link__note").textContent,
    tr("share.no_note")
  );
  assert.equal(
    alphaRows[1].querySelector(".shared-link__permissions").textContent,
    "Read"
  );
  assert.equal(
    alphaRows[1].querySelector(".shared-link__created").textContent,
    tr("share.created_at", tr("common.unknown"))
  );
  const betaRow = groups[1].querySelector(".shared-link");
  assert.equal(betaRow.querySelector(".shared-link__note").textContent, "Beta link");
  assert.equal(
    betaRow.querySelector(".shared-link__permissions").textContent,
    "2 permissions"
  );
  assert.equal(
    betaRow.querySelector(".shared-link__revoke").textContent,
    tr("common.revoke")
  );
  assert.equal(
    betaRow.querySelector(".shared-link__revoke").getAttribute("aria-label"),
    tr("share.revoke_link_label", "Beta link", tr("common.unknown"))
  );

  // The h3 falls back to the local grain title when the server title is empty.
  state.sharingLinks = state.sharingLinks.map((group) =>
    group.grainId === ID_B ? { ...group, grainTitle: "" } : group
  );
  node = renderRoute("sharing");
  assert.equal(
    node.querySelectorAll(".shared-links__grain")[1].querySelector("h3").textContent,
    "Beta"
  );
  // Re-fetch the authoritative list so local removal assertions start clean.
  dispatch({ type: "Navigate", hash: "#/sharing" });
  await settle();
  node = renderRoute("sharing");
  const freshGroups = node.querySelectorAll(".shared-links__grain");
  assert.equal(freshGroups.length, 2);
  const freshAlphaRows = freshGroups[0].querySelectorAll(".shared-link");

  // Confirming false sends nothing; confirming true posts the id.
  const confirms = [];
  dom.window.confirm = (msg) => {
    confirms.push(msg);
    return false;
  };
  const revokeA1 = freshAlphaRows[1].querySelector(".shared-link__revoke");
  revokeA1.click();
  await settle();
  assert.equal(
    confirms[0],
    tr("share.revoke_confirm", tr("share.no_note"), "Alpha")
  );
  const revokes = () =>
    server.calls.filter(
      (c) =>
        c.method === "POST" &&
        c.path === `/shell/api/grains/${ID_A}/sharing-tokens/revoke`
    );
  assert.equal(revokes().length, 0);

  dom.window.confirm = (msg) => {
    confirms.push(msg);
    return true;
  };
  revokeA1.click();
  await settle();
  assert.equal(revokes().length, 1);
  assert.deepEqual(revokes()[0].jsonBody, { id: "tokA1" });
  assert.equal(revokes()[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(
    state.openGrains[ID_A].sharingTokens.map((t) => t.id),
    ["tokA2"]
  );
  node = renderRoute("sharing");
  let afterGroups = node.querySelectorAll(".shared-links__grain");
  assert.equal(afterGroups.length, 2);
  assert.equal(afterGroups[0].querySelectorAll(".shared-link").length, 1);

  // Revoking the last link drops the group from the page.
  const revokeA2 = afterGroups[0].querySelector(".shared-link__revoke");
  revokeA2.click();
  await settle();
  assert.equal(revokes().length, 2);
  assert.deepEqual(revokes()[1].jsonBody, { id: "tokA2" });
  assert.equal(
    confirms[confirms.length - 1],
    tr("share.revoke_confirm", "Design team", "Alpha")
  );
  node = renderRoute("sharing");
  afterGroups = node.querySelectorAll(".shared-links__grain");
  assert.equal(afterGroups.length, 1);
  assert.equal(afterGroups[0].querySelector("h3").textContent, "Beta");
  assert.equal(state.errors.length, 0);
});
