import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/redeem.js");
const {
  dispatch,
  initialShareDialog,
  resetState,
  state,
} = await import("../shell/state.js");
const { createShellView } = await import("../shell/views/shell.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);
const tr = makeL10N(enCatalog).t;

const SHARED_ID = "sharedGrain1";

function grain(id, title, extra = {}) {
  return {
    id,
    title,
    sessionToken: "tok-" + id,
    subdomain: id,
    viewInfoKnown: true,
    viewInfo: { permissions: [], roles: [] },
    appVersion: 1,
    updateAvailable: false,
    updateAppVersion: 0,
    updateUpgradable: false,
    ...extra,
  };
}

function userSession() {
  return { hasUser: true, isAdmin: false, isAnonymous: false, locale: "en" };
}

function guestSession() {
  return { hasUser: false, isAdmin: false, isAnonymous: true, locale: "en" };
}

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

// makeFakeServer is a small in-memory bridge: the snapshot endpoint, the
// redeem endpoint (immediate or deferred) and the focused grain's usage
// endpoint. The default redeem succeeds and adds the shared grain to the
// snapshot, so a following GET /shell/api/grains returns it.
function makeFakeServer(initial = {}) {
  const snapshot = {
    grains: (initial.grains || []).map((g) => ({ ...g })),
    trashed: [],
  };
  const calls = [];
  let redeemImpl = initial.redeemImpl || null;
  let pendingRedeem = null;
  let pendingSnapshot = null;
  let deferSnapshot = false;

  function defaultRedeem() {
    const shared = grain(SHARED_ID, "Shared Grain");
    if (!snapshot.grains.some((g) => g.id === shared.id)) {
      snapshot.grains.push(shared);
    }
    return response(200, { grain: shared });
  }

  async function fetchImpl(path, init) {
    const method = (init && init.method) || "GET";
    const rawBody =
      init && typeof init.body === "string" && init.body !== ""
        ? init.body
        : "";
    const body = rawBody !== "" ? JSON.parse(rawBody) : undefined;
    calls.push({
      method,
      path,
      headers: (init && init.headers) || {},
      body,
      rawBody,
    });

    if (method === "GET" && path === "/shell/api/grains") {
      if (deferSnapshot) {
        deferSnapshot = false;
        return new Promise((resolve) => {
          pendingSnapshot = resolve;
        });
      }
      return response(200, {
        grains: snapshot.grains.map((g) => ({ ...g })),
        trashed: [],
      });
    }
    if (method === "POST" && path === "/shell/api/share-links/redeem") {
      if (pendingRedeem !== null || initial.deferRedeem) {
        initial.deferRedeem = false;
        return new Promise((resolve) => {
          pendingRedeem = resolve;
        });
      }
      const result = redeemImpl ? redeemImpl(body) : defaultRedeem(body);
      return result;
    }
    const usage = path.match(/^\/shell\/api\/grains\/([^/]+)\/usage$/);
    if (method === "GET" && usage) {
      return response(200, { cpu: 0, memory: 0 });
    }
    return response(404, { error: "not found" });
  }

  return {
    snapshot,
    calls,
    fetch: fetchImpl,
    setRedeemImpl(fn) {
      redeemImpl = fn;
    },
    deferNextRedeem() {
      initial.deferRedeem = true;
    },
    hasPendingRedeem() {
      return pendingRedeem !== null;
    },
    resolveRedeem(status, body) {
      const resolve = pendingRedeem;
      pendingRedeem = null;
      resolve(response(status, body));
    },
    deferNextSnapshot() {
      deferSnapshot = true;
    },
    hasPendingSnapshot() {
      return pendingSnapshot !== null;
    },
    resolveSnapshot() {
      const resolve = pendingSnapshot;
      pendingSnapshot = null;
      resolve(
        response(200, {
          grains: snapshot.grains.map((g) => ({ ...g })),
          trashed: [],
        })
      );
    },
    redeemCalls() {
      return calls.filter(
        (c) =>
          c.method === "POST" && c.path === "/shell/api/share-links/redeem"
      );
    },
    snapshotCalls() {
      return calls.filter(
        (c) => c.method === "GET" && c.path === "/shell/api/grains"
      );
    },
  };
}

function setup(server) {
  const dom = installDOM();
  dom.window.sessionStorage.setItem("tempest-tab-id", "AAAAAAAAAAAAAAAAAAAAAA");
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  return { ...dom, root, view, server };
}

async function settle(ticks = 10) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

// Navigating to #/grain/<id> starts the 5 s usage poll; capture long timers
// so a test does not keep the process alive.
function guardLongTimers() {
  const realSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (typeof ms === "number" && ms >= 1000) {
      return 0;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  return () => {
    globalThis.setTimeout = realSetTimeout;
  };
}

test("shared route shows loading, redeems, merges, refreshes and navigates", async () => {
  const restoreTimers = guardLongTimers();
  try {
    const token = "token-abc_123";
    const server = makeFakeServer();
    const { root, view, document } = setup(server);
    server.deferNextSnapshot();
    // Leaving another modal route drops its dialog state.
    state.share = initialShareDialog();
    state.share.grainId = "other";
    state.share.link = "https://example.com/#/shared/leak";

    dispatch({ type: "BootstrapLoaded", session: userSession() });
    dispatch({ type: "Navigate", hash: "#/shared/" + token });

    // Before the response: focus is the shared route and the page renders the
    // loading placeholder with the shared-grain title.
    assert.equal(state.focus.name, "shared");
    assert.equal(state.focus.params.token, token);
    assert.equal(state.share.grainId, "");
    assert.equal(state.share.link, "");
    view.update(state);
    assert.equal(document.title, tr("title.loading_shared"));
    const placeholder = root.querySelector(
      '.shell-placeholder[data-route="shared"]'
    );
    assert.ok(placeholder);
    assert.equal(placeholder.textContent, tr("common.loading"));

    await settle();

    const redeems = server.redeemCalls();
    assert.equal(redeems.length, 1);
    assert.equal(redeems[0].path, "/shell/api/share-links/redeem");
    assert.deepEqual(redeems[0].body, { sturdyRef: token });
    assert.equal(redeems[0].headers["X-Tempest-CSRF"], "csrf-token");
    // The token is a fragment secret: it travels only in the JSON body.
    assert.ok(!redeems[0].path.includes(token));
    assert.ok(redeems[0].rawBody.includes(token));

    // The returned grain is merged immediately and the snapshot refresh has
    // been requested, but navigation waits for the refresh to resolve.
    assert.ok(server.hasPendingSnapshot());
    assert.equal(server.snapshotCalls().length, 1);
    assert.ok(
      server.calls.indexOf(redeems[0]) <
        server.calls.indexOf(server.snapshotCalls()[0])
    );
    assert.ok(state.grains[SHARED_ID]);
    assert.equal(state.grains[SHARED_ID].title, "Shared Grain");
    assert.equal(state.focus.name, "shared");
    assert.equal(state.focusedGrain, "");

    server.resolveSnapshot();
    await settle();

    assert.equal(state.focus.name, "grain");
    assert.equal(state.focus.params.id, SHARED_ID);
    assert.equal(state.focusedGrain, SHARED_ID);
    assert.ok(state.openGrains[SHARED_ID]);
    assert.deepEqual(state.errors, []);
  } finally {
    restoreTimers();
  }
});

test("redeem failure appends the server error and does not navigate", async () => {
  const server = makeFakeServer({
    redeemImpl: () =>
      response(404, { error: "this link has expired or been revoked" }),
  });
  const { root, view, document } = setup(server);
  state.share = initialShareDialog();
  state.share.grainId = "other";

  dispatch({ type: "BootstrapLoaded", session: userSession() });
  dispatch({ type: "Navigate", hash: "#/shared/expired-token" });
  await settle();

  assert.deepEqual(state.errors, ["this link has expired or been revoked"]);
  assert.equal(state.focus.name, "shared");
  assert.equal(state.focus.params.token, "expired-token");
  assert.equal(state.focusedGrain, "");
  assert.equal(server.snapshotCalls().length, 0);
  assert.equal(server.redeemCalls().length, 1);

  view.update(state);
  assert.equal(document.title, tr("title.loading_shared"));
  const notice = root.querySelector(".error-notice");
  assert.ok(notice);
  assert.equal(notice.textContent, "this link has expired or been revoked");
  assert.ok(root.querySelector('.shell-placeholder[data-route="shared"]'));
});

test("malformed redeem response shows the localized generic error", async () => {
  const server = makeFakeServer({
    redeemImpl: () => response(200, { grain: null }),
  });
  setup(server);

  dispatch({ type: "BootstrapLoaded", session: userSession() });
  dispatch({ type: "Navigate", hash: "#/shared/broken-token" });
  await settle();

  assert.deepEqual(state.errors, [tr("errors.restore_failed")]);
  assert.equal(state.focus.name, "shared");
  assert.equal(state.focus.params.token, "broken-token");
  assert.equal(server.snapshotCalls().length, 0);
});

test("a late redeem success after the route changed is ignored", async () => {
  const server = makeFakeServer();
  const { view } = setup(server);
  server.deferNextRedeem();

  dispatch({ type: "BootstrapLoaded", session: userSession() });
  dispatch({ type: "Navigate", hash: "#/shared/late-token" });
  await settle();
  assert.equal(server.redeemCalls().length, 1);
  assert.ok(server.hasPendingRedeem());

  dispatch({ type: "Navigate", hash: "#/grains" });
  server.resolveRedeem(200, { grain: grain(SHARED_ID, "Shared Grain") });
  await settle();

  assert.equal(state.focus.name, "grains");
  assert.equal(state.focusedGrain, "");
  assert.equal(state.grains[SHARED_ID], undefined);
  assert.deepEqual(state.errors, []);
  assert.equal(server.snapshotCalls().length, 0);
  view.update(state);
});

test("guest bootstrap redeems and shows the guest banner after navigation", async () => {
  const restoreTimers = guardLongTimers();
  try {
    const server = makeFakeServer();
    const { root, view } = setup(server);

    // main.js boot order: BootstrapLoaded, then Navigate for the initial hash.
    dispatch({ type: "BootstrapLoaded", session: guestSession() });
    dispatch({ type: "Navigate", hash: "#/shared/guest-token" });
    await settle();

    assert.equal(state.session.hasUser, false);
    assert.equal(state.focus.name, "grain");
    assert.equal(state.focus.params.id, SHARED_ID);
    assert.ok(state.openGrains[SHARED_ID]);
    assert.deepEqual(state.errors, []);

    view.update(state);
    assert.ok(root.textContent.includes(tr("guest.banner")));
    assert.equal(root.querySelector('a[href="#/sharing"]'), null);
    const banner = root.querySelector(".guest-banner");
    assert.ok(banner);
    assert.equal(banner.hasAttribute("hidden"), false);
  } finally {
    restoreTimers();
  }
});

test("no redeem request is sent before bootstrap completes", async () => {
  const restoreTimers = guardLongTimers();
  try {
    const server = makeFakeServer();
    setup(server);

    dispatch({ type: "Navigate", hash: "#/shared/waiting-token" });
    await settle();
    assert.equal(server.calls.length, 0);
    assert.equal(state.focus.name, "shared");

    dispatch({ type: "BootstrapLoaded", session: userSession() });
    await settle();
    assert.equal(server.redeemCalls().length, 1);
    assert.equal(server.redeemCalls()[0].body.sturdyRef, "waiting-token");
    assert.equal(state.focus.name, "grain");
    assert.equal(state.focus.params.id, SHARED_ID);
  } finally {
    restoreTimers();
  }
});

test("redeem is attempted once per token and session", async () => {
  const restoreTimers = guardLongTimers();
  try {
    const server = makeFakeServer();
    setup(server);
    const session = userSession();
    dispatch({ type: "BootstrapLoaded", session });
    dispatch({ type: "Navigate", hash: "#/shared/once-token" });
    await settle();
    assert.equal(server.redeemCalls().length, 1);
    assert.equal(state.focus.name, "grain");

    // Another Navigate to the same token in the same session does not POST.
    dispatch({ type: "Navigate", hash: "#/shared/once-token" });
    await settle();
    assert.equal(server.redeemCalls().length, 1);

    // A new session may attempt the same token again.
    dispatch({ type: "BootstrapLoaded", session: userSession() });
    await settle();
    assert.equal(server.redeemCalls().length, 2);
    assert.equal(state.focus.name, "grain");
  } finally {
    restoreTimers();
  }
});
