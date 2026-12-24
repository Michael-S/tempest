import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/market.js");
const {
  filterMarketEntries,
  installMarket,
  loadMarket,
  marketCategories,
  marketInstallAction,
  marketInstallPayload,
  refreshMarket,
} = await import("../shell/views/market.js");
const {
  dispatch,
  getRouteView,
  resetState,
  state,
} = await import("../shell/state.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

function makeEntry(overrides = {}) {
  return {
    appId: "app1",
    name: "Wekan",
    tagline: "Kanban board",
    description: "Boards for teams",
    categories: ["productivity"],
    iconUrl: "/account/apps/index/icon/app1",
    latestVersion: "1.2",
    installedVersion: "",
    packageUrl: "https://example.test/app1.spk",
    packageId: "pkg1",
    latestAppVersion: 0,
    upToDate: false,
    ...overrides,
  };
}

function makeFakeServer(initial = {}) {
  const snapshot = {
    index: (initial.apps || []).map((entry) => JSON.parse(JSON.stringify(entry))),
    apps: initial.installedApps || [],
  };
  const calls = [];
  const failures = new Map();
  const holds = new Map();
  const installErrors = new Map();

  function response(status, body) {
    return {
      ok: status >= 200 && status < 300,
      status,
      text: async () => JSON.stringify(body),
    };
  }

  function holdInstall(appId) {
    let release;
    const promise = new Promise((resolve) => {
      release = resolve;
    });
    holds.set(appId, { promise, release });
    return release;
  }

  async function fetchImpl(path, init) {
    const method = (init && init.method) || "GET";
    const rawBody = init ? init.body : undefined;
    const jsonBody =
      typeof rawBody === "string" && rawBody !== ""
        ? JSON.parse(rawBody)
        : undefined;
    calls.push({
      method,
      path,
      headers: init ? init.headers || {} : {},
      body: rawBody,
      jsonBody,
    });

    const barePath = path.split("?")[0];
    const key = `${method} ${barePath}`;
    if (failures.has(key)) {
      const f = failures.get(key);
      return response(f.status, { error: f.error });
    }

    if (method === "GET" && barePath === "/account/apps/index") {
      return response(200, { apps: snapshot.index });
    }
    if (method === "POST" && barePath === "/account/apps/index/refresh") {
      return response(200, { apps: snapshot.index });
    }
    if (method === "POST" && barePath === "/account/apps/install-url") {
      const appId = jsonBody && jsonBody.appId;
      const hold = holds.get(appId);
      if (hold) {
        await hold.promise;
      }
      if (installErrors.has(appId)) {
        const e = installErrors.get(appId);
        return response(e.status, { error: e.error });
      }
      return response(200, {
        packageId: "pkg-" + appId,
        appId,
        appVersion: 1,
        global: jsonBody ? jsonBody.global : false,
        unchanged: false,
      });
    }
    if (method === "GET" && barePath === "/shell/api/apps") {
      return response(200, { apps: snapshot.apps, warnings: [] });
    }
    return response(404, { error: "not found" });
  }

  return { snapshot, calls, failures, holds, installErrors, holdInstall, fetch: fetchImpl };
}

function setup(server, session = { hasUser: true, isAdmin: false, offline: false }) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  state.session = { hasUser: false, isAdmin: false, offline: false, ...session };
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  dom.document.body.appendChild(root);
  return { ...dom, root, server };
}

function renderMarket() {
  const view = getRouteView("market");
  assert.ok(view, "market route is registered");
  return view(state, {}, {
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

function enterMarket() {
  dispatch({ type: "Navigate", hash: "#/market" });
}

test("market pure helpers match the wasm shell tables", () => {
  assert.deepEqual(
    marketCategories([
      { categories: [" productivity ", "ollama", ""] },
      { categories: ["notes", "productivity"] },
    ]),
    ["notes", "ollama", "productivity"]
  );
  assert.deepEqual(marketCategories([{}, { categories: [] }]), []);

  const apps = [
    { appId: "aaa", name: "Wekan", tagline: "Kanban board", categories: ["productivity"] },
    { appId: "bbb", name: "Davros", tagline: "File storage", categories: ["files"] },
    { appId: "ccc", name: "EtherCalc", tagline: "Spreadsheet", categories: ["Productivity"] },
  ];
  assert.deepEqual(
    filterMarketEntries(apps, "  BOARD ", "").map((app) => app.appId),
    ["aaa"]
  );
  assert.deepEqual(
    filterMarketEntries(apps, "", "productivity").map((app) => app.appId),
    ["aaa", "ccc"]
  );
  assert.deepEqual(
    filterMarketEntries(apps, "files", "productivity").map((app) => app.appId),
    []
  );
  assert.deepEqual(
    filterMarketEntries(apps, "ccc", "").map((app) => app.appId),
    ["ccc"]
  );

  const cases = [
    ["installing wins", { upToDate: true }, true, "installing"],
    ["up to date", { installedVersion: "7", upToDate: true }, false, "up-to-date"],
    ["installed not current", { installedVersion: "7" }, false, "update"],
    ["not installed", {}, false, "install"],
  ];
  for (const [name, entry, installing, want] of cases) {
    assert.equal(marketInstallAction(entry, installing), want, name);
  }

  const normal = marketInstallPayload(
    "app1",
    "https://example.test/app1.spk",
    false,
    false
  );
  assert.deepEqual(normal, {
    url: "https://example.test/app1.spk",
    global: false,
    appId: "app1",
    force: false,
  });
  const reinstall = marketInstallPayload(
    "app1",
    "https://example.test/app1.spk",
    true,
    true
  );
  assert.deepEqual(reinstall, {
    url: "https://example.test/app1.spk",
    global: true,
    appId: "app1",
    force: true,
  });
});

test("market loads on route enter and renders cards, icons and loading", async () => {
  const server = makeFakeServer({
    apps: [
      makeEntry(),
      makeEntry({
        appId: "app2",
        name: "",
        tagline: "",
        description: "",
        categories: [],
        iconUrl: "",
        latestVersion: "",
        installedVersion: "",
        packageUrl: "https://example.test/app2.spk",
        packageId: "pkg2",
      }),
    ],
  });
  setup(server);

  enterMarket();
  const loadingPage = renderMarket();
  assert.match(loadingPage.textContent, /Loading/);

  await settle();
  assert.equal(
    server.calls.filter(
      (call) => call.method === "GET" && call.path === "/account/apps/index"
    ).length,
    1
  );
  assert.equal(state.market.loaded, true);
  assert.equal(state.market.apps.length, 2);
  assert.equal(state.market.error, "");
  assert.equal(state.market.apps[0].latestAppVersion, 0);

  const page = renderMarket();
  assert.equal(page, loadingPage, "page node identity is stable across renders");
  assert.equal(page.querySelector("h2").textContent, "Market");
  assert.equal(page.querySelector(".market-refresh").textContent, "Refresh");
  assert.equal(
    page.querySelector('label[for="market-search"]').textContent,
    "Search"
  );
  const search = page.querySelector("input.market-search");
  assert.equal(search.getAttribute("type"), "search");
  assert.equal(search.getAttribute("placeholder"), "Search apps");
  const select = page.querySelector("select.market-category");
  assert.deepEqual(
    select.querySelectorAll("option").map((option) => option.textContent),
    ["All categories", "productivity"]
  );
  assert.equal(page.querySelector('input[name="market-install-global"]'), null);

  const cards = page.querySelectorAll(".market-card");
  assert.equal(cards.length, 2);

  const writer = cards[0];
  assert.equal(writer.querySelector(".app-card__title").textContent, "Wekan");
  assert.equal(
    writer.querySelector(".app-card__marketing-version").textContent,
    "1.2"
  );
  assert.equal(
    writer.querySelector(".app-card__tagline").textContent,
    "Kanban board"
  );
  assert.equal(
    writer.querySelector(".app-card__description").textContent,
    "Boards for teams"
  );
  assert.equal(
    writer.querySelector(".app-card__categories").textContent,
    "productivity"
  );
  assert.equal(writer.querySelector(".app-card__installed"), null);
  assert.equal(
    writer.querySelector(".market-install").textContent,
    "Install"
  );
});

test("market renders installed version and icon fallback, and falls back to appId", async () => {
  const server = makeFakeServer({
    apps: [
      makeEntry({ installedVersion: "3", upToDate: false }),
      makeEntry({
        appId: "app2",
        name: "",
        tagline: "",
        description: "",
        categories: [],
        iconUrl: "",
        latestVersion: "",
        installedVersion: "",
        packageUrl: "https://example.test/app2.spk",
      }),
    ],
  });
  setup(server);
  enterMarket();
  await settle();

  const page = renderMarket();
  const cards = page.querySelectorAll(".market-card");
  const first = cards[0];
  assert.equal(
    first.querySelector(".app-card__installed").textContent,
    "Installed v3"
  );
  const icon = first.querySelector("img.app-icon");
  assert.ok(icon);
  assert.equal(icon.getAttribute("src"), "/account/apps/index/icon/app1");
  assert.equal(icon.getAttribute("alt"), "");
  icon.dispatchEvent({ type: "error" });
  assert.ok(icon.classList.contains("app-icon--missing"));
  assert.equal(icon.hasAttribute("src"), false);

  const second = cards[1];
  assert.equal(second.querySelector(".app-card__title").textContent, "app2");
  assert.equal(second.querySelector("img.app-icon"), null);
  const placeholder = second.querySelector("span.app-icon");
  assert.ok(placeholder);
  assert.ok(placeholder.classList.contains("app-icon--missing"));
  assert.equal(second.querySelector(".app-card__marketing-version"), null);
  assert.equal(second.querySelector(".app-card__tagline"), null);
  assert.equal(second.querySelector(".app-card__description"), null);
  assert.equal(second.querySelector(".app-card__categories"), null);
});

test("market client-side search and category filters update state only", async () => {
  const server = makeFakeServer({
    apps: [
      makeEntry({ appId: "aaa", name: "Wekan", tagline: "Kanban board", description: "Kanban board app", categories: ["productivity"] }),
      makeEntry({ appId: "bbb", name: "Davros", tagline: "File storage", description: "File storage app", categories: ["files"] }),
      makeEntry({ appId: "ccc", name: "EtherCalc", tagline: "Spreadsheet", description: "Spreadsheet app", categories: ["Productivity"] }),
    ],
  });
  setup(server);
  enterMarket();
  await settle();
  const requestsAfterLoad = server.calls.length;

  let page = renderMarket();
  const search = page.querySelector("input.market-search");
  search.value = "  BOARD ";
  search.dispatchEvent({ type: "input" });
  await settle();
  assert.equal(state.market.query, "  BOARD ");
  page = renderMarket();
  assert.equal(page.querySelectorAll(".market-card").length, 1);
  assert.equal(page.querySelector(".app-card__title").textContent, "Wekan");

  const select = page.querySelector("select.market-category");
  select.value = "productivity";
  select.dispatchEvent({ type: "change" });
  await settle();
  assert.equal(state.market.category, "productivity");
  page = renderMarket();
  assert.equal(page.querySelectorAll(".market-card").length, 1);
  assert.equal(page.querySelector(".app-card__title").textContent, "Wekan");

  search.value = "files";
  search.dispatchEvent({ type: "input" });
  await settle();
  page = renderMarket();
  assert.equal(page.querySelectorAll(".market-card").length, 0);
  assert.equal(page.querySelector(".market-empty").textContent, "No apps match.");

  // Clearing the query leaves the case-insensitive category filter matching
  // both productivity-tagged apps.
  search.value = "";
  search.dispatchEvent({ type: "input" });
  await settle();
  page = renderMarket();
  assert.equal(page.querySelectorAll(".market-card").length, 2);
  assert.equal(
    server.calls.length,
    requestsAfterLoad,
    "filters never issue a request"
  );
});

test("market refresh succeeds and failure keeps the cached list with an error", async () => {
  const server = makeFakeServer({ apps: [makeEntry()] });
  setup(server);
  enterMarket();
  await settle();

  server.snapshot.index = [
    makeEntry(),
    makeEntry({ appId: "app2", name: "Davros", packageUrl: "https://example.test/app2.spk" }),
  ];
  let page = renderMarket();
  page.querySelector(".market-refresh").click();
  await settle();

  const refresh = server.calls.find(
    (call) =>
      call.method === "POST" && call.path === "/account/apps/index/refresh"
  );
  assert.ok(refresh, "refresh posts to the refresh endpoint");
  assert.equal(refresh.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.market.apps.length, 2);
  assert.equal(state.market.error, "");
  assert.equal(renderMarket().querySelectorAll(".market-card").length, 2);

  server.failures.set("POST /account/apps/index/refresh", {
    status: 502,
    error: "refresh exploded",
  });
  page = renderMarket();
  page.querySelector(".market-refresh").click();
  await settle();
  assert.equal(state.market.apps.length, 2, "cached list is kept");
  assert.equal(state.market.loaded, true);
  assert.equal(state.market.error, "refresh exploded");
  page = renderMarket();
  assert.equal(page.querySelector(".market-error").textContent, "refresh exploded");
  assert.equal(page.querySelector(".market-error").getAttribute("role"), "alert");
  assert.equal(page.querySelectorAll(".market-card").length, 2);
});

test("market initial load failure shows the error banner", async () => {
  const server = makeFakeServer({ apps: [makeEntry()] });
  server.failures.set("GET /account/apps/index", {
    status: 500,
    error: "index down",
  });
  setup(server);
  enterMarket();
  await settle();

  assert.equal(state.market.loaded, false);
  assert.equal(state.market.error, "index down");
  let page = renderMarket();
  assert.equal(page.querySelector(".market-error").textContent, "index down");
  assert.equal(page.querySelectorAll(".market-card").length, 0);
  assert.doesNotMatch(page.textContent, /Loading/);

  server.failures.delete("GET /account/apps/index");
  assert.equal(await loadMarket(), true);
  page = renderMarket();
  assert.equal(state.market.loaded, true);
  assert.equal(state.market.error, "");
  assert.equal(page.querySelector(".market-error"), null);
  assert.equal(page.querySelectorAll(".market-card").length, 1);
});

test("market visitor sees the notice and makes no request", async () => {
  const server = makeFakeServer({ apps: [makeEntry()] });
  setup(server, { hasUser: false });

  enterMarket();
  await settle();
  assert.equal(server.calls.length, 0, "a visitor must not load the index");
  const page = renderMarket();
  assert.equal(
    page.querySelector(".visitor-notice").textContent,
    "Your account is a visitor; ask an admin to grant the user role before installing apps."
  );
  assert.equal(page.querySelector(".market-controls"), null);
  assert.equal(page.querySelector(".market-card"), null);
  assert.equal(await loadMarket(), false);
  assert.equal(await refreshMarket(), false);
  assert.equal(server.calls.length, 0);
});

test("market offline mode hides URL install controls and the admin checkbox", async () => {
  const server = makeFakeServer({ apps: [makeEntry({ installedVersion: "3" })] });
  setup(server, { hasUser: true, isAdmin: true, offline: true });
  enterMarket();
  await settle();

  const page = renderMarket();
  assert.equal(
    page.querySelector(".offline-notice.market-offline").textContent,
    "Offline mode is enabled; installing from the market is disabled. Upload an .spk file on the Apps page instead."
  );
  assert.equal(
    page.querySelector(".offline-notice.market-offline").getAttribute("role"),
    "status"
  );
  assert.equal(page.querySelector('input[name="market-install-global"]'), null);
  assert.equal(page.querySelector(".app-card__actions"), null);
  assert.equal(page.querySelector(".market-install"), null);
  assert.equal(page.querySelectorAll(".market-card").length, 1);
  assert.equal(
    page.querySelector(".app-card__installed").textContent,
    "Installed v3"
  );
});

test("market admin checkbox shares installGlobal and only admins send global", async () => {
  const server = makeFakeServer({ apps: [makeEntry()] });
  setup(server, { hasUser: true, isAdmin: true, offline: false });
  enterMarket();
  await settle();

  let page = renderMarket();
  const box = page.querySelector('input[name="market-install-global"]');
  assert.ok(box, "admins get the install-global checkbox");
  assert.equal(box.getAttribute("type"), "checkbox");
  assert.equal(box.getAttribute("id"), "market-install-global");
  assert.equal(page.querySelector("#market-install-global"), box);
  const boxLabel = page.querySelector('label[for="market-install-global"]');
  assert.equal(boxLabel.getAttribute("for"), box.getAttribute("id"));
  assert.equal(boxLabel.textContent, "Install for everyone");
  box.checked = true;
  box.dispatchEvent({ type: "change" });
  await settle();
  assert.equal(state.installGlobal, true);

  page = renderMarket();
  page.querySelector(".market-install").click();
  await settle();
  let posts = server.calls.filter(
    (call) =>
      call.method === "POST" && call.path === "/account/apps/install-url"
  );
  assert.equal(posts.length, 1);
  assert.deepEqual(posts[0].jsonBody, {
    url: "https://example.test/app1.spk",
    global: true,
    appId: "app1",
    force: false,
  });
  assert.equal(posts[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(posts[0].headers["Content-Type"], "application/json");

  // A non-admin never sees the checkbox and never sends global, even if the
  // shared flag was left on.
  state.session = { hasUser: true, isAdmin: false, offline: false };
  page = renderMarket();
  assert.equal(page.querySelector('input[name="market-install-global"]'), null);
  page.querySelector(".market-install").click();
  await settle();
  posts = server.calls.filter(
    (call) =>
      call.method === "POST" && call.path === "/account/apps/install-url"
  );
  assert.equal(posts.length, 2);
  assert.equal(posts[1].jsonBody.global, false);
  assert.equal(posts[1].jsonBody.appId, "app1");
});

test("market install buttons render action states and send exact payloads", async () => {
  const server = makeFakeServer({
    apps: [
      makeEntry({ appId: "new", name: "New", packageUrl: "https://example.test/new.spk" }),
      makeEntry({
        appId: "upd",
        name: "Upd",
        installedVersion: "7",
        upToDate: false,
        packageUrl: "https://example.test/upd.spk",
      }),
      makeEntry({
        appId: "cur",
        name: "Cur",
        installedVersion: "7",
        upToDate: true,
        packageUrl: "https://example.test/cur.spk",
      }),
      makeEntry({
        appId: "nourl",
        name: "NoUrl",
        packageUrl: "",
      }),
    ],
  });
  setup(server, { hasUser: true, isAdmin: false });
  enterMarket();
  await settle();

  let page = renderMarket();
  const cards = page.querySelectorAll(".market-card");
  assert.equal(cards.length, 4);
  assert.equal(cards[0].querySelector(".market-install").textContent, "Install");
  assert.equal(cards[1].querySelector(".market-install").textContent, "Update");
  assert.equal(
    cards[2].querySelector(".market-up-to-date").textContent,
    "Up to date"
  );
  assert.equal(
    cards[2].querySelector(".market-install.market-reinstall").textContent,
    "Reinstall"
  );
  assert.equal(cards[3].querySelector(".app-card__actions"), null);

  const posted = () =>
    server.calls.filter(
      (call) =>
        call.method === "POST" && call.path === "/account/apps/install-url"
    );

  cards[0].querySelector(".market-install").click();
  await settle();
  assert.equal(posted().length, 1);
  assert.deepEqual(posted()[0].jsonBody, {
    url: "https://example.test/new.spk",
    global: false,
    appId: "new",
    force: false,
  });
  const successTail = server.calls.slice(-2);
  assert.equal(successTail[0].method, "GET");
  assert.equal(successTail[0].path, "/shell/api/apps");
  assert.equal(successTail[1].method, "GET");
  assert.equal(successTail[1].path, "/account/apps/index");

  page = renderMarket();
  page.querySelectorAll(".market-card")[1].querySelector(".market-install").click();
  await settle();
  assert.equal(posted().length, 2);
  assert.deepEqual(posted()[1].jsonBody, {
    url: "https://example.test/upd.spk",
    global: false,
    appId: "upd",
    force: false,
  });

  page = renderMarket();
  page
    .querySelectorAll(".market-card")[2]
    .querySelector(".market-install.market-reinstall")
    .click();
  await settle();
  assert.equal(posted().length, 3);
  assert.deepEqual(posted()[2].jsonBody, {
    url: "https://example.test/cur.spk",
    global: false,
    appId: "cur",
    force: true,
  });
});

test("market tracks installs per appId, allows concurrency and ignores duplicates", async () => {
  const server = makeFakeServer({
    apps: [
      makeEntry({ appId: "app1", name: "One", packageUrl: "https://example.test/1.spk" }),
      makeEntry({ appId: "app2", name: "Two", packageUrl: "https://example.test/2.spk" }),
    ],
  });
  setup(server, { hasUser: true, isAdmin: false });
  enterMarket();
  await settle();

  const release1 = server.holdInstall("app1");
  const release2 = server.holdInstall("app2");

  let page = renderMarket();
  page.querySelectorAll(".market-card")[0].querySelector(".market-install").click();
  await settle(2);
  assert.equal(state.market.installing.app1, true);
  assert.equal(state.market.installing.app2, undefined);

  page = renderMarket();
  let cards = page.querySelectorAll(".market-card");
  let firstButton = cards[0].querySelector(".market-install");
  assert.equal(firstButton.hasAttribute("disabled"), true);
  assert.equal(firstButton.textContent, "Installing...");
  let secondButton = cards[1].querySelector(".market-install");
  assert.equal(secondButton.hasAttribute("disabled"), false);
  assert.equal(secondButton.textContent, "Install");

  const secondInstall = installMarket(
    "app2",
    "https://example.test/2.spk",
    false
  );
  // The fake server holds app2, so the install stays in flight.
  await settle(1);
  assert.equal(state.market.installing.app1, true);
  assert.equal(state.market.installing.app2, true);

  // A duplicate click for an in-flight app is ignored without another POST.
  const postsBefore = server.calls.filter(
    (call) => call.method === "POST" && call.path === "/account/apps/install-url"
  ).length;
  const duplicate = installMarket(
    "app1",
    "https://example.test/1.spk",
    false
  );
  assert.equal(
    await Promise.race([duplicate, Promise.resolve("pending")]),
    false
  );
  assert.equal(
    server.calls.filter(
      (call) => call.method === "POST" && call.path === "/account/apps/install-url"
    ).length,
    postsBefore
  );

  page = renderMarket();
  cards = page.querySelectorAll(".market-card");
  assert.equal(
    cards[0].querySelector(".market-install").hasAttribute("disabled"),
    true
  );
  assert.equal(
    cards[1].querySelector(".market-install").hasAttribute("disabled"),
    true
  );

  release1();
  await settle(10);
  assert.equal(state.market.installing.app1, undefined);
  assert.equal(state.market.installing.app2, true);

  const lastCalls = server.calls.slice(-2);
  assert.equal(lastCalls[0].path, "/shell/api/apps");
  assert.equal(lastCalls[1].path, "/account/apps/index");

  page = renderMarket();
  cards = page.querySelectorAll(".market-card");
  assert.equal(cards[0].querySelector(".market-install").hasAttribute("disabled"), false);
  assert.equal(cards[0].querySelector(".market-install").textContent, "Install");
  assert.equal(cards[1].querySelector(".market-install").hasAttribute("disabled"), true);

  release2();
  assert.equal(await secondInstall, true);
  await settle(10);
  assert.deepEqual(state.market.installing, {});
});

test("market install failure sets the error banner, clears installing and does not reload", async () => {
  const server = makeFakeServer({
    apps: [makeEntry({ appId: "app1", packageUrl: "https://example.test/1.spk" })],
  });
  server.installErrors.set("app1", { status: 400, error: "bad package" });
  setup(server, { hasUser: true, isAdmin: false });
  enterMarket();
  await settle();
  const callsBefore = server.calls.length;

  let page = renderMarket();
  page.querySelector(".market-install").click();
  await settle();

  assert.equal(state.market.installing.app1, undefined);
  assert.equal(state.market.error, "bad package");
  page = renderMarket();
  assert.equal(page.querySelector(".market-error").textContent, "bad package");
  assert.equal(page.querySelector(".market-install").hasAttribute("disabled"), false);
  const after = server.calls.slice(callsBefore);
  assert.equal(
    after.filter((call) => call.method === "POST").length,
    1
  );
  assert.equal(
    after.filter((call) => call.method === "GET").length,
    0,
    "a failed install does not reload apps or the market"
  );
});
