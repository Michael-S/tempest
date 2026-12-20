// Activity feed page and poll-chain wiring (M12-15).
//
// The page mirrors the wasm shell's viewActivity: a header, a loading or
// empty line, or the feed grouped by grain in first-appearance order. Each
// item links into the grain at the event's path; clicking an unread item marks
// it read and lets the link navigate. App-provided titles are assigned with
// textContent/setText, never innerHTML. Importing this module registers the
// activity route and the bootstrap hook that starts the single poll chain.

import { el, replaceChildren, setText } from "../dom.js";
import { navigate } from "../router.js";
import {
  markActivityRead,
  registerMessage,
  registerRoute,
  startActivityPoll,
  stopActivityPoll,
} from "../state.js";

function pad2(n) {
  return String(n).padStart(2, "0");
}

// formatActivityTime formats Unix seconds as local "YYYY-MM-DD HH:MM" with
// zero-padded components, matching the wasm shell's Go time layout.
export function formatActivityTime(created) {
  const n = Number(created);
  const d = new Date((Number.isFinite(n) ? n : 0) * 1000);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  return (
    `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ` +
    `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  );
}

// activityLink builds "#/grain/<id>[/path]" with leading slashes trimmed from
// the event path (Go strings.TrimLeft(path, "/")). An empty path yields the
// bare grain link.
export function activityLink(entry) {
  const grainId = String(entry && entry.grainId ? entry.grainId : "");
  const path = String(entry && entry.path ? entry.path : "").replace(
    /^\/+/,
    ""
  );
  return "#/grain/" + grainId + (path !== "" ? "/" + path : "");
}

// groupActivityFeed groups without sorting: the feed arrives newest first, so
// the first appearance of a grain fixes its position.
export function groupActivityFeed(feed) {
  const groups = [];
  const index = new Map();
  for (const entry of Array.isArray(feed) ? feed : []) {
    if (!entry || typeof entry !== "object") {
      continue;
    }
    const id = String(entry.grainId ?? "");
    let at = index.get(id);
    if (at === undefined) {
      at = groups.length;
      index.set(id, at);
      groups.push({
        id,
        title: String(entry.grainTitle ?? ""),
        rows: [],
      });
    }
    groups[at].rows.push(entry);
  }
  return groups;
}

function createActivityItem(entry, ctx) {
  const href = activityLink(entry);
  const link = el("a", { href }, String(entry.title ?? ""));
  link.appendChild(
    el(
      "span",
      { class: "activity-time" },
      formatActivityTime(entry.created)
    )
  );
  const className =
    "activity-item" + (!entry.read ? " activity-item--unread" : "");
  const li = el("li", { class: className }, [link]);
  link.addEventListener("click", () => {
    // Mark-read is idempotent server-side; skip it for an already-read item
    // so a re-open does not write a second time.
    if (!entry.read && typeof ctx.dispatch === "function") {
      ctx.dispatch({ type: "MarkActivityRead", id: entry.id });
    }
    navigate(href);
  });
  return li;
}

function createActivityView() {
  const root = el("div");
  const header = el("h2");

  function update(st, ctx) {
    const t = ctx.t;
    setText(header, t("activity.title"));
    if (!st.activityLoaded) {
      replaceChildren(root, [header, t("common.loading")]);
      return;
    }
    const entries = Array.isArray(st.activityFeed) ? st.activityFeed : [];
    if (entries.length === 0) {
      replaceChildren(root, [header, t("activity.empty")]);
      return;
    }
    const feed = el("div", { class: "activity-feed" });
    for (const group of groupActivityFeed(entries)) {
      const list = el("ul", { class: "activity-list" });
      for (const entry of group.rows) {
        list.appendChild(createActivityItem(entry, ctx));
      }
      feed.appendChild(
        el("section", { class: "activity-grain" }, [
          el("h3", null, group.title),
          list,
        ])
      );
    }
    replaceChildren(root, [header, feed]);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical across
// renders (the core shell view swaps pageArea only when the node changes).
const activityViews = new WeakMap();

function renderActivityRoute(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? activityViews.get(doc) : null;
  if (!view) {
    view = createActivityView();
    if (doc) {
      activityViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
}

registerRoute("activity", renderActivityRoute);

// Bootstrap starts the single poll chain for a user session and stops it for
// visitors/guests. Navigating to #/activity only selects the page and never
// starts another chain.
registerMessage("BootstrapLoaded", (st) => {
  if (st.session && st.session.hasUser) {
    startActivityPoll();
  } else {
    stopActivityPoll();
  }
});

registerMessage("MarkActivityRead", (st, msg) => {
  void markActivityRead(msg.id);
});
