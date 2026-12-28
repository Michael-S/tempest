// Central state, message dispatch and render scheduling for the JS shell.
//
// Feature modules extend the shell without changing main.js: registerMessage
// adds an update handler, registerRoute adds a page view, and addWindowListener
// registers a window event listener (installed once by main.js). Importing
// this module has no DOM side effects.

import { apiFetch, getCSRFToken, rawFetch } from "./api.js";
import { makeL10N, translateKey } from "./i18n.js";
import { navigate, parseHash } from "./router.js";
import {
  StorageKey,
  chooseFocus as chooseTabFocus,
  decode as decodeTabState,
  encode as encodeTabState,
  filter as filterTabState,
  shouldSave as shouldSaveTabs,
} from "./tabs.js";
import {
  MAX_SHARE_NOTE_LEN,
  SHARE_ROLE_CUSTOM,
  SHARE_ROLE_FULL_ACCESS,
  allPermissions,
  rolePermissions,
  truncateRunes,
} from "./views/sharing_format.js";

// initialShareDialog is the share dialog state for one grain. One dialog is
// open at a time; the fields mirror the wasm shell's ShareDialog plus the
// in-flight guards the bridge needs (creating, grantsLoading).
export function initialShareDialog() {
  return {
    grainId: "",
    viewId: "",
    inited: false,
    checked: [],
    role: SHARE_ROLE_FULL_ACCESS,
    note: "",
    expiry: 0,
    link: "",
    grants: [],
    grantsLoaded: false,
    grantsLoading: false,
    addQuery: "",
    addMatches: [],
    creating: false,
  };
}

// initialMailboxState is the grain settings page's inbound-mail panel (M17-06).
export function initialMailboxState() {
  return {
    loaded: false,
    loading: false,
    loadFailed: false,
    forbidden: false,
    enabled: false,
    domain: "",
    active: false,
    address: "",
    addresses: [],
    error: "",
    statusKey: "",
  };
}

// initialStandbyState is the grain settings page's standby panel (M17-11).
export function initialStandbyState() {
  return {
    loaded: false,
    loading: false,
    loadFailed: false,
    forbidden: false,
    timeout: "",
    disabled: null,
    timeoutDraft: "",
    disabledDraft: "",
    serverEnabled: true,
    serverTimeout: "",
    isAdmin: false,
    sleeping: false,
    error: "",
    statusKey: "",
    saving: false,
  };
}

function initialGrainSettings() {
  return {
    grainId: "",
    loaded: false,
    loadFailed: false,
    loading: false,
    error: "",
    offered: [],
    saved: [],
    confirm: null,
    mailbox: initialMailboxState(),
    standby: initialStandbyState(),
  };
}

// initialAccountConversion is the guest conversion confirmation page state
// (M17-21).
function initialAccountConversion() {
  return {
    loaded: false,
    mode: "",
    counts: {
      grains: 0,
      keyringEntries: 0,
      grants: 0,
      orgMembers: 0,
      packages: 0,
      apiTokens: 0,
      activity: 0,
      ongoingNotifications: 0,
      publishedSites: 0,
      transfers: 0,
    },
    conflicts: [],
  };
}

function initialState() {
  return {
    session: null,
    sessionFailed: false,
    devLoginEnabled: false,
    bootError: null,
    focus: { name: "grains", params: {} },
    errors: [],
    // Grain state (M12-05) and per-view rows (M17-18).
    grains: {},
    views: {},
    openGrains: {},
    trashedGrains: {},
    focusedGrain: "",
    focusedView: "",
    viewStatus: "",
    // Open-grain DOM slots and tab persistence (M12-06).
    grainDomOrder: [],
    tabStateReady: false,
    grainListLoaded: false,
    // Apps page (M12-08).
    appsLoaded: false,
    appsForbidden: false,
    apps: [],
    appWarnings: [],
    appAction: {},
    packageErrors: {},
    installGlobal: false,
    installing: false,
    appsUploadReset: 0,
    // Market page (M12-18).
    market: {
      apps: [],
      loaded: false,
      error: "",
      query: "",
      category: "",
      installing: {},
    },
    // Active sessions and account profile pages (M12-19a).
    accountSessions: [],
    accountSessionsLoaded: false,
    accountSessionsError: "",
    accountProfile: {
      displayName: "",
      handle: "",
      pronouns: "",
      avatarUrl: "",
      emailNotifications: false,
    },
    accountProfileLoaded: false,
    accountProfileError: "",
    accountProfileSaved: false,
    avatarVersion: 0,
    // Guest conversion confirmation page (M17-21).
    accountConversion: initialAccountConversion(),
    accountConversionError: "",
    // Published sites and API tokens pages (M12-19b).
    publishedSites: [],
    publishedOwnedGrains: [],
    publishedSitesLoaded: false,
    publishedAllowScripts: {},
    apiTokens: [],
    apiTokensLoaded: false,
    apiTokenLabel: "",
    apiTokenGrainId: "",
    apiTokenExpiryDays: "",
    apiTokenDelivery: "",
    apiTokenPermissions: [],
    apiTokenError: "",
    sidebarCollapsed: false,
    locale: "en",
    catalog: {},
    l10n: makeL10N({}),
    loginForm: { emailInput: "", tokenInput: "", tokenSent: false },
    // A guest can ask to see the login form from the sidebar/banner.
    showLogin: false,
    // Placeholders for later pages and dialogs.
    offers: [],
    powerboxRequest: null,
    // Grain settings page (M12-10): offered/saved capabilities and the revoke
    // confirmation modal.
    grainSettings: initialGrainSettings(),
    apiTokenShown: "",
    // Grain transfers page (M17-09).
    transfers: [],
    transfersLoaded: false,
    transfersError: "",
    transfersPolicy: {
      enabled: true,
      offline: false,
      maxActive: 1,
      allowPrivate: false,
    },
    transferOwnedGrains: [],
    transferOwnedGrainsLoaded: false,
    transferOutgoingBusy: false,
    transferSelectedGrains: {},
    transferDestination: "",
    transferShown: null,
    transferIncomingSource: "",
    transferIncomingToken: "",
    transferIncomingPreview: [],
    transferIncomingPreviewed: false,
    transferIncomingSelected: {},
    transferIncomingError: "",
    transferIncomingBusy: false,
    transferPolling: false,
    // Activity feed, unread bell and ongoing-notification strip (M12-15).
    activityFeed: [],
    activityLoaded: false,
    activityNext: 0,
    unreadActivity: 0,
    ongoingNotifications: [],
    activityPolling: false,
    activityGeneration: 0,
    activityInFlight: false,
    // Share dialog and shared-links page (M12-12).
    share: initialShareDialog(),
    sharingLinks: [],
    sharingLinksLoaded: false,
    // Share-link redemption (M12-13): the last (token, session) attempt so a
    // repeated Navigate for the same pair does not POST again.
    redeemAttempt: { token: "", session: null },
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
const attachedWindowListeners = new WeakMap();
let windowInstallTarget = null;

function attachedFor(win) {
  let set = attachedWindowListeners.get(win);
  if (!set) {
    set = new WeakSet();
    attachedWindowListeners.set(win, set);
  }
  return set;
}

// addWindowListener records a window event listener. If main.js has already
// installed the target, the listener is attached immediately so feature steps
// can register message/pagehide listeners without touching main.js.
export function addWindowListener(type, fn) {
  if (!windowListeners.has(type)) {
    windowListeners.set(type, []);
  }
  windowListeners.get(type).push(fn);
  if (windowInstallTarget) {
    const attached = attachedFor(windowInstallTarget);
    if (!attached.has(fn)) {
      windowInstallTarget.addEventListener(type, fn);
      attached.add(fn);
    }
  }
}

export function installWindowListeners(win) {
  if (!win || typeof win.addEventListener !== "function") {
    return;
  }
  windowInstallTarget = win;
  const attached = attachedFor(win);
  for (const [type, fns] of windowListeners) {
    for (const fn of fns) {
      if (!attached.has(fn)) {
        win.addEventListener(type, fn);
        attached.add(fn);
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
    text = state.l10n.t("errors.unknown");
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
    appendError(state.l10n.t("errors.invalid_message"));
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

// --- Open-grain tabs and persistence (M12-06) ------------------------------
//
// openGrains maps a grain id to its tab state; grainDomOrder is the stable
// slot list (empty string = freed slot rendered as div.dummy-node). Slots are
// reused before appending and only cleared on an explicit close, matching the
// wasm shell's PoolSlice so iframe nodes never move or get recreated.

function localStorageRef() {
  try {
    if (
      globalThis.window &&
      typeof globalThis.window.localStorage !== "undefined" &&
      globalThis.window.localStorage
    ) {
      return globalThis.window.localStorage;
    }
    if (
      typeof globalThis.localStorage !== "undefined" &&
      globalThis.localStorage
    ) {
      return globalThis.localStorage;
    }
  } catch {
    // Storage access can throw (disabled storage or a sandboxed iframe).
  }
  return null;
}

function readStoredTabs() {
  const storage = localStorageRef();
  if (!storage || typeof storage.getItem !== "function") {
    return decodeTabState("");
  }
  try {
    return decodeTabState(storage.getItem(StorageKey) || "");
  } catch {
    return decodeTabState("");
  }
}

function writeStoredTabs(value) {
  const storage = localStorageRef();
  if (!storage) {
    return;
  }
  try {
    if (value === "") {
      if (typeof storage.removeItem === "function") {
        storage.removeItem(StorageKey);
      }
    } else if (typeof storage.setItem === "function") {
      storage.setItem(StorageKey, value);
    }
  } catch {
    // A full quota or disabled storage must not break the shell.
  }
}

function emptySlotIndex(order) {
  for (let i = 0; i < order.length; i++) {
    if (order[i] === "" || order[i] === null || order[i] === undefined) {
      return i;
    }
  }
  return -1;
}

function openGrainTabOn(st, id, path) {
  if (!id) {
    return null;
  }
  if (st.openGrains[id]) {
    return st.openGrains[id];
  }
  if (!Array.isArray(st.grainDomOrder)) {
    st.grainDomOrder = [];
  }
  let index = emptySlotIndex(st.grainDomOrder);
  if (index === -1) {
    index = st.grainDomOrder.length;
    st.grainDomOrder.push(id);
  } else {
    st.grainDomOrder[index] = id;
  }
  const normalized = String(path === null || path === undefined ? "" : path)
    .replace(/^\/+/, "");
  const view = st.views && st.views[id];
  const grainId =
    view && typeof view.grainId === "string" && view.grainId !== ""
      ? view.grainId
      : id;
  st.openGrains[id] = {
    viewId: id,
    grainId,
    domIndex: index,
    path: normalized,
    reloadCount: 0,
    debugLogOpen: false,
    debugLog: [],
    debugLogNextSeq: 0,
    debugLogEpoch: 0,
    usage: null,
    usageLoaded: false,
    usageEpoch: 0,
    usagePolling: false,
    sharingTokens: [],
  };
  return st.openGrains[id];
}

// persistOpenTabs writes the current open-tab list (M8-03 semantics): only
// more than one open grain is stored, empty/one removes the key, and tabs
// whose id is not in the current keyring are never saved. It is a no-op
// until the first snapshot has been restored (tabStateReady).
export function persistOpenTabs(st = state) {
  if (!st || !st.tabStateReady) {
    return;
  }
  const order = Array.isArray(st.grainDomOrder) ? st.grainDomOrder : [];
  const tabs = [];
  for (const id of order) {
    if (!id) {
      continue;
    }
    // Visible tabs are the keys of st.views (root views use the grain id,
    // saved views their keyring view id). The legacy grain map is kept as a
    // fallback for snapshots that predate the views array.
    const visible =
      (st.views && st.views[id]) || (st.grains && st.grains[id]);
    if (!visible) {
      continue;
    }
    const og = st.openGrains && st.openGrains[id];
    if (!og) {
      continue;
    }
    tabs.push({ id, path: og.path || "" });
  }
  if (!shouldSaveTabs(tabs.length)) {
    writeStoredTabs("");
    return;
  }
  const focusId = st.focusedView || st.focusedGrain || "";
  const focused =
    focusId && st.openGrains && st.openGrains[focusId] ? focusId : "";
  const encoded = encodeTabState(focused, tabs);
  if (!encoded) {
    writeStoredTabs("");
    return;
  }
  writeStoredTabs(encoded);
}

// flushOpenTabs is the pagehide last-chance save of the current tab state.
export function flushOpenTabs(st = state) {
  if (!st || !st.tabStateReady) {
    return;
  }
  persistOpenTabs(st);
}

// viewIsRoot reports whether tab/view id names a grain's root view. Unknown
// ids from legacy snapshots fall back to the grain map (root view id == grain
// id, M17-18).
function viewIsRoot(st, viewId) {
  const view = st.views && st.views[viewId];
  if (view) {
    return !!view.isRoot;
  }
  return !!(st.grains && st.grains[viewId]);
}

// focusedTabId is the focused tab key. focusedView tracks the tab key for
// both root and saved views; focusedGrain is kept as the focused grain id and
// as a fallback for manually seeded state in tests.
function focusedTabId(st) {
  return (st && (st.focusedView || st.focusedGrain)) || "";
}

// tabGrainId resolves the parent grain id for a tab/view id (M17-18): root
// views use the grain id as their key, saved views carry their grain id on
// the view entry. API calls stay grain-addressed.
function tabGrainId(st, tabId) {
  const view = st && st.views && st.views[tabId];
  if (view && typeof view.grainId === "string" && view.grainId !== "") {
    return view.grainId;
  }
  const og = st && st.openGrains && st.openGrains[tabId];
  if (og && typeof og.grainId === "string" && og.grainId !== "") {
    return og.grainId;
  }
  return tabId;
}

function isGrainRoute(st) {
  const name = st && st.focus && st.focus.name;
  return name === "grain" || name === "view";
}

// beginGrainFocusOn mirrors the wasm shell's FocusGrain: every new focus
// starts a fresh usage poll epoch and cancels the previous chain's polling
// flag so a stale timer is ignored and a new chain can start.
function beginGrainFocusOn(st, id) {
  openGrainTabOn(st, id, "");
  const og = st.openGrains[id];
  og.usageEpoch = (og.usageEpoch || 0) + 1;
  og.usagePolling = false;
  st.focusedView = id;
  st.focusedGrain = (og && og.grainId) || id;
}

function focusViewPathOn(st, id, path, updatePath, routeName) {
  if (!id) {
    return;
  }
  beginGrainFocusOn(st, id);
  const og = st.openGrains[id];
  if (updatePath) {
    og.path = String(path === null || path === undefined ? "" : path).replace(
      /^\/+/,
      ""
    );
  }
  st.focus = {
    name: routeName || (viewIsRoot(st, id) ? "grain" : "view"),
    params: { id, path: og.path || "" },
  };
  persistOpenTabs(st);
}

function focusGrainOn(st, id) {
  focusViewPathOn(st, id, "", false);
}

function focusGrainPathOn(st, id, path) {
  focusViewPathOn(st, id, path, true);
}

export function focusGrain(id) {
  focusGrainOn(state, id);
  startGrainUsageOn(state, id);
}

export function focusGrainPath(id, path) {
  focusGrainPathOn(state, id, path);
  startGrainUsageOn(state, id);
}

// focusView opens or focuses a saved view tab (M17-18).
export function focusView(viewId, path) {
  focusViewPathOn(state, viewId, path, true);
  startGrainUsageOn(state, viewId);
}

function closeGrainOn(st, id) {
  const og = st.openGrains && st.openGrains[id];
  if (!og) {
    persistOpenTabs(st);
    return;
  }
  delete st.openGrains[id];
  const order = Array.isArray(st.grainDomOrder) ? st.grainDomOrder : [];
  let index = typeof og.domIndex === "number" ? og.domIndex : -1;
  if (index < 0 || order[index] !== id) {
    index = order.indexOf(id);
  }
  if (index >= 0) {
    order[index] = "";
  }
  if (
    st.focus &&
    (st.focus.name === "grain" || st.focus.name === "view") &&
    (st.focusedView === id || st.focusedGrain === id)
  ) {
    st.focus = { name: "grains", params: {} };
    st.focusedView = "";
    st.focusedGrain = "";
  }
  persistOpenTabs(st);
}

export function closeGrain(id) {
  closeGrainOn(state, id);
}

export function toggleDebugLog(id) {
  const og = state.openGrains && state.openGrains[id];
  if (!og) {
    return;
  }
  // Every open/close toggle advances the epoch so a reply or timer from the
  // previous opening is discarded.
  og.debugLogEpoch = (og.debugLogEpoch || 0) + 1;
  og.debugLog = [];
  og.debugLogNextSeq = 0;
  og.debugLogOpen = !og.debugLogOpen;
  if (!og.debugLogOpen) {
    return;
  }
  const grainId = tabGrainId(state, id);
  if (!state.grains || !state.grains[grainId]) {
    return;
  }
  void fetchDebugLog(id, og.debugLogEpoch, 0);
}

// restoreOpenTabsOn runs once after the first grain snapshot: it filters the
// stored list to visible grains, opens those tabs without changing focus, and
// adopts the saved focused grain only when the current route is the default
// grain list. The filtered list replaces the stored one.
function restoreOpenTabsOn(st) {
  st.tabStateReady = true;
  const visible = new Set(Object.keys(st.views || {}));
  if (visible.size === 0) {
    for (const id of Object.keys(st.grains || {})) {
      visible.add(id);
    }
  }
  const saved = filterTabState(readStoredTabs(), visible);
  for (const tab of saved.tabs) {
    if (st.openGrains[tab.id]) {
      // A deep link already opened this grain; keep its current path.
      continue;
    }
    openGrainTabOn(st, tab.id, tab.path);
  }
  if (st.focus && st.focus.name === "grains") {
    const target = chooseTabFocus("", saved);
    if (target && st.openGrains[target]) {
      const tab = saved.tabs.find((t) => t.id === target);
      focusGrainPathOn(st, target, tab ? tab.path : "");
      startGrainUsageOn(st, target);
    }
  }
  persistOpenTabs(st);
}

// --- Grain panels and settings state (M12-10) ------------------------------
//
// Debug log lines are fetched on open with the panel's epoch and polled every
// 2 s only after the previous reply resolves, so requests never overlap. Usage
// is fetched on grain focus and polled every 5 s with the focus epoch. The
// settings page loads offered/saved capabilities on route enter and after a
// successful revoke.

export const DEBUG_LOG_POLL_MS = 2000;
export const DEBUG_LOG_MAX_LINES = 2000;
export const USAGE_POLL_MS = 5000;

export async function fetchDebugLog(id, epoch, sinceSeq) {
  const since =
    sinceSeq === null || sinceSeq === undefined ? 0 : Number(sinceSeq) || 0;
  const grainId = tabGrainId(state, id);
  const path =
    `/shell/api/grains/${encodeURIComponent(String(grainId))}/debug-log` +
    `?sinceSeq=${encodeURIComponent(String(since))}`;
  try {
    const data = await apiFetch(path);
    dispatch({
      type: "DebugLogLines",
      id,
      epoch,
      lines: data && Array.isArray(data.lines) ? data.lines : [],
      nextSeq: data && typeof data.nextSeq === "number" ? data.nextSeq : 0,
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// pollDebugLog is the timer callback for an open debug log panel. It drops
// stale epochs/closed panels before doing anything and fetches only newer
// lines from the captured sequence number.
export async function pollDebugLog(id, epoch, sinceSeq) {
  const og = state.openGrains && state.openGrains[id];
  if (!og || !og.debugLogOpen || (og.debugLogEpoch || 0) !== epoch) {
    return false;
  }
  const grainId = tabGrainId(state, id);
  if (!state.grains || !state.grains[grainId]) {
    return false;
  }
  await fetchDebugLog(id, epoch, sinceSeq);
  return true;
}

function scheduleDebugLogPoll(id, epoch, sinceSeq) {
  const schedule = globalThis.setTimeout;
  if (typeof schedule !== "function") {
    return;
  }
  schedule(() => {
    void pollDebugLog(id, epoch, sinceSeq);
  }, DEBUG_LOG_POLL_MS);
}

registerMessage("DebugLogLines", (st, msg) => {
  const og = st.openGrains && st.openGrains[msg.id];
  if (!og || !og.debugLogOpen || (og.debugLogEpoch || 0) !== msg.epoch) {
    // The panel was closed or reopened while this fetch was in flight.
    return;
  }
  const incoming = Array.isArray(msg.lines) ? msg.lines : [];
  if (incoming.length > 0) {
    const current = Array.isArray(og.debugLog) ? og.debugLog : [];
    let combined = current.concat(incoming);
    if (combined.length > DEBUG_LOG_MAX_LINES) {
      combined = combined.slice(combined.length - DEBUG_LOG_MAX_LINES);
    }
    og.debugLog = combined;
  } else if (!Array.isArray(og.debugLog)) {
    og.debugLog = [];
  }
  og.debugLogNextSeq = msg.nextSeq;
  scheduleDebugLogPoll(msg.id, msg.epoch, msg.nextSeq);
});

export async function fetchGrainUsage(id, epoch) {
  const grainId = tabGrainId(state, id);
  const path = `/shell/api/grains/${encodeURIComponent(String(grainId))}/usage`;
  try {
    const usage = await apiFetch(path);
    dispatch({
      type: "GrainUsageReceived",
      id,
      epoch,
      usage: usage && typeof usage === "object" ? usage : {},
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// pollGrainUsage is the timer callback for the focused grain's usage panel.
// It stops the chain when focus moved away or the grain closed.
export async function pollGrainUsage(id, epoch) {
  const og = state.openGrains && state.openGrains[id];
  if (!og || (og.usageEpoch || 0) !== epoch) {
    return false;
  }
  if (!isGrainRoute(state) || focusedTabId(state) !== id) {
    og.usagePolling = false;
    return false;
  }
  const grainId = tabGrainId(state, id);
  if (!state.grains || !state.grains[grainId]) {
    og.usagePolling = false;
    return false;
  }
  await fetchGrainUsage(id, epoch);
  return true;
}

function scheduleGrainUsagePoll(id, epoch) {
  const schedule = globalThis.setTimeout;
  if (typeof schedule !== "function") {
    return;
  }
  schedule(() => {
    void pollGrainUsage(id, epoch);
  }, USAGE_POLL_MS);
}

function startGrainUsageOn(st, id) {
  if (!st || !id) {
    return false;
  }
  if (!isGrainRoute(st) || focusedTabId(st) !== id) {
    return false;
  }
  const og = st.openGrains && st.openGrains[id];
  if (!og || og.usagePolling) {
    return false;
  }
  const grainId = tabGrainId(st, id);
  if (!st.grains || !st.grains[grainId]) {
    return false;
  }
  og.usagePolling = true;
  void fetchGrainUsage(id, og.usageEpoch || 0);
  return true;
}

registerMessage("GrainUsageReceived", (st, msg) => {
  const og = st.openGrains && st.openGrains[msg.id];
  if (!og || (og.usageEpoch || 0) !== msg.epoch) {
    return;
  }
  og.usage = msg.usage || {};
  og.usageLoaded = true;
  if (!isGrainRoute(st) || focusedTabId(st) !== msg.id) {
    og.usagePolling = false;
    return;
  }
  scheduleGrainUsagePoll(msg.id, msg.epoch);
});

export async function loadCapabilities(id) {
  if (!id) {
    return false;
  }
  const gs = state.grainSettings;
  if (!gs || gs.grainId !== id) {
    return false;
  }
  gs.loading = true;
  const path = `/shell/api/grains/${encodeURIComponent(String(id))}/capabilities`;
  try {
    const data = await apiFetch(path);
    dispatch({
      type: "CapabilitiesLoaded",
      id,
      offered: data && Array.isArray(data.offered) ? data.offered : [],
      saved: data && Array.isArray(data.saved) ? data.saved : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "CapabilitiesLoadFailed", id, error: err });
    return false;
  }
}

function errorText(err, fallback = "") {
  if (err && typeof err.message === "string" && err.message !== "") {
    return err.message;
  }
  if (err === null || err === undefined) {
    return fallback;
  }
  const text = String(err);
  return text === "" ? fallback : text;
}

export async function revokeCapability(id, prefix) {
  const path =
    `/shell/api/grains/${encodeURIComponent(String(id))}/capabilities/revoke`;
  try {
    const res = await apiFetch(path, {
      method: "POST",
      body: { tokenHashPrefix: prefix },
    });
    if (!res || res.ok !== true) {
      const message =
        res && typeof res.message === "string" && res.message !== ""
          ? res.message
          : revokeFailedText();
      dispatch({ type: "CapabilityRevokeResult", id, ok: false, message });
      return false;
    }
    dispatch({
      type: "CapabilityRevokeResult",
      id,
      ok: true,
      message: res && typeof res.message === "string" ? res.message : "",
    });
    return true;
  } catch (err) {
    dispatch({
      type: "CapabilityRevokeResult",
      id,
      ok: false,
      message: errorText(err, revokeFailedText()),
    });
    return false;
  }
}

function revokeFailedText(st = state) {
  if (st && st.l10n && typeof st.l10n.t === "function") {
    return st.l10n.t("capabilities.revoke_failed");
  }
  return "capabilities.revoke_failed";
}

registerMessage("CapabilitiesLoaded", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  gs.loading = false;
  gs.loaded = true;
  gs.loadFailed = false;
  gs.offered = Array.isArray(msg.offered) ? msg.offered : [];
  gs.saved = Array.isArray(msg.saved) ? msg.saved : [];
  gs.error = "";
});

registerMessage("CapabilitiesLoadFailed", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  gs.loading = false;
  gs.loaded = true;
  gs.loadFailed = true;
  gs.error = errorText(msg.error, "");
});

registerMessage("RequestRevokeCapability", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  gs.error = "";
  gs.confirm = {
    prefix: String(msg.prefix ?? ""),
    label: String(msg.label ?? ""),
  };
});

registerMessage("CancelRevokeCapability", (st) => {
  if (st.grainSettings) {
    st.grainSettings.confirm = null;
  }
});

registerMessage("ConfirmRevokeCapability", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id || !gs.confirm) {
    return;
  }
  const confirm = gs.confirm;
  gs.confirm = null;
  void revokeCapability(msg.id, confirm.prefix);
});

registerMessage("CapabilityRevokeResult", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  if (!msg.ok) {
    gs.error =
      typeof msg.message === "string" && msg.message !== ""
        ? msg.message
        : revokeFailedText(st);
    return;
  }
  gs.error = "";
  void loadCapabilities(msg.id);
});

// --- Inbound mailbox panel (M17-06) ----------------------------------------

function applyMailboxState(mb, data) {
  const raw = data || {};
  mb.enabled = raw.enabled === true;
  mb.domain = typeof raw.domain === "string" ? raw.domain : "";
  mb.active = raw.active === true;
  mb.address = typeof raw.address === "string" ? raw.address : "";
  mb.addresses = Array.isArray(raw.addresses) ? raw.addresses : [];
}

export async function loadMailbox(id) {
  if (!id) {
    return false;
  }
  const gs = state.grainSettings;
  if (!gs || gs.grainId !== id) {
    return false;
  }
  const mb = gs.mailbox || initialMailboxState();
  gs.mailbox = mb;
  mb.loading = true;
  const path = `/grain/${encodeURIComponent(String(id))}/mailbox`;
  try {
    const data = await apiFetch(path);
    dispatch({ type: "MailboxLoaded", id, mailbox: data });
    return true;
  } catch (err) {
    if (err && err.status === 403) {
      dispatch({ type: "MailboxForbidden", id, error: err });
      return false;
    }
    dispatch({ type: "MailboxLoadFailed", id, error: err });
    return false;
  }
}

async function postMailbox(id, action) {
  if (!id) {
    return false;
  }
  const gs = state.grainSettings;
  if (!gs || gs.grainId !== id) {
    return false;
  }
  const mb = gs.mailbox || initialMailboxState();
  gs.mailbox = mb;
  mb.loading = true;
  mb.error = "";
  const path = `/grain/${encodeURIComponent(String(id))}/mailbox/${action}`;
  try {
    const data = await apiFetch(path, { method: "POST" });
    dispatch({ type: "MailboxUpdated", id, action, mailbox: data });
    return true;
  } catch (err) {
    dispatch({ type: "MailboxActionFailed", id, error: err });
    return false;
  }
}

export function rotateMailbox(id) {
  return postMailbox(id, "rotate");
}

export function enableMailbox(id) {
  return postMailbox(id, "enable");
}

export function disableMailbox(id) {
  return postMailbox(id, "disable");
}

registerMessage("MailboxLoaded", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const mb = gs.mailbox || (gs.mailbox = initialMailboxState());
  applyMailboxState(mb, msg.mailbox);
  mb.loading = false;
  mb.loaded = true;
  mb.loadFailed = false;
  mb.forbidden = false;
  mb.error = "";
});

registerMessage("MailboxForbidden", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const mb = gs.mailbox || (gs.mailbox = initialMailboxState());
  mb.loading = false;
  mb.loaded = true;
  mb.loadFailed = false;
  mb.forbidden = true;
  mb.error = "";
});

registerMessage("MailboxLoadFailed", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const mb = gs.mailbox || (gs.mailbox = initialMailboxState());
  mb.loading = false;
  mb.loaded = true;
  mb.loadFailed = true;
  mb.forbidden = false;
  mb.error = errorText(msg.error, "");
});

function mailboxStatusKey(action) {
  if (action === "rotate") {
    return "mailbox.rotated";
  }
  if (action === "enable") {
    return "mailbox.enabled_status";
  }
  return "mailbox.disabled_status";
}

registerMessage("MailboxUpdated", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const mb = gs.mailbox || (gs.mailbox = initialMailboxState());
  applyMailboxState(mb, msg.mailbox);
  mb.loading = false;
  mb.loaded = true;
  mb.loadFailed = false;
  mb.forbidden = false;
  mb.error = "";
  mb.statusKey = mailboxStatusKey(msg.action);
});

registerMessage("MailboxActionFailed", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const mb = gs.mailbox || (gs.mailbox = initialMailboxState());
  mb.loading = false;
  mb.error = errorText(msg.error, "");
});

registerMessage("RotateMailbox", (st, msg) => {
  const gs = st.grainSettings;
  if (gs && gs.grainId === msg.id) {
    void rotateMailbox(msg.id);
  }
});

registerMessage("EnableMailbox", (st, msg) => {
  const gs = st.grainSettings;
  if (gs && gs.grainId === msg.id) {
    void enableMailbox(msg.id);
  }
});

registerMessage("DisableMailbox", (st, msg) => {
  const gs = st.grainSettings;
  if (gs && gs.grainId === msg.id) {
    void disableMailbox(msg.id);
  }
});

// --- Grain standby settings panel (M17-11) --------------------------------

function applyStandbyState(sb, data) {
  const raw = data || {};
  sb.serverEnabled = raw.serverEnabled !== false;
  sb.serverTimeout =
    typeof raw.serverTimeout === "string" ? raw.serverTimeout : "";
  sb.isAdmin = raw.isAdmin === true;
  sb.sleeping = raw.sleeping === true;
  sb.timeout = typeof raw.timeout === "string" ? raw.timeout : "";
  sb.disabled =
    raw.disabled === null || raw.disabled === undefined
      ? null
      : raw.disabled === true;
  sb.timeoutDraft = sb.timeout;
  sb.disabledDraft =
    sb.disabled === null ? "" : sb.disabled ? "disabled" : "enabled";
}

export async function loadStandby(id) {
  if (!id) {
    return false;
  }
  const gs = state.grainSettings;
  if (!gs || gs.grainId !== id) {
    return false;
  }
  const sb = gs.standby || initialStandbyState();
  gs.standby = sb;
  sb.loading = true;
  const path = `/grain/${encodeURIComponent(String(id))}/standby`;
  try {
    const data = await apiFetch(path);
    dispatch({ type: "StandbyLoaded", id, standby: data });
    return true;
  } catch (err) {
    if (err && err.status === 403) {
      dispatch({ type: "StandbyForbidden", id, error: err });
      return false;
    }
    dispatch({ type: "StandbyLoadFailed", id, error: err });
    return false;
  }
}

function standbyDisabledPostValue(value) {
  if (value === "disabled") {
    return true;
  }
  if (value === "enabled") {
    return false;
  }
  return null;
}

export async function saveGrainStandby(id, timeout, disabled) {
  if (!id) {
    return false;
  }
  const gs = state.grainSettings;
  if (!gs || gs.grainId !== id) {
    return false;
  }
  const sb = gs.standby || initialStandbyState();
  gs.standby = sb;
  sb.saving = true;
  sb.error = "";
  const body = {
    timeout: String(timeout ?? "").trim(),
    disabled: standbyDisabledPostValue(String(disabled ?? "")),
  };
  const path = `/grain/${encodeURIComponent(String(id))}/standby`;
  try {
    const data = await apiFetch(path, { method: "POST", body });
    dispatch({
      type: "StandbyUpdated",
      id,
      standby: data,
      cleared: body.timeout === "" && body.disabled === null,
    });
    return true;
  } catch (err) {
    dispatch({ type: "StandbyUpdateFailed", id, error: err });
    return false;
  }
}

registerMessage("StandbyTimeoutDraft", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  sb.timeoutDraft = String(msg.value ?? "");
});

registerMessage("StandbyDisabledDraft", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  sb.disabledDraft = String(msg.value ?? "");
});

registerMessage("SaveStandby", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  void saveGrainStandby(
    msg.id,
    sb.timeoutDraft ?? "",
    sb.disabledDraft ?? ""
  );
});

registerMessage("ClearStandby", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  void saveGrainStandby(msg.id, "", "");
});

registerMessage("StandbyLoaded", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  applyStandbyState(sb, msg.standby);
  sb.loading = false;
  sb.loaded = true;
  sb.loadFailed = false;
  sb.forbidden = false;
  sb.error = "";
});

registerMessage("StandbyForbidden", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  sb.loading = false;
  sb.loaded = true;
  sb.loadFailed = false;
  sb.forbidden = true;
  sb.error = "";
});

registerMessage("StandbyLoadFailed", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  sb.loading = false;
  sb.loaded = true;
  sb.loadFailed = true;
  sb.forbidden = false;
  sb.error = errorText(msg.error, "");
});

registerMessage("StandbyUpdated", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  applyStandbyState(sb, msg.standby);
  sb.saving = false;
  sb.loaded = true;
  sb.loadFailed = false;
  sb.forbidden = false;
  sb.error = "";
  sb.statusKey = msg.cleared ? "grain.standby_cleared" : "grain.standby_saved";
});

registerMessage("StandbyUpdateFailed", (st, msg) => {
  const gs = st.grainSettings;
  if (!gs || gs.grainId !== msg.id) {
    return;
  }
  const sb = gs.standby || (gs.standby = initialStandbyState());
  sb.saving = false;
  sb.error = errorText(msg.error, standbySaveFailedText(st));
});

function standbySaveFailedText(st = state) {
  if (st && st.l10n && typeof st.l10n.t === "function") {
    return st.l10n.t("grain.standby_save_failed");
  }
  return "grain.standby_save_failed";
}

// GrainsStandbyUpdated merges the runtime sleeping/running flags polled for
// the caller's visible grains into the existing snapshot. It never touches
// sessionToken, so open iframes are not reloaded.
registerMessage("GrainsStandbyUpdated", (st, msg) => {
  const list = Array.isArray(msg.grains) ? msg.grains : [];
  for (const row of list) {
    if (!row || typeof row.id !== "string") {
      continue;
    }
    const grain = st.grains && st.grains[row.id];
    if (!grain) {
      continue;
    }
    grain.sleeping = row.sleeping === true;
    grain.running = row.running === true;
  }
});

// --- Share dialog and shared-links page (M12-12) ---------------------------
//
// The share dialog state lives in state.share (one dialog at a time). Opening
// the dialog on #/share-grain/<id> resets it and initialises the permission
// set from the grain's ViewInfo when known; a deep link initialises the set
// when the snapshot arrives. Closing or navigating away drops the one-time
// link. The shared-links page keeps the grouped server snapshot and removes
// revoked rows (and emptied groups) locally, matching the wasm shell.

function l10nText(key, ...args) {
  const l10n = state && state.l10n;
  return translateKey(l10n && l10n.t, key, ...args);
}

// initShareDialogFromGrain derives the initial permission set from the
// grain's ViewInfo: full access with every permission checked. A grain whose
// ViewInfo is not known leaves the dialog uninited.
function initShareDialogFromGrain(dialog, grain) {
  if (!dialog || !grain || !grain.viewInfoKnown || dialog.inited) {
    return false;
  }
  const info = grain.viewInfo || {};
  const permissions = Array.isArray(info.permissions) ? info.permissions : [];
  dialog.inited = true;
  dialog.checked = allPermissions(permissions.length);
  dialog.role = SHARE_ROLE_FULL_ACCESS;
  return true;
}

function openShareDialogOn(st, grainId, viewId) {
  st.share = initialShareDialog();
  st.share.grainId = grainId;
  // Only a saved view that belongs to the dialog's grain is recorded; any
  // other value (unknown, foreign, root) is ignored (M17-18 R3).
  if (typeof viewId === "string" && viewId !== "") {
    const view = st.views && st.views[viewId];
    if (view && view.grainId === grainId && !view.isRoot) {
      st.share.viewId = viewId;
    }
  }
  initShareDialogFromGrain(st.share, st.grains && st.grains[grainId]);
}

export function openShareDialog(grainId) {
  const id = String(grainId === null || grainId === undefined ? "" : grainId);
  openShareDialogOn(state, id, "");
  return state.share;
}

// shareLinkOrigin is the root the shell was loaded from, matching the wasm
// shell's ServerAddr.Root() (built from window.location protocol and host).
// location.origin is used when available; otherwise scheme + host are derived
// the same way.
function shareLinkOrigin() {
  let loc = null;
  if (globalThis.window && globalThis.window.location) {
    loc = globalThis.window.location;
  } else if (typeof globalThis.location !== "undefined") {
    loc = globalThis.location;
  }
  if (!loc) {
    return "";
  }
  if (
    typeof loc.origin === "string" &&
    loc.origin !== "" &&
    loc.origin !== "null"
  ) {
    return loc.origin;
  }
  const scheme = loc.protocol === "https:" ? "https" : "http";
  const host = typeof loc.host === "string" ? loc.host : "";
  if (host === "") {
    return "";
  }
  return scheme + "://" + host;
}

export async function loadGrants(id) {
  const target = String(id === null || id === undefined ? "" : id);
  if (target === "") {
    return false;
  }
  const dialog = state.share;
  const current = !!(dialog && dialog.grainId === target);
  if (current) {
    dialog.grantsLoading = true;
  }
  try {
    const data = await apiFetch(
      `/shell/api/grains/${encodeURIComponent(target)}/grants`
    );
    dispatch({
      type: "GrantsResult",
      id: target,
      grants: data && Array.isArray(data.grants) ? data.grants : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  } finally {
    if (current && state.share === dialog) {
      dialog.grantsLoading = false;
    }
  }
}

export async function editGrantQuery(query) {
  const share = state.share;
  if (!share) {
    return false;
  }
  share.addQuery = String(query === null || query === undefined ? "" : query);
  const trimmed = share.addQuery.trim();
  if (trimmed === "") {
    share.addMatches = [];
    return false;
  }
  if (!(state.session && state.session.hasUser)) {
    return false;
  }
  try {
    const data = await apiFetch(
      `/shell/api/accounts?query=${encodeURIComponent(trimmed)}`
    );
    dispatch({
      type: "GrantMatchesResult",
      query: trimmed,
      matches: data && Array.isArray(data.accounts) ? data.accounts : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

export async function addGrant(id, accountId) {
  const grainId = String(id === null || id === undefined ? "" : id);
  const grain = state.grains && state.grains[grainId];
  if (!grain) {
    dispatch({
      type: "AddError",
      error: l10nText("errors.grain_not_loaded_share"),
    });
    return false;
  }
  const share = state.share;
  if (!share || share.grainId !== grainId) {
    return false;
  }
  const checked = Array.isArray(share.checked) ? share.checked.slice() : [];
  const note = truncateRunes(share.note, MAX_SHARE_NOTE_LEN);
  try {
    await apiFetch(`/shell/api/grains/${encodeURIComponent(grainId)}/grants`, {
      method: "POST",
      body: {
        grantee: String(accountId === null || accountId === undefined ? "" : accountId),
        permissions: checked,
        note,
      },
    });
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "GrantAdded", id: grainId });
  return true;
}

export async function removeGrant(id, accountId) {
  const grainId = String(id === null || id === undefined ? "" : id);
  if (!state.grains || !state.grains[grainId]) {
    return false;
  }
  try {
    await apiFetch(
      `/shell/api/grains/${encodeURIComponent(grainId)}/grants/remove`,
      {
        method: "POST",
        body: {
          grantee: String(accountId === null || accountId === undefined ? "" : accountId),
        },
      }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "GrantRemoved", id: grainId });
  return true;
}

export async function loadSharingTokens(id) {
  const target = String(id === null || id === undefined ? "" : id);
  if (target === "") {
    return false;
  }
  try {
    const data = await apiFetch(
      `/shell/api/grains/${encodeURIComponent(target)}/sharing-tokens`
    );
    dispatch({
      type: "SharingTokensResult",
      id: target,
      tokens: data && Array.isArray(data.tokens) ? data.tokens : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

export async function confirmShare(id) {
  const grainId = String(id === null || id === undefined ? "" : id);
  const grain = state.grains && state.grains[grainId];
  if (!grain) {
    dispatch({
      type: "AddError",
      error: l10nText("errors.grain_not_loaded_share"),
    });
    return false;
  }
  const dialog = state.share;
  if (
    !dialog ||
    dialog.grainId !== grainId ||
    dialog.link !== "" ||
    dialog.creating
  ) {
    // The dialog moved on (or the link was already created / is being
    // created); a second click must not mint another token.
    return false;
  }
  const checked = Array.isArray(dialog.checked) ? dialog.checked.slice() : [];
  const note = truncateRunes(dialog.note, MAX_SHARE_NOTE_LEN);
  const rawExpiry = Number(dialog.expiry);
  const expiry = Number.isFinite(rawExpiry) && rawExpiry > 0 ? Math.trunc(rawExpiry) : 0;
  dialog.creating = true;
  try {
    const res = await apiFetch(
      `/shell/api/grains/${encodeURIComponent(grainId)}/sharing-tokens`,
      {
        method: "POST",
        body: { permissions: checked, note, expiresInSeconds: expiry },
      }
    );
    if (!res || typeof res.token !== "string" || res.token === "") {
      throw new Error("invalid sharing token response");
    }
    dispatch({ type: "ShareLinkCreated", id: grainId, token: res.token });
    void loadSharingTokens(grainId);
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  } finally {
    if (state.share === dialog) {
      dialog.creating = false;
    }
  }
}

export async function loadSharingLinks() {
  if (!(state.session && state.session.hasUser)) {
    return false;
  }
  try {
    const data = await apiFetch("/shell/api/sharing-links");
    dispatch({
      type: "SharingLinksResult",
      grains: data && Array.isArray(data.grains) ? data.grains : [],
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

export async function revokeSharingToken(id, tokenId) {
  const grainId = String(id === null || id === undefined ? "" : id);
  const tid = tokenId === null || tokenId === undefined ? "" : String(tokenId);
  try {
    await apiFetch(
      `/shell/api/grains/${encodeURIComponent(grainId)}/sharing-tokens/revoke`,
      { method: "POST", body: { id: tid } }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "SharingTokenRevoked", id: grainId, tokenId: tid });
  return true;
}

// closeShareDialog resets the dialog (dropping the one-time link) and returns
// to the grain page, matching the wasm shell's close button and EscapeKey.
export function closeShareDialog(id) {
  const grainId = String(id === null || id === undefined ? "" : id);
  state.share = initialShareDialog();
  if (grainId === "") {
    return;
  }
  const target = "#/grain/" + grainId;
  navigate(target);
  dispatch({ type: "Navigate", hash: target });
}

// --- Share-link redemption (M12-13) ----------------------------------------
//
// Opening #/shared/<token> redeems the link through
// POST /shell/api/share-links/redeem. Bootstrap mints the guest cookie before
// the route runs, the shell sends the token only in the JSON body (the URL
// fragment never reaches the server), and a response is applied only while the
// shell is still on #/shared/<same token>.

function onSharedRouteForToken(st, token) {
  return !!(
    st.focus &&
    st.focus.name === "shared" &&
    st.focus.params &&
    st.focus.params.token === token
  );
}

function restoreFailedText() {
  if (state.l10n && typeof state.l10n.t === "function") {
    return state.l10n.t("errors.restore_failed");
  }
  return "errors.restore_failed";
}

export async function redeemShareLink(token) {
  const sturdyRef = typeof token === "string" ? token : String(token ?? "");
  if (sturdyRef === "") {
    return false;
  }
  let response;
  try {
    response = await apiFetch("/shell/api/share-links/redeem", {
      method: "POST",
      body: { sturdyRef },
    });
  } catch (err) {
    if (!onSharedRouteForToken(state, sturdyRef)) {
      return false;
    }
    const message =
      err && typeof err.message === "string" && err.message !== ""
        ? err.message
        : restoreFailedText();
    dispatch({ type: "AddError", error: message });
    return false;
  }
  const bodyError =
    response && typeof response.error === "string" && response.error !== ""
      ? response.error
      : "";
  const grain =
    response &&
    response.grain &&
    typeof response.grain.id === "string" &&
    response.grain.id !== ""
      ? response.grain
      : null;
  if (!grain) {
    if (!onSharedRouteForToken(state, sturdyRef)) {
      return false;
    }
    dispatch({
      type: "AddError",
      error: bodyError !== "" ? bodyError : restoreFailedText(),
    });
    return false;
  }
  if (!onSharedRouteForToken(state, sturdyRef)) {
    // A late response must not yank the user off another page.
    return false;
  }
  dispatch({ type: "ShareLinkRedeemed", grain });
  await loadGrains();
  if (!onSharedRouteForToken(state, sturdyRef)) {
    return false;
  }
  const hash = "#/grain/" + grain.id;
  navigate(hash);
  dispatch({ type: "Navigate", hash });
  return true;
}

registerMessage("EditSharePermission", (st, msg) => {
  const share = st.share;
  if (!share) {
    return;
  }
  const index = Number(msg.index);
  if (!Number.isInteger(index) || index < 0 || index >= share.checked.length) {
    return;
  }
  share.checked[index] = !!msg.checked;
  // The checkboxes no longer match any role the app offers.
  share.role = SHARE_ROLE_CUSTOM;
});

registerMessage("EditShareRole", (st, msg) => {
  const share = st.share;
  if (!share) {
    return;
  }
  const grain = st.grains && st.grains[share.grainId];
  if (!grain || !grain.viewInfoKnown) {
    return;
  }
  const info = grain.viewInfo || {};
  const roles = Array.isArray(info.roles) ? info.roles : [];
  const n = Array.isArray(info.permissions) ? info.permissions.length : 0;
  const role = Number(msg.role);
  if (role === SHARE_ROLE_FULL_ACCESS) {
    share.role = SHARE_ROLE_FULL_ACCESS;
    share.checked = allPermissions(n);
  } else if (role >= 0 && role < roles.length) {
    share.role = role;
    share.checked = rolePermissions(roles[role], n);
  }
});

registerMessage("EditShareNote", (st, msg) => {
  if (st.share) {
    st.share.note = String(msg.note === null || msg.note === undefined ? "" : msg.note);
  }
});

registerMessage("EditShareExpiry", (st, msg) => {
  if (!st.share) {
    return;
  }
  const seconds = Number(msg.seconds);
  st.share.expiry = Number.isFinite(seconds) && seconds > 0 ? Math.trunc(seconds) : 0;
});

registerMessage("ConfirmShare", (st, msg) => {
  void confirmShare(msg.id);
});

registerMessage("ShareLinkCreated", (st, msg) => {
  const share = st.share;
  if (!share || share.grainId !== msg.id) {
    // The dialog was closed or reset while the request was in flight.
    return;
  }
  share.link = shareLinkOrigin() + "/#/shared/" + String(msg.token ?? "");
});

registerMessage("GrantsResult", (st, msg) => {
  const share = st.share;
  if (!share || share.grainId !== msg.id) {
    return;
  }
  share.grants = Array.isArray(msg.grants) ? msg.grants : [];
  share.grantsLoaded = true;
  share.grantsLoading = false;
});

registerMessage("EditGrantQuery", (st, msg) => {
  void editGrantQuery(msg.query);
});

registerMessage("GrantMatchesResult", (st, msg) => {
  const share = st.share;
  if (!share) {
    return;
  }
  // Ignore a reply for text the user has already changed.
  if (msg.query !== String(share.addQuery ?? "").trim()) {
    return;
  }
  share.addMatches = Array.isArray(msg.matches) ? msg.matches : [];
});

registerMessage("AddGrant", (st, msg) => {
  void addGrant(msg.id, msg.accountId);
});

registerMessage("GrantAdded", (st, msg) => {
  const share = st.share;
  if (!share || share.grainId !== msg.id) {
    return;
  }
  share.addQuery = "";
  share.addMatches = [];
  void loadGrants(msg.id);
});

registerMessage("RemoveGrant", (st, msg) => {
  void removeGrant(msg.id, msg.accountId);
});

registerMessage("GrantRemoved", (st, msg) => {
  const share = st.share;
  if (!share || share.grainId !== msg.id) {
    return;
  }
  void loadGrants(msg.id);
});

registerMessage("SharingTokensResult", (st, msg) => {
  const og = st.openGrains && st.openGrains[msg.id];
  if (!og) {
    return;
  }
  og.sharingTokens = Array.isArray(msg.tokens) ? msg.tokens : [];
});

registerMessage("RevokeSharingToken", (st, msg) => {
  void revokeSharingToken(msg.id, msg.tokenId);
});

registerMessage("SharingTokenRevoked", (st, msg) => {
  const og = st.openGrains && st.openGrains[msg.id];
  if (og && Array.isArray(og.sharingTokens)) {
    og.sharingTokens = og.sharingTokens.filter(
      (token) => !token || String(token.id ?? "") !== msg.tokenId
    );
  }
  // The shared-links page is one grouped snapshot, so drop the row there too.
  // A grain whose last link was revoked disappears from the page, matching
  // the server's "only grains with live links" rule.
  const groups = Array.isArray(st.sharingLinks) ? st.sharingLinks : [];
  const next = [];
  for (const group of groups) {
    if (!group || group.grainId !== msg.id) {
      next.push(group);
      continue;
    }
    const tokens = (Array.isArray(group.tokens) ? group.tokens : []).filter(
      (token) => !token || String(token.id ?? "") !== msg.tokenId
    );
    if (tokens.length === 0) {
      continue;
    }
    next.push({ ...group, tokens });
  }
  st.sharingLinks = next;
});

registerMessage("SharingLinksResult", (st, msg) => {
  st.sharingLinks = Array.isArray(msg.grains) ? msg.grains : [];
  st.sharingLinksLoaded = true;
});

registerMessage("CloseShareDialog", (st, msg) => {
  closeShareDialog(msg.id);
});

// ShareLinkRedeemed merges the returned grain DTO into the grain map (the
// grant was already attached server-side); the following loadGrains refresh
// replaces the map with the authoritative snapshot.
registerMessage("ShareLinkRedeemed", (st, msg) => {
  const grain = msg.grain;
  if (!grain || typeof grain.id !== "string" || grain.id === "") {
    return;
  }
  st.grains[grain.id] = {
    ...st.grains[grain.id],
    ...grain,
    renameInput:
      typeof grain.renameInput === "string" ? grain.renameInput : "",
  };
  delete st.trashedGrains[grain.id];
});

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
  // Leaving the share dialog drops its state, including the one-time link.
  if (focus.name !== "share-grain") {
    st.share = initialShareDialog();
  }
  if (focus.name === "sharing" && st.session && st.session.hasUser) {
    void loadSharingLinks();
  }
  const params = focus.params || {};
  const id = typeof params.id === "string" ? params.id : "";
  if (id !== "") {
    if (focus.name === "grain") {
      st.focusedGrain = id;
      focusViewPathOn(
        st,
        id,
        typeof params.path === "string" ? params.path : "",
        true,
        "grain"
      );
      startGrainUsageOn(st, id);
      return;
    }
    if (focus.name === "view") {
      focusViewPathOn(
        st,
        id,
        typeof params.path === "string" ? params.path : "",
        true,
        "view"
      );
      startGrainUsageOn(st, id);
      return;
    }
    if (focus.name === "share-grain" || focus.name === "grain-settings") {
      // FocusGrain opens/focuses the tab without changing its stored path,
      // then the route's own page owns CurrentFocus. It also advances the
      // usage epoch so a poll from the grain page stops.
      openGrainTabOn(st, id, "");
      const og = st.openGrains[id];
      og.usageEpoch = (og.usageEpoch || 0) + 1;
      og.usagePolling = false;
      st.focusedView = id;
      st.focusedGrain = id;
      st.focus = focus;
      if (focus.name === "grain-settings") {
        st.grainSettings = initialGrainSettings();
        st.grainSettings.grainId = id;
        void loadCapabilities(id);
        void loadMailbox(id);
        void loadStandby(id);
      }
      if (focus.name === "share-grain") {
        openShareDialogOn(
          st,
          id,
          typeof params.viewId === "string" ? params.viewId : ""
        );
        void loadGrants(id);
      }
      persistOpenTabs(st);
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
    closeShareDialog(id);
  }
});

registerMessage("BootstrapLoaded", (st, msg) => {
  st.session = msg.session || null;
  st.sessionFailed = false;
  st.showLogin = false;
  st.devLoginEnabled = !!(msg.session && msg.session.devLoginEnabled);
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

registerMessage("ShowLogin", (st) => {
  st.showLogin = true;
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

// viewMapFromList builds the per-view map keyed by viewId (M17-18). Root
// views have viewId == grainId; saved views carry their keyring entry id.
function viewMapFromList(list) {
  const out = {};
  if (!Array.isArray(list)) {
    return out;
  }
  for (const view of list) {
    if (
      !view ||
      typeof view.viewId !== "string" ||
      view.viewId === "" ||
      typeof view.grainId !== "string" ||
      view.grainId === ""
    ) {
      continue;
    }
    out[view.viewId] = {
      ...view,
      renameInput:
        typeof view.renameInput === "string" ? view.renameInput : "",
    };
  }
  return out;
}

function grainURL(id, action) {
  return `/shell/api/grains/${encodeURIComponent(String(id))}/${action}`;
}

function viewURL(id, action) {
  return `/shell/api/views/${encodeURIComponent(String(id))}/${action}`;
}

// loadGrains fetches GET /shell/api/grains and replaces the grain and view
// maps atomically. A failed request keeps the prior state and appends the
// error.
export async function loadGrains() {
  try {
    const data = await apiFetch("/shell/api/grains");
    dispatch({
      type: "GrainsLoaded",
      grains: data ? data.grains : [],
      trashed: data ? data.trashed : [],
      views: data ? data.views : [],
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
    // The grain route is handled directly by the shell view (it is not a
    // registered route view), so always open the new grain after it exists.
    const hash = "#/grain/" + grain.id;
    navigate(hash);
    dispatch({ type: "Navigate", hash });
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

// renameView renames a saved view (the caller's keyring row only) and updates
// the local state without reloading the snapshot, so open iframes/tokens keep
// working (M17-18 R2/R4).
export async function renameView(viewId, title) {
  try {
    const res = await apiFetch(viewURL(viewId, "rename"), {
      method: "POST",
      body: { title },
    });
    const renamed = res && typeof res.title === "string" ? res.title : title;
    dispatch({ type: "ViewRenamed", viewId, title: renamed });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// dropView drops a saved view from the caller's keyring (never the grain),
// then refreshes the snapshot like other lifecycle mutations (M17-18 R2/R4).
export async function dropView(viewId) {
  try {
    await apiFetch(viewURL(viewId, "drop"), { method: "POST" });
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "ViewDropped", viewId });
  await loadGrains();
  return true;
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

// restoreBackup uploads a raw backup zip to POST /grain/restore (M12-06 R4).
// The endpoint takes a raw application/zip body, not JSON; a 2xx reloads the
// grain snapshot, a non-2xx shows the response text (falling back to the
// localized restore-failed message), and a transport failure shows the
// restore-request-failed message.
export async function restoreBackup(file) {
  let response;
  try {
    response = await rawFetch("/grain/restore", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/zip" },
      body: file,
    });
  } catch {
    const message =
      state.l10n && typeof state.l10n.t === "function"
        ? state.l10n.t("errors.restore_request_failed")
        : "errors.restore_request_failed";
    dispatch({ type: "AddError", error: message });
    return false;
  }
  const ok =
    response && typeof response.ok === "boolean"
      ? response.ok
      : response &&
          typeof response.status === "number" &&
          response.status >= 200 &&
          response.status < 300;
  if (ok) {
    await loadGrains();
    return true;
  }
  let reason = "";
  if (response && typeof response.text === "function") {
    try {
      reason = String(await response.text()).trim();
    } catch {
      reason = "";
    }
  }
  if (reason === "") {
    reason =
      state.l10n && typeof state.l10n.t === "function"
        ? state.l10n.t("errors.restore_failed")
        : "errors.restore_failed";
  }
  dispatch({ type: "AddError", error: reason });
  return false;
}

const BACKUP_DOWNLOAD_CLEANUP_DELAY_MS = 60000;
let backupDownloadFrameCounter = 0;

// downloadBackup asks the server to stream POST /grain/{id}/backup to disk.
// The endpoint stops the grain, so it is a CSRF-protected POST; a browser
// navigation cannot send the X-Tempest-CSRF header, so the shell posts a
// hidden form carrying the session's CSRF token into a hidden iframe and lets
// the browser's download machinery stream the zip straight to disk instead of
// buffering it in a JS Blob.
export async function downloadBackup(id) {
  const backupFailed = () =>
    state.l10n && typeof state.l10n.t === "function"
      ? state.l10n.t("errors.backup_failed")
      : "errors.backup_failed";
  const token = getCSRFToken();
  if (
    typeof document === "undefined" ||
    !document ||
    typeof document.createElement !== "function" ||
    !document.body ||
    typeof document.body.appendChild !== "function" ||
    typeof token !== "string" ||
    token === ""
  ) {
    dispatch({ type: "AddError", error: backupFailed() });
    return false;
  }

  backupDownloadFrameCounter += 1;
  const frameName = "tempest-backup-download-" + backupDownloadFrameCounter;
  const frame = document.createElement("iframe");
  frame.setAttribute("name", frameName);
  frame.setAttribute("aria-hidden", "true");
  if (frame.style) frame.style.display = "none";
  document.body.appendChild(frame);

  const form = document.createElement("form");
  form.setAttribute("method", "post");
  form.setAttribute("action", "/grain/" + encodeURIComponent(id) + "/backup");
  form.setAttribute("target", frameName);
  if (form.style) form.style.display = "none";
  const input = document.createElement("input");
  input.setAttribute("type", "hidden");
  input.setAttribute("name", "csrf");
  input.setAttribute("value", token);
  form.appendChild(input);
  // The default download format stays Tempest's legacy format; selecting the
  // Sandstorm-compatible layout is a server option (?format= / form field).
  const formatInput = document.createElement("input");
  formatInput.setAttribute("type", "hidden");
  formatInput.setAttribute("name", "format");
  formatInput.setAttribute("value", "tempest");
  form.appendChild(formatInput);
  document.body.appendChild(form);
  form.submit();
  if (typeof form.remove === "function") {
    form.remove();
  } else if (form.parentNode && typeof form.parentNode.removeChild === "function") {
    form.parentNode.removeChild(form);
  }
  const removeFrame = () => {
    if (typeof frame.remove === "function") {
      frame.remove();
    } else if (frame.parentNode && typeof frame.parentNode.removeChild === "function") {
      frame.parentNode.removeChild(frame);
    }
  };
  if (typeof setTimeout === "function") {
    setTimeout(removeFrame, BACKUP_DOWNLOAD_CLEANUP_DELAY_MS);
  }
  return true;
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
          : state.l10n.t("errors.update_failed");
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
  st.views = viewMapFromList(msg.views);
  // Snapshots that predate the views array (old fixtures, older payloads)
  // still render: synthesize a root view for every live grain. Root view id
  // == grain id (M17-18 R2).
  for (const id of Object.keys(st.grains)) {
    if (!st.views[id]) {
      const grain = st.grains[id];
      st.views[id] = {
        viewId: id,
        grainId: id,
        title: grain.title ?? "",
        isRoot: true,
        appId: "",
        iconUrl: "",
        permissions: [],
        sharingScope: "grain",
        sessionToken: grain.sessionToken ?? "",
        renameInput: "",
      };
    }
  }
  st.grainListLoaded = true;
  if (!st.tabStateReady) {
    restoreOpenTabsOn(st);
  }
  // A deep-linked grain or saved view can arrive after the route and snapshot
  // load in either order: start usage polling once its row exists.
  if (st.focus && st.focus.name === "grain" && st.focusedGrain) {
    startGrainUsageOn(st, st.focusedGrain);
  }
  if (st.focus && st.focus.name === "view" && st.focusedView) {
    startGrainUsageOn(st, st.focusedView);
  }
  // A deep link to #/share-grain/<id> can arrive before the snapshot does;
  // initialise the dialog as soon as the app's permissions are known.
  if (
    st.focus &&
    st.focus.name === "share-grain" &&
    st.share &&
    st.share.grainId
  ) {
    const grain = st.grains[st.share.grainId];
    if (st.focus.params && typeof st.focus.params.viewId === "string") {
      const requested = st.focus.params.viewId;
      const view = requested && st.views ? st.views[requested] : null;
      if (
        !st.share.viewId &&
        view &&
        view.grainId === st.share.grainId &&
        !view.isRoot
      ) {
        st.share.viewId = requested;
      }
    }
    if (grain && !st.share.inited) {
      initShareDialogFromGrain(st.share, grain);
    }
    if (grain && !st.share.grantsLoaded && !st.share.grantsLoading) {
      void loadGrants(st.share.grainId);
    }
  }
  if (
    st.focus &&
    st.focus.name === "grain-settings" &&
    st.grainSettings &&
    st.grainSettings.grainId &&
    !st.grainSettings.loaded &&
    !st.grainSettings.loading
  ) {
    void loadCapabilities(st.grainSettings.grainId);
  }
  if (
    st.focus &&
    st.focus.name === "grain-settings" &&
    st.grainSettings &&
    st.grainSettings.grainId &&
    st.grainSettings.mailbox &&
    !st.grainSettings.mailbox.loaded &&
    !st.grainSettings.mailbox.loading
  ) {
    void loadMailbox(st.grainSettings.grainId);
  }
  if (
    st.focus &&
    st.focus.name === "grain-settings" &&
    st.grainSettings &&
    st.grainSettings.grainId &&
    st.grainSettings.standby &&
    !st.grainSettings.standby.loaded &&
    !st.grainSettings.standby.loading
  ) {
    void loadStandby(st.grainSettings.grainId);
  }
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
  // The root view shares the grain title (root view id == grain id).
  const rootView = st.views && st.views[msg.id];
  if (rootView && rootView.isRoot && grain) {
    rootView.title = grain.title;
  }
});

// EditViewTitle tracks a saved view's rename draft; ViewRenamed applies the
// server title in place without a snapshot reload (M17-18 R2/R4).
registerMessage("EditViewTitle", (st, msg) => {
  const view = st.views && st.views[msg.viewId];
  if (view) {
    view.renameInput = String(msg.value ?? "");
  }
});

registerMessage("ViewRenamed", (st, msg) => {
  const view = st.views && st.views[msg.viewId];
  const title = String(msg.title ?? "").trim();
  if (view) {
    const grain = st.grains && st.grains[view.grainId];
    const wasGrainTitle = !!(
      grain &&
      grain.title !== undefined &&
      view.title === grain.title
    );
    view.title = title;
    view.renameInput = "";
    if (grain && (view.isRoot || wasGrainTitle)) {
      grain.title = title;
    }
  }
  st.viewStatus = l10nText("grain.view_renamed", title);
});

registerMessage("ViewDropped", (st, msg) => {
  const view = st.views && st.views[msg.viewId];
  const title = view && view.title ? String(view.title) : "";
  if (st.views) {
    delete st.views[msg.viewId];
  }
  if (st.openGrains && st.openGrains[msg.viewId]) {
    closeGrainOn(st, msg.viewId);
  }
  st.viewStatus = l10nText("grain.view_dropped", title);
});

registerMessage("RenameView", (st, msg) => {
  void renameView(msg.viewId, msg.title);
});

registerMessage("DropView", (st, msg) => {
  void dropView(msg.viewId);
});

registerMessage("GrainTrashed", (st, msg) => {
  const grain = st.grains[msg.id];
  if (grain) {
    delete st.grains[msg.id];
    st.trashedGrains[msg.id] = grain;
  }
  // A trashed grain cannot be viewed: close its open tab (if any).
  if (st.openGrains && st.openGrains[msg.id]) {
    closeGrainOn(st, msg.id);
  } else if (
    st.focus &&
    st.focus.name === "grain" &&
    st.focus.params &&
    st.focus.params.id === msg.id
  ) {
    st.focus = { name: "grains", params: {} };
    st.focusedGrain = "";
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

// --- Apps page state and actions (M12-08) ----------------------------------
//
// The server owns grouping and manifest parsing (M12-07): the shell keeps the
// grouped app DTOs as returned by GET /shell/api/apps, the local action
// selection per app key and the inline uninstall refusal messages per package
// id. Visitors get a 403 from the list endpoint; that shows the visitor
// notice and is never retried.

function appByKey(key) {
  const apps = Array.isArray(state.apps) ? state.apps : [];
  return apps.find((app) => app && app.key === key) || null;
}

function appActionCount(app) {
  return app && Array.isArray(app.actions) ? app.actions.length : 0;
}

function clampAppAction(key, value) {
  const app = appByKey(key);
  const count = appActionCount(app);
  let idx = Number(value);
  if (!Number.isFinite(idx)) {
    idx = 0;
  }
  idx = Math.trunc(idx);
  if (idx < 0 || idx >= count) {
    idx = 0;
  }
  return idx;
}

export function isAdminSession(st = state) {
  return !!(st.session && (st.session.isAdmin || st.session.hasAdmin));
}

// loadApps fetches GET /shell/api/apps and replaces the grouped app list.
// A visitor's 403 is not an error: it shows the visitor notice and is not
// retried. Other failures append the server error and keep the current list.
export async function loadApps() {
  try {
    const data = await apiFetch("/shell/api/apps");
    dispatch({
      type: "AppsLoaded",
      apps: data ? data.apps : [],
      warnings: data ? data.warnings : [],
    });
    return true;
  } catch (err) {
    if (err && err.status === 403) {
      dispatch({ type: "AppsForbidden" });
      return false;
    }
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

export function editAppAction(key, index) {
  dispatch({ type: "EditAppAction", key, index });
}

export function toggleInstallGlobal(value) {
  dispatch({ type: "EditInstallGlobal", global: !!value });
}

// createGrainFromApp creates a grain from the newest installed package of an
// app using the action selected in its dropdown. It delegates to M12-05's
// createGrain, which merges the returned grain and navigates to it.
export async function createGrainFromApp(key) {
  const app = appByKey(key);
  if (!app || !Array.isArray(app.packages) || app.packages.length === 0) {
    return null;
  }
  const selection = clampAppAction(key, state.appAction ? state.appAction[key] : 0);
  return createGrain(app.packages[0].id, selection);
}

// installPackageFile uploads the raw File as the request body (no JSON
// wrapper, no arrayBuffer copy). `global` is sent only when the admin
// checkbox is on and the session is admin; `force` is not offered here. A
// success reloads the app list and clears the file input; a failure appends
// the error and leaves the current list in place.
export async function installPackageFile(file) {
  if (!file) {
    return null;
  }
  dispatch({ type: "InstallPackageStarted" });
  const global = !!state.installGlobal && isAdminSession(state);
  const path = "/shell/api/packages/install" + (global ? "?global=true" : "");
  try {
    const res = await apiFetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/octet-stream" },
      body: file,
    });
    dispatch({ type: "InstallPackageSucceeded", result: res });
    await loadApps();
    return res;
  } catch (err) {
    dispatch({ type: "InstallPackageFailed" });
    dispatch({ type: "AddError", error: err });
    return null;
  }
}

// uninstallPackage removes an installed package. A 200 with ok:false is an
// intentional refusal: its reason is shown inline on that package's card and
// the list is not refreshed. A success clears any inline error and reloads.
export async function uninstallPackage(id) {
  try {
    const res = await apiFetch(
      `/shell/api/packages/${encodeURIComponent(String(id))}/uninstall`,
      { method: "POST" }
    );
    if (!res || res.ok !== true) {
      const reason =
        res && typeof res.reason === "string" && res.reason !== ""
          ? res.reason
          : state.l10n.t("errors.uninstall_failed");
      dispatch({ type: "UninstallPackageFailed", id, reason });
      return false;
    }
    dispatch({ type: "PackageUninstalled", id });
    await loadApps();
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

registerMessage("AppsLoaded", (st, msg) => {
  st.apps = Array.isArray(msg.apps) ? msg.apps : [];
  st.appWarnings = Array.isArray(msg.warnings) ? msg.warnings : [];
  st.appsLoaded = true;
  st.appsForbidden = false;
  const actions = {};
  const pkgIDs = new Set();
  for (const app of st.apps) {
    if (!app || typeof app.key !== "string" || app.key === "") {
      continue;
    }
    const count = appActionCount(app);
    let selected = Number(st.appAction ? st.appAction[app.key] : 0);
    if (!Number.isFinite(selected)) {
      selected = 0;
    }
    selected = Math.trunc(selected);
    if (selected < 0 || selected >= count) {
      selected = 0;
    }
    actions[app.key] = selected;
    for (const pkg of app.packages || []) {
      if (pkg && typeof pkg.id === "string" && pkg.id !== "") {
        pkgIDs.add(pkg.id);
      }
    }
  }
  // Selections for apps that disappeared are dropped by replacing the map;
  // inline refusal texts for packages no longer listed are cleared too.
  st.appAction = actions;
  const errors = {};
  for (const [id, reason] of Object.entries(st.packageErrors || {})) {
    if (pkgIDs.has(id)) {
      errors[id] = reason;
    }
  }
  st.packageErrors = errors;
});

registerMessage("AppsForbidden", (st) => {
  st.appsLoaded = true;
  st.appsForbidden = true;
  st.apps = [];
  st.appWarnings = [];
  st.appAction = {};
  st.packageErrors = {};
});

registerMessage("EditAppAction", (st, msg) => {
  if (!msg.key) {
    return;
  }
  st.appAction[msg.key] = clampAppAction(msg.key, msg.index);
});

registerMessage("EditInstallGlobal", (st, msg) => {
  st.installGlobal = !!msg.global;
});

registerMessage("InstallPackageStarted", (st) => {
  st.installing = true;
});

registerMessage("InstallPackageSucceeded", (st) => {
  st.installing = false;
  st.appsUploadReset = (st.appsUploadReset || 0) + 1;
});

registerMessage("InstallPackageFailed", (st) => {
  st.installing = false;
});

registerMessage("UninstallPackageFailed", (st, msg) => {
  if (!msg.id) {
    return;
  }
  st.packageErrors[msg.id] = String(msg.reason ?? "");
});

registerMessage("PackageUninstalled", (st, msg) => {
  delete st.packageErrors[msg.id];
});

// --- Activity feed and ongoing notifications (M12-15) ----------------------
//
// One poll chain per user session refreshes the activity page, the unread
// badge and the ongoing-notification strip together. A generation counter
// drops replies that arrive after a re-bootstrap/logout, setTimeout schedules
// the next tick only after the current one settles (never overlapping), and
// the merge rules mirror the wasm shell's ActivityResult exactly.

export const ACTIVITY_POLL_MS = 30000;
export const ACTIVITY_FEED_CAP = 200;

let activityGenerationSeq = 0;

function activityCursor(value) {
  const n = Number(value);
  if (!Number.isFinite(n) || n < 0) {
    return 0;
  }
  return Math.trunc(n);
}

function normalizeActivityEntry(raw) {
  if (!raw || typeof raw !== "object") {
    return null;
  }
  return {
    id: activityCursor(raw.id),
    grainId: String(raw.grainId ?? ""),
    grainTitle: String(raw.grainTitle ?? ""),
    path: String(raw.path ?? ""),
    threadPath: String(raw.threadPath ?? ""),
    typeId: activityCursor(raw.typeId),
    title: String(raw.title ?? ""),
    body: String(raw.body ?? ""),
    created: activityCursor(raw.created),
    read: !!raw.read,
  };
}

function normalizeActivityEvents(events) {
  if (!Array.isArray(events)) {
    return [];
  }
  const out = [];
  for (const raw of events) {
    const entry = normalizeActivityEntry(raw);
    if (entry) {
      out.push(entry);
    }
  }
  return out;
}

function normalizeNotifications(list) {
  if (!Array.isArray(list)) {
    return [];
  }
  const out = [];
  for (const raw of list) {
    if (!raw || typeof raw !== "object") {
      continue;
    }
    out.push({
      id: String(raw.id ?? ""),
      grainId: String(raw.grainId ?? ""),
      grainTitle: String(raw.grainTitle ?? ""),
      caption: String(raw.caption ?? ""),
      created: activityCursor(raw.created),
    });
  }
  return out;
}

function resetActivityDataOn(st) {
  st.activityFeed = [];
  st.activityLoaded = false;
  st.activityNext = 0;
  st.unreadActivity = 0;
  st.ongoingNotifications = [];
}

// startActivityPoll starts the single poll chain for a user session. A chain
// already running is left alone, so repeated BootstrapLoaded messages (or
// navigating to #/activity) never start a second one.
export function startActivityPoll() {
  if (!hasUserSession() || state.activityPolling) {
    return false;
  }
  activityGenerationSeq += 1;
  state.activityGeneration = activityGenerationSeq;
  state.activityPolling = true;
  state.activityInFlight = false;
  resetActivityDataOn(state);
  void pollActivity(0);
  return true;
}

// stopActivityPoll invalidates any in-flight tick and clears the feed so a
// visitor never sees a previous user's activity.
export function stopActivityPoll() {
  activityGenerationSeq += 1;
  state.activityGeneration = activityGenerationSeq;
  state.activityPolling = false;
  state.activityInFlight = false;
  resetActivityDataOn(state);
}

// pollActivity performs one tick: it fetches the activity page for `since`
// and the ongoing notifications in parallel. A failed activity request appends
// an error and keeps the cursor; a failed notifications request keeps the
// previous strip. The next tick is scheduled 30 s after this one completes.
export async function pollActivity(since = 0) {
  if (!hasUserSession() || state.activityInFlight) {
    return false;
  }
  const generation = state.activityGeneration;
  const cursor = activityCursor(since);
  state.activityInFlight = true;
  try {
    const [activity, notifications, standby] = await Promise.allSettled([
      apiFetch(
        `/shell/api/activity?since=${encodeURIComponent(String(cursor))}`
      ),
      apiFetch("/shell/api/notifications"),
      apiFetch("/shell/api/standby"),
    ]);
    if (generation !== state.activityGeneration) {
      return false;
    }
    if (activity.status === "fulfilled") {
      const data =
        activity.value && typeof activity.value === "object"
          ? activity.value
          : {};
      dispatch({
        type: "ActivityResult",
        since: cursor,
        events: data.events,
        next: data.next,
        unread: data.unread,
      });
    } else {
      dispatch({ type: "AddError", error: activity.reason });
    }
    if (notifications.status === "fulfilled") {
      const data =
        notifications.value && typeof notifications.value === "object"
          ? notifications.value
          : {};
      dispatch({
        type: "NotificationsFetched",
        notifications: data.notifications,
      });
    }
    if (standby.status === "fulfilled") {
      const data =
        standby.value && typeof standby.value === "object"
          ? standby.value
          : {};
      dispatch({ type: "GrainsStandbyUpdated", grains: data.grains });
    }
    return activity.status === "fulfilled";
  } finally {
    if (generation === state.activityGeneration) {
      state.activityInFlight = false;
      if (state.activityPolling && hasUserSession()) {
        const next = activityCursor(state.activityNext);
        const schedule = globalThis.setTimeout;
        if (typeof schedule === "function") {
          schedule(() => {
            if (generation !== state.activityGeneration) {
              return;
            }
            void pollActivity(next);
          }, ACTIVITY_POLL_MS);
        }
      }
    }
  }
}

// markActivityRead marks one feed entry read on the server. The reply carries
// the server's recomputed unread count, which becomes the badge value.
export async function markActivityRead(id) {
  const raw = Number(id);
  if (!Number.isFinite(raw) || raw < 0) {
    return false;
  }
  const entryId = Math.trunc(raw);
  try {
    const res = await apiFetch("/shell/api/activity/read", {
      method: "POST",
      body: { ids: [entryId] },
    });
    const unread = res && typeof res.unread === "number" ? res.unread : -1;
    dispatch({ type: "ActivityRead", id: entryId, unread });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
}

// dismissNotification removes one strip entry only after the server call
// succeeds; a failure keeps the entry and appends the error.
export async function dismissNotification(id) {
  const target = String(id ?? "");
  if (target === "") {
    return false;
  }
  try {
    await apiFetch(
      `/shell/api/notifications/${encodeURIComponent(target)}/dismiss`,
      { method: "POST" }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: err });
    return false;
  }
  dispatch({ type: "NotificationDismissed", id: target });
  return true;
}

registerMessage("ActivityResult", (st, msg) => {
  const events = normalizeActivityEvents(msg.events);
  if (activityCursor(msg.since) === 0) {
    st.activityFeed = events;
  } else {
    const seen = new Set();
    const merged = [];
    const existing = Array.isArray(st.activityFeed) ? st.activityFeed : [];
    for (const entry of events.concat(existing)) {
      if (!entry || seen.has(entry.id)) {
        continue;
      }
      seen.add(entry.id);
      merged.push(entry);
    }
    st.activityFeed = merged.slice(0, ACTIVITY_FEED_CAP);
  }
  st.activityLoaded = true;
  st.activityNext = activityCursor(msg.next);
  if (typeof msg.unread === "number" && msg.unread >= 0) {
    st.unreadActivity = msg.unread;
  }
});

registerMessage("NotificationsFetched", (st, msg) => {
  st.ongoingNotifications = normalizeNotifications(msg.notifications);
});

registerMessage("ActivityRead", (st, msg) => {
  const id = activityCursor(msg.id);
  const feed = Array.isArray(st.activityFeed) ? st.activityFeed : [];
  for (const entry of feed) {
    if (entry && entry.id === id) {
      entry.read = true;
      break;
    }
  }
  if (typeof msg.unread === "number" && msg.unread >= 0) {
    st.unreadActivity = msg.unread;
  }
});

registerMessage("NotificationDismissed", (st, msg) => {
  const id = String(msg.id ?? "");
  const list = Array.isArray(st.ongoingNotifications)
    ? st.ongoingNotifications
    : [];
  st.ongoingNotifications = list.filter(
    (n) => !n || String(n.id ?? "") !== id
  );
});

// --- Active sessions and account profile (M12-19a) -------------------------
//
// Both pages use the existing root-host JSON routes (/account/sessions,
// /account/profile, /account/avatar) with same-origin credentials. They are
// user-only: guests get the visitor notice in the view and these actions
// refuse without making a request. Profile save errors carry the server's
// specific validation message inline; a transport failure or a non-JSON error
// body falls back to the localized request-failed text.

// hasUserSession reports whether the state represents a signed-in user.
export function hasUserSession(st = state) {
  return !!(st.session && st.session.hasUser);
}

function accountRequestErrorText(err) {
  if (
    err &&
    err.body &&
    typeof err.body.error === "string" &&
    err.body.error !== ""
  ) {
    return err.body.error;
  }
  return l10nText("errors.request_failed");
}

function emptyAccountProfile() {
  return {
    displayName: "",
    handle: "",
    pronouns: "",
    avatarUrl: "",
    emailNotifications: false,
  };
}

function normalizeAccountProfile(raw, fallback) {
  const base = fallback || emptyAccountProfile();
  const src = raw && typeof raw === "object" ? raw : {};
  return {
    displayName:
      typeof src.displayName === "string" ? src.displayName : base.displayName,
    handle: typeof src.handle === "string" ? src.handle : base.handle,
    pronouns:
      typeof src.pronouns === "string" ? src.pronouns : base.pronouns,
    avatarUrl:
      typeof src.avatarUrl === "string" ? src.avatarUrl : base.avatarUrl,
    emailNotifications:
      typeof src.emailNotifications === "boolean"
        ? src.emailNotifications
        : !!base.emailNotifications,
  };
}

// resetAccountSessions clears the sessions page (used by tests, visitor
// gating, and a fresh load).
export function resetAccountSessions(st = state) {
  st.accountSessions = [];
  st.accountSessionsLoaded = false;
  st.accountSessionsError = "";
}

// resetAccountProfile clears the profile page so a visitor never sees a
// previous user's fields.
export function resetAccountProfile(st = state) {
  st.accountProfile = emptyAccountProfile();
  st.accountProfileLoaded = false;
  st.accountProfileError = "";
  st.accountProfileSaved = false;
}

function normalizeSessionRow(raw) {
  const s = raw && typeof raw === "object" ? raw : {};
  return {
    id: String(s.id ?? ""),
    idPrefix: String(s.idPrefix ?? ""),
    current: !!s.current,
    createdAt: String(s.createdAt ?? ""),
    lastSeenAt: String(s.lastSeenAt ?? ""),
    userAgent: String(s.userAgent ?? ""),
    remoteAddr: String(s.remoteAddr ?? ""),
  };
}

export async function loadAccountSessions() {
  if (!hasUserSession()) {
    resetAccountSessions();
    return false;
  }
  try {
    const data = await apiFetch("/account/sessions");
    if (!data || !Array.isArray(data.sessions)) {
      dispatch({
        type: "AccountSessionsLoadFailed",
        error: l10nText("errors.session_list_read"),
      });
      return false;
    }
    dispatch({
      type: "AccountSessionsLoaded",
      sessions: data.sessions.map(normalizeSessionRow),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AccountSessionsLoadFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function revokeAccountSession(id) {
  const target = String(id ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  try {
    const res = await apiFetch(
      `/account/sessions/${encodeURIComponent(target)}/revoke`,
      { method: "POST" }
    );
    dispatch({
      type: "AccountSessionRevoked",
      id: target,
      current: !!(res && res.current),
    });
    return true;
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
}

export async function revokeAllAccountSessions() {
  if (!hasUserSession()) {
    return false;
  }
  try {
    await apiFetch("/account/sessions/revoke-all", { method: "POST" });
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadAccountSessions();
  return true;
}

export async function loadAccountProfile() {
  if (!hasUserSession()) {
    resetAccountProfile();
    return false;
  }
  try {
    const data = await apiFetch("/account/profile");
    if (!data || typeof data !== "object") {
      dispatch({
        type: "AccountProfileLoadFailed",
        error: l10nText("errors.profile_read"),
      });
      return false;
    }
    dispatch({
      type: "AccountProfileLoaded",
      profile: normalizeAccountProfile(data),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AccountProfileLoadFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

// saveAccountProfile posts the whole profile form as JSON. The server returns
// the saved profile; the follow-up GET refreshes any server-normalised value.
export async function saveAccountProfile() {
  if (!hasUserSession()) {
    return false;
  }
  const p = state.accountProfile || emptyAccountProfile();
  const body = {
    displayName: String(p.displayName ?? ""),
    handle: String(p.handle ?? ""),
    pronouns: String(p.pronouns ?? ""),
    avatarUrl: String(p.avatarUrl ?? ""),
    emailNotifications: !!p.emailNotifications,
  };
  try {
    const res = await apiFetch("/account/profile", { method: "POST", body });
    if (!res || typeof res !== "object") {
      dispatch({
        type: "AccountProfileFailed",
        error: l10nText("errors.profile_save"),
      });
      return false;
    }
    dispatch({
      type: "AccountProfileSaved",
      profile: normalizeAccountProfile(res, p),
    });
    await loadAccountProfile();
    return true;
  } catch (err) {
    dispatch({
      type: "AccountProfileFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

// uploadAvatar sends the selected file as multipart form field `image`. The
// Content-Type header is deliberately left unset so the browser adds the
// multipart boundary itself.
export async function uploadAvatar(file) {
  if (!file || !hasUserSession()) {
    return false;
  }
  const form = new FormData();
  form.append("image", file);
  try {
    await apiFetch("/account/avatar", { method: "POST", body: form });
  } catch (err) {
    dispatch({
      type: "AccountProfileFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
  dispatch({ type: "AvatarUploaded" });
  return true;
}

// --- Guest conversion and merge (M17-21) -----------------------------------
//
// The guest CTA records a conversion intent before opening the login form.
// After a login carries the guest through, #/account/convert previews the
// move with GET /account/conversion and confirms or cancels with the matching
// POSTs. Confirm reloads the shell into the target account; cancel and a
// missing/expired preview navigate home.

export function resetAccountConversion(st = state) {
  st.accountConversion = initialAccountConversion();
  st.accountConversionError = "";
}

function normalizeConversionCounts(raw) {
  const src = raw && typeof raw === "object" ? raw : {};
  const count = (value) => {
    const n = Number(value);
    return Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0;
  };
  return {
    grains: count(src.grains),
    keyringEntries: count(src.keyringEntries),
    grants: count(src.grants),
    orgMembers: count(src.orgMembers),
    packages: count(src.packages),
    apiTokens: count(src.apiTokens),
    activity: count(src.activity),
    ongoingNotifications: count(src.ongoingNotifications),
    publishedSites: count(src.publishedSites),
    transfers: count(src.transfers),
  };
}

function normalizeConversionConflict(raw) {
  const src = raw && typeof raw === "object" ? raw : {};
  const kinds = Array.isArray(src.kinds)
    ? src.kinds.map((kind) => String(kind ?? "")).filter((kind) => kind !== "")
    : [];
  return {
    grainId: String(src.grainId ?? ""),
    title: String(src.title ?? ""),
    kinds,
  };
}

function reloadToRoot() {
  const loc =
    globalThis.location ||
    (globalThis.window && globalThis.window.location) ||
    null;
  if (loc && typeof loc.assign === "function") {
    loc.assign("/");
  }
}

function navigateHome() {
  navigate("#/");
  if (typeof globalThis.location === "undefined") {
    // Node tests have no location to update; navigate directly.
    dispatch({ type: "Navigate", hash: "#/" });
  }
}

export async function startGuestConversion() {
  try {
    await apiFetch("/account/convert-intent", { method: "POST" });
    dispatch({ type: "ShowLogin" });
    return true;
  } catch (err) {
    dispatch({
      type: "GuestConversionFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function loadAccountConversion() {
  try {
    const data = await apiFetch("/account/conversion");
    const src = data && typeof data === "object" ? data : {};
    dispatch({
      type: "ConversionPreviewLoaded",
      mode: src.mode === "merge" ? "merge" : "convert",
      counts: normalizeConversionCounts(src.counts),
      conflicts: Array.isArray(src.conflicts)
        ? src.conflicts.map(normalizeConversionConflict)
        : [],
    });
    return true;
  } catch (err) {
    const notFound = !!(err && err.status === 404);
    dispatch({
      type: "ConversionPreviewFailed",
      notFound,
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function confirmGuestConversion() {
  try {
    await apiFetch("/account/conversion/confirm", { method: "POST" });
    dispatch({ type: "ConversionConfirmed" });
    return true;
  } catch (err) {
    dispatch({
      type: "ConversionFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function cancelGuestConversion() {
  try {
    await apiFetch("/account/conversion/cancel", { method: "POST" });
  } catch (err) {
    dispatch({
      type: "ConversionFailed",
      error: accountRequestErrorText(err),
    });
    return false;
  }
  resetAccountConversion();
  navigateHome();
  return true;
}

registerMessage("StartGuestConversion", () => {
  void startGuestConversion();
});

registerMessage("GuestConversionFailed", (st, msg) => {
  if (msg.error) {
    appendError(msg.error);
  }
});

registerMessage("ConversionPreviewLoaded", (st, msg) => {
  st.accountConversion = {
    loaded: true,
    mode: msg.mode === "merge" ? "merge" : "convert",
    counts: normalizeConversionCounts(msg.counts),
    conflicts: Array.isArray(msg.conflicts) ? msg.conflicts : [],
  };
  st.accountConversionError = "";
});

registerMessage("ConversionPreviewFailed", (st, msg) => {
  resetAccountConversion(st);
  if (msg.notFound) {
    navigateHome();
    return;
  }
  st.accountConversionError = String(msg.error ?? "");
});

registerMessage("ConversionConfirmed", (st) => {
  resetAccountConversion(st);
  reloadToRoot();
});

registerMessage("ConversionFailed", (st, msg) => {
  if (msg.error) {
    appendError(msg.error);
  }
});

registerMessage("AccountSessionsLoaded", (st, msg) => {
  st.accountSessions = Array.isArray(msg.sessions) ? msg.sessions : [];
  st.accountSessionsLoaded = true;
  st.accountSessionsError = "";
});

registerMessage("AccountSessionsLoadFailed", (st, msg) => {
  st.accountSessions = [];
  st.accountSessionsLoaded = false;
  st.accountSessionsError = String(msg.error ?? "");
});

registerMessage("AccountSessionRevoked", (st, msg) => {
  if (msg.current) {
    // The server expired the cookie in the same response; reload so the shell
    // comes back without a session and shows the login form.
    const loc = globalThis.location;
    if (loc && typeof loc.reload === "function") {
      loc.reload();
    }
    return;
  }
  const list = Array.isArray(st.accountSessions) ? st.accountSessions : [];
  st.accountSessions = list.filter((sess) => !sess || sess.id !== msg.id);
  void loadAccountSessions();
});

registerMessage("AccountProfileLoaded", (st, msg) => {
  st.accountProfile = normalizeAccountProfile(msg.profile);
  st.accountProfileLoaded = true;
  st.accountProfileError = "";
});

registerMessage("AccountProfileLoadFailed", (st, msg) => {
  st.accountProfileError = String(msg.error ?? "");
});

registerMessage("EditAccountProfileField", (st, msg) => {
  const profile = st.accountProfile || emptyAccountProfile();
  st.accountProfile = profile;
  switch (String(msg.field ?? "")) {
    case "displayName":
      profile.displayName = String(msg.value ?? "");
      break;
    case "handle":
      profile.handle = String(msg.value ?? "");
      break;
    case "pronouns":
      profile.pronouns = String(msg.value ?? "");
      break;
    case "emailNotifications":
      profile.emailNotifications = !!msg.value;
      break;
    default:
      return;
  }
  st.accountProfileSaved = false;
  st.accountProfileError = "";
});

registerMessage("AccountProfileSaved", (st, msg) => {
  st.accountProfile = normalizeAccountProfile(msg.profile, st.accountProfile);
  st.accountProfileLoaded = true;
  st.accountProfileSaved = true;
  st.accountProfileError = "";
});

registerMessage("AccountProfileFailed", (st, msg) => {
  st.accountProfileError = String(msg.error ?? "");
  st.accountProfileSaved = false;
});

registerMessage("AvatarUploaded", (st) => {
  // The avatar URL is stable (Cache-Control max-age=3600), so bumping the
  // version is what makes the browser refetch the new bytes.
  st.avatarVersion = (Number(st.avatarVersion) || 0) + 1;
  void loadAccountProfile();
});

// --- Published sites and API tokens pages (M12-19b) ------------------------
//
// Both pages use the existing root-host JSON routes (/account/published-sites,
// /account/api-tokens) with same-origin credentials and are user-only: guests
// get the visitor notice in the view and these actions refuse without making a
// request. Published sites keep a per-grain allow-scripts checkbox map locally;
// the API token form keeps its fields in state so route cleanup and create
// validation can clear the show-once token.

function emptyPublishedSites(st = state) {
  st.publishedSites = [];
  st.publishedOwnedGrains = [];
  st.publishedSitesLoaded = false;
  st.publishedAllowScripts = {};
}

export function resetPublishedSites(st = state) {
  emptyPublishedSites(st);
}

export function resetAPITokens(st = state) {
  st.apiTokens = [];
  st.apiTokensLoaded = false;
  st.apiTokenLabel = "";
  st.apiTokenGrainId = "";
  st.apiTokenExpiryDays = "";
  st.apiTokenDelivery = "";
  st.apiTokenPermissions = [];
  st.apiTokenError = "";
  st.apiTokenShown = "";
}

function normalizePublishedSite(raw) {
  const s = raw && typeof raw === "object" ? raw : {};
  return {
    publicId: String(s.publicId ?? ""),
    grainId: String(s.grainId ?? ""),
    grainTitle: String(s.grainTitle ?? ""),
    url: String(s.url ?? ""),
    published: !!s.published,
    allowScripts: !!s.allowScripts,
  };
}

function normalizePublishedGrain(raw) {
  const g = raw && typeof raw === "object" ? raw : {};
  return { id: String(g.id ?? ""), title: String(g.title ?? "") };
}

function normalizeAPIToken(raw) {
  const t = raw && typeof raw === "object" ? raw : {};
  return {
    id: String(t.id ?? ""),
    hashPrefix: String(t.hashPrefix ?? ""),
    label: String(t.label ?? ""),
    grainId: String(t.grainId ?? ""),
    grainTitle: String(t.grainTitle ?? ""),
    accountWide: !!t.accountWide,
    delivery: String(t.delivery ?? ""),
    permissions: Array.isArray(t.permissions) ? t.permissions.map(Boolean) : [],
    createdAt: String(t.createdAt ?? ""),
    expiresAt:
      t.expiresAt === null || t.expiresAt === undefined
        ? ""
        : String(t.expiresAt),
    lastUsedAt:
      t.lastUsedAt === null || t.lastUsedAt === undefined
        ? ""
        : String(t.lastUsedAt),
  };
}

export async function loadPublishedSites() {
  if (!hasUserSession()) {
    resetPublishedSites();
    return false;
  }
  try {
    const data = await apiFetch("/account/published-sites");
    if (
      !data ||
      typeof data !== "object" ||
      !Array.isArray(data.sites) ||
      !Array.isArray(data.grains)
    ) {
      dispatch({
        type: "AddError",
        error: l10nText("errors.published_read"),
      });
      return false;
    }
    dispatch({
      type: "PublishedSitesLoaded",
      sites: data.sites.map(normalizePublishedSite),
      grains: data.grains.map(normalizePublishedGrain),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AddError",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function publishSite(grainId, allowScripts) {
  const target = String(grainId ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  try {
    await apiFetch("/account/published-sites/publish", {
      method: "POST",
      body: { grainId: target, allowScripts: !!allowScripts },
    });
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadPublishedSites();
  return true;
}

export async function unpublishSite(publicId) {
  const target = String(publicId ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  try {
    await apiFetch(
      `/account/published-sites/${encodeURIComponent(target)}/unpublish`,
      { method: "POST" }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadPublishedSites();
  return true;
}

export async function loadAPITokens() {
  if (!hasUserSession()) {
    resetAPITokens();
    return false;
  }
  try {
    const data = await apiFetch("/account/api-tokens");
    if (!data || typeof data !== "object" || !Array.isArray(data.tokens)) {
      dispatch({
        type: "AddError",
        error: l10nText("errors.apitokens_read"),
      });
      return false;
    }
    dispatch({
      type: "APITokensLoaded",
      tokens: data.tokens.map(normalizeAPIToken),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AddError",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

// createAPIToken mirrors CreateAPIToken: trim label, parse a non-empty expiry
// as a base-10 integer (invalid or negative is an inline error without a
// request; 0 omits expiresInDays), default delivery to host, and only send
// grainId + permissions when a grain is selected.
export async function createAPIToken() {
  if (!hasUserSession()) {
    return false;
  }
  const body = { label: String(state.apiTokenLabel ?? "").trim() };
  const grainId = String(state.apiTokenGrainId ?? "");
  if (grainId !== "") {
    body.grainId = grainId;
    body.permissions = Array.isArray(state.apiTokenPermissions)
      ? state.apiTokenPermissions.map(Boolean)
      : [];
  }
  body.delivery = String(state.apiTokenDelivery ?? "") || "host";
  const daysText = String(state.apiTokenExpiryDays ?? "").trim();
  if (daysText !== "") {
    if (!/^[+-]?\d+$/.test(daysText)) {
      dispatch({
        type: "APITokenErrorSet",
        error: l10nText("apitokens.expiry_invalid"),
      });
      return false;
    }
    const days = Number(daysText);
    if (!Number.isSafeInteger(days) || days < 0) {
      dispatch({
        type: "APITokenErrorSet",
        error: l10nText("apitokens.expiry_invalid"),
      });
      return false;
    }
    if (days > 0) {
      body.expiresInDays = days;
    }
  }
  let res;
  try {
    res = await apiFetch("/account/api-tokens", { method: "POST", body });
  } catch (err) {
    dispatch({
      type: "APITokenFailed",
      reason: accountRequestErrorText(err),
    });
    return false;
  }
  if (!res || typeof res.token !== "string" || res.token === "") {
    dispatch({
      type: "APITokenFailed",
      reason: l10nText("errors.apitokens_read_new"),
    });
    return false;
  }
  dispatch({ type: "APITokenCreated", token: res.token });
  return true;
}

export async function revokeAPIToken(id) {
  const target = String(id ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  try {
    await apiFetch(
      `/account/api-tokens/${encodeURIComponent(target)}/revoke`,
      { method: "POST" }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadAPITokens();
  return true;
}

// ---------------------------------------------------------------------------
// Grain transfers page (M17-09). The server returns per-grain statuses and the
// live transfer policy; the shell never infers state from timing. A token is
// only ever held in transferShown (the once-only creation response) and is
// never read back from history.

export const TRANSFER_POLL_MS = 2000;

let transferPollGeneration = 0;

function normalizeTransferGrain(raw) {
  const g = raw && typeof raw === "object" ? raw : {};
  return {
    grainId: String(g.grainId ?? ""),
    title: String(g.title ?? ""),
    appId: String(g.appId ?? ""),
    appVersion: Number(g.appVersion) || 0,
    packageId: String(g.packageId ?? ""),
    size: Number(g.size) || 0,
    lastUsed: Number(g.lastUsed) || 0,
    status: String(g.status ?? ""),
    reason: String(g.reason ?? ""),
    localGrainId: String(g.localGrainId ?? ""),
  };
}

function normalizeTransfer(raw) {
  const tr = raw && typeof raw === "object" ? raw : {};
  return {
    id: String(tr.id ?? ""),
    direction: String(tr.direction ?? ""),
    status: String(tr.status ?? ""),
    source: String(tr.source ?? ""),
    destination: String(tr.destination ?? ""),
    createdAt: String(tr.createdAt ?? ""),
    expiresAt: String(tr.expiresAt ?? ""),
    completedAt: String(tr.completedAt ?? ""),
    cancelledAt: String(tr.cancelledAt ?? ""),
    error: String(tr.error ?? ""),
    grains: Array.isArray(tr.grains)
      ? tr.grains.map(normalizeTransferGrain)
      : [],
  };
}

function normalizeTransferPolicy(raw) {
  const p = raw && typeof raw === "object" ? raw : {};
  return {
    enabled: p.enabled !== false,
    offline: !!p.offline,
    maxActive: Number(p.maxActive) > 0 ? Number(p.maxActive) : 1,
    allowPrivate: !!p.allowPrivate,
  };
}

export function resetTransfers(st = state) {
  transferPollGeneration += 1;
  st.transfers = [];
  st.transfersLoaded = false;
  st.transfersError = "";
  st.transfersPolicy = {
    enabled: true,
    offline: false,
    maxActive: 1,
    allowPrivate: false,
  };
  st.transferOwnedGrains = [];
  st.transferOwnedGrainsLoaded = false;
  st.transferOutgoingBusy = false;
  st.transferSelectedGrains = {};
  st.transferDestination = "";
  st.transferShown = null;
  st.transferIncomingSource = "";
  st.transferIncomingToken = "";
  st.transferIncomingPreview = [];
  st.transferIncomingPreviewed = false;
  st.transferIncomingSelected = {};
  st.transferIncomingError = "";
  st.transferIncomingBusy = false;
  st.transferPolling = false;
}

export function transferIsActive(tr) {
  if (!tr || typeof tr !== "object") {
    return false;
  }
  if (tr.direction === "outgoing") {
    return tr.status === "active";
  }
  if (tr.status === "pending" || tr.status === "running") {
    return true;
  }
  return (Array.isArray(tr.grains) ? tr.grains : []).some(
    (g) =>
      g &&
      (g.status === "pending" ||
        g.status === "downloading" ||
        g.status === "restoring")
  );
}

// maybeScheduleTransferPoll keeps the page's per-grain progress fresh while
// any incoming transfer still has work left. The timer is unref'd so Node tests
// never hang on it, and a generation counter invalidates stale chains after a
// logout or reset.
export function maybeScheduleTransferPoll(st = state) {
  if (!hasUserSession(st)) {
    st.transferPolling = false;
    return;
  }
  const active = (Array.isArray(st.transfers) ? st.transfers : []).some(
    transferIsActive
  );
  if (!active) {
    st.transferPolling = false;
    return;
  }
  if (st.transferPolling) {
    return;
  }
  st.transferPolling = true;
  const generation = ++transferPollGeneration;
  const scheduleNext = () => {
    const timer = setTimeout(tick, TRANSFER_POLL_MS);
    if (timer && typeof timer.unref === "function") {
      timer.unref();
    }
  };
  const tick = async () => {
    if (generation !== transferPollGeneration || !hasUserSession()) {
      if (generation === transferPollGeneration) {
        state.transferPolling = false;
      }
      return;
    }
    if (
      !(Array.isArray(state.transfers) ? state.transfers : []).some(
        transferIsActive
      )
    ) {
      state.transferPolling = false;
      return;
    }
    await loadTransfers();
    if (generation !== transferPollGeneration) {
      return;
    }
    if (
      (Array.isArray(state.transfers) ? state.transfers : []).some(
        transferIsActive
      )
    ) {
      scheduleNext();
    } else {
      state.transferPolling = false;
    }
  };
  scheduleNext();
}

export async function loadTransfers() {
  if (!hasUserSession()) {
    resetTransfers();
    return false;
  }
  try {
    const data = await apiFetch("/transfers");
    if (!data || typeof data !== "object" || !Array.isArray(data.transfers)) {
      dispatch({ type: "AddError", error: l10nText("errors.transfers_read") });
      return false;
    }
    dispatch({
      type: "TransfersLoaded",
      transfers: data.transfers.map(normalizeTransfer),
      policy: normalizeTransferPolicy(data),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AddError",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

export async function loadTransferOwnedGrains() {
  if (!hasUserSession()) {
    return false;
  }
  if (!state.transfersPolicy || !state.transfersPolicy.enabled) {
    dispatch({ type: "TransferOwnedGrainsLoaded", grains: [] });
    return true;
  }
  try {
    const data = await apiFetch("/transfers/outgoing/grains");
    if (!data || typeof data !== "object" || !Array.isArray(data.grains)) {
      dispatch({
        type: "AddError",
        error: l10nText("errors.transfers_grains"),
      });
      return false;
    }
    dispatch({
      type: "TransferOwnedGrainsLoaded",
      grains: data.grains.map((raw) => {
        const g = raw && typeof raw === "object" ? raw : {};
        return {
          id: String(g.id ?? ""),
          title: String(g.title ?? ""),
          appId: String(g.appId ?? ""),
          appVersion: Number(g.appVersion) || 0,
          packageId: String(g.packageId ?? ""),
          size: Number(g.size) || 0,
        };
      }),
    });
    return true;
  } catch (err) {
    dispatch({
      type: "AddError",
      error: accountRequestErrorText(err),
    });
    return false;
  }
}

// loadTransfersPage loads the history/policy and, when allowed, the outgoing
// grain picker.
export async function loadTransfersPage() {
  if (!hasUserSession()) {
    resetTransfers();
    return false;
  }
  const ok = await loadTransfers();
  await loadTransferOwnedGrains();
  return ok;
}

export async function createOutgoingTransfer() {
  if (!hasUserSession() || !state.transfersPolicy.enabled) {
    return false;
  }
  const body = {};
  const destination = String(state.transferDestination ?? "").trim();
  if (destination !== "") {
    body.destination = destination;
  }
  const selected = Object.keys(state.transferSelectedGrains || {}).filter(
    (id) => state.transferSelectedGrains[id]
  );
  if (selected.length > 0) {
    body.grainIds = selected;
  }
  dispatch({ type: "TransferOutgoingBusy", busy: true });
  let res;
  try {
    res = await apiFetch("/transfers/outgoing", { method: "POST", body });
  } catch (err) {
    dispatch({ type: "TransferOutgoingBusy", busy: false });
    dispatch({
      type: "AddError",
      error: accountRequestErrorText(err),
    });
    return false;
  }
  if (!res || typeof res.token !== "string" || res.token === "") {
    dispatch({ type: "TransferOutgoingBusy", busy: false });
    dispatch({
      type: "AddError",
      error: l10nText("errors.transfers_read"),
    });
    return false;
  }
  dispatch({
    type: "TransferOutgoingCreated",
    shown: {
      id: String(res.id ?? ""),
      token: res.token,
      listUrl: String(res.listUrl ?? ""),
      backupUrl: String(res.backupUrl ?? ""),
      expiresAt: String(res.expiresAt ?? ""),
      destination,
    },
  });
  return true;
}

export async function previewTransferIncoming() {
  if (!hasUserSession() || !state.transfersPolicy.enabled) {
    return false;
  }
  const source = String(state.transferIncomingSource ?? "").trim();
  const token = String(state.transferIncomingToken ?? "").trim();
  if (source === "") {
    dispatch({
      type: "TransferIncomingErrorSet",
      error: l10nText("transfers.invalid_source"),
    });
    return false;
  }
  if (!/^[0-9a-f]{64}$/.test(token)) {
    dispatch({
      type: "TransferIncomingErrorSet",
      error: l10nText("transfers.invalid_token"),
    });
    return false;
  }
  dispatch({ type: "TransferIncomingBusy", busy: true });
  let res;
  try {
    res = await apiFetch("/transfers/incoming", {
      method: "POST",
      body: { source, token },
    });
  } catch (err) {
    dispatch({ type: "TransferIncomingBusy", busy: false });
    dispatch({
      type: "TransferIncomingErrorSet",
      error: accountRequestErrorText(err),
    });
    return false;
  }
  if (!res || !Array.isArray(res.grains)) {
    dispatch({ type: "TransferIncomingBusy", busy: false });
    dispatch({
      type: "TransferIncomingErrorSet",
      error: l10nText("errors.transfers_read"),
    });
    return false;
  }
  dispatch({
    type: "TransferIncomingPreviewed",
    grains: res.grains.map((raw) => {
      const g = raw && typeof raw === "object" ? raw : {};
      return {
        id: String(g.id ?? ""),
        title: String(g.title ?? ""),
        appId: String(g.appId ?? ""),
        appVersion: Number(g.appVersion) || 0,
        packageId: String(g.packageId ?? ""),
        size: Number(g.size) || 0,
        lastUsed: Number(g.lastUsed) || 0,
      };
    }),
  });
  return true;
}

export async function confirmTransferIncoming() {
  if (!hasUserSession() || !state.transfersPolicy.enabled) {
    return false;
  }
  const source = String(state.transferIncomingSource ?? "").trim();
  const token = String(state.transferIncomingToken ?? "").trim();
  const grains = Object.keys(state.transferIncomingSelected || {}).filter(
    (id) => state.transferIncomingSelected[id]
  );
  if (grains.length === 0) {
    dispatch({
      type: "TransferIncomingErrorSet",
      error: l10nText("transfers.select_at_least_one"),
    });
    return false;
  }
  dispatch({ type: "TransferIncomingBusy", busy: true });
  try {
    await apiFetch("/transfers/incoming", {
      method: "POST",
      body: { source, token, grains },
    });
  } catch (err) {
    dispatch({ type: "TransferIncomingBusy", busy: false });
    dispatch({
      type: "TransferIncomingErrorSet",
      error: accountRequestErrorText(err),
    });
    return false;
  }
  dispatch({ type: "TransferIncomingStarted" });
  await loadTransfers();
  return true;
}

export async function cancelTransfer(direction, id) {
  const target = String(id ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  const prefix =
    direction === "outgoing"
      ? "/transfers/outgoing/"
      : "/transfers/incoming/";
  try {
    await apiFetch(`${prefix}${encodeURIComponent(target)}/cancel`, {
      method: "POST",
    });
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadTransfers();
  return true;
}

export async function retryTransfer(id, grainId = "") {
  const target = String(id ?? "");
  if (target === "" || !hasUserSession()) {
    return false;
  }
  const body = {};
  const grain = String(grainId ?? "");
  if (grain !== "") {
    body.grainIds = [grain];
  }
  try {
    await apiFetch(
      `/transfers/incoming/${encodeURIComponent(target)}/retry`,
      { method: "POST", body }
    );
  } catch (err) {
    dispatch({ type: "AddError", error: accountRequestErrorText(err) });
    return false;
  }
  await loadTransfers();
  return true;
}

registerMessage("TransfersLoaded", (st, msg) => {
  st.transfers = Array.isArray(msg.transfers) ? msg.transfers : [];
  st.transfersPolicy = normalizeTransferPolicy(msg.policy);
  st.transfersLoaded = true;
  st.transfersError = "";
  maybeScheduleTransferPoll(st);
});

registerMessage("TransferOwnedGrainsLoaded", (st, msg) => {
  st.transferOwnedGrains = Array.isArray(msg.grains) ? msg.grains : [];
  st.transferOwnedGrainsLoaded = true;
  for (const id of Object.keys(st.transferSelectedGrains || {})) {
    if (!st.transferOwnedGrains.some((g) => g.id === id)) {
      delete st.transferSelectedGrains[id];
    }
  }
});

registerMessage("EditTransferDestination", (st, msg) => {
  st.transferDestination = String(msg.value ?? "");
});

registerMessage("ToggleTransferGrain", (st, msg) => {
  const id = String(msg.grainId ?? "");
  if (id === "") {
    return;
  }
  if (!st.transferSelectedGrains || typeof st.transferSelectedGrains !== "object") {
    st.transferSelectedGrains = {};
  }
  st.transferSelectedGrains[id] = !st.transferSelectedGrains[id];
});

registerMessage("SelectAllTransferGrains", (st) => {
  const next = {};
  for (const g of Array.isArray(st.transferOwnedGrains) ? st.transferOwnedGrains : []) {
    if (g && g.id) {
      next[g.id] = true;
    }
  }
  st.transferSelectedGrains = next;
});

registerMessage("ClearTransferGrains", (st) => {
  st.transferSelectedGrains = {};
});

registerMessage("TransferOutgoingBusy", (st, msg) => {
  st.transferOutgoingBusy = !!msg.busy;
});

registerMessage("TransferOutgoingCreated", (st, msg) => {
  st.transferOutgoingBusy = false;
  st.transferShown = msg.shown && typeof msg.shown === "object" ? msg.shown : null;
  st.transferSelectedGrains = {};
  st.transferDestination = "";
  void loadTransfers();
});

registerMessage("DismissTransferShown", (st) => {
  st.transferShown = null;
});

registerMessage("EditTransferIncomingSource", (st, msg) => {
  st.transferIncomingSource = String(msg.value ?? "");
  st.transferIncomingError = "";
});

registerMessage("EditTransferIncomingToken", (st, msg) => {
  st.transferIncomingToken = String(msg.value ?? "");
  st.transferIncomingError = "";
});

registerMessage("ToggleTransferIncomingGrain", (st, msg) => {
  const id = String(msg.grainId ?? "");
  if (id === "") {
    return;
  }
  if (
    !st.transferIncomingSelected ||
    typeof st.transferIncomingSelected !== "object"
  ) {
    st.transferIncomingSelected = {};
  }
  st.transferIncomingSelected[id] = !st.transferIncomingSelected[id];
});

registerMessage("SelectAllTransferIncomingGrains", (st, msg) => {
  const next = {};
  for (const g of Array.isArray(st.transferIncomingPreview)
    ? st.transferIncomingPreview
    : []) {
    if (g && g.id && (!Array.isArray(msg.ids) || msg.ids.includes(g.id))) {
      next[g.id] = true;
    }
  }
  st.transferIncomingSelected = next;
});

registerMessage("TransferIncomingBusy", (st, msg) => {
  st.transferIncomingBusy = !!msg.busy;
});

registerMessage("TransferIncomingErrorSet", (st, msg) => {
  st.transferIncomingError = String(msg.error ?? "");
});

registerMessage("TransferIncomingPreviewed", (st, msg) => {
  st.transferIncomingBusy = false;
  st.transferIncomingError = "";
  st.transferIncomingPreview = Array.isArray(msg.grains) ? msg.grains : [];
  st.transferIncomingPreviewed = true;
  const next = {};
  for (const g of st.transferIncomingPreview) {
    if (g && g.id) {
      next[g.id] = true;
    }
  }
  st.transferIncomingSelected = next;
});

registerMessage("TransferIncomingBack", (st) => {
  st.transferIncomingPreview = [];
  st.transferIncomingPreviewed = false;
  st.transferIncomingSelected = {};
  st.transferIncomingError = "";
});

registerMessage("TransferIncomingStarted", (st) => {
  st.transferIncomingBusy = false;
  st.transferIncomingPreview = [];
  st.transferIncomingPreviewed = false;
  st.transferIncomingSelected = {};
  st.transferIncomingSource = "";
  st.transferIncomingToken = "";
  st.transferIncomingError = "";
  void loadTransfers();
});

registerMessage("PublishedSitesLoaded", (st, msg) => {
  st.publishedSites = Array.isArray(msg.sites) ? msg.sites : [];
  st.publishedOwnedGrains = Array.isArray(msg.grains) ? msg.grains : [];
  st.publishedSitesLoaded = true;
});

registerMessage("TogglePublishedAllowScripts", (st, msg) => {
  const id = String(msg.grainId ?? "");
  if (id === "") {
    return;
  }
  if (!st.publishedAllowScripts || typeof st.publishedAllowScripts !== "object") {
    st.publishedAllowScripts = {};
  }
  st.publishedAllowScripts[id] = !st.publishedAllowScripts[id];
});

registerMessage("APITokensLoaded", (st, msg) => {
  st.apiTokens = Array.isArray(msg.tokens) ? msg.tokens : [];
  st.apiTokensLoaded = true;
});

registerMessage("EditAPITokenLabel", (st, msg) => {
  st.apiTokenLabel = String(msg.value ?? "");
  st.apiTokenError = "";
});

registerMessage("EditAPITokenGrain", (st, msg) => {
  const grainId = String(msg.grainId ?? "");
  st.apiTokenGrainId = grainId;
  st.apiTokenError = "";
  st.apiTokenPermissions = [];
  if (grainId !== "") {
    const grain = st.grains && st.grains[grainId];
    if (grain && grain.viewInfoKnown) {
      const info = grain.viewInfo || {};
      const perms = Array.isArray(info.permissions) ? info.permissions : [];
      st.apiTokenPermissions = perms.map(() => true);
    }
  }
});

registerMessage("EditAPITokenExpiry", (st, msg) => {
  st.apiTokenExpiryDays = String(msg.value ?? "");
  st.apiTokenError = "";
});

registerMessage("EditAPITokenDelivery", (st, msg) => {
  st.apiTokenDelivery = String(msg.value ?? "");
  st.apiTokenError = "";
});

registerMessage("ToggleAPITokenPermission", (st, msg) => {
  const index = Number(msg.index);
  const list = Array.isArray(st.apiTokenPermissions)
    ? st.apiTokenPermissions
    : [];
  if (Number.isInteger(index) && index >= 0 && index < list.length) {
    list[index] = !list[index];
    st.apiTokenPermissions = list;
  }
  st.apiTokenError = "";
});

registerMessage("APITokenErrorSet", (st, msg) => {
  st.apiTokenError = String(msg.error ?? "");
});

registerMessage("APITokenCreated", (st, msg) => {
  st.apiTokenShown = String(msg.token ?? "");
  st.apiTokenLabel = "";
  st.apiTokenExpiryDays = "";
  st.apiTokenError = "";
  void loadAPITokens();
});

registerMessage("APITokenFailed", (st, msg) => {
  st.apiTokenError = String(msg.reason ?? "");
  st.apiTokenShown = "";
});

registerMessage("DismissAPIToken", (st) => {
  st.apiTokenShown = "";
});

// pagehide last-chance tab save (M12-06 R2). Installed once by main.js
// through installWindowListeners; skip a bfcache freeze so live state is
// restored as-is instead of being re-saved, and never save before the first
// snapshot or a deep link would erase the stored list.
addWindowListener("pagehide", (event) => {
  if (event && event.persisted) {
    return;
  }
  if (!state.tabStateReady) {
    return;
  }
  flushOpenTabs(state);
});
