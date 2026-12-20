// Ongoing-notification strip (M12-15).
//
// Mirrors the wasm shell's viewOngoingNotifications: one li per notification
// with a grain title link, the translated "grain.ongoing_label" caption, and
// a dismiss button. The shell inserts the strip above the page content only
// when the list is non-empty. App-provided titles and captions are assigned
// with textContent/setText, never innerHTML.

import { el, replaceChildren, setAttr, setText } from "../dom.js";
import { dismissNotification, registerMessage } from "../state.js";

function makeNotificationRow() {
  const link = el("a");
  const label = globalThis.document.createTextNode("");
  const button = el("button", {
    type: "button",
    class: "ongoing-notification__dismiss",
  });
  const li = el("li", { class: "ongoing-notification" }, [link, label, button]);
  const row = { li, link, label, button, current: null, ctx: null };
  button.addEventListener("click", () => {
    const cur = row.current;
    const dispatch = row.ctx && row.ctx.dispatch;
    if (!cur || typeof dispatch !== "function") {
      return;
    }
    dispatch({ type: "DismissNotification", id: cur.id });
  });
  row.update = (item, ctx) => {
    row.current = item;
    row.ctx = ctx;
    const grainId = String(item.grainId ?? "");
    setAttr(row.link, "href", "#/grain/" + grainId);
    setText(row.link, String(item.grainTitle ?? ""));
    const caption = String(item.caption ?? "");
    const label = caption !== "" ? caption : ctx.t("grain.ongoing");
    setText(row.label, ctx.t("grain.ongoing_label", label));
    setText(row.button, ctx.t("common.dismiss"));
  };
  return row;
}

// createNotificationStrip builds the strip's stable node. update() reconciles
// the rows in place keyed by notification id.
export function createNotificationStrip() {
  const node = el("div", { class: "ongoing-notifications", role: "status" });
  const list = el("ul", { class: "ongoing-notifications__list" });
  node.appendChild(list);
  const rows = new Map();

  function update(st, ctx) {
    const items = Array.isArray(st.ongoingNotifications)
      ? st.ongoingNotifications
      : [];
    const desired = [];
    const seen = new Set();
    for (const item of items) {
      if (!item || typeof item !== "object") {
        continue;
      }
      const id = String(item.id ?? "");
      seen.add(id);
      let row = rows.get(id);
      if (!row) {
        row = makeNotificationRow();
        rows.set(id, row);
      }
      row.update(item, ctx);
      desired.push(row.li);
    }
    for (const id of Array.from(rows.keys())) {
      if (!seen.has(id)) {
        rows.delete(id);
      }
    }
    replaceChildren(list, desired);
  }

  return { node, update };
}

registerMessage("DismissNotification", (st, msg) => {
  void dismissNotification(msg.id);
});
