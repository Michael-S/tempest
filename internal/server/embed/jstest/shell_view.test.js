import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
const { createShellView } = await import("../shell/views/shell.js");
const {
  dispatch,
  flushRender,
  registerMessage,
  resetState,
  sendLoginEmail,
  setRenderer,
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

function setup() {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  return { ...dom, root };
}

function hrefsOf(root) {
  return root.querySelectorAll("a").map((a) => a.getAttribute("href"));
}

test("sidebar, banners, errors and role-gated links", () => {
  const { document, root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));

  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
    demoBannerText: "Maintenance window",
    demoResetInterval: "24h",
    offline: false,
  };
  state.trashedGrains = { g1: {}, g2: {} };
  state.unreadActivity = 3;
  state.errors = ["something broke"];
  view.update(state);

  const hrefs = hrefsOf(root);
  for (const href of [
    "#/apps",
    "#/market",
    "#/grains",
    "#/trash",
    "#/activity",
    "#/sharing",
    "#/published",
    "#/api-tokens",
    "#/account/sessions",
    "#/account/profile",
  ]) {
    assert.ok(hrefs.includes(href), `missing nav link ${href}`);
  }
  assert.ok(!hrefs.includes("/admin"), "non-admin must not get the admin link");

  const links = root.querySelectorAll("a");
  const trash = links.find((a) => a.getAttribute("href") === "#/trash");
  assert.equal(trash.textContent, "Trash (2)");
  const activity = links.find((a) => a.getAttribute("href") === "#/activity");
  assert.equal(activity.textContent, "Activity (3)");
  assert.ok(activity.classList.contains("activity-bell"));

  // The current page link is marked with aria-current, and follows route
  // changes without a full reload.
  state.focus = { name: "grains", params: {} };
  view.update(state);
  const current = root
    .querySelectorAll("a")
    .filter((a) => a.getAttribute("aria-current") === "page");
  assert.equal(current.length, 1);
  assert.equal(current[0].getAttribute("href"), "#/grains");
  state.focus = { name: "trash", params: {} };
  view.update(state);
  const retargeted = root
    .querySelectorAll("a")
    .filter((a) => a.getAttribute("aria-current") === "page");
  assert.equal(retargeted.length, 1);
  assert.equal(retargeted[0].getAttribute("href"), "#/trash");

  const logout = root.querySelector(".logout-form");
  assert.equal(logout.getAttribute("action"), "/logout");
  assert.equal(logout.getAttribute("method"), "post");
  assert.equal(logout.hasAttribute("hidden"), false);
  // A signed-in user is not a guest: no Log In button on the left.
  assert.equal(root.querySelector(".login-link").hasAttribute("hidden"), true);
  assert.equal(
    root.querySelector(".main-ui__sidebar-nav h2").textContent,
    "Active grains"
  );

  const demo = root.querySelector(".demo-banner");
  assert.equal(demo.hasAttribute("hidden"), false);
  assert.match(demo.textContent, /Maintenance window/);
  assert.match(demo.textContent, /resets every 24h/);

  const guest = root.querySelector(".guest-banner");
  assert.equal(guest.hasAttribute("hidden"), true);

  const notices = root.querySelectorAll(".error-notice");
  assert.equal(notices.length, 1);
  assert.equal(notices[0].textContent, "something broke");

  // Narrow-layout toggle updates the class and aria-expanded.
  const toggle = root.querySelector(".nav-toggle");
  assert.equal(toggle.getAttribute("aria-expanded"), "true");
  toggle.click();
  flushRender();
  const sidebar = root.querySelector(".main-ui__sidebar");
  assert.ok(sidebar.classList.contains("main-ui__sidebar--collapsed"));
  assert.equal(toggle.getAttribute("aria-expanded"), "false");

  // Admin gets the /admin link.
  state.session = {
    hasUser: true,
    isAdmin: true,
    isAnonymous: false,
    locale: "en",
  };
  view.update(state);
  const adminLink = root
    .querySelectorAll("a")
    .find((a) => a.getAttribute("href") === "/admin");
  assert.ok(adminLink);
  assert.equal(adminLink.textContent, "Administration");

  // A guest visitor loses the user-only links but keeps the core ones and the
  // guest banner; the logout form stays (a session exists).
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
  };
  state.errors = [];
  state.trashedGrains = {};
  view.update(state);
  const guestHrefs = hrefsOf(root);
  for (const href of ["#/apps", "#/market", "#/grains", "#/trash"]) {
    assert.ok(guestHrefs.includes(href), `guest missing core link ${href}`);
  }
  for (const href of [
    "#/activity",
    "#/sharing",
    "#/published",
    "#/api-tokens",
    "#/account/sessions",
    "#/account/profile",
    "/admin",
  ]) {
    assert.ok(
      !guestHrefs.includes(href),
      `guest must not get user link ${href}`
    );
  }
  const guestBanner = root.querySelector(".guest-banner");
  assert.equal(guestBanner.hasAttribute("hidden"), false);
  assert.match(guestBanner.textContent, /browsing as a guest/);
  const guestLogin = root.querySelector(".login-link");
  assert.equal(guestLogin.hasAttribute("hidden"), false);
  assert.equal(guestLogin.textContent, "Log In");
  assert.equal(
    guestBanner.querySelector(".guest-banner__login").hasAttribute("hidden"),
    false
  );
  assert.equal(
    root.querySelector(".logout-form").hasAttribute("hidden"),
    false
  );
  assert.equal(root.querySelectorAll(".error-notice").length, 0);

  // A logged-in visitor (hasUser false, not anonymous) is gated the same way.
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  view.update(state);
  assert.ok(!hrefsOf(root).includes("#/activity"));
  assert.equal(root.querySelector(".login-link").hasAttribute("hidden"), true);
  assert.equal(
    root.querySelector(".guest-banner__login").hasAttribute("hidden"),
    true
  );

  // Routes without a registered view render a placeholder.
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  state.focus = { name: "apps", params: {} };
  view.update(state);
  let placeholder = root.querySelector(".shell-placeholder");
  assert.equal(placeholder.getAttribute("data-route"), "apps");
  assert.equal(placeholder.textContent, "Loading...");

  state.focus = { name: "trash", params: {} };
  view.update(state);
  placeholder = root.querySelector(".shell-placeholder");
  assert.equal(placeholder.getAttribute("data-route"), "trash");
  assert.equal(document.title, "Tempest - Trash");
});

test("shell landmarks, skip link, route announcer and document language", () => {
  const { document, root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));

  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  state.focus = { name: "grains", params: {} };
  view.update(state);

  // The skip link is the first element child of the shell root and targets
  // the main landmark.
  const skip = root.children[0];
  assert.equal(skip.tagName, "A");
  assert.equal(skip.getAttribute("href"), "#main");
  assert.ok(skip.classList.contains("skip-link"));
  assert.equal(skip.textContent, "Skip to main content");

  const main = root.querySelector("main");
  assert.ok(main, "content is a <main> landmark");
  assert.equal(main.getAttribute("id"), "main");
  assert.ok(main.classList.contains("main-ui__content"));
  const sidebar = root.querySelector(".main-ui__sidebar");
  assert.equal(sidebar.tagName, "ASIDE");

  const navs = root.querySelectorAll(".main-ui__sidebar-nav nav");
  assert.equal(navs.length, 2);
  assert.equal(navs[0].getAttribute("aria-label"), "Primary");
  assert.equal(navs[1].getAttribute("aria-label"), "Active grains");
  assert.notEqual(
    navs[0].getAttribute("aria-label"),
    navs[1].getAttribute("aria-label")
  );

  // The route announcer is a polite status region that starts empty and only
  // announces actual route changes.
  const announcer = root.querySelector(".route-announcer");
  assert.ok(announcer);
  assert.ok(announcer.classList.contains("visually-hidden"));
  assert.equal(announcer.getAttribute("role"), "status");
  assert.equal(announcer.getAttribute("aria-live"), "polite");
  assert.equal(announcer.textContent, "");

  // Same-route re-render does not announce.
  view.update(state);
  assert.equal(announcer.textContent, "");

  state.focus = { name: "trash", params: {} };
  view.update(state);
  assert.equal(announcer.textContent, "Tempest - Trash");

  // Same route again (a polling/state re-render) leaves the announcement.
  state.unreadActivity = 4;
  view.update(state);
  assert.equal(announcer.textContent, "Tempest - Trash");

  // The document language follows the active locale.
  assert.equal(document.documentElement.getAttribute("lang"), "en");
  state.locale = "fr";
  view.update(state);
  assert.equal(document.documentElement.getAttribute("lang"), "fr");

  // The Menu toggle is named by its visible text (no aria-label) and still
  // exposes its expanded state.
  const toggle = root.querySelector(".nav-toggle");
  assert.equal(toggle.hasAttribute("aria-label"), false);
  assert.equal(toggle.textContent, "Menu");
  assert.equal(toggle.getAttribute("aria-expanded"), "true");
  toggle.click();
  flushRender();
  assert.equal(toggle.getAttribute("aria-expanded"), "false");
});

test("login form: dev form, email token flow and token login", async () => {
  const { document, root } = setup();
  const calls = [];
  configureAPI({
    csrf: "csrf-token",
    fetch: async (path, init) => {
      calls.push({ path, init });
      return { ok: true, status: 200, text: async () => "{}" };
    },
  });
  let navigatedTo = null;
  const actions = {
    sendLoginEmail,
    navigateToLoginToken: (token) => {
      navigatedTo = token;
    },
  };
  const view = createShellView(root, { dispatch, actions });
  setRenderer((st) => view.update(st));
  state.session = null;
  state.sessionFailed = true;
  state.devLoginEnabled = true;
  view.update(state);

  assert.ok(root.querySelector(".shell-login-form"));
  const devForm = root.querySelector("form[action='/login/dev']");
  assert.ok(devForm);
  assert.equal(devForm.hasAttribute("hidden"), false);
  assert.equal(devForm.getAttribute("method"), "post");
  const devInput = devForm.querySelector("input[name='name']");
  assert.ok(devInput);
  assert.equal(devInput.getAttribute("id"), "name");
  assert.equal(devInput.getAttribute("autocomplete"), "username");
  assert.equal(document.getElementById("name"), devInput);
  assert.ok(document.querySelector('label[for="name"]'));
  const devButton = devForm.querySelector("button");
  assert.equal(devButton.getAttribute("type"), "submit");
  assert.equal(devButton.textContent, "Submit");

  const emailSection = root.querySelector(".login-email");
  const tokenSection = root.querySelector(".login-token");
  assert.equal(emailSection.tagName, "FORM");
  assert.equal(tokenSection.tagName, "FORM");
  assert.equal(emailSection.hasAttribute("hidden"), false);
  assert.equal(tokenSection.hasAttribute("hidden"), true);

  const emailInput = emailSection.querySelector("input[name='address']");
  const sendButton = emailSection.querySelector("button");
  assert.equal(emailInput.getAttribute("id"), "address");
  assert.equal(emailInput.getAttribute("autocomplete"), "email");
  assert.equal(emailInput.getAttribute("aria-describedby"), "login-email-help");
  assert.equal(document.getElementById("address"), emailInput);
  assert.ok(document.querySelector('label[for="address"]'));
  const emailHelp = document.getElementById("login-email-help");
  assert.ok(emailHelp, "the described-by help paragraph exists");
  assert.equal(
    emailHelp.textContent,
    "Enter your email address and we will send you a login link."
  );
  assert.equal(emailInput.hasAttribute("aria-invalid"), false);
  assert.equal(sendButton.getAttribute("type"), "submit");
  assert.equal(sendButton.textContent, "Send token");
  assert.equal(sendButton.hasAttribute("disabled"), true);

  // A non-empty address without @ explains the problem and marks the input invalid.
  emailInput.value = "alice";
  emailInput.dispatchEvent({ type: "input" });
  flushRender();
  assert.equal(emailInput.getAttribute("aria-invalid"), "true");
  assert.equal(emailHelp.textContent, "Enter a valid email address.");
  assert.equal(sendButton.hasAttribute("disabled"), true);

  emailInput.value = "alice@example.com";
  emailInput.dispatchEvent({ type: "input" });
  flushRender();
  assert.equal(emailInput.hasAttribute("aria-invalid"), false);
  assert.equal(
    emailHelp.textContent,
    "Enter your email address and we will send you a login link."
  );
  assert.equal(sendButton.hasAttribute("disabled"), false);

  emailSection.submit();
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushRender();

  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, "/shell/api/login/email");
  assert.equal(calls[0].init.method, "POST");
  assert.equal(calls[0].init.credentials, "same-origin");
  assert.equal(calls[0].init.headers["Content-Type"], "application/json");
  assert.equal(calls[0].init.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(JSON.parse(calls[0].init.body), {
    address: "alice@example.com",
  });

  // Success switches to the token input with login disabled until non-empty.
  assert.equal(state.loginForm.tokenSent, true);
  assert.equal(emailSection.hasAttribute("hidden"), true);
  assert.equal(tokenSection.hasAttribute("hidden"), false);
  const tokenInput = tokenSection.querySelector("input[name='token']");
  const loginButton = tokenSection.querySelector("button");
  assert.equal(tokenInput.getAttribute("id"), "token");
  assert.equal(tokenInput.getAttribute("autocomplete"), "one-time-code");
  assert.equal(document.getElementById("token"), tokenInput);
  assert.ok(document.querySelector('label[for="token"]'));
  assert.equal(loginButton.getAttribute("type"), "submit");
  assert.equal(tokenInput.value, "");
  assert.equal(loginButton.textContent, "Log In");
  assert.equal(loginButton.hasAttribute("disabled"), true);

  tokenInput.value = "tok-123";
  tokenInput.dispatchEvent({ type: "input" });
  flushRender();
  assert.equal(loginButton.hasAttribute("disabled"), false);

  tokenSection.submit();
  assert.equal(navigatedTo, "tok-123");

  resetAPI();
});

test("guest login buttons open the login form", () => {
  const { root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
  };
  view.update(state);

  // The ordinary guest view shows the route page, not the login form.
  assert.equal(root.querySelector(".shell-login-form"), null);

  root.querySelector(".login-link").click();
  flushRender();
  assert.ok(root.querySelector(".shell-login-form"));
  assert.equal(
    root.querySelector(".login-email").hasAttribute("hidden"),
    false
  );

  // The banner button does the same (a fresh view starts without showLogin).
  const second = setup();
  const secondView = createShellView(second.root, { dispatch, actions: {} });
  setRenderer((st) => secondView.update(st));
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
  };
  secondView.update(state);
  second.root.querySelector(".guest-banner__login").click();
  flushRender();
  assert.ok(second.root.querySelector(".shell-login-form"));
});

test("guest banner Save your progress records intent before showing login", async () => {
  const { root } = setup();
  const calls = [];
  configureAPI({
    csrf: "csrf-token",
    fetch: async (path, init) => {
      calls.push({ path, init });
      return { ok: true, status: 200, text: async () => "{}" };
    },
  });
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
  };
  view.update(state);

  const keep = root.querySelector(".guest-banner__keep");
  assert.ok(keep);
  assert.equal(keep.hasAttribute("hidden"), false);
  assert.equal(keep.textContent, "Save your progress");
  const login = root.querySelector(".guest-banner__login");
  assert.equal(login.hasAttribute("hidden"), false);

  keep.click();
  for (let i = 0; i < 10 && !state.showLogin; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
  flushRender();
  assert.equal(calls.length, 1);
  assert.equal(calls[0].path, "/account/convert-intent");
  assert.equal(String(calls[0].init.method).toUpperCase(), "POST");
  assert.equal(calls[0].init.headers["X-Tempest-CSRF"], "csrf-token");
  assert.ok(root.querySelector(".shell-login-form"));

  // A signed-in user does not get the guest CTA.
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  view.update(state);
  assert.equal(
    root.querySelector(".guest-banner__keep").hasAttribute("hidden"),
    true
  );
  resetAPI();
});

test("login form hides the dev form when DEV_LOGIN_ENABLED is off", () => {
  const { root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = null;
  state.sessionFailed = true;
  state.devLoginEnabled = false;
  view.update(state);

  const devForm = root.querySelector("form[action='/login/dev']");
  assert.ok(devForm);
  assert.equal(devForm.hasAttribute("hidden"), true);
  assert.equal(root.querySelector(".login-email").hasAttribute("hidden"), false);
});

test("login form shows configured provider buttons", () => {
  const { root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
    providers: [],
  };
  state.showLogin = true;
  view.update(state);

  const providers = root.querySelector(".login-providers");
  assert.ok(providers);
  assert.equal(providers.hasAttribute("hidden"), true, "no provider means no section");

  state.session = {
    hasUser: false,
    isAdmin: false,
    isAnonymous: true,
    locale: "en",
    providers: [
      { type: "google", label: "Google" },
      { type: "oidc", label: "Acme SSO" },
    ],
  };
  view.update(state);

  assert.equal(providers.hasAttribute("hidden"), false);
  assert.equal(
    providers.querySelector(".login-providers__heading").textContent,
    "Or continue with:"
  );
  const links = providers.querySelectorAll("a");
  assert.equal(links.length, 2);
  assert.equal(links[0].getAttribute("href"), "/login/google");
  assert.equal(links[0].textContent, "Continue with Google");
  assert.equal(links[1].getAttribute("href"), "/login/oidc");
  assert.equal(links[1].textContent, "Continue with Acme SSO");
});

test("login email failure appends an error and keeps the address form", async () => {
  const { root } = setup();
  configureAPI({
    csrf: "csrf-token",
    fetch: async () => ({
      ok: false,
      status: 400,
      text: async () => JSON.stringify({ error: "invalid email address" }),
    }),
  });
  const view = createShellView(root, {
    dispatch,
    actions: { sendLoginEmail, navigateToLoginToken: () => {} },
  });
  setRenderer((st) => view.update(st));
  state.session = null;
  state.sessionFailed = true;
  view.update(state);

  const emailInput = root.querySelector(".login-email input[name='address']");
  const emailSection = root.querySelector(".login-email");
  emailInput.value = "bad@example.com";
  emailInput.dispatchEvent({ type: "input" });
  flushRender();
  emailSection.submit();
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushRender();

  assert.ok(state.errors.includes("invalid email address"));
  const notices = root.querySelectorAll(".error-notice");
  assert.equal(notices.length, 1);
  assert.equal(notices[0].textContent, "invalid email address");
  assert.equal(state.loginForm.tokenSent, false);
  assert.equal(root.querySelector(".login-email").hasAttribute("hidden"), false);
  assert.equal(root.querySelector(".login-token").hasAttribute("hidden"), true);

  resetAPI();
});

test("grain-settings keeps the default document title", () => {
  const { document, root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  state.grains = {
    g1: { id: "g1", title: "My Grain" },
  };
  state.focus = { name: "grain-settings", params: { id: "g1" } };
  state.focusedGrain = "g1";
  view.update(state);
  assert.equal(document.title, "Tempest");
});

test("dispatch catches handler errors and never throws", () => {
  setup();
  registerMessage("Boom", () => {
    throw new Error("handler exploded");
  });
  assert.doesNotThrow(() => dispatch({ type: "Boom" }));
  assert.ok(state.errors.includes("handler exploded"));
  assert.doesNotThrow(() => dispatch({ type: "NoSuchMessage" }));
  assert.doesNotThrow(() => dispatch(null));
});

test("global error notices are live alerts reconciled in place inside main", () => {
  const { root } = setup();
  const view = createShellView(root, { dispatch, actions: {} });
  setRenderer((st) => view.update(st));
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };

  state.errors = ["first problem"];
  view.update(state);
  const main = root.querySelector("main");
  assert.ok(main);
  const notices = main.querySelectorAll(".error-notice");
  assert.equal(notices.length, 1);
  assert.equal(notices[0].getAttribute("role"), "alert");
  assert.equal(notices[0].textContent, "first problem");

  // Re-rendering with the same errors keeps the exact node identity.
  view.update(state);
  assert.equal(root.querySelector(".error-notice"), notices[0]);

  // Changing the error list replaces the notice.
  state.errors = ["second problem"];
  view.update(state);
  const changed = root.querySelectorAll(".error-notice");
  assert.equal(changed.length, 1);
  assert.equal(changed[0].getAttribute("role"), "alert");
  assert.equal(changed[0].textContent, "second problem");
  assert.notEqual(changed[0], notices[0]);

  // Clearing the list removes every notice.
  state.errors = [];
  view.update(state);
  assert.equal(root.querySelectorAll(".error-notice").length, 0);

  // The page-loading placeholder is a status region.
  state.session = null;
  state.sessionFailed = false;
  state.showLogin = false;
  view.update(state);
  const loading = root.querySelector(".shell-loading");
  assert.ok(loading);
  assert.equal(loading.getAttribute("role"), "status");
});
