// Market page (M12-18).
//
// Loads the server's normalised app index from GET /account/apps/index (and
// POST /account/apps/index/refresh), filters it client-side, renders the
// existing app cards and installs/updates/reinstalls through
// POST /account/apps/install-url. The server keeps the index verified; the
// pure filtering helpers live here so they can be unit-tested without a
// browser. Several installs may run at once, so installing is a map keyed by
// appId (never a single boolean). Importing this module registers the route,
// the message handlers and the route-enter load.

import { el, replaceChildren, setAttr, setText } from "../dom.js";
import { apiFetch } from "../api.js";
import {
  dispatch,
  isAdminSession,
  loadApps,
  registerMessage,
  registerRoute,
  state,
} from "../state.js";

function textValue(value) {
  return value === null || value === undefined ? "" : String(value);
}

function categoriesOf(entry) {
  return entry && Array.isArray(entry.categories) ? entry.categories : [];
}

// marketCategories returns the distinct, trimmed categories of apps, sorted
// bytewise like Go's sort.Strings (the old shell's marketCategories).
export function marketCategories(apps) {
  const seen = new Set();
  const out = [];
  for (const app of Array.isArray(apps) ? apps : []) {
    if (!app) {
      continue;
    }
    for (const raw of categoriesOf(app)) {
      const category = textValue(raw).trim();
      if (category === "" || seen.has(category)) {
        continue;
      }
      seen.add(category);
      out.push(category);
    }
  }
  out.sort();
  return out;
}

// filterMarketEntries applies the search and category controls client-side;
// the server's list is already verified and normalised.
export function filterMarketEntries(apps, query, category) {
  const q = textValue(query).trim().toLowerCase();
  const wantedCategory = textValue(category).trim();
  const wantedLower = wantedCategory.toLowerCase();
  const out = [];
  for (const app of Array.isArray(apps) ? apps : []) {
    if (!app) {
      continue;
    }
    if (wantedCategory !== "") {
      const found = categoriesOf(app).some(
        (raw) => textValue(raw).trim().toLowerCase() === wantedLower
      );
      if (!found) {
        continue;
      }
    }
    if (q !== "") {
      const haystack = [
        textValue(app.name),
        textValue(app.tagline),
        textValue(app.description),
        categoriesOf(app).map(textValue).join(" "),
        textValue(app.appId),
      ]
        .join(" ")
        .toLowerCase();
      if (!haystack.includes(q)) {
        continue;
      }
    }
    out.push(app);
  }
  return out;
}

// marketInstallAction decides what the card's action renders: the in-flight
// installing state wins, then an up-to-date entry, then Update for an
// installed version and Install otherwise. The string values mirror the old
// shell's marketAction constants.
export function marketInstallAction(entry, installing) {
  if (installing) {
    return "installing";
  }
  if (entry && entry.upToDate) {
    return "up-to-date";
  }
  if (entry && textValue(entry.installedVersion) !== "") {
    return "update";
  }
  return "install";
}

// marketInstallPayload builds the JSON body for POST
// /account/apps/install-url. The field names are wire values the server's
// duplicate guard reads (appId + url) and must stay exact.
export function marketInstallPayload(appId, pkgUrl, global, force) {
  return {
    url: pkgUrl,
    global: !!global,
    appId,
    force: !!force,
  };
}

function hasUserSession(st = state) {
  return !!(st.session && st.session.hasUser);
}

function isOffline(st = state) {
  return !!(
    (st.session && (st.session.offline || st.session.offlineMode)) ||
    st.offline
  );
}

function localText(key, fallback) {
  if (state.l10n && typeof state.l10n.t === "function") {
    const text = state.l10n.t(key);
    if (text !== "" && text !== key) {
      return text;
    }
  }
  return fallback;
}

function errorMessage(err, fallbackKey, fallback) {
  if (err && typeof err.message === "string" && err.message !== "") {
    return err.message;
  }
  return localText(fallbackKey, fallback);
}

async function fetchMarket(method, path) {
  try {
    const data = await apiFetch(path, { method });
    if (
      !data ||
      typeof data !== "object" ||
      (data.apps !== undefined &&
        data.apps !== null &&
        !Array.isArray(data.apps))
    ) {
      dispatch({
        type: "MarketFailed",
        error: localText("errors.market_index_read", "could not read the app index"),
      });
      return false;
    }
    dispatch({
      type: "MarketLoaded",
      apps: Array.isArray(data.apps) ? data.apps : [],
    });
    return true;
  } catch (err) {
    dispatch({
      type: "MarketFailed",
      error: errorMessage(err, "errors.request_failed", "request failed"),
    });
    return false;
  }
}

// loadMarket fetches GET /account/apps/index when the Market page opens (or
// reloads after a successful install). Visitors never request the index.
export async function loadMarket() {
  if (!hasUserSession()) {
    return false;
  }
  return fetchMarket("GET", "/account/apps/index");
}

// refreshMarket posts to the manual refresh endpoint. A failure keeps the
// cached list and shows the error, matching the old shell.
export async function refreshMarket() {
  if (!hasUserSession()) {
    return false;
  }
  return fetchMarket("POST", "/account/apps/index/refresh");
}

// installMarket installs, updates or reinstalls one entry. Installs are
// tracked per appId so several apps can install concurrently while a second
// click on the same app is ignored. A 2xx response is success regardless of
// its JSON body; success refreshes the Apps page and the Market list.
export async function installMarket(appId, pkgUrl, force = false) {
  const id = textValue(appId);
  const url = textValue(pkgUrl);
  if (!hasUserSession()) {
    return false;
  }
  if (url === "") {
    dispatch({
      type: "MarketFailed",
      error: localText("errors.market_no_url", "this app has no package URL"),
    });
    return false;
  }
  if (!state.market.installing || typeof state.market.installing !== "object") {
    state.market.installing = {};
  }
  if (state.market.installing[id]) {
    return false;
  }
  dispatch({ type: "MarketInstallStarted", appId: id });
  const global = !!state.installGlobal && isAdminSession(state);
  const payload = marketInstallPayload(id, url, global, !!force);
  try {
    await apiFetch("/account/apps/install-url", {
      method: "POST",
      body: payload,
    });
  } catch (err) {
    dispatch({
      type: "MarketInstallDone",
      appId: id,
      error: errorMessage(err, "errors.market_install", "could not install the app"),
    });
    return false;
  }
  dispatch({ type: "MarketInstallDone", appId: id, error: "" });
  await loadApps();
  await loadMarket();
  return true;
}

// --- View -----------------------------------------------------------------

function buildMarketCard(entry, market, offline, t, dispatchFn) {
  const e = entry && typeof entry === "object" ? entry : {};
  const name = textValue(e.name);
  const appId = textValue(e.appId);
  const title = name !== "" ? name : appId;

  const heading = el("div", { class: "app-card__heading" });
  const iconUrl = textValue(e.iconUrl);
  if (iconUrl !== "") {
    const icon = el("img", { class: "app-icon", src: iconUrl, alt: "" });
    icon.addEventListener("error", () => {
      icon.classList.add("app-icon--missing");
      icon.removeAttribute("src");
    });
    heading.appendChild(icon);
  } else {
    heading.appendChild(el("span", { class: "app-icon app-icon--missing" }));
  }
  heading.appendChild(el("h3", { class: "app-card__title" }, title));
  const latestVersion = textValue(e.latestVersion);
  if (latestVersion !== "") {
    heading.appendChild(
      el("span", { class: "app-card__marketing-version" }, latestVersion)
    );
  }

  const card = [heading];
  const tagline = textValue(e.tagline);
  if (tagline !== "") {
    card.push(el("p", { class: "app-card__tagline" }, tagline));
  }
  const description = textValue(e.description);
  if (description !== "") {
    card.push(el("p", { class: "app-card__description" }, description));
  }
  const rawCategories = categoriesOf(e);
  if (rawCategories.length > 0) {
    card.push(
      el(
        "div",
        { class: "app-card__categories" },
        rawCategories.map(textValue).join(", ")
      )
    );
  }
  const installedVersion = textValue(e.installedVersion);
  if (installedVersion !== "") {
    card.push(
      el(
        "div",
        { class: "app-card__installed" },
        t("market.installed_version", installedVersion)
      )
    );
  }

  // Offline mode leaves uploaded .spk files as the only install path, so no
  // URL-install control is rendered at all.
  const pkgUrl = textValue(e.packageUrl);
  if (!offline && pkgUrl !== "") {
    const actions = el("div", { class: "app-card__actions" });
    const installing = !!(
      market.installing &&
      typeof market.installing === "object" &&
      market.installing[appId]
    );
    const action = marketInstallAction(e, installing);
    if (action === "installing") {
      actions.appendChild(
        el(
          "button",
          {
            type: "button",
            class: "market-install",
            disabled: "disabled",
          },
          t("market.installing")
        )
      );
    } else if (action === "up-to-date") {
      const wrap = el("span", { class: "market-up-to-date-actions" });
      wrap.appendChild(
        el("span", { class: "market-up-to-date" }, t("market.up_to_date"))
      );
      const reinstall = el(
        "button",
        { type: "button", class: "market-install market-reinstall" },
        t("market.reinstall")
      );
      reinstall.addEventListener("click", () => {
        dispatchFn({
          type: "MarketInstall",
          appId,
          url: pkgUrl,
          force: true,
        });
      });
      wrap.appendChild(reinstall);
      actions.appendChild(wrap);
    } else {
      const label =
        action === "update" ? t("market.update") : t("market.install");
      const install = el(
        "button",
        { type: "button", class: "market-install" },
        label
      );
      install.addEventListener("click", () => {
        dispatchFn({
          type: "MarketInstall",
          appId,
          url: pkgUrl,
          force: false,
        });
      });
      actions.appendChild(install);
    }
    card.push(actions);
  }

  return el("li", { class: "app-card market-card" }, card);
}

export function createMarketView() {
  const root = el("div", { class: "market" });
  const visitorNotice = el("div", { class: "visitor-notice" });
  const heading = el("h2");
  const refreshButton = el("button", {
    type: "button",
    class: "market-refresh",
  });
  const actions = el("div", { class: "market-actions" }, [refreshButton]);
  const offlineNotice = el("p", {
    class: "offline-notice market-offline",
  });
  const errorNotice = el("div", { class: "error-notice market-error" });
  const controls = el("div", { class: "market-controls" });
  const searchLabel = el("label", { for: "market-search" });
  const searchInput = el("input", {
    type: "search",
    id: "market-search",
    class: "market-search",
    name: "market-search",
  });
  const categoryLabel = el("label", { for: "market-category" });
  const categorySelect = el("select", {
    id: "market-category",
    class: "market-category",
    name: "market-category",
  });
  const globalLabel = el("label", { for: "market-install-global" });
  const globalInput = el("input", {
    type: "checkbox",
    name: "market-install-global",
  });

  let mode = null;
  let ctx = null;
  let contentNode = null;

  refreshButton.addEventListener("click", () => {
    if (ctx && typeof ctx.dispatch === "function") {
      ctx.dispatch({ type: "RefreshMarket" });
    }
  });
  searchInput.addEventListener("input", () => {
    if (ctx && typeof ctx.dispatch === "function") {
      ctx.dispatch({
        type: "EditMarketQuery",
        value: searchInput.value || "",
      });
    }
  });
  categorySelect.addEventListener("change", () => {
    if (ctx && typeof ctx.dispatch === "function") {
      ctx.dispatch({
        type: "EditMarketCategory",
        category: categorySelect.value || "",
      });
    }
  });
  globalInput.addEventListener("change", () => {
    if (ctx && typeof ctx.dispatch === "function") {
      ctx.dispatch({
        type: "EditInstallGlobal",
        global: !!globalInput.checked,
      });
    }
  });

  function attach(parent, node, anchor) {
    if (node.parentNode === parent) {
      return;
    }
    parent.insertBefore(node, anchor || null);
  }

  function detach(parent, node) {
    if (node.parentNode === parent) {
      parent.removeChild(node);
    }
  }

  function setContent(node) {
    if (node === contentNode) {
      return;
    }
    if (contentNode && contentNode.parentNode === root) {
      root.removeChild(contentNode);
    }
    contentNode = node;
    if (node) {
      root.appendChild(node);
    }
  }

  function update(st, params, context) {
    ctx = context;
    const t = ctx.t;
    const hasUser = !!(st.session && st.session.hasUser);

    // Visitors cannot install apps; say so instead of offering controls that
    // would fail against a null capability.
    if (!hasUser) {
      setText(visitorNotice, t("market.visitor_notice"));
      if (mode !== "visitor") {
        mode = "visitor";
        contentNode = null;
        replaceChildren(root, [visitorNotice]);
      }
      return;
    }

    if (mode !== "user") {
      mode = "user";
      contentNode = null;
      replaceChildren(root, [heading, actions, controls]);
      replaceChildren(controls, [searchLabel, searchInput]);
    }

    const market =
      st.market && typeof st.market === "object"
        ? st.market
        : {
            apps: [],
            loaded: false,
            error: "",
            query: "",
            category: "",
            installing: {},
          };
    const offline = isOffline(st);
    const error = textValue(market.error);

    setText(heading, t("nav.market"));
    setText(refreshButton, t("market.refresh"));

    if (offline) {
      setText(offlineNotice, t("market.offline_notice"));
      attach(
        root,
        offlineNotice,
        errorNotice.parentNode === root ? errorNotice : controls
      );
    } else {
      detach(root, offlineNotice);
    }
    if (error !== "") {
      setText(errorNotice, error);
      attach(root, errorNotice, controls);
    } else {
      detach(root, errorNotice);
    }

    setText(searchLabel, t("market.search"));
    setAttr(searchInput, "placeholder", t("market.search_placeholder"));
    const query = textValue(market.query);
    if (searchInput.value !== query) {
      searchInput.value = query;
    }
    setAttr(searchInput, "value", query);

    const apps = Array.isArray(market.apps) ? market.apps : [];
    const categories = marketCategories(apps);
    if (categories.length > 0) {
      setText(categoryLabel, t("market.category"));
      const selectedCategory = textValue(market.category);
      const options = [
        el("option", { value: "" }, t("market.all_categories")),
      ];
      for (const category of categories) {
        const attrs = { value: category };
        if (category === selectedCategory) {
          attrs.selected = "selected";
        }
        options.push(el("option", attrs, category));
      }
      replaceChildren(categorySelect, options);
      const anchor =
        globalLabel.parentNode === controls ? globalLabel : null;
      attach(controls, categoryLabel, anchor);
      attach(controls, categorySelect, anchor);
    } else {
      detach(controls, categoryLabel);
      detach(controls, categorySelect);
    }

    const isAdmin = isAdminSession(st);
    if (isAdmin && !offline) {
      setText(globalLabel, t("apps.install_global"));
      globalInput.checked = !!st.installGlobal;
      setAttr(globalInput, "checked", st.installGlobal ? true : false);
      attach(controls, globalLabel, null);
      attach(controls, globalInput, null);
    } else {
      detach(controls, globalLabel);
      detach(controls, globalInput);
    }

    if (!market.loaded) {
      if (error === "") {
        const doc = globalThis.document || searchInput.ownerDocument;
        if (doc) {
          setContent(doc.createTextNode(t("common.loading")));
        }
      } else {
        setContent(null);
      }
      return;
    }

    const entries = filterMarketEntries(apps, market.query, market.category);
    if (entries.length === 0) {
      setContent(el("p", { class: "market-empty" }, t("market.no_match")));
      return;
    }
    const list = el("ul", { class: "app-list market-list" });
    for (const entry of entries) {
      list.appendChild(
        buildMarketCard(entry, market, offline, t, ctx.dispatch)
      );
    }
    setContent(list);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical
// across renders while Node tests with a fresh stub document start clean.
const marketViews = new WeakMap();

function renderMarketRoute(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? marketViews.get(doc) : null;
  if (!view) {
    view = createMarketView();
    if (doc) {
      marketViews.set(doc, view);
    }
  }
  view.update(st, params, ctx);
  return view.node;
}

registerRoute("market", renderMarketRoute);

// Message actions dispatched by the view and by route entry.
registerMessage("MarketLoaded", (st, msg) => {
  st.market.apps = Array.isArray(msg.apps) ? msg.apps : [];
  st.market.loaded = true;
  st.market.error = "";
});

registerMessage("MarketFailed", (st, msg) => {
  st.market.error = textValue(msg.error);
});

registerMessage("MarketInstallStarted", (st, msg) => {
  if (!st.market.installing || typeof st.market.installing !== "object") {
    st.market.installing = {};
  }
  st.market.installing[textValue(msg.appId)] = true;
  st.market.error = "";
});

registerMessage("MarketInstallDone", (st, msg) => {
  const id = textValue(msg.appId);
  if (st.market.installing && typeof st.market.installing === "object") {
    delete st.market.installing[id];
  }
  st.market.error = textValue(msg.error);
});

registerMessage("MarketInstall", (st, msg) => {
  void installMarket(msg.appId, msg.url, !!msg.force);
});

registerMessage("RefreshMarket", () => {
  void refreshMarket();
});

registerMessage("EditMarketQuery", (st, msg) => {
  st.market.query = textValue(msg.value);
});

registerMessage("EditMarketCategory", (st, msg) => {
  st.market.category = textValue(msg.category);
});

// Load the index on entering #/market (and only for user sessions). Both
// messages are handled because a deep link can resolve the route before or
// after bootstrap.
function maybeLoadMarket(st) {
  if (
    st.focus &&
    st.focus.name === "market" &&
    st.session &&
    st.session.hasUser
  ) {
    void loadMarket();
  }
}

registerMessage("Navigate", (st) => {
  maybeLoadMarket(st);
});

registerMessage("BootstrapLoaded", (st) => {
  maybeLoadMarket(st);
});

export { buildMarketCard };
