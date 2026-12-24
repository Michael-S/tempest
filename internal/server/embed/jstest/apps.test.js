import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/apps.js");
const {
  createGrainFromApp,
  dispatch,
  editAppAction,
  getRouteView,
  installPackageFile,
  loadApps,
  resetState,
  state,
  uninstallPackage,
} = await import("../shell/state.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

function makeApp(overrides = {}) {
  return {
    key: "appOne",
    unknown: false,
    title: "Writer",
    description: "A word processor",
    marketingVersion: "1.0",
    website: "https://example.com/writer",
    packages: [
      { id: "pkg2", version: 2 },
      { id: "pkg1", version: 1 },
    ],
    actions: [
      { index: 0, title: "New document", nounPhrase: "", description: "" },
      { index: 1, title: "", nounPhrase: "spreadsheet", description: "" },
      { index: 2, title: "", nounPhrase: "", description: "" },
    ],
    ...overrides,
  };
}

function createdGrain(id = "newgrain", title = "New Grain") {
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
  };
}

// makeFakeServer models the M12-07 apps/packages bridge endpoints plus the
// M12-04 grain create endpoint in memory. Calls record the raw init.body so
// the upload test can assert the File object was passed through untouched.
function makeFakeServer(initial = {}) {
  const snapshot = {
    apps: (initial.apps || []).map((app) => JSON.parse(JSON.stringify(app))),
    warnings: [...(initial.warnings || [])],
  };
  const calls = [];
  const failures = new Map();
  const opts = {
    installError: null,
    uninstallResponses: new Map(),
    installHold: null,
  };

  function response(status, body) {
    return {
      ok: status >= 200 && status < 300,
      status,
      text: async () => JSON.stringify(body),
    };
  }

  function removePackage(pkgID) {
    for (let i = snapshot.apps.length - 1; i >= 0; i--) {
      const app = snapshot.apps[i];
      app.packages = app.packages.filter((pkg) => pkg.id !== pkgID);
      if (app.packages.length === 0) {
        snapshot.apps.splice(i, 1);
      }
    }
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

    if (method === "GET" && barePath === "/shell/api/apps") {
      return response(200, snapshot);
    }
    if (method === "POST" && barePath === "/shell/api/packages/install") {
      if (opts.installHold) {
        await opts.installHold;
      }
      if (opts.installError) {
        return response(opts.installError.status, {
          error: opts.installError.error,
        });
      }
      return response(200, {
        packageId: "pkgNew",
        appId: "appNew",
        appVersion: 1,
        unchanged: false,
      });
    }
    const uninstall = barePath.match(/^\/shell\/api\/packages\/([^/]+)\/uninstall$/);
    if (method === "POST" && uninstall) {
      const id = decodeURIComponent(uninstall[1]);
      const planned = opts.uninstallResponses.get(id);
      if (planned && planned.ok === false) {
        opts.uninstallResponses.delete(id);
        return response(200, planned);
      }
      removePackage(id);
      delete opts.uninstallResponses[id];
      return response(200, { ok: true, reason: "" });
    }
    if (method === "POST" && barePath === "/shell/api/grains") {
      const created = createdGrain();
      return response(200, created);
    }
    return response(404, { error: "not found" });
  }

  return { snapshot, calls, failures, opts, fetch: fetchImpl };
}

function setup(server, session = { hasUser: true, isAdmin: false }) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  state.session = { ...session };
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  dom.document.body.appendChild(root);
  return { ...dom, root, server };
}

function renderApps() {
  const view = getRouteView("apps");
  assert.ok(view, "apps route is registered");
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

function defaultApps() {
  return [
    makeApp(),
    makeApp({
      key: "appUnknown",
      unknown: true,
      title: "",
      description: "",
      marketingVersion: "",
      website: "",
      packages: [{ id: "pkgX", version: 3 }],
      actions: [],
    }),
    makeApp({
      key: "",
      title: "Legacy",
      description: "",
      marketingVersion: "",
      packages: [{ id: "pkgL", version: 1 }],
      actions: [],
    }),
  ];
}

test("apps page renders loading, warnings, cards, icons and action labels", async () => {
  const server = makeFakeServer({
    apps: defaultApps(),
    warnings: ["package pkgBad has an unreadable manifest; skipped"],
  });
  setup(server);

  const before = renderApps();
  assert.equal(before.querySelector("h2").textContent, "Apps");
  assert.equal(before.querySelector(".app-list-loading").textContent, "Loading...");
  assert.equal(
    before.querySelector(".app-list-loading").getAttribute("role"),
    "status"
  );
  assert.equal(
    before.querySelector(".app-list-loading").hasAttribute("hidden"),
    false
  );
  assert.equal(before.querySelector(".app-list").hasAttribute("hidden"), true);
  assert.equal(before.querySelectorAll(".app-card").length, 0);

  await loadApps();
  const page = renderApps();
  assert.equal(page, before, "page node identity is stable across renders");
  assert.equal(page.querySelector(".app-list-loading").hasAttribute("hidden"), true);
  assert.equal(page.querySelector(".app-list").hasAttribute("hidden"), false);

  const list = page.querySelector(".app-list");
  const items = list.querySelectorAll("li");
  assert.equal(items.length, 4, "one warning item plus three app cards");
  assert.equal(items[0].className, "error-notice app-warning");
  assert.equal(items[0].getAttribute("role"), "alert");
  assert.equal(
    items[0].textContent,
    "package pkgBad has an unreadable manifest; skipped"
  );

  const cards = page.querySelectorAll(".app-card");
  assert.equal(cards.length, 3);

  // Known app with two versions and three actions.
  const writer = cards[0];
  assert.equal(writer.querySelector(".app-card__title").textContent, "Writer");
  assert.equal(
    writer.querySelector(".app-card__marketing-version").textContent,
    "1.0"
  );
  assert.equal(
    writer.querySelector(".app-card__description").textContent,
    "A word processor"
  );
  assert.equal(
    writer.querySelector(".app-card__versions").textContent,
    "Installed versions: 2, 1"
  );
  const icon = writer.querySelector("img.app-icon");
  assert.ok(icon);
  assert.equal(icon.getAttribute("src"), "/app-icon/appOne/appGrid");
  assert.equal(icon.getAttribute("alt"), "");
  // The error listener swaps the broken image for the placeholder style.
  icon.dispatchEvent({ type: "error" });
  assert.ok(icon.classList.contains("app-icon--missing"));
  assert.equal(icon.hasAttribute("src"), false);

  const select = writer.querySelector("select.app-card__action");
  assert.ok(select);
  assert.equal(select.getAttribute("aria-label"), "Action for Writer");
  const options = select.querySelectorAll("option");
  assert.deepEqual(
    options.map((option) => option.textContent),
    ["New document", "New spreadsheet", "New grain"]
  );
  assert.deepEqual(
    options.map((option) => option.getAttribute("value")),
    ["0", "1", "2"]
  );
  assert.equal(options[0].hasAttribute("selected"), true);
  assert.equal(options[1].hasAttribute("selected"), false);
  const createButton = writer.querySelector(".app-card__create button");
  assert.equal(createButton.textContent, "Create new grain");

  const uninstallButtons = writer.querySelectorAll(".app-uninstall");
  assert.deepEqual(
    uninstallButtons.map((button) => button.textContent),
    ["Uninstall version 2", "Uninstall version 1"]
  );
  assert.equal(
    uninstallButtons[0].getAttribute("aria-label"),
    "Uninstall Writer version 2"
  );
  assert.equal(
    uninstallButtons[1].getAttribute("aria-label"),
    "Uninstall Writer version 1"
  );

  // Unknown app: placeholder title, single-version wording, no create row.
  const unknown = cards[1];
  assert.equal(unknown.querySelector(".app-card__title").textContent, "unknown app");
  assert.equal(unknown.querySelector(".app-card__marketing-version"), null);
  assert.equal(unknown.querySelector(".app-card__description"), null);
  assert.equal(
    unknown.querySelector(".app-card__versions").textContent,
    "Installed version: 3"
  );
  assert.equal(unknown.querySelector(".app-card__create"), null);

  // Legacy package with no app key: placeholder span instead of an img.
  const legacy = cards[2];
  assert.equal(legacy.querySelector(".app-card__title").textContent, "Legacy");
  assert.equal(legacy.querySelector("img.app-icon"), null);
  const placeholder = legacy.querySelector("span.app-icon");
  assert.ok(placeholder);
  assert.ok(placeholder.classList.contains("app-icon--missing"));

  // Re-rendering keeps the upload input node (a file picker stays usable).
  const inputBefore = page.querySelector('input[type="file"]');
  const again = renderApps();
  assert.equal(again, page);
  assert.equal(again.querySelector('input[type="file"]'), inputBefore);
});

test("app action selections are clamped, kept per app and dropped with the app", async () => {
  const server = makeFakeServer({ apps: [makeApp()] });
  setup(server);
  await loadApps();

  assert.equal(state.appAction.appOne, 0);
  editAppAction("appOne", 2);
  assert.equal(state.appAction.appOne, 2);
  editAppAction("appOne", 99);
  assert.equal(state.appAction.appOne, 0, "out-of-range selection clamps to 0");

  // Selecting an option through the dropdown updates the stored selection.
  const page = renderApps();
  const select = page.querySelector("select.app-card__action");
  select.value = "1";
  select.dispatchEvent({ type: "change" });
  await settle();
  assert.equal(state.appAction.appOne, 1);

  // A reload with fewer actions clamps the selection; a removed app drops it.
  server.snapshot.apps = [
    makeApp({
      key: "appOne",
      actions: [{ index: 0, title: "Only", nounPhrase: "", description: "" }],
    }),
    makeApp({ key: "appTwo", actions: [] }),
  ];
  state.appAction.appOne = 5;
  state.appAction.gone = 3;
  await loadApps();
  assert.equal(state.appAction.appOne, 0);
  assert.equal(state.appAction.gone, undefined);
  assert.equal(state.appAction.appTwo, 0);
});

test("visitor sees the notice with no request; a 403 is not retried", async () => {
  const server = makeFakeServer({ apps: [makeApp()] });
  setup(server, { hasUser: false, isAdmin: false });

  const page = renderApps();
  assert.equal(page.querySelector("h2").textContent, "Apps");
  assert.equal(page.querySelector(".visitor-notice").textContent,
    "Your account is a visitor; ask an admin to grant the user role before installing or creating apps.");
  assert.equal(page.querySelector(".app-card"), null);
  assert.equal(page.querySelector('input[type="file"]'), null);

  dispatch({
    type: "BootstrapLoaded",
    session: { hasUser: false, isAdmin: false },
  });
  await settle();
  assert.equal(server.calls.length, 0, "a visitor must not list apps");

  // A 403 from the list endpoint shows the notice and appends no error.
  server.failures.set("GET /shell/api/apps", {
    status: 403,
    error: "insufficient role",
  });
  state.session = { hasUser: true, isAdmin: false };
  const ok = await loadApps();
  assert.equal(ok, false);
  assert.equal(state.appsForbidden, true);
  assert.equal(state.errors.length, 0);
  assert.equal(server.calls.length, 1);
  const after = renderApps();
  assert.match(after.textContent, /Your account is a visitor/);
  await settle();
  assert.equal(server.calls.length, 1, "the 403 is not retried");
});

test("create button posts the newest package and selected action index", async () => {
  const server = makeFakeServer({ apps: [makeApp()] });
  setup(server);
  await loadApps();

  const page = renderApps();
  const select = page.querySelector("select.app-card__action");
  select.value = "2";
  select.dispatchEvent({ type: "change" });
  await settle();

  const createButton = page.querySelector(".app-card__create button");
  createButton.click();
  await settle();

  const post = server.calls.find(
    (call) => call.method === "POST" && call.path === "/shell/api/grains"
  );
  assert.ok(post, "create button posts to the grain create endpoint");
  assert.deepEqual(post.jsonBody, { pkgId: "pkg2", actionIndex: 2 });
  assert.equal(post.headers["X-Tempest-CSRF"], "csrf-token");
  assert.ok(state.grains.newgrain, "the created grain is merged locally");

  // Direct action call uses the same source of truth.
  const created = await createGrainFromApp("appOne");
  assert.ok(created);
  const posts = server.calls.filter(
    (call) => call.method === "POST" && call.path === "/shell/api/grains"
  );
  assert.equal(posts.length, 2);
  assert.deepEqual(posts[1].jsonBody, { pkgId: "pkg2", actionIndex: 2 });
});

test("uninstall refuses inline without refreshing and refreshes on success", async () => {
  const server = makeFakeServer({ apps: defaultApps() });
  const { window } = setup(server);
  await loadApps();

  const page = renderApps();
  const writer = page.querySelectorAll(".app-card")[0];
  const confirmations = [];
  window.confirm = (message) => {
    confirmations.push(message);
    return false;
  };
  const pkg2Button = writer.querySelectorAll(".app-uninstall")[0];
  pkg2Button.click();
  await settle();
  assert.deepEqual(confirmations, [
    "Uninstall Writer? Its grains are not deleted; trash and permanently delete them first.",
  ]);
  assert.equal(
    server.calls.filter((call) => call.method === "POST").length,
    0,
    "cancelled confirmation must not call the server"
  );

  // Refusal: HTTP 200 {ok:false,reason} shows the exact reason inline and
  // does not reload the list.
  window.confirm = () => true;
  const reason = "2 grains still use this package; trash and purge them first";
  server.opts.uninstallResponses.set("pkg2", { ok: false, reason });
  const getsBefore = server.calls.filter((call) => call.method === "GET").length;
  pkg2Button.click();
  await settle();
  const refused = server.calls.find(
    (call) => call.method === "POST" && call.path.endsWith("/uninstall")
  );
  assert.ok(refused);
  assert.equal(refused.path, "/shell/api/packages/pkg2/uninstall");
  assert.equal(refused.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.packageErrors.pkg2, reason);
  assert.equal(
    server.calls.filter((call) => call.method === "GET").length,
    getsBefore,
    "a refusal does not refresh the list"
  );
  const afterRefusal = renderApps();
  const errorNode = afterRefusal.querySelector(".app-uninstall-error");
  assert.ok(errorNode);
  assert.equal(errorNode.textContent, reason);
  assert.equal(errorNode.getAttribute("role"), "alert");
  assert.equal(state.errors.length, 0, "refusal is inline, not a top-level error");

  // Success: clears the error and reloads; the removed package's button and
  // card disappear from the refreshed list.
  const refreshed = renderApps();
  const currentWriter = refreshed.querySelectorAll(".app-card")[0];
  currentWriter.querySelectorAll(".app-uninstall")[0].click();
  await settle();
  assert.equal(state.packageErrors.pkg2, undefined);
  const tail = server.calls.slice(-2);
  assert.equal(tail[0].path, "/shell/api/packages/pkg2/uninstall");
  assert.equal(tail[1].method, "GET");
  assert.equal(tail[1].path, "/shell/api/apps");
  const afterSuccess = renderApps();
  const remainingWriter = afterSuccess.querySelectorAll(".app-card")[0];
  const remaining = remainingWriter.querySelectorAll(".app-uninstall");
  assert.deepEqual(
    remaining.map((button) => button.textContent),
    ["Uninstall version 1"]
  );
  assert.equal(afterSuccess.querySelector(".app-uninstall-error"), null);
});

test("upload sends the raw file, admin-only global flag, reloads and clears", async () => {
  const server = makeFakeServer({ apps: [makeApp()] });
  setup(server, { hasUser: true, isAdmin: true });
  await loadApps();

  const page = renderApps();
  const fileInput = page.querySelector('input[type="file"]');
  assert.equal(fileInput.getAttribute("name"), "package");
  assert.equal(fileInput.getAttribute("id"), "package");
  assert.equal(page.querySelector("#package"), fileInput);
  const uploadLabel = page.querySelector('label[for="package"]');
  assert.equal(uploadLabel.getAttribute("for"), fileInput.getAttribute("id"));
  assert.equal(uploadLabel.textContent, "upload new app");
  const globalInput = page.querySelector('input[name="install-global"]');
  assert.ok(globalInput, "admins get the install-global checkbox");
  assert.equal(globalInput.getAttribute("type"), "checkbox");
  assert.equal(globalInput.getAttribute("id"), "install-global");
  assert.equal(page.querySelector("#install-global"), globalInput);
  assert.equal(
    page.querySelector('label[for="install-global"]').getAttribute("for"),
    globalInput.getAttribute("id")
  );
  assert.equal(
    page.querySelector('label[for="install-global"]').textContent,
    "Install for everyone"
  );

  // Ticking the admin checkbox turns on the `global` query flag.
  globalInput.checked = true;
  globalInput.dispatchEvent({ type: "change" });
  await settle();
  assert.equal(state.installGlobal, true);

  const file = new Blob(["spk-bytes"], { type: "application/octet-stream" });
  fileInput.value = "app.spk";
  fileInput.files = [file];
  fileInput.dispatchEvent({ type: "change" });
  await settle();

  const upload = server.calls.find(
    (call) => call.method === "POST" && call.path.startsWith("/shell/api/packages/install")
  );
  assert.ok(upload, "file selection starts an upload");
  assert.equal(upload.path, "/shell/api/packages/install?global=true");
  assert.equal(upload.headers["Content-Type"], "application/octet-stream");
  assert.equal(upload.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(upload.body, file, "the raw File object is the request body");
  const tail = server.calls.slice(-2);
  assert.equal(tail[1].method, "GET");
  assert.equal(tail[1].path, "/shell/api/apps", "a success reloads the list");
  renderApps();
  assert.equal(fileInput.value, "", "a successful upload clears the input");

  // Non-admins never get the checkbox and never send `global`, even if the
  // state flag was somehow left on.
  server.opts.installError = { status: 400, error: "invalid or unreadable package" };
  state.session = { hasUser: true, isAdmin: false };
  state.installGlobal = true;
  const nonAdminPage = renderApps();
  assert.equal(nonAdminPage.querySelector('input[name="install-global"]'), null);
  assert.equal(
    nonAdminPage.querySelector('input[type="file"]'),
    fileInput,
    "the file input node is reused across renders"
  );
  const appsBefore = JSON.stringify(state.apps);
  const getsBefore = server.calls.filter((call) => call.method === "GET").length;
  const second = new Blob(["second"], { type: "application/octet-stream" });
  const result = await installPackageFile(second);
  assert.equal(result, null);
  const uploads = server.calls.filter(
    (call) => call.method === "POST" && call.path.startsWith("/shell/api/packages/install")
  );
  assert.equal(uploads.length, 2);
  assert.equal(
    uploads[1].path,
    "/shell/api/packages/install",
    "non-admins never send the global flag"
  );
  assert.equal(uploads[1].body, second);
  assert.ok(state.errors.includes("invalid or unreadable package"));
  assert.equal(JSON.stringify(state.apps), appsBefore, "the old list is kept");
  assert.equal(
    server.calls.filter((call) => call.method === "GET").length,
    getsBefore,
    "a failed upload does not reload the list"
  );
  assert.ok(renderApps().querySelectorAll(".app-card").length > 0);
});

test("an upload in flight disables the file input until it finishes", async () => {
  const server = makeFakeServer({ apps: [makeApp()] });
  setup(server, { hasUser: true, isAdmin: false });
  await loadApps();

  let release;
  server.opts.installHold = new Promise((resolve) => {
    release = resolve;
  });
  const page = renderApps();
  const fileInput = page.querySelector('input[type="file"]');
  const file = new Blob(["spk-bytes"], { type: "application/octet-stream" });
  fileInput.files = [file];
  fileInput.dispatchEvent({ type: "change" });
  await settle(2);

  assert.equal(state.installing, true);
  renderApps();
  assert.equal(fileInput.hasAttribute("disabled"), true);

  release();
  await settle();
  assert.equal(state.installing, false);
  renderApps();
  assert.equal(fileInput.hasAttribute("disabled"), false);
});
