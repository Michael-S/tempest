// Open-grain sidebar tabs, focused menu/rename form and stable iframe slots
// (M12-06 R2/R3).
//
// The sidebar rows keep their nodes keyed by grain id and update in place so
// the rename input is never recreated while typing. The iframe host keeps one
// node per grainDomOrder slot: an iframe is updated in place (src/title/class)
// for as long as its slot holds the same grain, and only an explicit close
// replaces it with a div.dummy-node. Never splice or reorder the slot list.

import { closeButton, el, replaceChildren, setAttr, setText } from "../dom.js";
import {
  closeGrain,
  registerMessage,
  renameGrain,
  restartGrain,
  toggleDebugLog,
  trashGrain,
} from "../state.js";
import { tabID } from "../tabs.js";
import { createDebugLogPanel, createUsagePanel } from "./grain_panels.js";

function versionText(value) {
  if (value === null || value === undefined || value === "") {
    return "0";
  }
  return String(value);
}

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

function makeOpenGrainRow(id, options, closeLabel) {
  const link = el("a", { class: "open-grain-tab__title" });
  const closeBtn = closeButton(closeLabel);
  const titleRow = el("div", { class: "open-grain-tab__title-row" }, [
    link,
    closeBtn,
  ]);

  const shareLink = el("a", {
    class: "open-grain-menu-item open-grain-menu-share-item",
  });
  const settingsLink = el("a", {
    class: "open-grain-menu-item open-grain-menu-settings-item",
  });
  const downloadLink = el("a", {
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
    closeButton: closeBtn,
    menuNav,
    menuList,
    shareLink,
    settingsLink,
    downloadLink,
    restartButton,
    debugButton,
    trashButton,
    renameForm,
    renameInput,
    renameButton,
    usagePanel,
    debugLogPanel,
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
    if (dispatch) {
      dispatch({
        type: "EditGrainTitle",
        id: row.id,
        value: renameInput.value || "",
      });
    }
  });
  renameButton.addEventListener("click", () => {
    const dispatch = (row.ctx && row.ctx.dispatch) || options.dispatch;
    const value = renameInput.value || "";
    if (dispatch && value.trim() !== "") {
      dispatch({ type: "RenameGrain", id: row.id, title: value });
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

function ensureChildren(node, nodes) {
  const current = node.children.slice();
  if (
    current.length === nodes.length &&
    nodes.every((child, i) => current[i] === child)
  ) {
    return;
  }
  // Reconcile in place: existing nodes (the rename input, an open panel) keep
  // their DOM identity and focus while a sibling panel is added or removed.
  for (const child of current) {
    if (!nodes.includes(child)) {
      node.removeChild(child);
    }
  }
  for (let i = 0; i < nodes.length; i++) {
    const child = nodes[i];
    const at = node.children[i] || null;
    if (at === child) {
      continue;
    }
    node.insertBefore(child, at);
  }
}

function updateOpenGrainRow(row, grain, st, ctx, options) {
  const t = ctx.t;
  const id = row.id;
  row.current = grain;
  row.ctx = ctx;

  const title = grain && grain.title ? grain.title : "";
  setText(row.link, title);
  setAttr(row.link, "href", "#/grain/" + id);
  setText(row.closeButton, t("grain.close"));
  setAttr(row.closeButton, "aria-label", t("grain.close"));

  const focused = st.focusedGrain === id;
  const className =
    "open-grain-tab" + (focused ? " open-grain-tab--focused" : " open-grain-tab--unfocused");
  if (row.li.className !== className) {
    row.li.className = className;
  }

  if (!focused) {
    ensureChildren(row.li, [row.titleRow]);
    return;
  }

  const canShare = !!(st.session && st.session.hasUser);
  setText(row.shareLink, t("grain.share_access"));
  setAttr(row.shareLink, "href", "#/share-grain/" + id);
  setText(row.settingsLink, t("grain.settings"));
  setAttr(row.settingsLink, "href", "#/grain-settings/" + id);
  setText(row.downloadLink, t("grain.download_backup"));
  setAttr(row.downloadLink, "href", "/grain/" + id + "/backup");
  setAttr(row.downloadLink, "title", t("grain.download_title"));
  setText(row.restartButton, t("grain.restart"));
  setText(row.debugButton, t("grain.debug_log"));
  setText(row.trashButton, t("common.trash"));

  const items = [];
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
        const cur = row.current;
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
          dispatch({ type: "UpdateGrainApp", id: row.id });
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
    el("li", null, row.downloadLink),
    el("li", null, row.restartButton),
    el("li", null, row.debugButton),
    el("li", null, row.trashButton)
  );
  replaceChildren(row.menuList, items);

  const renamePlaceholder = t("grain.rename_placeholder");
  setAttr(row.renameInput, "placeholder", renamePlaceholder);
  const draft =
    grain && typeof grain.renameInput === "string" ? grain.renameInput : "";
  if (row.renameInput.value !== draft) {
    row.renameInput.value = draft;
  }
  setText(row.renameButton, t("grain.rename"));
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
  ensureChildren(row.li, children);
}

// createOpenGrainSidebar renders the open-grain tabs into the sidebar's
// active list. Rows are keyed by grain id and sorted by title like the wasm
// shell. Existing rows are never recreated on a normal render, so the rename
// input keeps focus and caret while the user types.
export function createOpenGrainSidebar(listNode, options = {}) {
  const rows = new Map();

  function update(st, ctx) {
    const open = st.openGrains || {};
    const grains = st.grains || {};
    const ids = Object.keys(open).sort((a, b) => {
      const ta = String((grains[a] && grains[a].title) || "");
      const tb = String((grains[b] && grains[b].title) || "");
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
      updateOpenGrainRow(row, grains[id] || { id }, st, ctx, options);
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
    const current = listNode.children.slice();
    if (
      current.length === desired.length &&
      desired.every((node, i) => current[i] === node)
    ) {
      return;
    }
    for (const node of current) {
      if (!desired.includes(node)) {
        listNode.removeChild(node);
      }
    }
    for (let i = 0; i < desired.length; i++) {
      const node = desired[i];
      const at = listNode.children[i] || null;
      if (at === node) {
        continue;
      }
      listNode.insertBefore(node, at);
    }
  }

  return { update };
}

function dummyNode() {
  return el("div", { class: "dummy-node" });
}

function currentLocation() {
  if (globalThis.window && globalThis.window.location) {
    return globalThis.window.location;
  }
  if (typeof globalThis.location !== "undefined") {
    return globalThis.location;
  }
  return { protocol: "http:", host: "" };
}

// grainIframeURL builds the exact wasm shell URL: scheme from
// location.protocol, host ui-<subdomain>.<host>, path /_sandstorm-init and
// query parameters sorted like Go's url.Values.Encode (path,
// sandstorm-reload when >0, sandstorm-sid, sandstorm-tab).
function grainIframeURL(grain, og, tabId) {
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
  params.set("sandstorm-sid", grain.sessionToken || "");
  params.set("sandstorm-tab", tabId);
  return scheme + "://" + host + "/_sandstorm-init?" + params.toString();
}

function updateIframe(node, grain, id, og, st, ctx, tabId) {
  const src = grainIframeURL(grain, og, tabId);
  if (node.getAttribute("src") !== src) {
    setAttr(node, "src", src);
  }
  const titleName = grain.title ? grain.title : id;
  const title = ctx.t("grain.iframe_title", titleName);
  if (node.getAttribute("title") !== title) {
    setAttr(node, "title", title);
  }
  const focusName = st.focus && st.focus.name;
  const active =
    (focusName === "grain" || focusName === "share-grain") &&
    st.focusedGrain === id;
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
      const grain = id && st.grains ? st.grains[id] : null;
      let entry = entries[i];

      if (!id || !grain) {
        if (entry && entry.iframe) {
          const replacement = {
            grainId: id,
            node: dummyNode(),
            iframe: null,
          };
          entries[i] = replacement;
          placeAt(container, base + i, replacement.node);
        } else if (!entry) {
          const created = { grainId: id, node: dummyNode(), iframe: null };
          entries[i] = created;
          placeAt(container, base + i, created.node);
        } else {
          entry.grainId = id;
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
      if (entry && entry.iframe && entry.grainId === id) {
        updateIframe(entry.node, grain, id, og, st, ctx, tabId);
        continue;
      }
      const iframe = el("iframe", { class: "grain-iframe" });
      updateIframe(iframe, grain, id, og, st, ctx, tabId);
      const replacement = { grainId: id, node: iframe, iframe };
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
