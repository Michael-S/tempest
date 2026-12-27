// Open-grain sidebar tabs, focused menu/rename form and stable iframe slots
// (M12-06 R2/R3).
//
// The sidebar rows keep their nodes keyed by grain id and update in place so
// the rename input is never recreated while typing. The iframe host keeps one
// node per grainDomOrder slot: an iframe is updated in place (src/title/class)
// for as long as its slot holds the same grain, and only an explicit close
// replaces it with a div.dummy-node. Never splice or reorder the slot list.

import {
  closeButton,
  confirmMessage,
  currentLocation,
  el,
  setAttr,
  setText,
  replaceChildren,
  syncChildren,
} from "../dom.js";
import { versionText } from "./format.js";
import {
  closeGrain,
  downloadBackup,
  registerMessage,
  renameGrain,
  restartGrain,
  toggleDebugLog,
  trashGrain,
} from "../state.js";
import { tabID } from "../tabs.js";
import { createDebugLogPanel, createUsagePanel } from "./grain_panels.js";



function makeOpenGrainRow(id, options, closeLabel) {
  const link = el("a", { class: "open-grain-tab__title" });
  const stateNode = el("span", { class: "open-grain-tab__state" });
  const closeBtn = closeButton(closeLabel);
  const titleRow = el("div", { class: "open-grain-tab__title-row" }, [
    link,
    stateNode,
    closeBtn,
  ]);

  const shareLink = el("a", {
    class: "open-grain-menu-item open-grain-menu-share-item",
  });
  const settingsLink = el("a", {
    class: "open-grain-menu-item open-grain-menu-settings-item",
  });
  const downloadButton = el("button", {
    type: "button",
    class: "open-grain-menu-item open-grain-menu-download-item",
  });
  const restartButton = el("button", {
    type: "button",
    class: "open-grain-menu-item open-grain-menu-restart-item",
  });
  const debugButton = el("button", {
    type: "button",
    class: "open-grain-menu-item open-grain-menu-debug-log-item",
  });
  const trashButton = el("button", {
    type: "button",
    class: "open-grain-menu-item open-grain-menu-trash-item",
  });
  const dropViewButton = el("button", {
    type: "button",
    class: "open-grain-menu-item open-grain-menu-drop-view-item",
  });

  const menuList = el("ul", { class: "nav-links" });
  const menuNav = el("nav", null, menuList);

  const renameInput = el("input", { name: "title" });
  const renameButton = el("button", { type: "button" });
  const renameForm = el("div", { class: "rename-grain-form" }, [
    renameInput,
    renameButton,
  ]);

  const li = el("li", {
    class: "open-grain-tab open-grain-tab--unfocused",
  });
  li.appendChild(titleRow);

  const usagePanel = createUsagePanel();
  const debugLogPanel = createDebugLogPanel();

  const row = {
    id,
    li,
    titleRow,
    link,
    state: stateNode,
    closeButton: closeBtn,
    menuNav,
    menuList,
    shareLink,
    settingsLink,
    downloadButton,
    restartButton,
    debugButton,
    trashButton,
    dropViewButton,
    renameForm,
    renameInput,
    renameButton,
    usagePanel,
    debugLogPanel,
    view: null,
    grain: null,
    grainId: "",
    isRoot: true,
    current: null,
    ctx: null,
  };

  closeBtn.addEventListener("click", () => {
    const dispatch = (row.ctx && row.ctx.dispatch) || options.dispatch;
    if (dispatch) {
      dispatch({ type: "CloseGrain", id: row.id });
    }
  });
  renameInput.addEventListener("input", () => {
    const dispatch = (row.ctx && row.ctx.dispatch) || options.dispatch;
    if (!dispatch) {
      return;
    }
    if (row.isRoot) {
      dispatch({
        type: "EditGrainTitle",
        id: row.grainId || row.id,
        value: renameInput.value || "",
      });
    } else {
      dispatch({
        type: "EditViewTitle",
        viewId: row.id,
        value: renameInput.value || "",
      });
    }
  });
  renameButton.addEventListener("click", () => {
    const dispatch = (row.ctx && row.ctx.dispatch) || options.dispatch;
    const value = renameInput.value || "";
    if (dispatch && value.trim() !== "") {
      if (row.isRoot) {
        dispatch({ type: "RenameGrain", id: row.grainId || row.id, title: value });
      } else {
        dispatch({ type: "RenameView", viewId: row.id, title: value });
      }
    }
  });
  dropViewButton.addEventListener("click", () => {
    const cur = row.view;
    const ctx = row.ctx;
    const dispatch = (ctx && ctx.dispatch) || options.dispatch;
    if (!cur || !ctx || !dispatch) {
      return;
    }
    const title = cur.title || (row.grain && row.grain.title) || "";
    const message = ctx.t("grain.drop_view_confirm", title);
    if (confirmMessage(message)) {
      dispatch({ type: "DropView", viewId: row.id });
    }
  });
  restartButton.addEventListener("click", () => {
    const cur = row.current;
    const ctx = row.ctx;
    const dispatch = (ctx && ctx.dispatch) || options.dispatch;
    if (!cur || !ctx || !dispatch) {
      return;
    }
    const message = ctx.t("grain.restart_confirm", cur.title || "");
    if (confirmMessage(message)) {
      dispatch({ type: "RestartGrain", id: row.id });
    }
  });
  debugButton.addEventListener("click", () => {
    const dispatch = (row.ctx && row.ctx.dispatch) || options.dispatch;
    if (dispatch) {
      dispatch({ type: "ToggleDebugLog", id: row.id });
    }
  });
  downloadButton.addEventListener("click", () => {
    void downloadBackup(row.id);
  });
  trashButton.addEventListener("click", () => {
    const cur = row.current;
    const ctx = row.ctx;
    const dispatch = (ctx && ctx.dispatch) || options.dispatch;
    if (!cur || !ctx || !dispatch) {
      return;
    }
    const message = ctx.t("grain.trash_confirm", cur.title || "");
    if (confirmMessage(message)) {
      dispatch({ type: "TrashGrain", id: row.id });
    }
  });

  return row;
}

function updateOpenGrainRow(row, view, grain, st, ctx, options) {
  const t = ctx.t;
  const id = row.id;
  const isRoot = !view || view.isRoot !== false;
  const grainId = view && view.grainId ? String(view.grainId) : id;
  row.view = view || null;
  row.grain = grain || null;
  row.grainId = grainId;
  row.isRoot = isRoot;
  row.current = grain || null;
  row.ctx = ctx;

  const title =
    (view && view.title ? view.title : "") ||
    (grain && grain.title ? grain.title : "");
  setText(row.link, title);
  setAttr(
    row.link,
    "href",
    isRoot ? "#/grain/" + grainId : "#/view/" + id
  );
  if (grain && grain.sleeping === true) {
    setText(row.state, t("grain.state_sleeping"));
    row.state.className = "open-grain-tab__state open-grain-tab__state--sleeping";
    setAttr(row.state, "hidden", null);
  } else if (grain && grain.running === true) {
    setText(row.state, t("grain.state_running"));
    row.state.className = "open-grain-tab__state open-grain-tab__state--running";
    setAttr(row.state, "hidden", null);
  } else {
    setText(row.state, "");
    setAttr(row.state, "hidden", true);
  }
  setAttr(
    row.menuNav,
    "aria-label",
    t("nav.grain_actions", title !== "" ? title : id)
  );
  setText(row.closeButton, t("grain.close"));
  setAttr(row.closeButton, "aria-label", t("grain.close"));

  const focused = (st.focusedView || st.focusedGrain) === id;
  const className =
    "open-grain-tab" + (focused ? " open-grain-tab--focused" : " open-grain-tab--unfocused");
  if (row.li.className !== className) {
    row.li.className = className;
  }

  if (!focused) {
    syncChildren(row.li, [row.titleRow]);
    return;
  }

  const canShare = !!(st.session && st.session.hasUser);
  const items = [];
  if (isRoot) {
    setText(row.shareLink, t("grain.share_access"));
    setAttr(row.shareLink, "href", "#/share-grain/" + grainId);
    setText(row.settingsLink, t("grain.settings"));
    setAttr(row.settingsLink, "href", "#/grain-settings/" + grainId);
    setText(row.downloadButton, t("grain.download_backup"));
    setAttr(row.downloadButton, "title", t("grain.download_title"));
    setText(row.restartButton, t("grain.restart"));
    setText(row.debugButton, t("grain.debug_log"));
    setText(row.trashButton, t("common.trash"));

    if (grain && grain.updateAvailable) {
      const appVersion = versionText(grain.appVersion);
      const updateVersion = versionText(grain.updateAppVersion);
      let updateNode;
      if (!grain.updateUpgradable) {
        updateNode = el(
          "span",
          { class: "open-grain-menu-item update-unavailable" },
          t("grain.update_unavailable", appVersion, updateVersion)
        );
      } else {
        updateNode = el("button", {
          type: "button",
          class: "open-grain-menu-item open-grain-menu-update-item",
        });
        setText(updateNode, t("grain.update_to", updateVersion));
        updateNode.addEventListener("click", () => {
          const cur = row.grain;
          const c = row.ctx;
          const dispatch = (c && c.dispatch) || options.dispatch;
          if (!cur || !c || !dispatch) {
            return;
          }
          const message = c.t(
            "grain.update_confirm",
            cur.title || "",
            versionText(cur.appVersion),
            versionText(cur.updateAppVersion)
          );
          if (confirmMessage(message)) {
            dispatch({ type: "UpdateGrainApp", id: row.grainId });
          }
        });
      }
      items.push(el("li", null, updateNode));
    }
    if (canShare) {
      items.push(el("li", null, row.shareLink));
    }
    items.push(
      el("li", null, row.settingsLink),
      el("li", null, row.downloadButton),
      el("li", null, row.restartButton),
      el("li", null, row.debugButton),
      el("li", null, row.trashButton)
    );
  } else {
    // A saved view's menu keeps only actions that make sense per view:
    // Share (grain-level, labeled in the dialog), Settings and Debug log for
    // the parent grain, plus Drop view (M17-18 R2). Root-only lifecycle
    // actions (download, restart, trash, update) are not offered here.
    setText(row.shareLink, t("grain.share_access"));
    setAttr(
      row.shareLink,
      "href",
      "#/share-grain/" + grainId + "?view=" + encodeURIComponent(id)
    );
    setAttr(row.shareLink, "aria-label", t("grain.share_view_for", title));
    setText(row.settingsLink, t("grain.settings"));
    setAttr(row.settingsLink, "href", "#/grain-settings/" + grainId);
    setText(row.debugButton, t("grain.debug_log"));
    setText(row.dropViewButton, t("grain.drop_view"));
    setAttr(row.dropViewButton, "aria-label", t("grain.drop_view_for", title));
    if (canShare) {
      items.push(el("li", null, row.shareLink));
    }
    items.push(
      el("li", null, row.settingsLink),
      el("li", null, row.debugButton),
      el("li", null, row.dropViewButton)
    );
  }
  replaceChildren(row.menuList, items);

  const renamePlaceholder = t("grain.rename_placeholder");
  setAttr(row.renameInput, "placeholder", renamePlaceholder);
  const draft = isRoot
    ? grain && typeof grain.renameInput === "string"
      ? grain.renameInput
      : ""
    : view && typeof view.renameInput === "string"
      ? view.renameInput
      : "";
  if (isRoot) {
    setAttr(
      row.renameInput,
      "aria-label",
      t("grain.rename_for", title !== "" ? title : id)
    );
    setText(row.renameButton, t("grain.rename"));
  } else {
    setAttr(row.renameInput, "aria-label", t("grain.rename_view_for", title));
    setText(row.renameButton, t("grain.rename_view"));
  }
  if (row.renameInput.value !== draft) {
    row.renameInput.value = draft;
  }
  setAttr(row.renameButton, "disabled", draft.trim() === "");

  const children = [row.titleRow, row.menuNav, row.renameForm];
  const og = st.openGrains && st.openGrains[id];
  if (og && og.usageLoaded) {
    row.usagePanel.update(og, ctx);
    children.push(row.usagePanel.node);
  }
  if (og && og.debugLogOpen) {
    row.debugLogPanel.update(og, ctx);
    children.push(row.debugLogPanel.node);
  }
  syncChildren(row.li, children);
}

// createOpenGrainSidebar renders the open-grain tabs into the sidebar's
// active list. Rows are keyed by grain id; the focused grain stays on top and
// the rest are sorted by title (case-insensitive, then id) so a rename only
// reshuffles the unfocused tabs. Existing rows are never recreated on a normal
// render, so the rename input keeps focus and caret while the user types.
export function createOpenGrainSidebar(listNode, options = {}) {
  const rows = new Map();

  function update(st, ctx) {
    const open = st.openGrains || {};
    const views = st.views || {};
    const grains = st.grains || {};
    const focused = st.focusedView || st.focusedGrain || "";
    const titleKey = (id) => {
      const view = views[id];
      const grain = grains[(view && view.grainId) || id];
      const title =
        (view && view.title) || (grain && grain.title) || "";
      return String(title).toLowerCase();
    };
    const ids = Object.keys(open).sort((a, b) => {
      if (a === focused) return -1;
      if (b === focused) return 1;
      const ta = titleKey(a);
      const tb = titleKey(b);
      if (ta < tb) return -1;
      if (ta > tb) return 1;
      if (a < b) return -1;
      if (a > b) return 1;
      return 0;
    });
    const desired = [];
    const seen = new Set();
    for (const id of ids) {
      seen.add(id);
      let row = rows.get(id);
      if (!row) {
        row = makeOpenGrainRow(id, options, ctx.t("grain.close"));
        rows.set(id, row);
      }
      const view = views[id] || null;
      const grainId = (view && view.grainId) || id;
      updateOpenGrainRow(
        row,
        view,
        grains[grainId] || { id: grainId },
        st,
        ctx,
        options
      );
      desired.push(row.li);
    }
    for (const id of Array.from(rows.keys())) {
      if (!seen.has(id)) {
        const row = rows.get(id);
        if (row.li.parentNode === listNode) {
          listNode.removeChild(row.li);
        }
        rows.delete(id);
      }
    }
    // Reconcile the list without touching nodes that are already in place.
    syncChildren(listNode, desired);
  }

  return { update };
}

function dummyNode() {
  return el("div", { class: "dummy-node" });
}


// grainIframeURL builds the exact wasm shell URL: scheme from
// location.protocol, host ui-<subdomain>.<host>, path /_sandstorm-init and
// query parameters sorted like Go's url.Values.Encode (path,
// sandstorm-reload when >0, sandstorm-sid, sandstorm-tab).
function grainIframeURL(grain, view, og, tabId) {
  const loc = currentLocation();
  const scheme = loc && loc.protocol === "https:" ? "https" : "http";
  const baseHost = loc && typeof loc.host === "string" ? loc.host : "";
  const subdomain =
    grain.subdomain && grain.subdomain !== "" ? grain.subdomain : grain.id || "";
  const host = "ui-" + subdomain + "." + baseHost;
  const rawPath = og && typeof og.path === "string" ? og.path : "";
  const path =
    rawPath === "" ? "/" : "/" + rawPath.replace(/^\/+/, "");
  const params = new URLSearchParams();
  params.set("path", path);
  const reload = og && typeof og.reloadCount === "number" ? og.reloadCount : 0;
  if (reload > 0) {
    params.set("sandstorm-reload", String(reload));
  }
  // A saved view carries its own sealed grain session token (M17-18); root
  // views use the grain's token as before.
  const token =
    (view && view.sessionToken) || grain.sessionToken || "";
  params.set("sandstorm-sid", token);
  params.set("sandstorm-tab", tabId);
  return scheme + "://" + host + "/_sandstorm-init?" + params.toString();
}

function updateIframe(node, grain, view, id, og, st, ctx, tabId) {
  const src = grainIframeURL(grain, view, og, tabId);
  if (node.getAttribute("src") !== src) {
    setAttr(node, "src", src);
  }
  const titleName =
    (view && view.title) || (grain.title ? grain.title : id);
  const title = ctx.t("grain.iframe_title", titleName);
  if (node.getAttribute("title") !== title) {
    setAttr(node, "title", title);
  }
  const focusName = st.focus && st.focus.name;
  const active =
    (focusName === "grain" ||
      focusName === "view" ||
      focusName === "share-grain") &&
    (st.focusedView || st.focusedGrain) === id;
  const className = active
    ? "grain-iframe"
    : "grain-iframe grain-iframe--inactive";
  if (node.className !== className) {
    node.className = className;
  }
}

function placeAt(container, index, node) {
  const current = container.children[index] || null;
  if (current === node) {
    return;
  }
  if (current) {
    if (typeof container.replaceChild === "function") {
      container.replaceChild(node, current);
    } else {
      container.removeChild(current);
      if (typeof container.insertBefore === "function") {
        container.insertBefore(node, container.children[index] || null);
      } else {
        container.appendChild(node);
      }
    }
    return;
  }
  if (typeof container.insertBefore === "function") {
    container.insertBefore(node, container.children[index] || null);
  } else {
    container.appendChild(node);
  }
}

// createGrainFrames renders one node per grainDomOrder slot into the content
// container (after the page content): div.dummy-node for empty slots and a
// stable iframe for assigned slots. Existing iframes are updated in place and
// never moved or recreated while their slot keeps the same grain.
export function createGrainFrames(container, options = {}) {
  const entries = [];

  function update(st, ctx) {
    const slots = Array.isArray(st.grainDomOrder) ? st.grainDomOrder : [];
    // Trim trailing entries if the slot list ever shrinks (tests reset state
    // while a view may still be attached).
    while (entries.length > slots.length) {
      const entry = entries.pop();
      if (entry && entry.node && entry.node.parentNode === container) {
        container.removeChild(entry.node);
      }
    }
    const base = container.children.length - entries.length;
    let tabId = null;
    let resolvedTabId = false;

    for (let i = 0; i < slots.length; i++) {
      const raw = slots[i];
      const id = typeof raw === "string" ? raw : "";
      const view = id && st.views ? st.views[id] : null;
      const grainId = (view && view.grainId) || id;
      const grain = grainId && st.grains ? st.grains[grainId] : null;
      let entry = entries[i];

      if (!id || !grain) {
        if (entry && entry.iframe) {
          const replacement = {
            tabId: id,
            node: dummyNode(),
            iframe: null,
          };
          entries[i] = replacement;
          placeAt(container, base + i, replacement.node);
        } else if (!entry) {
          const created = { tabId: id, node: dummyNode(), iframe: null };
          entries[i] = created;
          placeAt(container, base + i, created.node);
        } else {
          entry.tabId = id;
        }
        continue;
      }

      if (!resolvedTabId) {
        resolvedTabId = true;
        try {
          tabId = tabID();
        } catch {
          tabId = "";
        }
      }
      const og = (st.openGrains && st.openGrains[id]) || {};
      if (entry && entry.iframe && entry.tabId === id) {
        updateIframe(entry.node, grain, view, id, og, st, ctx, tabId);
        continue;
      }
      const iframe = el("iframe", { class: "grain-iframe" });
      updateIframe(iframe, grain, view, id, og, st, ctx, tabId);
      const replacement = { tabId: id, node: iframe, iframe };
      entries[i] = replacement;
      placeAt(container, base + i, iframe);
    }
  }

  return { update, entries };
}

// The sidebar menu dispatches these messages; they run the shared state
// actions that call the bridge lifecycle endpoints.
registerMessage("CloseGrain", (st, msg) => {
  closeGrain(msg.id);
});

registerMessage("RestartGrain", (st, msg) => {
  void restartGrain(msg.id);
});

registerMessage("TrashGrain", (st, msg) => {
  void trashGrain(msg.id);
});

registerMessage("RenameGrain", (st, msg) => {
  void renameGrain(msg.id, msg.title);
});

registerMessage("ToggleDebugLog", (st, msg) => {
  toggleDebugLog(msg.id);
});