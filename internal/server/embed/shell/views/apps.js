// Apps page (M12-08).
//
// Renders the grouped apps returned by GET /shell/api/apps (M12-07): upload
// controls at the top, then a .app-list with warning items followed by one
// .app-card per app. The view builds the upload controls once and keeps them
// across renders so a file picker is never closed by a re-render; the card
// list is reconciled per app key. All app-supplied text is assigned through
// textContent/el, never innerHTML. Importing this module registers the route,
// the app message actions and the initial list load.

import {
  el,
  replaceChildren,
  setAttr,
  setHidden,
  setText,
} from "../dom.js";
import {
  createGrainFromApp,
  installPackageFile,
  loadApps,
  registerMessage,
  registerRoute,
  toggleInstallGlobal,
  uninstallPackage,
} from "../state.js";

// Icon context used by the apps page (appinfo.IconAppGrid).
const ICON_CONTEXT = "appGrid";

function confirmMessage(text) {
  const win = globalThis.window;
  if (win && typeof win.confirm === "function") {
    return !!win.confirm(text);
  }
  if (typeof globalThis.confirm === "function") {
    return !!globalThis.confirm(text);
  }
  return false;
}

function versionText(value) {
  if (value === null || value === undefined || value === "") {
    return "0";
  }
  return String(value);
}

// appTitle shows the app's own title, or the localized placeholder for an
// unknown/empty one. App text is never passed through the catalog.
function appTitle(app, t) {
  const title = app && typeof app.title === "string" ? app.title : "";
  if (!app || app.unknown || title === "") {
    return t("apps.unknown");
  }
  return title;
}

// actionLabel is the three-way rule for the create dropdown: the manifest
// action's title, else "New <nounPhrase>", else "New grain".
function actionLabel(action, t) {
  if (action && action.title) {
    return action.title;
  }
  if (action && action.nounPhrase) {
    return t("apps.new_action", action.nounPhrase);
  }
  return t("apps.new_grain");
}

function actionSelection(st, app) {
  const actions = Array.isArray(app.actions) ? app.actions : [];
  let selected = Number(st.appAction ? st.appAction[app.key] : 0);
  if (!Number.isFinite(selected)) {
    selected = 0;
  }
  selected = Math.trunc(selected);
  if (selected < 0 || selected >= actions.length) {
    selected = 0;
  }
  return selected;
}

// makeAppCard builds one reusable card object. The card rebuilds its children
// only when its data (app, selection, inline refusal texts, locale) changes,
// so nodes stay stable across unrelated renders.
function makeAppCard() {
  const li = el("li", { class: "app-card" });
  const card = {
    li,
    current: null,
    ctx: null,
    l10n: null,
    sig: null,
    update(app, st, ctx) {
      card.current = app;
      card.ctx = ctx;
      const t = ctx.t;
      const selection = actionSelection(st, app);
      const packages = Array.isArray(app.packages) ? app.packages : [];
      const actions = Array.isArray(app.actions) ? app.actions : [];
      const errors = packages.map((pkg) =>
        st.packageErrors && pkg && typeof pkg.id === "string"
          ? st.packageErrors[pkg.id] || ""
          : ""
      );
      const sig =
        JSON.stringify([app, selection, errors]) +
        "|" +
        (st.l10n === card.l10n ? "1" : "0");
      if (sig === card.sig) {
        return;
      }
      card.sig = sig;
      card.l10n = st.l10n;

      const title = appTitle(app, t);
      const heading = el("div", { class: "app-card__heading" });

      let icon;
      if (app.key) {
        icon = el("img", {
          class: "app-icon",
          src: "/app-icon/" + app.key + "/" + ICON_CONTEXT,
          alt: "",
        });
        // No icon (or a package uninstalled in another tab) is normal: show
        // the placeholder instead of the browser's broken-image glyph.
        icon.addEventListener("error", () => {
          icon.classList.add("app-icon--missing");
          icon.removeAttribute("src");
        });
      } else {
        icon = el("span", { class: "app-icon app-icon--missing" });
      }
      heading.appendChild(icon);
      heading.appendChild(el("h3", { class: "app-card__title" }, title));
      if (app.marketingVersion) {
        heading.appendChild(
          el("span", { class: "app-card__marketing-version" }, app.marketingVersion)
        );
      }

      const children = [heading];
      if (app.description) {
        children.push(
          el("p", { class: "app-card__description" }, app.description)
        );
      }

      const versions = packages.map((pkg) => versionText(pkg ? pkg.version : 0));
      const versionKey =
        packages.length === 1
          ? "apps.installed_version"
          : "apps.installed_versions";
      children.push(
        el(
          "div",
          { class: "app-card__versions" },
          t(versionKey, versions.join(", "))
        )
      );

      // One control creates a grain from the newest installed version, using
      // the action selected in the dropdown.
      if (actions.length > 0) {
        const select = el("select", { class: "app-card__action" });
        for (let i = 0; i < actions.length; i++) {
          const action = actions[i];
          const attrs = { value: String(action.index) };
          if (i === selection) {
            attrs.selected = "selected";
          }
          select.appendChild(el("option", attrs, actionLabel(action, t)));
        }
        select.addEventListener("change", (event) => {
          const cur = card.current;
          const c = card.ctx;
          if (!cur || !c) {
            return;
          }
          const rawValue =
            event && event.target && event.target.value !== undefined
              ? event.target.value
              : select.value;
          const value = parseInt(String(rawValue), 10);
          if (Number.isNaN(value)) {
            return;
          }
          const list = Array.isArray(cur.actions) ? cur.actions : [];
          let pos = list.findIndex((a) => a && a.index === value);
          if (pos < 0) {
            pos = value;
          }
          c.dispatch({ type: "EditAppAction", key: cur.key, index: pos });
        });
        const create = el(
          "button",
          { type: "button" },
          t("apps.create_grain")
        );
        create.addEventListener("click", () => {
          const cur = card.current;
          const c = card.ctx;
          if (!cur || !c) {
            return;
          }
          c.dispatch({ type: "CreateGrainFromApp", key: cur.key });
        });
        children.push(
          el("div", { class: "app-card__create" }, [select, create])
        );
      }

      // Uninstall stays per installed version: the server refuses while any
      // grain still uses that package and reports the reason inline.
      for (let i = 0; i < packages.length; i++) {
        const pkg = packages[i];
        if (!pkg || typeof pkg.id !== "string") {
          continue;
        }
        const pkgID = pkg.id;
        const button = el(
          "button",
          { type: "button", class: "app-uninstall" },
          t("apps.uninstall_version", versionText(pkg.version))
        );
        button.addEventListener("click", () => {
          const cur = card.current;
          const c = card.ctx;
          if (!cur || !c) {
            return;
          }
          const message = c.t("apps.uninstall_confirm", appTitle(cur, c.t));
          if (confirmMessage(message)) {
            c.dispatch({ type: "UninstallPackage", id: pkgID });
          }
        });
        children.push(button);
        if (errors[i]) {
          children.push(
            el(
              "div",
              { class: "error-notice app-uninstall-error" },
              errors[i]
            )
          );
        }
      }

      replaceChildren(li, children);
    },
  };
  return card;
}

function createAppsView() {
  const root = el("div");
  const visitorNotice = el("div", { class: "visitor-notice" });
  const uploadLabel = el("label", { for: "package" });
  const fileInput = el("input", { type: "file", name: "package" });
  const globalLabel = el("label", { for: "install-global" });
  const globalInput = el("input", { type: "checkbox", name: "install-global" });
  const loading = el("p", { class: "app-list-loading" });
  const list = el("ul", { class: "app-list" });
  const cards = new Map();
  let currentMode = null;
  let uploadResetSeen = 0;

  fileInput.addEventListener("change", (event) => {
    const target = (event && event.target) || fileInput;
    const files = target.files || fileInput.files;
    const file = files && files.length > 0 ? files[0] : null;
    if (file) {
      // The input is cleared after a successful upload (appsUploadReset).
      void installPackageFile(file);
    }
  });

  function isChecked(target) {
    if (target && typeof target.checked === "boolean") {
      return target.checked;
    }
    if (target && typeof target.hasAttribute === "function") {
      return target.hasAttribute("checked");
    }
    return false;
  }

  globalInput.addEventListener("change", (event) => {
    const target = (event && event.target) || globalInput;
    toggleInstallGlobal(isChecked(target));
  });

  function update(st, ctx) {
    const t = ctx.t;
    const hasUser = !!(st.session && st.session.hasUser);
    if (!hasUser || st.appsForbidden) {
      setText(visitorNotice, t("apps.visitor_notice"));
      if (root.firstChild !== visitorNotice) {
        replaceChildren(root, [visitorNotice]);
      }
      currentMode = "visitor";
      return;
    }

    setText(uploadLabel, t("apps.upload"));
    setText(globalLabel, t("apps.install_global"));
    const isAdmin = !!(
      st.session &&
      (st.session.isAdmin || st.session.hasAdmin)
    );
    const mode = isAdmin ? "admin" : "user";
    if (currentMode !== mode) {
      currentMode = mode;
      const children = [uploadLabel, fileInput];
      if (isAdmin) {
        children.push(globalLabel, globalInput);
      }
      children.push(loading, list);
      replaceChildren(root, children);
    }

    setAttr(fileInput, "disabled", !!st.installing);
    if (isAdmin) {
      setAttr(globalInput, "checked", st.installGlobal ? "checked" : false);
      globalInput.checked = !!st.installGlobal;
    }
    if (st.appsUploadReset !== uploadResetSeen) {
      uploadResetSeen = st.appsUploadReset || 0;
      fileInput.value = "";
    }

    if (!st.appsLoaded) {
      setText(loading, t("common.loading"));
      setHidden(loading, false);
      setHidden(list, true);
      replaceChildren(list, []);
      cards.clear();
      return;
    }
    setText(loading, "");
    setHidden(loading, true);
    setHidden(list, false);

    const apps = Array.isArray(st.apps) ? st.apps : [];
    const warnings = Array.isArray(st.appWarnings) ? st.appWarnings : [];
    const items = [];
    for (const warning of warnings) {
      items.push(
        el("li", { class: "error-notice app-warning" }, String(warning))
      );
    }
    const seen = new Set();
    for (let i = 0; i < apps.length; i++) {
      const app = apps[i];
      if (!app || typeof app !== "object") {
        continue;
      }
      // Legacy packages have no app key; key their card by their package so
      // the placeholder icon and card still render.
      const mapKey = app.key
        ? "key:" + app.key
        : "legacy:" +
          ((app.packages && app.packages[0] && app.packages[0].id) ||
            "app" + i);
      seen.add(mapKey);
      let card = cards.get(mapKey);
      if (!card) {
        card = makeAppCard();
        cards.set(mapKey, card);
      }
      card.update(app, st, ctx);
      items.push(card.li);
    }
    for (const key of Array.from(cards.keys())) {
      if (!seen.has(key)) {
        cards.delete(key);
      }
    }
    replaceChildren(list, items);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical
// across renders while Node tests with a fresh stub document start clean.
const appsViews = new WeakMap();

function renderAppsRoute(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? appsViews.get(doc) : null;
  if (!view) {
    view = createAppsView();
    if (doc) {
      appsViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
}

registerRoute("apps", renderAppsRoute);

// Message actions dispatched by the view.
registerMessage("CreateGrainFromApp", (st, msg) => {
  void createGrainFromApp(msg.key);
});

registerMessage("UninstallPackage", (st, msg) => {
  void uninstallPackage(msg.id);
});

export { createAppsView };

// Load the app list after a successful bootstrap, but only for user sessions:
// visitors see the visitor notice and never trigger a request.
registerMessage("BootstrapLoaded", (st) => {
  if (st.session && st.session.hasUser) {
    void loadApps();
  }
});
