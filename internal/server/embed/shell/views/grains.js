// Grain list and trash pages (M12-05).
//
// Both pages build their container and row nodes once and update titles,
// hrefs, badge state and counts in place, matching the wasm shell's DOM
// structure and class names. Every dynamic string is assigned with
// textContent/setText, never innerHTML: grain titles are app/user supplied.
// Importing this module registers the routes and the initial snapshot load.

import {
  confirmMessage,
  el,
  replaceChildren,
  setAttr,
  setHidden,
  setText,
  syncChildren,
} from "../dom.js";
import { versionText } from "./format.js";
import {
  deleteGrain,
  getRouteView,
  loadGrains,
  registerMessage,
  registerRoute,
  restoreBackup,
  restoreGrain,
  updateGrainApp,
} from "../state.js";

function compareViews(a, b) {
  const ta = String(a.title ?? "");
  const tb = String(b.title ?? "");
  if (ta < tb) {
    return -1;
  }
  if (ta > tb) {
    return 1;
  }
  const ia = String(a.viewId ?? "");
  const ib = String(b.viewId ?? "");
  if (ia < ib) {
    return -1;
  }
  if (ia > ib) {
    return 1;
  }
  return 0;
}

function compareGrains(a, b) {
  const ta = String(a.title ?? "");
  const tb = String(b.title ?? "");
  if (ta < tb) {
    return -1;
  }
  if (ta > tb) {
    return 1;
  }
  const ia = String(a.id ?? "");
  const ib = String(b.id ?? "");
  if (ia < ib) {
    return -1;
  }
  if (ia > ib) {
    return 1;
  }
  return 0;
}

function sortedGrains(map) {
  const list = Object.values(map || {});
  list.sort(compareGrains);
  return list;
}

// sortedViews returns the per-view rows (M17-18). When a snapshot has no
// views array (old fixtures), synthesize one root view per grain.
function sortedViews(st) {
  let list = Object.values(st.views || {});
  if (list.length === 0 && st.grains) {
    list = Object.entries(st.grains).map(([id, grain]) => ({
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
    }));
  }
  list = list.slice();
  list.sort(compareViews);
  return list;
}

// makeGrainRow builds one <li><span class="grain-list-item"> row per view: an
// icon, a title link, grain state and update badges, and (for saved views) the
// Share/Rename/Drop actions plus an inline rename form. Nodes are reused
// across renders so the rename input keeps focus and caret.
function makeGrainRow() {
  const iconSlot = el("span", { class: "view-icon" });
  const iconImg = el("img", { class: "app-icon", alt: "" });
  const iconFallback = el("span", { class: "app-icon app-icon--missing" });
  iconImg.addEventListener("error", () => {
    iconImg.classList.add("app-icon--missing");
    setAttr(iconImg, "src", null);
  });
  const link = el("a");
  const stateNode = el("span", { class: "grain-state" });
  const shareLink = el("a", { class: "view-action view-action-share" });
  const renameButton = el("button", {
    type: "button",
    class: "view-action view-action-rename",
  });
  const dropButton = el("button", {
    type: "button",
    class: "view-action view-action-drop",
  });
  const actions = el("span", { class: "view-actions" });
  const renameInput = el("input", { name: "view-title" });
  const renameSubmit = el("button", {
    type: "submit",
    class: "view-rename-submit",
  });
  const renameForm = el("form", { class: "view-rename-form" }, [
    renameInput,
    renameSubmit,
  ]);
  const span = el("span", { class: "grain-list-item" });
  const li = el("li", null, span);
  const row = {
    li,
    span,
    link,
    state: stateNode,
    iconSlot,
    iconImg,
    iconFallback,
    actions,
    shareLink,
    renameButton,
    dropButton,
    renameForm,
    renameInput,
    renameSubmit,
    current: null,
    grain: null,
    ctx: null,
    badge: null,
    badgeKey: "",
    iconMode: "",
    renaming: false,
    removeBadge() {
      row.badge = null;
      row.badgeKey = "";
    },
    updateState() {
      const grain = row.grain;
      const ctx = row.ctx;
      const t = ctx.t;
      if (!grain) {
        setText(row.state, "");
        setHidden(row.state, true);
        return;
      }
      if (grain.sleeping === true) {
        setText(row.state, t("grain.state_sleeping"));
        row.state.className = "grain-state grain-state--sleeping";
        setHidden(row.state, false);
      } else if (grain.running === true) {
        setText(row.state, t("grain.state_running"));
        row.state.className = "grain-state grain-state--running";
        setHidden(row.state, false);
      } else {
        setText(row.state, "");
        setHidden(row.state, true);
      }
    },
    updateBadge() {
      const grain = row.grain;
      const ctx = row.ctx;
      const t = ctx.t;
      if (!grain || !grain.updateAvailable) {
        row.removeBadge();
        return;
      }
      const upgradable = !!grain.updateUpgradable;
      const key = [
        upgradable ? "available" : "unavailable",
        versionText(grain.appVersion),
        versionText(grain.updateAppVersion),
      ].join("|");
      if (row.badge && row.badgeKey === key) {
        // Keep the node; refresh its localized text and handler context.
        setText(
          row.badge,
          upgradable
            ? t("grain.update_to", versionText(grain.updateAppVersion))
            : t(
                "grain.update_unavailable",
                versionText(grain.appVersion),
                versionText(grain.updateAppVersion)
              )
        );
        return;
      }
      row.removeBadge();
      if (upgradable) {
        const button = el("button", {
          type: "button",
          class: "grain-update-badge grain-update-badge--available",
        });
        button.addEventListener("click", () => {
          const cur = row.grain;
          const c = row.ctx;
          if (!cur || !c) {
            return;
          }
          const message = c.t(
            "grain.update_confirm",
            cur.title,
            versionText(cur.appVersion),
            versionText(cur.updateAppVersion)
          );
          if (confirmMessage(message)) {
            c.dispatch({ type: "UpdateGrainApp", id: cur.id });
          }
        });
        setText(
          button,
          t("grain.update_to", versionText(grain.updateAppVersion))
        );
        row.badge = button;
      } else {
        const badge = el("span", {
          class: "grain-update-badge grain-update-badge--unavailable",
        });
        setText(
          badge,
          t(
            "grain.update_unavailable",
            versionText(grain.appVersion),
            versionText(grain.updateAppVersion)
          )
        );
        row.badge = badge;
      }
      row.badgeKey = key;
    },
    update(view, st, ctx) {
      row.current = view;
      row.grain =
        st.grains && view.grainId && st.grains[view.grainId]
          ? st.grains[view.grainId]
          : null;
      row.ctx = ctx;
      const t = ctx.t;
      const isRoot = !!view.isRoot;
      const title =
        view.title ?? (row.grain && row.grain.title) ?? view.viewId ?? "";

      if (view.iconUrl) {
        if (row.iconMode !== "img") {
          row.iconMode = "img";
          replaceChildren(row.iconSlot, [row.iconImg]);
        }
        if (row.iconImg.getAttribute("src") !== view.iconUrl) {
          row.iconImg.classList.remove("app-icon--missing");
          setAttr(row.iconImg, "src", view.iconUrl);
        }
      } else if (row.iconMode !== "fallback") {
        row.iconMode = "fallback";
        replaceChildren(row.iconSlot, [row.iconFallback]);
      }

      setAttr(
        row.link,
        "href",
        isRoot ? "#/grain/" + String(view.grainId) : "#/view/" + String(view.viewId)
      );
      setText(row.link, title);

      if (isRoot) {
        replaceChildren(row.actions, []);
        setHidden(row.actions, true);
        setHidden(row.renameForm, true);
      } else {
        setHidden(row.actions, false);
        setText(row.shareLink, t("grain.share_access"));
        setAttr(
          row.shareLink,
          "href",
          "#/share-grain/" +
            String(view.grainId) +
            "?view=" +
            encodeURIComponent(String(view.viewId))
        );
        setAttr(row.shareLink, "aria-label", t("grain.share_view_for", title));
        setText(row.renameButton, t("grain.rename_view"));
        setAttr(
          row.renameButton,
          "aria-label",
          t("grain.rename_view_for", title)
        );
        setText(row.dropButton, t("grain.drop_view"));
        setAttr(row.dropButton, "aria-label", t("grain.drop_view_for", title));
        const canShare = !!(st.session && st.session.hasUser);
        const items = [];
        if (canShare) {
          items.push(row.shareLink);
        }
        items.push(row.renameButton, row.dropButton);
        syncChildren(row.actions, items);

        setHidden(row.renameForm, !row.renaming);
        setAttr(row.renameInput, "placeholder", t("grain.rename_placeholder"));
        setAttr(
          row.renameInput,
          "aria-label",
          t("grain.rename_view_for", title)
        );
        const draft =
          typeof view.renameInput === "string" ? view.renameInput : "";
        if (row.renameInput.value !== draft) {
          row.renameInput.value = draft;
        }
        setText(row.renameSubmit, t("grain.rename"));
        setAttr(row.renameSubmit, "disabled", draft.trim() === "");
      }

      row.updateState();
      row.updateBadge();
      const children = [
        row.iconSlot,
        row.link,
        row.state,
        row.actions,
        row.renameForm,
      ];
      if (row.badge) {
        children.push(row.badge);
      }
      syncChildren(row.span, children);
    },
  };

  renameButton.addEventListener("click", () => {
    row.renaming = !row.renaming;
    setHidden(row.renameForm, !row.renaming);
  });
  renameInput.addEventListener("input", () => {
    const c = row.ctx;
    if (c && typeof c.dispatch === "function" && row.current) {
      c.dispatch({
        type: "EditViewTitle",
        viewId: row.current.viewId,
        value: renameInput.value || "",
      });
    }
  });
  renameForm.addEventListener("submit", (event) => {
    if (event && typeof event.preventDefault === "function") {
      event.preventDefault();
    }
    const c = row.ctx;
    const value = renameInput.value || "";
    if (
      c &&
      typeof c.dispatch === "function" &&
      row.current &&
      value.trim() !== ""
    ) {
      c.dispatch({
        type: "RenameView",
        viewId: row.current.viewId,
        title: value,
      });
      row.renaming = false;
      setHidden(row.renameForm, true);
    }
  });
  dropButton.addEventListener("click", () => {
    const cur = row.current;
    const c = row.ctx;
    if (!cur || !c || typeof c.dispatch !== "function") {
      return;
    }
    const message = c.t("grain.drop_view_confirm", cur.title || "");
    if (confirmMessage(message)) {
      c.dispatch({ type: "DropView", viewId: cur.viewId });
    }
  });

  return row;
}

function createGrainListView() {
  const root = el("div");
  const heading = el("h2");
  const loading = el("p", { class: "grain-list-loading", role: "status" });
  const nav = el("nav");
  const list = el("ul", { class: "nav-links" });
  nav.appendChild(list);
  const restoreForm = el("div", { class: "restore-backup-form" });
  const restoreLabel = el("label", { for: "grain-backup" });
  const restoreInput = el("input", {
    type: "file",
    id: "grain-backup",
    name: "grain-backup",
    accept: ".zip,application/zip",
  });
  restoreForm.appendChild(restoreLabel);
  restoreForm.appendChild(restoreInput);
  root.appendChild(heading);
  root.appendChild(loading);
  root.appendChild(nav);
  const statusLine = el("p", {
    class: "grain-list-status",
    role: "status",
    "aria-live": "polite",
  });
  root.appendChild(statusLine);
  const rows = new Map();
  let currentCtx = null;

  restoreInput.addEventListener("change", (event) => {
    const target = (event && event.target) || restoreInput;
    const files = target.files || restoreInput.files;
    const file = files && files.length > 0 ? files[0] : null;
    if (file && currentCtx && typeof currentCtx.dispatch === "function") {
      currentCtx.dispatch({ type: "RestoreBackupFile", file });
    }
    // Clear the input so selecting the same file again re-fires change.
    restoreInput.value = "";
  });

  function update(st, ctx) {
    const t = ctx.t;
    currentCtx = ctx;
    setText(heading, t("nav.grains"));
    setAttr(nav, "aria-label", t("nav.grains"));
    setText(restoreLabel, t("grains.restore_placeholder"));
    setText(
      statusLine,
      typeof st.viewStatus === "string" ? st.viewStatus : ""
    );
    const hasUser = !!(st.session && st.session.hasUser);
    if (hasUser && restoreForm.parentNode !== root) {
      root.appendChild(restoreForm);
    } else if (!hasUser && restoreForm.parentNode === root) {
      root.removeChild(restoreForm);
    }
    if (!st.grainListLoaded) {
      setText(loading, t("common.loading"));
      setHidden(loading, false);
      setHidden(nav, true);
      replaceChildren(list, []);
      rows.clear();
      return;
    }
    setText(loading, "");
    setHidden(loading, true);
    setHidden(nav, false);

    const views = sortedViews(st);
    const seen = new Set();
    const nodes = [];
    for (const view of views) {
      const id = view.viewId;
      seen.add(id);
      let row = rows.get(id);
      if (!row) {
        row = makeGrainRow();
        rows.set(id, row);
      }
      row.update(view, st, ctx);
      nodes.push(row.li);
    }
    for (const id of Array.from(rows.keys())) {
      if (!seen.has(id)) {
        rows.delete(id);
      }
    }
    replaceChildren(list, nodes);
  }

  return { node: root, update };
}

// makeTrashedGrainRow builds one <li class="trashed-grain"> row: title,
// restore button and delete-forever button.
function makeTrashedGrainRow() {
  const title = el("span", { class: "trashed-grain__title" });
  const restore = el("button", { type: "button" });
  const remove = el("button", {
    type: "button",
    class: "trashed-grain__delete",
  });
  const li = el("li", { class: "trashed-grain" }, [title, restore, remove]);
  const row = {
    li,
    title,
    restore,
    remove,
    current: null,
    ctx: null,
    attach() {
      restore.addEventListener("click", () => {
        if (row.ctx && row.current) {
          row.ctx.dispatch({ type: "RestoreGrain", id: row.current.id });
        }
      });
      remove.addEventListener("click", () => {
        const cur = row.current;
        const c = row.ctx;
        if (!cur || !c) {
          return;
        }
        const message = c.t("grain.delete_forever_confirm", cur.title);
        if (confirmMessage(message)) {
          c.dispatch({ type: "DeleteGrain", id: cur.id });
        }
      });
    },
    update(grain, ctx) {
      row.current = grain;
      row.ctx = ctx;
      setText(row.title, grain.title ?? "");
      setText(row.restore, ctx.t("common.restore"));
      setText(row.remove, ctx.t("grain.delete_forever"));
    },
  };
  row.attach();
  return row;
}

function createTrashView() {
  const root = el("div", { class: "trash-grain-list" });
  const heading = el("h2");
  const loading = el("p", { class: "trash-loading", role: "status" });
  const empty = el("p", { class: "trash-empty" });
  const help = el("p", { class: "trash-help" });
  const list = el("ul", { class: "nav-links" });
  root.appendChild(heading);
  root.appendChild(loading);
  root.appendChild(empty);
  root.appendChild(help);
  root.appendChild(list);
  const rows = new Map();

  function update(st, ctx) {
    const t = ctx.t;
    setText(heading, t("common.trash"));
    if (!st.grainListLoaded) {
      setText(loading, t("common.loading"));
      setHidden(loading, false);
      setHidden(empty, true);
      setHidden(help, true);
      setHidden(list, true);
      replaceChildren(list, []);
      rows.clear();
      return;
    }
    setText(loading, "");
    setHidden(loading, true);

    const trashed = sortedGrains(st.trashedGrains);
    const isEmpty = trashed.length === 0;
    setText(empty, t("grains.trash_empty"));
    setText(help, t("grains.trash_help"));
    setHidden(empty, !isEmpty);
    setHidden(help, isEmpty);
    setHidden(list, isEmpty);
    if (isEmpty) {
      replaceChildren(list, []);
      rows.clear();
      return;
    }

    const seen = new Set();
    const nodes = [];
    for (const grain of trashed) {
      seen.add(grain.id);
      let row = rows.get(grain.id);
      if (!row) {
        row = makeTrashedGrainRow();
        rows.set(grain.id, row);
      }
      row.update(grain, ctx);
      nodes.push(row.li);
    }
    for (const id of Array.from(rows.keys())) {
      if (!seen.has(id)) {
        rows.delete(id);
      }
    }
    replaceChildren(list, nodes);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical
// across renders (the core shell view swaps pageArea only when the node
// changes) while Node tests with a fresh stub document start clean.
const grainListViews = new WeakMap();
const trashViews = new WeakMap();

function registerView(cache, factory) {
  return function renderRoute(st, params, ctx) {
    const doc = globalThis.document;
    let view = doc ? cache.get(doc) : null;
    if (!view) {
      view = factory();
      if (doc) {
        cache.set(doc, view);
      }
    }
    view.update(st, ctx);
    return view.node;
  };
}

registerRoute("grains", registerView(grainListViews, createGrainListView));
registerRoute("trash", registerView(trashViews, createTrashView));

// Load the first snapshot after a successful bootstrap (M12-05 R1/R2).
registerMessage("BootstrapLoaded", (st) => {
  if (st.session) {
    void loadGrains();
  }
});

// The views dispatch the lifecycle messages below; these handlers run the
// same state actions the Go shell's Update methods did.
registerMessage("UpdateGrainApp", (st, msg) => {
  void updateGrainApp(msg.id);
});

registerMessage("RestoreGrain", (st, msg) => {
  void restoreGrain(msg.id);
});

registerMessage("DeleteGrain", (st, msg) => {
  void deleteGrain(msg.id);
});

registerMessage("RestoreBackupFile", (st, msg) => {
  void restoreBackup(msg.file);
});

export { createGrainListView, createTrashView };
