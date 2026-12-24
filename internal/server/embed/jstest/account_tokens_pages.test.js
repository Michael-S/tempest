import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/published.js");
const { apiTokenDisplayTime } = await import("../shell/views/apitokens.js");
const {
  dispatch,
  resetState,
  loadPublishedSites,
  publishSite,
  unpublishSite,
  loadAPITokens,
  createAPIToken,
  revokeAPIToken,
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

function userSession() {
  return { hasUser: true, isAdmin: false, isAnonymous: false, locale: "en" };
}

function guestSession() {
  return { hasUser: false, isAdmin: false, isAnonymous: true, locale: "en" };
}

function response(status, body) {
  const text =
    typeof body === "string" ? body : JSON.stringify(body === undefined ? {} : body);
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => text,
  };
}

function tokenRow(extra = {}) {
  return {
    id: "aa11",
    hashPrefix: "abcd1234",
    label: "Token",
    grainId: "",
    grainTitle: "",
    accountWide: true,
    delivery: "host",
    permissions: [],
    createdAt: "2026-01-02T03:04:05Z",
    expiresAt: null,
    lastUsedAt: null,
    ...extra,
  };
}

function grainRow(id, title, extra = {}) {
  return {
    id,
    title,
    sessionToken: "tok-" + id,
    subdomain: "ui-" + id,
    viewInfoKnown: false,
    viewInfo: { permissions: [], roles: [] },
    appVersion: 1,
    updateAvailable: false,
    updateAppVersion: 1,
    updateUpgradable: false,
    ...extra,
  };
}

// makeBridge fakes every published-sites and API-tokens endpoint, records every
// request and lets a test override any endpoint with a handler.
function makeBridge() {
  const calls = [];
  const handlers = {};
  let publishedPayload = { sites: [], grains: [] };
  let tokensPayload = { tokens: [] };
  const defaults = {
    listPublished: () => response(200, publishedPayload),
    publishSite: () => response(200, {}),
    unpublishSite: () => response(200, { ok: true }),
    listTokens: () => response(200, tokensPayload),
    createToken: () => response(200, { token: "PLAINTEXT-ONE-TIME" }),
    revokeToken: () => response(200, { ok: true }),
  };

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const headers = init.headers || {};
    const body = init.body;
    let jsonBody;
    if (typeof body === "string" && body !== "") {
      try {
        jsonBody = JSON.parse(body);
      } catch {
        jsonBody = undefined;
      }
    }
    const call = {
      method,
      path,
      headers,
      body,
      jsonBody,
      name: "",
      param: "",
      credentials: init.credentials,
    };
    calls.push(call);

    const unpublish = path.match(/^\/account\/published-sites\/([^/]+)\/unpublish$/);
    const revoke = path.match(/^\/account\/api-tokens\/([^/]+)\/revoke$/);
    if (method === "GET" && path === "/account/published-sites") {
      call.name = "listPublished";
    } else if (method === "POST" && path === "/account/published-sites/publish") {
      call.name = "publishSite";
    } else if (method === "POST" && unpublish) {
      call.name = "unpublishSite";
      call.param = decodeURIComponent(unpublish[1]);
    } else if (method === "GET" && path === "/account/api-tokens") {
      call.name = "listTokens";
    } else if (method === "POST" && path === "/account/api-tokens") {
      call.name = "createToken";
    } else if (method === "POST" && revoke) {
      call.name = "revokeToken";
      call.param = decodeURIComponent(revoke[1]);
    }
    if (call.name === "") {
      return response(404, { error: "not found" });
    }
    const handler = handlers[call.name] || defaults[call.name];
    return handler(call);
  }

  return {
    calls,
    fetch: fetchImpl,
    setHandler(name, fn) {
      handlers[name] = fn;
    },
    setPublished(payload) {
      publishedPayload = payload;
    },
    setTokens(payload) {
      tokensPayload = payload;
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
  if (bridge) {
    configureAPI({ csrf: "csrf-token", fetch: bridge.fetch });
  }
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  return { ...dom, root, view, bridge };
}

async function settle(ticks = 12) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

// Enter a route the way main.js does: bootstrap the session, then Navigate.
async function enterRoute(bridge, hash, session = userSession()) {
  dispatch({ type: "BootstrapLoaded", session });
  dispatch({ type: "Navigate", hash });
  await settle();
}

test("published sites page loads on route enter and renders grains, links, statuses and controls", async () => {
  const bridge = makeBridge();
  bridge.setPublished({
    sites: [
      {
        publicId: "p1",
        grainId: "g1",
        grainTitle: "Alpha",
        url: "https://p1.example/",
        published: true,
        allowScripts: false,
      },
      {
        publicId: "p2",
        grainId: "g2",
        grainTitle: "",
        url: "https://p2.example/",
        published: true,
        allowScripts: true,
      },
      {
        publicId: "p4",
        grainId: "g4",
        grainTitle: "Delta",
        url: "",
        published: true,
        allowScripts: false,
      },
    ],
    grains: [
      { id: "g1", title: "Alpha" },
      { id: "g2", title: "" },
      { id: "g3", title: "Gamma" },
      { id: "g4", title: "Delta" },
    ],
  });
  const { root, view } = setup(bridge);

  await enterRoute(bridge, "#/published");
  assert.equal(state.focus.name, "published");
  assert.equal(bridge.callsFor("listPublished").length, 1);
  const get = bridge.callsFor("listPublished")[0];
  assert.equal(get.method, "GET");
  assert.equal(get.credentials, "same-origin");
  assert.equal(state.publishedSitesLoaded, true);
  assert.equal(state.publishedOwnedGrains.length, 4);

  view.update(state);
  const page = root.querySelector(".shell-page .published-sites");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.published_sites"));
  assert.equal(
    page.querySelector(".published-sites__warning").textContent,
    tr("publish.warning")
  );
  const rows = page.querySelectorAll("li.published-sites__grain");
  assert.equal(rows.length, 4);

  // g1: published without scripts, link with rel and URL text.
  const g1 = rows[0];
  assert.equal(g1.querySelector("h3").textContent, "Alpha");
  const url = g1.querySelector(".published-sites__url");
  assert.ok(url);
  const link = url.querySelector("a");
  assert.equal(link.getAttribute("href"), "https://p1.example/");
  assert.equal(link.getAttribute("rel"), "noopener noreferrer");
  assert.equal(link.textContent, "https://p1.example/");
  assert.equal(
    g1.querySelector(".published-sites__status").textContent,
    tr("publish.published")
  );
  const unpub = g1.querySelector("button.published-sites__unpublish");
  assert.ok(unpub);
  assert.equal(unpub.textContent, tr("publish.unpublish"));
  assert.equal(unpub.getAttribute("aria-label"), tr("publish.unpublish_label", "Alpha"));

  // g2: empty title falls back to the grain id; scripts allowed status.
  const g2 = rows[1];
  assert.equal(g2.querySelector("h3").textContent, "g2");
  assert.equal(
    g2.querySelector(".published-sites__status").textContent,
    tr("publish.published_scripts")
  );
  assert.ok(g2.querySelector("button.published-sites__unpublish"));

  // g3: no site row yet -> not published, local allow-scripts checkbox.
  const g3 = rows[2];
  assert.equal(g3.querySelector("h3").textContent, "Gamma");
  assert.equal(
    g3.querySelector(".published-sites__status").textContent,
    tr("publish.not_published")
  );
  const box = g3.querySelector("input.published-sites__allow-scripts");
  assert.ok(box);
  assert.equal(box.getAttribute("type"), "checkbox");
  assert.equal(box.hasAttribute("checked"), false);
  assert.equal(box.checked, false);
  const label = box.parentNode;
  assert.equal(label.tagName, "LABEL");
  assert.equal(label.textContent, tr("publish.allow_scripts"));
  const pub = g3.querySelector("button.published-sites__publish");
  assert.ok(pub);
  assert.equal(pub.textContent, tr("publish.publish"));
  assert.equal(pub.getAttribute("aria-label"), tr("publish.publish_label", "Gamma"));

  // g4: a row with no URL renders no link at all (but still shows status).
  const g4 = rows[3];
  assert.equal(g4.querySelector(".published-sites__url") === null, true);
  assert.equal(g4.querySelector("a") === null, true);
  assert.equal(
    g4.querySelector(".published-sites__status").textContent,
    tr("publish.published")
  );
});

test("published page shows loading/empty states and a visitor notice without requests", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);

  dispatch({ type: "BootstrapLoaded", session: userSession() });
  state.focus = { name: "published", params: {} };
  state.publishedSitesLoaded = false;
  view.update(state);
  let page = root.querySelector(".published-sites");
  assert.equal(page.querySelector("h2").textContent, tr("nav.published_sites"));
  assert.match(page.textContent, new RegExp(tr("common.loading")));
  const loading = page.querySelector("[role='status']");
  assert.ok(loading);
  assert.equal(loading.tagName, "P");
  assert.equal(loading.textContent, tr("common.loading"));

  state.publishedOwnedGrains = [];
  state.publishedSites = [];
  state.publishedSitesLoaded = true;
  view.update(state);
  page = root.querySelector(".published-sites");
  assert.match(page.textContent, new RegExp(tr("publish.no_grains")));
  assert.equal(page.querySelector("ul.published-sites__list") === null, true);

  // Visitor: stale data is cleared, notice shown, no request made.
  state.publishedOwnedGrains = [{ id: "g1", title: "Old" }];
  state.publishedAllowScripts = { g1: true };
  const guest = makeBridge();
  const visitor = setup(guest);
  await enterRoute(guest, "#/published", guestSession());
  assert.equal(guest.calls.length, 0);
  assert.equal(state.publishedSitesLoaded, false);
  assert.deepEqual(state.publishedOwnedGrains, []);
  assert.deepEqual(state.publishedAllowScripts, {});
  visitor.view.update(state);
  page = visitor.root.querySelector(".published-sites");
  assert.equal(page.querySelector("h2").textContent, tr("nav.published_sites"));
  assert.ok(page.textContent.includes(tr("publish.visitor_notice")));
  assert.equal(page.querySelector(".published-sites__warning") === null, true);
  assert.equal(page.querySelector(".published-sites__list") === null, true);
});

test("published toggle is local, publish sends allowScripts, success reloads and unpublish encodes the id", async () => {
  const bridge = makeBridge();
  bridge.setPublished({
    sites: [],
    grains: [
      { id: "g1", title: "One" },
      { id: "g2", title: "Two" },
    ],
  });
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/published");
  view.update(state);

  let page = root.querySelector(".shell-page .published-sites");
  let rows = page.querySelectorAll("li.published-sites__grain");
  assert.equal(rows.length, 2);

  // Toggling the allow-scripts checkbox only updates local state: no request.
  const box = rows[0].querySelector("input.published-sites__allow-scripts");
  box.checked = true;
  box.dispatchEvent({ type: "change" });
  assert.equal(bridge.calls.length, 1);
  assert.equal(state.publishedAllowScripts.g1, true);
  view.update(state);
  page = root.querySelector(".shell-page .published-sites");
  rows = page.querySelectorAll("li.published-sites__grain");
  const rebox = rows[0].querySelector("input.published-sites__allow-scripts");
  assert.equal(rebox.hasAttribute("checked"), true);
  assert.equal(rebox.checked, true);

  // Publish sends the state map value, then reloads the page data.
  rows[0].querySelector("button.published-sites__publish").click();
  await settle();
  const pubCalls = bridge.callsFor("publishSite");
  assert.equal(pubCalls.length, 1);
  assert.equal(pubCalls[0].method, "POST");
  assert.equal(pubCalls[0].credentials, "same-origin");
  assert.deepEqual(pubCalls[0].jsonBody, { grainId: "g1", allowScripts: true });
  assert.equal(bridge.callsFor("listPublished").length, 2);

  // Publishing a second grain with the checkbox untouched sends false.
  view.update(state);
  page = root.querySelector(".shell-page .published-sites");
  rows = page.querySelectorAll("li.published-sites__grain");
  rows[1].querySelector("button.published-sites__publish").click();
  await settle();
  const second = bridge.callsFor("publishSite")[1];
  assert.deepEqual(second.jsonBody, { grainId: "g2", allowScripts: false });

  // Unpublish posts to the encoded publicId path and reloads on success.
  bridge.setPublished({
    sites: [
      {
        publicId: "pub 1/2",
        grainId: "g1",
        grainTitle: "One",
        url: "https://pub1.example/",
        published: true,
        allowScripts: false,
      },
    ],
    grains: [{ id: "g1", title: "One" }],
  });
  await loadPublishedSites();
  view.update(state);
  page = root.querySelector(".shell-page .published-sites");
  rows = page.querySelectorAll("li.published-sites__grain");
  assert.equal(rows.length, 1);
  const beforeUnpub = bridge.callsFor("listPublished").length;
  rows[0].querySelector("button.published-sites__unpublish").click();
  await settle();
  const unpubCalls = bridge.callsFor("unpublishSite");
  assert.equal(unpubCalls.length, 1);
  assert.equal(unpubCalls[0].path, "/account/published-sites/pub%201%2F2/unpublish");
  assert.equal(unpubCalls[0].method, "POST");
  assert.equal(bridge.callsFor("listPublished").length, beforeUnpub + 1);
});

test("published load, publish and unpublish failures append or show the server error", async () => {
  const bridge = makeBridge();
  bridge.setHandler("listPublished", () =>
    response(500, { error: "could not list published sites" })
  );
  const { view } = setup(bridge);
  await enterRoute(bridge, "#/published");
  assert.ok(state.errors.includes("could not list published sites"));
  assert.equal(state.publishedSitesLoaded, false);

  // A malformed 200 body reports errors.published_read.
  state.errors = [];
  bridge.setHandler("listPublished", () => response(200, { nope: true }));
  assert.equal(await loadPublishedSites(), false);
  assert.ok(state.errors.includes(tr("errors.published_read")));

  // Publish/unpublish HTTP errors surface the server string and skip reloads.
  state.errors = [];
  const okBridge = makeBridge();
  okBridge.setPublished({
    sites: [
      {
        publicId: "p1",
        grainId: "g1",
        url: "https://p1.example/",
        published: true,
        allowScripts: false,
      },
    ],
    grains: [{ id: "g1", title: "One" }],
  });
  setup(okBridge);
  await enterRoute(okBridge, "#/published");
  const listBefore = okBridge.callsFor("listPublished").length;
  okBridge.setHandler("publishSite", () =>
    response(403, { error: "only the grain owner can publish it" })
  );
  assert.equal(await publishSite("g1", false), false);
  assert.ok(state.errors.includes("only the grain owner can publish it"));
  okBridge.setHandler("unpublishSite", () =>
    response(500, { error: "could not unpublish site" })
  );
  assert.equal(await unpublishSite("p1"), false);
  assert.ok(state.errors.includes("could not unpublish site"));
  assert.equal(okBridge.callsFor("listPublished").length, listBefore);
  view.update(state);
});

test("API tokens page loads, renders list metadata and formats times like the wasm shell", async () => {
  const bridge = makeBridge();
  bridge.setTokens({
    tokens: [
      tokenRow({
        id: "tok1",
        hashPrefix: "abcd1234",
        label: "Wide",
        accountWide: true,
        grainId: "",
        grainTitle: "",
        delivery: "host",
        permissions: [],
        createdAt: "2026-01-02T03:04:05Z",
        expiresAt: null,
        lastUsedAt: null,
      }),
      tokenRow({
        id: "tok2",
        hashPrefix: "ef567890",
        label: "Grain token",
        accountWide: false,
        grainId: "g1",
        grainTitle: "",
        delivery: "bearer",
        permissions: [true, false],
        createdAt: "",
        expiresAt: "2026-02-03T04:05:06+02:00",
        lastUsedAt: "2026-03-04T05:06:07Z",
      }),
    ],
  });
  const { root, view } = setup(bridge);

  // Timestamp helper matches apiTokenDisplayTime.
  assert.equal(apiTokenDisplayTime("", tr), tr("apitokens.never"));
  assert.equal(apiTokenDisplayTime(null, tr), tr("apitokens.never"));
  assert.equal(
    apiTokenDisplayTime("2026-01-02T03:04:05Z", tr),
    "2026-01-02 03:04 UTC"
  );
  assert.equal(
    apiTokenDisplayTime("2026-01-02T03:04:05.987Z", tr),
    "2026-01-02 03:04 UTC"
  );
  assert.equal(
    apiTokenDisplayTime("2026-02-03T04:05:06+02:00", tr),
    "2026-02-03 02:05 UTC"
  );
  assert.equal(apiTokenDisplayTime("not-a-date", tr), "not-a-date");

  await enterRoute(bridge, "#/api-tokens");
  assert.equal(state.focus.name, "api-tokens");
  assert.equal(bridge.callsFor("listTokens").length, 1);
  const get = bridge.callsFor("listTokens")[0];
  assert.equal(get.credentials, "same-origin");
  assert.equal(state.apiTokensLoaded, true);
  assert.equal(state.apiTokens.length, 2);
  // Null optional timestamps normalize to empty strings.
  assert.equal(state.apiTokens[0].expiresAt, "");
  assert.equal(state.apiTokens[0].lastUsedAt, "");

  view.update(state);
  const page = root.querySelector(".shell-page .api-tokens");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.api_tokens"));
  assert.equal(page.querySelector(".api-tokens__help").textContent, tr("apitokens.help"));
  assert.ok(page.querySelector(".api-tokens__create-form"));

  const rows = page.querySelectorAll("ul.api-tokens__list li.api-tokens__item");
  assert.equal(rows.length, 2);

  const wide = rows[0];
  assert.equal(wide.querySelector("h3").textContent, "Wide");
  assert.equal(
    wide.querySelector(".api-tokens__meta").textContent,
    tr(
      "apitokens.meta",
      "abcd1234",
      tr("apitokens.account_wide"),
      "host",
      "2026-01-02 03:04 UTC",
      tr("apitokens.never"),
      tr("apitokens.never")
    )
  );

  const scoped = rows[1];
  assert.equal(scoped.querySelector("h3").textContent, "Grain token");
  assert.equal(
    scoped.querySelector(".api-tokens__meta").textContent,
    tr(
      "apitokens.meta",
      "ef567890",
      "g1",
      "bearer",
      tr("apitokens.never"),
      "2026-02-03 02:05 UTC",
      "2026-03-04 05:06 UTC"
    )
  );
  assert.equal(
    scoped.querySelector("button.api-tokens__revoke").textContent,
    tr("common.revoke")
  );
  assert.equal(
    scoped.querySelector("button.api-tokens__revoke").getAttribute("aria-label"),
    tr("apitokens.revoke_label", "Grain token")
  );
  assert.equal(
    rows[0].querySelector("button.api-tokens__revoke").getAttribute("aria-label"),
    tr("apitokens.revoke_label", "Wide")
  );
  // The list only renders metadata, never a plaintext token.
  assert.ok(!page.querySelector(".api-tokens__list").textContent.includes("PASS"));
});

test("API tokens create form renders exact controls, sorts grains and ties permissions to ViewInfo", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/api-tokens");
  dispatch({
    type: "GrainsLoaded",
    grains: [
      grainRow("g1", "Beta", {
        viewInfoKnown: true,
        viewInfo: {
          permissions: [
            { name: "read", title: "Read" },
            { name: "write", title: "" },
            { name: "", title: "" },
          ],
          roles: [],
        },
      }),
      grainRow("g2", "Alpha"),
      grainRow("g3", ""),
    ],
    trashed: [],
  });
  view.update(state);

  let page = root.querySelector(".shell-page .api-tokens");
  assert.equal(page.querySelector("h2").textContent, tr("nav.api_tokens"));
  assert.equal(page.querySelector(".api-tokens__help").textContent, tr("apitokens.help"));
  const form = page.querySelector(".api-tokens__create-form");
  assert.ok(form);
  assert.equal(form.querySelector("h3").textContent, tr("apitokens.create_title"));

  const labelInput = form.querySelector("#api-token-label");
  assert.ok(labelInput);
  assert.equal(labelInput.getAttribute("name"), "label");
  assert.equal(labelInput.getAttribute("maxlength"), "80");
  assert.equal(
    form.querySelector("label[for=api-token-label]").textContent,
    tr("apitokens.label")
  );

  const grainSelect = form.querySelector("#api-token-grain");
  assert.ok(grainSelect);
  assert.equal(grainSelect.getAttribute("name"), "grainId");
  let options = grainSelect.querySelectorAll("option");
  assert.equal(options.length, 4);
  assert.equal(options[0].getAttribute("value"), "");
  assert.equal(options[0].textContent, tr("apitokens.account_wide"));
  assert.equal(options[0].hasAttribute("selected"), true);
  // Sorted by title then id; the empty title displays its grain id.
  assert.deepEqual(
    options.slice(1).map((o) => [o.getAttribute("value"), o.textContent]),
    [
      ["g3", "g3"],
      ["g2", "Alpha"],
      ["g1", "Beta"],
    ]
  );

  // Account-wide is selected initially.
  assert.equal(
    form.querySelector(".api-tokens__help").textContent,
    tr("apitokens.account_wide_help")
  );
  assert.equal(form.querySelectorAll(".api-tokens__permission").length, 0);

  // Selecting a grain with known ViewInfo initialises every permission true.
  grainSelect.value = "g1";
  grainSelect.dispatchEvent({ type: "change" });
  assert.equal(state.apiTokenGrainId, "g1");
  assert.deepEqual(state.apiTokenPermissions, [true, true, true]);
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  let formNow = page.querySelector(".api-tokens__create-form");
  assert.equal(
    formNow.querySelector(".api-tokens__help").textContent,
    tr("apitokens.permissions_help")
  );
  let boxes = formNow.querySelectorAll("input.api-tokens__permission");
  assert.equal(boxes.length, 3);
  for (const box of boxes) {
    assert.equal(box.getAttribute("type"), "checkbox");
    assert.equal(box.getAttribute("name"), "permissions");
    assert.equal(box.hasAttribute("checked"), true);
    assert.equal(box.checked, true);
  }
  const permLabels = boxes.map((b) => b.parentNode.textContent);
  assert.deepEqual(permLabels, [
    "Read",
    "write",
    tr("share.permission_index", 3),
  ]);

  // Toggling one permission flips only that entry and clears the error.
  state.apiTokenError = "old error";
  boxes[1].checked = false;
  boxes[1].dispatchEvent({ type: "change" });
  assert.deepEqual(state.apiTokenPermissions, [true, false, true]);
  assert.equal(state.apiTokenError, "");

  // Selecting a grain with unknown ViewInfo has no synthetic permission list.
  page = root.querySelector(".shell-page .api-tokens");
  formNow = page.querySelector(".api-tokens__create-form");
  const select2 = formNow.querySelector("#api-token-grain");
  select2.value = "g2";
  select2.dispatchEvent({ type: "change" });
  assert.equal(state.apiTokenGrainId, "g2");
  assert.deepEqual(state.apiTokenPermissions, []);
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  formNow = page.querySelector(".api-tokens__create-form");
  assert.equal(
    formNow.querySelector(".api-tokens__help").textContent,
    tr("apitokens.unknown_permissions")
  );
  assert.equal(formNow.querySelectorAll(".api-tokens__permission").length, 0);

  // Account-wide clears the permission list again.
  const select3 = formNow.querySelector("#api-token-grain");
  select3.value = "";
  select3.dispatchEvent({ type: "change" });
  assert.equal(state.apiTokenGrainId, "");
  assert.deepEqual(state.apiTokenPermissions, []);
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  formNow = page.querySelector(".api-tokens__create-form");
  assert.equal(
    formNow.querySelector(".api-tokens__help").textContent,
    tr("apitokens.account_wide_help")
  );

  // Expiry input attributes and delivery select options/default.
  const expiry = formNow.querySelector("#api-token-expiry");
  assert.ok(expiry);
  assert.equal(expiry.getAttribute("name"), "expiresInDays");
  assert.equal(expiry.getAttribute("type"), "number");
  assert.equal(expiry.getAttribute("min"), "0");
  assert.equal(expiry.getAttribute("max"), "3650");
  assert.equal(expiry.getAttribute("placeholder"), tr("apitokens.never"));
  assert.equal(
    formNow.querySelector("label[for=api-token-expiry]").textContent,
    tr("apitokens.expires_days")
  );

  const delivery = formNow.querySelector("#api-token-delivery");
  assert.ok(delivery);
  assert.equal(delivery.getAttribute("name"), "delivery");
  const opts = delivery.querySelectorAll("option");
  assert.equal(opts.length, 2);
  assert.equal(opts[0].getAttribute("value"), "host");
  assert.equal(opts[0].textContent, tr("apitokens.delivery_host"));
  assert.equal(opts[0].hasAttribute("selected"), true);
  assert.equal(opts[1].getAttribute("value"), "bearer");
  assert.equal(opts[1].textContent, tr("apitokens.delivery_bearer"));
  assert.equal(opts[1].hasAttribute("selected"), false);
  assert.equal(
    formNow.querySelector("button.api-tokens__create").textContent,
    tr("apitokens.create_button")
  );
  delivery.value = "bearer";
  delivery.dispatchEvent({ type: "change" });
  assert.equal(state.apiTokenDelivery, "bearer");
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  formNow = page.querySelector(".api-tokens__create-form");
  const optsNow = formNow
    .querySelector("#api-token-delivery")
    .querySelectorAll("option");
  assert.equal(optsNow[0].hasAttribute("selected"), false);
  assert.equal(optsNow[1].hasAttribute("selected"), true);
});

test("API token account-wide create shows the token once, dismisses it and reloads the list", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/api-tokens");
  view.update(state);
  let page = root.querySelector(".shell-page .api-tokens");
  let form = page.querySelector(".api-tokens__create-form");
  const labelInput = form.querySelector("#api-token-label");
  labelInput.value = "  My token  ";
  labelInput.dispatchEvent({ type: "input" });
  assert.equal(state.apiTokenLabel, "  My token  ");

  // After create the list reload returns metadata for the new token.
  bridge.setTokens({
    tokens: [
      tokenRow({
        id: "toknew",
        hashPrefix: "9999aaaa",
        label: "My token",
        createdAt: "2026-04-05T06:07:08Z",
      }),
    ],
  });
  form.querySelector("button.api-tokens__create").click();
  await settle();

  const creates = bridge.callsFor("createToken");
  assert.equal(creates.length, 1);
  assert.equal(creates[0].method, "POST");
  assert.equal(creates[0].credentials, "same-origin");
  assert.equal(creates[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(creates[0].jsonBody, {
    label: "My token",
    delivery: "host",
  });
  assert.equal("grainId" in creates[0].jsonBody, false);
  assert.equal("permissions" in creates[0].jsonBody, false);
  assert.equal("expiresInDays" in creates[0].jsonBody, false);

  assert.equal(state.apiTokenShown, "PLAINTEXT-ONE-TIME");
  assert.equal(state.apiTokenLabel, "");
  assert.equal(state.apiTokenExpiryDays, "");
  assert.equal(state.apiTokenError, "");
  assert.equal(bridge.callsFor("listTokens").length, 2);

  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.equal(
    page.querySelector(".api-tokens__create-form #api-token-label").value,
    ""
  );
  const shown = page.querySelector(".api-tokens__shown");
  assert.ok(shown);
  assert.equal(
    shown.querySelector("p").textContent,
    tr("apitokens.copy_now")
  );
  assert.equal(shown.querySelector("p").getAttribute("role"), "status");
  const code = shown.querySelector("code.api-tokens__token");
  assert.equal(code.textContent, "PLAINTEXT-ONE-TIME");
  assert.equal(code.getAttribute("role"), "status");
  assert.equal(
    shown.querySelector("button.api-tokens__dismiss").textContent,
    tr("apitokens.copied")
  );
  const list = page.querySelector("ul.api-tokens__list");
  assert.ok(list);
  assert.equal(list.querySelectorAll("li.api-tokens__item").length, 1);
  assert.ok(!list.textContent.includes("PLAINTEXT-ONE-TIME"));

  // Dismiss clears the show-once token and removes the box.
  shown.querySelector("button.api-tokens__dismiss").click();
  assert.equal(state.apiTokenShown, "");
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.equal(page.querySelector(".api-tokens__shown") === null, true);
});

test("API token create sends grain permissions, validates expiry and supports delivery and 0 days", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/api-tokens");
  dispatch({
    type: "GrainsLoaded",
    grains: [
      grainRow("g1", "Beta", {
        viewInfoKnown: true,
        viewInfo: {
          permissions: [
            { name: "read", title: "Read" },
            { name: "write", title: "Write" },
          ],
          roles: [],
        },
      }),
    ],
    trashed: [],
  });
  view.update(state);

  let page = root.querySelector(".shell-page .api-tokens");
  let form = page.querySelector(".api-tokens__create-form");
  const grainSelect = form.querySelector("#api-token-grain");
  grainSelect.value = "g1";
  grainSelect.dispatchEvent({ type: "change" });
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  form = page.querySelector(".api-tokens__create-form");
  const allowed = form.querySelectorAll("input.api-tokens__permission");
  assert.equal(allowed.length, 2);
  allowed[1].checked = false;
  allowed[1].dispatchEvent({ type: "change" });
  assert.deepEqual(state.apiTokenPermissions, [true, false]);

  const setLabel = (value) => {
    const input = form.querySelector("#api-token-label");
    input.value = value;
    input.dispatchEvent({ type: "input" });
    view.update(state);
    page = root.querySelector(".shell-page .api-tokens");
    form = page.querySelector(".api-tokens__create-form");
  };
  const setExpiry = (value) => {
    const input = form.querySelector("#api-token-expiry");
    input.value = value;
    input.dispatchEvent({ type: "input" });
    view.update(state);
    page = root.querySelector(".shell-page .api-tokens");
    form = page.querySelector(".api-tokens__create-form");
  };
  const clickCreate = async () => {
    form.querySelector("button.api-tokens__create").click();
    await settle();
    view.update(state);
    page = root.querySelector(".shell-page .api-tokens");
    form = page.querySelector(".api-tokens__create-form");
  };

  // Invalid / negative / fractional / non-base-10 expiry: inline error, no request.
  for (const bad of ["abc", "-1", "1.5", "1x", "0x10", "1e2"]) {
    setLabel("Scoped");
    setExpiry(bad);
    await clickCreate();
    assert.ok(
      state.apiTokenError === tr("apitokens.expiry_invalid"),
      `expiry ${bad} should produce expiry_invalid`
    );
    assert.equal(bridge.callsFor("createToken").length, 0);
    assert.equal(
      page.querySelector(".error-notice.api-tokens__error").textContent,
      tr("apitokens.expiry_invalid")
    );
    assert.equal(
      page.querySelector(".error-notice.api-tokens__error").getAttribute("role"),
      "alert"
    );
  }
  // Editing a field clears the inline error.
  setLabel("Scoped");
  assert.equal(state.apiTokenError, "");
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.equal(page.querySelector(".api-tokens__error") === null, true);

  // Expiry 0 omits expiresInDays; grain + permissions are included.
  setExpiry("0");
  await clickCreate();
  let calls = bridge.callsFor("createToken");
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0].jsonBody, {
    label: "Scoped",
    grainId: "g1",
    permissions: [true, false],
    delivery: "host",
  });

  // Positive expiry sends expiresInDays; bearer delivery is sent when chosen.
  setLabel("  Thirty  ");
  setExpiry(" 30 ");
  const delivery = form.querySelector("#api-token-delivery");
  delivery.value = "bearer";
  delivery.dispatchEvent({ type: "change" });
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  form = page.querySelector(".api-tokens__create-form");
  await clickCreate();
  calls = bridge.callsFor("createToken");
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[1].jsonBody, {
    label: "Thirty",
    grainId: "g1",
    permissions: [true, false],
    delivery: "bearer",
    expiresInDays: 30,
  });
});

test("API token failures set inline errors, clear the show-once token and navigation clears it", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/api-tokens");

  // Create a token so a show-once value is displayed.
  bridge.setHandler("createToken", () => response(200, { token: "SHOWN-FIRST" }));
  state.apiTokenLabel = "First";
  assert.equal(await createAPIToken(), true);
  await settle();
  assert.equal(state.apiTokenShown, "SHOWN-FIRST");

  view.update(state);
  let page = root.querySelector(".shell-page .api-tokens");
  assert.ok(page.querySelector(".api-tokens__shown"));

  // Server error: inline message verbatim, show-once token cleared, list not reloaded.
  bridge.setHandler("createToken", () =>
    response(400, { error: "label is required" })
  );
  const listBefore = bridge.callsFor("listTokens").length;
  state.apiTokenLabel = "x";
  assert.equal(await createAPIToken(), false);
  assert.equal(state.apiTokenError, "label is required");
  assert.equal(state.apiTokenShown, "");
  assert.equal(bridge.callsFor("listTokens").length, listBefore);
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.equal(
    page.querySelector(".error-notice.api-tokens__error").textContent,
    "label is required"
  );
  assert.equal(page.querySelector(".api-tokens__shown") === null, true);

  // 2xx without a token reports errors.apitokens_read_new and clears shown.
  state.apiTokenShown = "STALE";
  bridge.setHandler("createToken", () => response(200, {}));
  state.apiTokenLabel = "y";
  assert.equal(await createAPIToken(), false);
  assert.equal(state.apiTokenError, tr("errors.apitokens_read_new"));
  assert.equal(state.apiTokenShown, "");
  view.update(state);

  // Transport failure falls back to errors.request_failed.
  bridge.setHandler("createToken", () => {
    throw new Error("Failed to fetch");
  });
  state.apiTokenLabel = "z";
  assert.equal(await createAPIToken(), false);
  assert.equal(state.apiTokenError, tr("errors.request_failed"));

  // Malformed list response appends errors.apitokens_read.
  state.errors = [];
  bridge.setHandler("listTokens", () => response(200, { nope: true }));
  assert.equal(await loadAPITokens(), false);
  assert.ok(state.errors.includes(tr("errors.apitokens_read")));

  // Navigating away from #/api-tokens clears the show-once token.
  state.apiTokenShown = "NAV-TOKEN";
  bridge.setHandler("listTokens", () => response(200, { tokens: [] }));
  await loadAPITokens();
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.ok(page.querySelector(".api-tokens__shown"));

  dispatch({ type: "Navigate", hash: "#/grains" });
  await settle();
  assert.equal(state.apiTokenShown, "");

  // Navigating back reloads the list.
  const loadsBefore = bridge.callsFor("listTokens").length;
  dispatch({ type: "Navigate", hash: "#/api-tokens" });
  await settle();
  assert.equal(bridge.callsFor("listTokens").length, loadsBefore + 1);
});

test("API token revoke posts the encoded id and reloads; errors append", async () => {
  const bridge = makeBridge();
  bridge.setTokens({
    tokens: [
      tokenRow({
        id: "aa11/xy+=2",
        hashPrefix: "feedface",
        label: "Revoke me",
      }),
    ],
  });
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/api-tokens");
  view.update(state);
  let page = root.querySelector(".shell-page .api-tokens");
  assert.equal(page.querySelectorAll("li.api-tokens__item").length, 1);

  page.querySelector("button.api-tokens__revoke").click();
  await settle();
  const revokes = bridge.callsFor("revokeToken");
  assert.equal(revokes.length, 1);
  assert.equal(revokes[0].method, "POST");
  assert.equal(
    revokes[0].path,
    "/account/api-tokens/aa11%2Fxy%2B%3D2/revoke"
  );
  assert.equal(revokes[0].param, "aa11/xy+=2");
  assert.equal(bridge.callsFor("listTokens").length, 2);

  // Revoke failure appends the server error and skips the reload.
  const listBefore = bridge.callsFor("listTokens").length;
  bridge.setHandler("revokeToken", () =>
    response(404, { error: "no such API token" })
  );
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  page.querySelector("button.api-tokens__revoke").click();
  await settle();
  assert.ok(state.errors.includes("no such API token"));
  assert.equal(bridge.callsFor("listTokens").length, listBefore);
});

test("visitors to published sites and API tokens get the notice with no requests and actions refuse", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  // Seed stale user data to make sure the visitor clears it.
  state.publishedOwnedGrains = [{ id: "g1", title: "Old" }];
  state.publishedSitesLoaded = true;
  state.apiTokens = [tokenRow()];
  state.apiTokensLoaded = true;
  state.apiTokenShown = "STALE";
  state.apiTokenLabel = "draft";

  await enterRoute(bridge, "#/published", guestSession());
  assert.equal(bridge.calls.length, 0);
  assert.equal(state.publishedSitesLoaded, false);
  assert.deepEqual(state.publishedOwnedGrains, []);
  view.update(state);
  let page = root.querySelector(".shell-page .published-sites");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.published_sites"));
  assert.ok(page.textContent.includes(tr("publish.visitor_notice")));
  assert.equal(page.querySelector("ul.published-sites__list") === null, true);
  assert.equal(await loadPublishedSites(), false);
  assert.equal(await publishSite("g1", true), false);
  assert.equal(await unpublishSite("p1"), false);
  assert.equal(bridge.calls.length, 0);

  await enterRoute(bridge, "#/api-tokens", guestSession());
  assert.equal(bridge.calls.length, 0);
  assert.equal(state.apiTokensLoaded, false);
  assert.deepEqual(state.apiTokens, []);
  assert.equal(state.apiTokenShown, "");
  assert.equal(state.apiTokenLabel, "");
  view.update(state);
  page = root.querySelector(".shell-page .api-tokens");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.api_tokens"));
  assert.ok(page.textContent.includes(tr("apitokens.visitor_notice")));
  assert.equal(page.querySelector(".api-tokens__create-form") === null, true);
  assert.equal(page.querySelector("ul.api-tokens__list") === null, true);
  assert.equal(await loadAPITokens(), false);
  assert.equal(await createAPIToken(), false);
  assert.equal(await revokeAPIToken("tok1"), false);
  assert.equal(bridge.calls.length, 0);
});
