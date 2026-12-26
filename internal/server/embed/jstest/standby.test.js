// M17-11: grain standby settings panel and grain list state tests.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/grain_panels.js");
await import("../shell/views/grains.js");
await import("../shell/views/open_grains.js");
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

const GRAIN = "AAAAAAAAAAAAAAAAAAAAAA";
const TAB_ID = "AAAAAAAAAAAAAAAAAAAAAB";

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

const GRAIN_SNAPSHOT = {
  id: GRAIN,
  title: "Alpha",
  sessionToken: "tok-alpha",
  subdomain: GRAIN,
  viewInfoKnown: false,
  viewInfo: { permissions: [], roles: [] },
  appVersion: 1,
  updateAvailable: false,
  updateAppVersion: 0,
  updateUpgradable: false,
  sleeping: false,
  running: false,
};

function defaultStandby(overrides = {}) {
  return {
    timeoutSeconds: null,
    timeout: "",
    disabled: null,
    serverEnabled: true,
    serverTimeout: "30m",
    serverTimeoutSeconds: 1800,
    isAdmin: false,
    sleeping: false,
    ...overrides,
  };
}

function setup(handlers = {}) {
  const dom = installDOM();
  dom.window.location.protocol = "http:";
  dom.window.location.host = "example.com";
  dom.window.sessionStorage.setItem("tempest-tab-id", TAB_ID);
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
  let current = handlers.standby ? handlers.standby() : defaultStandby();
  const calls = [];
  const fetchImpl = async (path, init = {}) => {
    const method = (init.method || "GET").toUpperCase();
    const rawBody = init.body;
    let jsonBody = null;
    if (typeof rawBody === "string" && rawBody !== "") {
      jsonBody = JSON.parse(rawBody);
    }
    calls.push({
      method,
      path,
      headers: init.headers || {},
      jsonBody,
    });
    if (method === "GET" && path === "/shell/api/grains") {
      return response(200, { grains: [GRAIN_SNAPSHOT], trashed: [] });
    }
    if (method === "GET" && path === `/shell/api/grains/${GRAIN}/capabilities`) {
      return response(200, { offered: [], saved: [] });
    }
    if (method === "GET" && path === `/grain/${GRAIN}/mailbox`) {
      return response(200, {
        enabled: true,
        domain: "mail.example.com",
        active: false,
        address: "",
        addresses: [],
      });
    }
    if (method === "GET" && path === `/grain/${GRAIN}/standby`) {
      if (handlers.standbyError) {
        return response(handlers.standbyError.status, {
          error: handlers.standbyError.error,
        });
      }
      return response(200, current);
    }
    if (method === "POST" && path === `/grain/${GRAIN}/standby`) {
      if (handlers.saveError) {
        return response(handlers.saveError.status, {
          error: handlers.saveError.error,
        });
      }
      current = defaultStandby({
        timeout: jsonBody.timeout || "",
        timeoutSeconds: jsonBody.timeout ? 3600 : null,
        disabled: jsonBody.disabled,
        isAdmin: current.isAdmin,
      });
      return response(200, current);
    }
    return response(404, { error: "not found" });
  };
  configureAPI({ csrf: "csrf-token", fetch: fetchImpl });
  return { ...dom, calls, current: () => current };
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

test("TestGrainStandbySettingsLabelsSaveAndClear", async () => {
  const dom = setup({
    standby: () =>
      defaultStandby({
        timeout: "1h",
        timeoutSeconds: 3600,
        disabled: true,
      }),
  });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  let node = renderRoute("grain-settings");
  const section = node.querySelector(".grain-settings__standby");
  assert.ok(section, "standby section is rendered");
  assert.equal(section.querySelector("h3").textContent, "Standby");
  assert.match(section.textContent, /Standby never deletes grain data/);
  assert.match(section.textContent, /Server default: standby enabled, timeout 30m\./);

  const timeout = section.querySelector(".standby__timeout");
  assert.equal(timeout.value, "1h");
  const disabled = section.querySelector(".standby__disabled");
  assert.equal(disabled.value, "disabled");
  assert.equal(section.querySelector(".standby__admin"), null);

  // Editing the draft and saving POSTs the full override with CSRF.
  timeout.value = "2h";
  timeout.dispatchEvent({ type: "input" });
  disabled.value = "enabled";
  disabled.dispatchEvent({ type: "change" });
  section.querySelector(".standby__save").click();
  await settle();
  const saveCall = dom.calls.find(
    (c) => c.method === "POST" && c.path === `/grain/${GRAIN}/standby`
  );
  assert.ok(saveCall);
  assert.equal(saveCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(saveCall.jsonBody, { timeout: "2h", disabled: false });

  node = renderRoute("grain-settings");
  const status = node.querySelector(".standby__status");
  assert.ok(status);
  assert.equal(status.getAttribute("role"), "status");
  assert.equal(status.getAttribute("aria-live"), "polite");
  assert.equal(status.textContent, "Standby override saved.");
  assert.equal(node.querySelector(".standby__timeout").value, "2h");
  assert.equal(node.querySelector(".standby__disabled").value, "enabled");

  // Clear sends an empty timeout and a null disabled override.
  node.querySelector(".standby__clear").click();
  await settle();
  const clearCall = dom.calls.filter(
    (c) => c.method === "POST" && c.path === `/grain/${GRAIN}/standby`
  )[1];
  assert.ok(clearCall);
  assert.deepEqual(clearCall.jsonBody, { timeout: "", disabled: null });
  node = renderRoute("grain-settings");
  assert.equal(
    node.querySelector(".standby__status").textContent,
    "Standby override cleared."
  );
  assert.equal(node.querySelector(".standby__timeout").value, "");
  assert.equal(node.querySelector(".standby__disabled").value, "");
});

test("TestGrainStandbySettingsAdminAndErrorStates", async () => {
  const dom = setup({
    standby: () => defaultStandby({ isAdmin: true, sleeping: true }),
  });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  let node = renderRoute("grain-settings");
  let section = node.querySelector(".grain-settings__standby");
  assert.equal(section.querySelector(".standby__state").textContent, "Status: Asleep");
  const admin = section.querySelector(".standby__admin");
  assert.ok(admin, "admins see the server-wide settings link");
  const link = admin.querySelector(".standby__admin-link");
  assert.ok(link);
  assert.equal(link.getAttribute("href"), "/admin/settings");
  assert.equal(link.textContent, "Open Administration settings");

  // A failed save shows a role=alert error.
  setup({ saveError: { status: 400, error: "standby timeout must be bounded" } });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  node = renderRoute("grain-settings");
  node.querySelector(".standby__save").click();
  await settle();
  node = renderRoute("grain-settings");
  const alert = node.querySelector(".standby__error");
  assert.ok(alert);
  assert.equal(alert.getAttribute("role"), "alert");
  assert.equal(alert.textContent, "standby timeout must be bounded");
  assert.equal(dom.calls.length > 0, true);
});

test("TestGrainStandbySettingsOwnerOnly", async () => {
  setup({ standbyError: { status: 403, error: "only the grain owner can manage standby settings" } });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  const node = renderRoute("grain-settings");
  const section = node.querySelector(".grain-settings__standby");
  assert.match(section.textContent, /Only the grain owner can view or change standby settings\./);
  assert.equal(section.querySelector(".standby__save"), null);
});

test("TestShellGrainListShowsSleepingState", async () => {
  setup();
  state.grainListLoaded = true;
  state.grains = {
    [GRAIN]: { ...GRAIN_SNAPSHOT, sleeping: false, running: true },
  };
  let node = renderRoute("grains");
  let badge = node.querySelector(".grain-state");
  assert.ok(badge);
  assert.equal(badge.textContent, "Running");
  assert.equal(badge.getAttribute("hidden"), null);

  // The polled standby status merges into the snapshot as asleep without
  // replacing the grain's session token.
  dispatch({
    type: "GrainsStandbyUpdated",
    grains: [{ id: GRAIN, sleeping: true, running: false }],
  });
  assert.equal(state.grains[GRAIN].sessionToken, "tok-alpha");
  node = renderRoute("grains");
  badge = node.querySelector(".grain-state");
  assert.ok(badge);
  assert.match(badge.className, /grain-state--sleeping/);
  assert.equal(badge.textContent, "Asleep");
  assert.equal(badge.getAttribute("hidden"), null);
  assert.equal(node.querySelector("a").textContent, "Alpha");
});
