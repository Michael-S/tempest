// M17-06: grain settings inbound-mail panel (shell) tests.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/grain_panels.js");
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
const ADDRESS = "abcdefghijklmnopqrstuv@mail.example.com";
const NEW_ADDRESS = "zyxwvutsrqponmlkjihgfe@mail.example.com";

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

function setup(handlers) {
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
  const calls = [];
  const fetchImpl = async (path, init = {}) => {
    const method = (init.method || "GET").toUpperCase();
    calls.push({ method, path, headers: init.headers || {} });
    if (method === "GET" && path === `/grain/${GRAIN}/mailbox`) {
      return handlers.getMailbox();
    }
    if (
      method === "POST" &&
      path === `/grain/${GRAIN}/mailbox/rotate`
    ) {
      return handlers.rotate();
    }
    if (
      method === "POST" &&
      path === `/grain/${GRAIN}/mailbox/disable`
    ) {
      return handlers.disable();
    }
    if (
      method === "POST" &&
      path === `/grain/${GRAIN}/mailbox/enable`
    ) {
      return handlers.enable
        ? handlers.enable()
        : response(200, handlers.getMailbox());
    }
    return response(404, { error: "not found" });
  };
  configureAPI({ csrf: "csrf-token", fetch: fetchImpl });
  return { ...dom, calls };
}

function renderRoute() {
  const routeView = getRouteView("grain-settings");
  assert.ok(routeView, "grain-settings route is registered");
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

test("TestShellShowsDisabledMailState", async () => {
  setup({
    getMailbox: () =>
      response(200, {
        enabled: false,
        domain: "",
        active: false,
        address: "",
        addresses: [],
      }),
    rotate: () => response(409, { error: "inbound email is disabled" }),
    disable: () => response(200, {}),
  });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  const node = renderRoute();
  const disabled = node.querySelector(".mailbox__disabled");
  assert.ok(disabled, "disabled explanation is rendered");
  assert.match(disabled.textContent, /Inbound email is disabled on this server/);
  assert.equal(node.querySelector(".mailbox__rotate"), null);
  assert.equal(node.querySelector(".mailbox__enable"), null);
  assert.equal(node.querySelector(".mailbox__copy"), null);
});

test("TestMailboxCopyAccessibleNameAndStatus", async () => {
  const dom = setup({
    getMailbox: () =>
      response(200, {
        enabled: true,
        domain: "mail.example.com",
        active: true,
        address: ADDRESS,
        addresses: [{ id: "abcdefghijklmnopqrstuv", address: ADDRESS }],
      }),
    rotate: () =>
      response(200, {
        enabled: true,
        domain: "mail.example.com",
        active: true,
        address: NEW_ADDRESS,
        addresses: [
          { id: "zyxwvutsrqponmlkjihgfe", address: NEW_ADDRESS },
          { id: "abcdefghijklmnopqrstuv", address: ADDRESS, revokedAt: "2026-01-01T00:00:00Z" },
        ],
      }),
    disable: () =>
      response(200, {
        enabled: true,
        domain: "mail.example.com",
        active: false,
        address: "",
        addresses: [],
      }),
  });
  const copied = [];
  dom.window.navigator = {
    clipboard: {
      writeText: async (text) => {
        copied.push(text);
      },
    },
  };
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  let node = renderRoute();
  const address = node.querySelector(".mailbox__address");
  assert.ok(address);
  assert.equal(address.textContent, ADDRESS);

  const copy = node.querySelector(".mailbox__copy");
  assert.equal(copy.getAttribute("aria-label"), "Copy email address " + ADDRESS);
  const status = node.querySelector(".mailbox__copy-status");
  assert.equal(status.getAttribute("role"), "status");
  assert.equal(status.getAttribute("aria-live"), "polite");
  copy.click();
  assert.deepEqual(copied, [ADDRESS]);
  assert.equal(status.textContent, "Address copied to clipboard.");

  // Rotate asks for confirmation, POSTs with the CSRF token, shows the new
  // address and a live status message.
  node.querySelector(".mailbox__rotate").click();
  await settle();
  const rotateCall = dom.calls.find(
    (c) => c.method === "POST" && c.path.endsWith("/mailbox/rotate")
  );
  assert.ok(rotateCall);
  assert.equal(rotateCall.headers["X-Tempest-CSRF"], "csrf-token");
  node = renderRoute();
  assert.equal(node.querySelector(".mailbox__address").textContent, NEW_ADDRESS);
  const statusNode = node.querySelector(".mailbox__status");
  assert.ok(statusNode);
  assert.equal(statusNode.getAttribute("role"), "status");
  assert.match(statusNode.textContent, /The address was rotated/);

  // Disable POSTs and shows the enable control afterwards.
  node.querySelector(".mailbox__disable").click();
  await settle();
  const disableCall = dom.calls.find(
    (c) => c.method === "POST" && c.path.endsWith("/mailbox/disable")
  );
  assert.ok(disableCall);
  node = renderRoute();
  assert.ok(node.querySelector(".mailbox__enable"));
  assert.match(node.textContent, /no longer accepts mail/);
});

test("non-owner mailbox response shows the owner-only notice", async () => {
  setup({
    getMailbox: () => response(403, { error: "only the grain owner can manage its mailbox" }),
    rotate: () => response(403, { error: "only the grain owner can manage its mailbox" }),
    disable: () => response(403, { error: "only the grain owner can manage its mailbox" }),
  });
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + GRAIN });
  await settle();
  const node = renderRoute();
  assert.match(node.textContent, /Only the grain owner can view or manage/);
  assert.equal(node.querySelector(".mailbox__rotate"), null);
});
