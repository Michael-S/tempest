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



// makeGrainRow builds one <li><span class="grain-list-item"> row: a title
// link and, when the grain has an available update, either the update button
// or the unavailable explanation. Nodes are reused across renders.
function makeGrainRow() {
  const link = el("a");
  const stateNode = el("span", { class: "grain-state" });
  const span = el("span", { class: "grain-list-item" });
  span.appendChild(link);
  span.appendChild(stateNode);
  const li = el("li", null, span);
  const row = {
    li,
    span,
    link,
    state: stateNode,
    current: null,
    ctx: null,
    badge: null,
    badgeKey: "",
    removeBadge() {
      if (row.badge && row.badge.parentNode) {
        row.badge.parentNode.removeChild(row.badge);
      }
      row.badge = null;
      row.badgeKey = "";
    },
    updateState() {
      const grain = row.current;
      const ctx = row.ctx;
      const t = ctx.t;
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
      const grain = row.current;
      const ctx = row.ctx;
      const t = ctx.t;
      if (!grain.updateAvailable) {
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
          const cur = row.current;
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
      span.appendChild(row.badge);
    },
    update(grain, ctx) {
      row.current = grain;
      row.ctx = ctx;
      setAttr(row.link, "href", "#/grain/" + String(grain.id));
      setText(row.link, grain.title ?? "");
      row.updateState();
      row.updateBadge();
    },
  };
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

    const grains = sortedGrains(st.grains);
    const seen = new Set();
    const nodes = [];
    for (const grain of grains) {
      seen.add(grain.id);
      let row = rows.get(grain.id);
      if (!row) {
        row = makeGrainRow();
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
