// Central state, message dispatch and render scheduling for the JS shell.
//
// Feature modules extend the shell without changing main.js: registerMessage
// adds an update handler, registerRoute adds a page view, and addWindowListener
// registers a window event listener (installed once by main.js). Importing
// this module has no DOM side effects.

import { apiFetch } from "./api.js";
import { makeL10N } from "./i18n.js";
import { navigate, parseHash } from "./router.js";

function initialState() {
  return {
    session: null,
    sessionFailed: false,
    bootError: null,
    focus: { name: "grains", params: {} },
    errors: [],
    // Grain state (M12-05).
    grains: {},
    openGrains: {},
    trashedGrains: {},
    focusedGrain: "",
    grainListLoaded: false,
    sidebarCollapsed: false,
    locale: "en",
    catalog: {},
    l10n: makeL10N({}),
    loginForm: { emailInput: "", tokenInput: "", tokenSent: false },
    // Placeholders for later pages and dialogs.
    offers: [],
    powerboxRequest: null,
    grainSettings: { grainId: "", confirm: null },
    apiTokenShown: "",
    activity: { unread: 0, items: [] },
  };
}

export const state = initialState();

// resetState restores the data fields (used by tests; handler and route
// registrations are kept).
export function resetState() {
  Object.assign(state, initialState());
  renderScheduled = false;
}

const messageHandlers = new Map();
const routeViews = new Map();

// registerMessage adds a synchronous update handler for a message type. The
// handler receives (state, message) and may mutate state or dispatch further
// messages.
export function registerMessage(type, handler) {
  if (!messageHandlers.has(type)) {
    messageHandlers.set(type, []);
  }
  messageHandlers.get(type).push(handler);
}

// registerRoute installs the view for a route name. The view is called as
// view(state, params, ctx) where ctx carries dispatch, actions and t.
export function registerRoute(name, view) {
  routeViews.set(name, view);
}

export function getRouteView(name) {
  return routeViews.get(name) || null;
}

const windowListeners = new Map();
const attachedWindowListeners = new WeakSet();
let windowInstallTarget = null;

// addWindowListener records a window event listener. If main.js has already
// installed the target, the listener is attached immediately so feature steps
// can register message/pagehide listeners without touching main.js.
export function addWindowListener(type, fn) {
  if (!windowListeners.has(type)) {
    windowListeners.set(type, []);
  }
  windowListeners.get(type).push(fn);
  if (windowInstallTarget && !attachedWindowListeners.has(fn)) {
    windowInstallTarget.addEventListener(type, fn);
    attachedWindowListeners.add(fn);
  }
}

export function installWindowListeners(win) {
  if (!win || typeof win.addEventListener !== "function") {
    return;
  }
  windowInstallTarget = win;
  for (const [type, fns] of windowListeners) {
    for (const fn of fns) {
      if (!attachedWindowListeners.has(fn)) {
        win.addEventListener(type, fn);
        attachedWindowListeners.add(fn);
      }
    }
  }
}

// appendError adds a user-visible error notice without throwing.
export function appendError(err) {
  let text;
  if (err && typeof err.message === "string" && err.message !== "") {
    text = err.message;
  } else if (err === undefined || err === null) {
    text = "unknown error";
  } else {
    text = String(err);
  }
  state.errors.push(text);
}

let renderer = null;
let renderScheduled = false;

export function setRenderer(fn) {
  renderer = fn;
}

function runRender() {
  if (!renderer) {
    return;
  }
  try {
    renderer(state);
  } catch (err) {
    appendError(err);
  }
}

function scheduleRender() {
  if (renderScheduled) {
    return;
  }
  renderScheduled = true;
  const call = () => {
    if (!renderScheduled) {
      return;
    }
    renderScheduled = false;
    runRender();
  };
  if (typeof globalThis.requestAnimationFrame === "function") {
    globalThis.requestAnimationFrame(call);
  } else if (typeof globalThis.setTimeout === "function") {
    globalThis.setTimeout(call, 0);
  } else {
    call();
  }
}

// flushRender applies a pending scheduled render synchronously (tests).
export function flushRender() {
  if (!renderScheduled) {
    return;
  }
  renderScheduled = false;
  runRender();
}

// dispatch applies a message synchronously and schedules one render. A
// handler error is caught and appended to the error list; dispatch never
// throws for a bad handler.
export function dispatch(message) {
  if (
    !message ||
    typeof message !== "object" ||
    typeof message.type !== "string"
  ) {
    appendError("invalid message");
    scheduleRender();
    return;
  }
  const handlers = messageHandlers.get(message.type);
  if (handlers) {
    for (const handler of handlers.slice()) {
      try {
        handler(state, message);
      } catch (err) {
        appendError(err);
      }
    }
  }
  scheduleRender();
}

// enqueue serializes async work (for example a refresh chain) while keeping
// failures from breaking the queue.
let messageQueue = Promise.resolve();

export function enqueue(task) {
  const run = messageQueue.then(() => task());
  messageQueue = run.then(
    () => undefined,
    () => undefined
  );
  return run;
}

// sendLoginEmail asks the server to mail a login token (M12-03 R2/R4). The
// form switches to the token input only when the request succeeds.
export async function sendLoginEmail(address) {
  try {
    await apiFetch("/shell/api/login/email", {
      method: "POST",
      body: { address },
    });
    dispatch({ type: "LoginEmailSent" });
    return true;
  } catch (err) {
    dispatch({ type: "LoginEmailFailed", error: err });
    return false;
  }
}

// navigateToLoginToken performs the ordinary page navigation to the token
// login route (the server sets the session cookie and redirects).
export function navigateToLoginToken(token) {
  const trimmed = String(token === null || token === undefined ? "" : token).trim();
  if (trimmed === "") {
    return;
  }
  const location =
    typeof globalThis.location !== "undefined" ? globalThis.location : null;
  if (location) {
    location.href = "/login/email/" + trimmed;
  }
}

// Built-in core messages.
registerMessage("Navigate", (st, msg) => {
  const hash =
    typeof msg.hash === "string"
      ? msg.hash
      : typeof msg.fragment === "string"
        ? msg.fragment
        : "";
  const focus = parseHash(hash);
  st.focus = focus;
  if (focus.name !== "api-tokens") {
    st.apiTokenShown = "";
  }
  if (focus.name !== "grain-settings") {
    st.grainSettings.confirm = null;
  }
  if (focus.params && typeof focus.params.id === "string" && focus.params.id) {
    st.focusedGrain = focus.params.id;
    if (focus.name === "grain-settings") {
      st.grainSettings.grainId = focus.params.id;
    }
  }
});

registerMessage("ToggleSidebar", (st) => {
  st.sidebarCollapsed = !st.sidebarCollapsed;
});

// EscapeKey mirrors message.go's order: an offer first, then a powerbox
// request, then the revoke confirmation, then leaving the share dialog.
registerMessage("EscapeKey", (st) => {
  if (st.offers && st.offers.length > 0) {
    const offer = st.offers[0];
    dispatch({
      type: "AcceptOffer",
      token: offer.token,
      grainId: offer.grainId,
      action: "dismiss",
    });
    return;
  }
  if (st.powerboxRequest) {
    dispatch({ type: "PowerboxCancelRequest" });
    return;
  }
  if (
    st.focus &&
    st.focus.name === "grain-settings" &&
    st.grainSettings &&
    st.grainSettings.confirm
  ) {
    dispatch({ type: "CancelRevokeCapability" });
    return;
  }
  if (st.focus && st.focus.name === "share-grain") {
    const id =
      st.focusedGrain ||
      (st.focus.params && typeof st.focus.params.id === "string"
        ? st.focus.params.id
        : "");
    if (id) {
      navigate("#/grain/" + id);
    }
  }
});

registerMessage("BootstrapLoaded", (st, msg) => {
  st.session = msg.session || null;
  st.sessionFailed = false;
  st.bootError = null;
});

registerMessage("BootstrapFailed", (st, msg) => {
  st.session = null;
  st.sessionFailed = true;
  st.bootError = msg.error || null;
  // A 401 just means there is no login to resume; the login form explains
  // the rest. Network/server failures get an error notice.
  if (msg.error && msg.error.status !== 401) {
    appendError(msg.error);
  }
});

registerMessage("LoginEmailInput", (st, msg) => {
  st.loginForm.emailInput = String(msg.value ?? "");
});

registerMessage("LoginTokenInput", (st, msg) => {
  st.loginForm.tokenInput = String(msg.value ?? "");
});

registerMessage("LoginEmailSent", (st) => {
  st.loginForm.tokenSent = true;
  st.loginForm.emailInput = "";
  st.loginForm.tokenInput = "";
});

registerMessage("LoginEmailFailed", (st, msg) => {
  if (msg.error) {
    appendError(msg.error);
  }
});

registerMessage("AddError", (st, msg) => {
  if (msg.error) {
    appendError(msg.error);
  }
});

// --- Grain snapshot and lifecycle (M12-05) ---------------------------------
//
// The snapshot endpoint returns arrays sorted by title; the model keeps them
// keyed by id so later steps can address grains from open tabs. Every
// mutation except rename refreshes the snapshot: a snapshot mints fresh grain
// session tokens and would change an open iframe's URL (M1-01).

function grainMapFromList(list) {
  const out = {};
  if (!Array.isArray(list)) {
    return out;
  }
  for (const grain of list) {
    if (!grain || typeof grain.id !== "string" || grain.id === "") {
      continue;
    }
    out[grain.id] = {
      ...grain,
      renameInput: typeof grain.renameInput === "string" ? grain.renameInput : "",
    };
  }
  return out;
}

function grainURL(id, action) {
  return `/shell/api/grains/${encodeURIComponent(String(id))}/${action}`;
}

// loadGrains fetches GET /shell/api/grains and replaces both grain maps
// atomically. A failed request keeps the prior state and appends the error.
export async function loadGrains() {
  try {
    const data = await apiFetch("/shell/api/grains");
    dispatch({
      type: "GrainsLoaded",
      grains: data ? data.grains : [],
      trashed: data ? data.trashed : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// createGrain creates a grain from a package action. The response is the
// created grainDTO, which is merged into the live list; M12-06's grain route
// is only navigated to once it exists.
export async function createGrain(pkgId, actionIndex) {
  try {
    const grain = await apiFetch("/shell/api/grains", {
      method: "POST",
      body: { pkgId, actionIndex },
    });
    if (!grain || typeof grain.id !== "string" || grain.id === "") {
      throw new Error("invalid grain response");
    }
    dispatch({ type: "GrainCreated", grain });
    if (getRouteView("grain")) {
      const hash = "#/grain/" + grain.id;
      navigate(hash);
      dispatch({ type: "Navigate", hash });
    }
    return grain;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return null;
  }
}

// renameGrain renames a grain and deliberately does not reload the snapshot:
// the local title update keeps the existing session token and iframe URL.
export async function renameGrain(id, title) {
  try {
    const res = await apiFetch(grainURL(id, "rename"), {
      method: "POST",
      body: { title },
    });
    const renamed = res && typeof res.title === "string" ? res.title : title;
    dispatch({ type: "GrainRenamed", id, title: renamed });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

export async function trashGrain(id) {
  try {
    await apiFetch(grainURL(id, "trash"), { method: "POST" });
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "GrainTrashed", id });
  await loadGrains();
  return true;
}

export async function restoreGrain(id) {
  try {
    await apiFetch(grainURL(id, "restore"), { method: "POST" });
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "GrainRestored", id });
  await loadGrains();
  return true;
}

export async function deleteGrain(id) {
  try {
    await apiFetch(grainURL(id, "delete"), { method: "POST" });
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "GrainPurged", id });
  await loadGrains();
  return true;
}

export async function restartGrain(id) {
  try {
    await apiFetch(grainURL(id, "restart"), { method: "POST" });
    dispatch({ type: "GrainRestarted", id });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// updateGrainApp updates a grain's app. HTTP 200 with ok:false is an
// intentional refusal whose message is shown as an ordinary error; it is not
// a transport failure and triggers no retry or refresh.
export async function updateGrainApp(id) {
  try {
    const res = await apiFetch(grainURL(id, "update-app"), { method: "POST" });
    if (!res || res.ok !== true) {
      const message =
        res && typeof res.message === "string" && res.message !== ""
          ? res.message
          : "update failed";
      dispatch({ type: "AddError", error: message });
      return false;
    }
    dispatch({ type: "GrainAppUpdated", id });
    await loadGrains();
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

registerMessage("GrainsLoaded", (st, msg) => {
  st.grains = grainMapFromList(msg.grains);
  st.trashedGrains = grainMapFromList(msg.trashed);
  st.grainListLoaded = true;
});

registerMessage("GrainCreated", (st, msg) => {
  const grain = msg.grain;
  if (!grain || typeof grain.id !== "string" || grain.id === "") {
    return;
  }
  st.grains[grain.id] = {
    ...grain,
    renameInput: typeof grain.renameInput === "string" ? grain.renameInput : "",
  };
  delete st.trashedGrains[grain.id];
});

// EditGrainTitle tracks the rename draft; GrainRenamed applies the trimmed
// server title in place and clears the draft without a snapshot reload.
registerMessage("EditGrainTitle", (st, msg) => {
  const grain = st.grains[msg.id];
  if (grain) {
    grain.renameInput = String(msg.value ?? "");
  }
});

registerMessage("GrainRenamed", (st, msg) => {
  const grain = st.grains[msg.id];
  if (grain) {
    grain.title = String(msg.title ?? "").trim();
    grain.renameInput = "";
  }
});

registerMessage("GrainTrashed", (st, msg) => {
  const grain = st.grains[msg.id];
  if (grain) {
    delete st.grains[msg.id];
    st.trashedGrains[msg.id] = grain;
  }
  // A trashed grain cannot be viewed: close its open tab (if any) and leave
  // the grain page for the list.
  if (st.openGrains && st.openGrains[msg.id]) {
    delete st.openGrains[msg.id];
  }
  if (st.focusedGrain === msg.id) {
    st.focusedGrain = "";
  }
  if (
    st.focus &&
    st.focus.name === "grain" &&
    st.focus.params &&
    st.focus.params.id === msg.id
  ) {
    st.focus = { name: "grains", params: {} };
  }
});

registerMessage("GrainRestored", (st, msg) => {
  const grain = st.trashedGrains[msg.id];
  if (grain) {
    delete st.trashedGrains[msg.id];
    st.grains[msg.id] = grain;
  }
});

registerMessage("GrainPurged", (st, msg) => {
  delete st.trashedGrains[msg.id];
});

registerMessage("GrainRestarted", (st, msg) => {
  const open = st.openGrains && st.openGrains[msg.id];
  if (open) {
    open.reloadCount = (open.reloadCount || 0) + 1;
  }
});

registerMessage("GrainAppUpdated", (st, msg) => {
  const grain = st.grains[msg.id];
  if (grain) {
    grain.appVersion = grain.updateAppVersion;
    grain.updateAvailable = false;
    grain.updateUpgradable = false;
  }
  const open = st.openGrains && st.openGrains[msg.id];
  if (open) {
    open.reloadCount = (open.reloadCount || 0) + 1;
  }
});
