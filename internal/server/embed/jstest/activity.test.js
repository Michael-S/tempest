import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/activity.js");
const {
  ACTIVITY_FEED_CAP,
  ACTIVITY_POLL_MS,
  dispatch,
  pollActivity,
  resetState,
  state,
} = await import("../shell/state.js");
const { createShellView } = await import("../shell/views/shell.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);
const tr = makeL10N(enCatalog).t;

function userSession() {
  return { hasUser: true, isAdmin: false, isAnonymous: false, locale: "en" };
}

function guestSession() {
  return { hasUser: false, isAdmin: false, isAnonymous: true, locale: "en" };
}

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

function entry(id, extra = {}) {
  return {
    id,
    grainId: "g1",
    grainTitle: "Grain One",
    path: "",
    threadPath: "",
    typeId: 1,
    title: "Event " + id,
    body: "",
    created: 0,
    read: false,
    ...extra,
  };
}

// makeBridge is a small fake of the activity/notification bridge endpoints.
// It records every request and lets a test override or defer any endpoint.
function makeBridge() {
  const calls = [];
  const handlers = {
    activity: () => response(200, { events: [], next: 0, unread: 0 }),
    notifications: () => response(200, { notifications: [] }),
    read: () => response(200, { unread: 0 }),
    dismiss: () => response(200, {}),
  };
  const deferred = {};
  const pending = {};

  async function fetchImpl(path, init) {
    const method = (init && init.method) || "GET";
    const headers = (init && init.headers) || {};
    const rawBody =
      init && typeof init.body === "string" && init.body !== ""
        ? init.body
        : "";
    const body = rawBody !== "" ? JSON.parse(rawBody) : undefined;
    const call = {
      method,
      path,
      headers,
      body,
      rawBody,
      name: "",
      param: "",
      since: 0,
    };
    calls.push(call);

    if (method === "GET" && path.startsWith("/shell/api/activity?")) {
      call.name = "activity";
      const query = path.slice(path.indexOf("?") + 1);
      call.since = Number(new URLSearchParams(query).get("since") || 0);
    } else if (method === "GET" && path === "/shell/api/notifications") {
      call.name = "notifications";
    } else if (method === "POST" && path === "/shell/api/activity/read") {
      call.name = "read";
    } else {
      const match = path.match(/^\/shell\/api\/notifications\/(.+)\/dismiss$/);
      if (method === "POST" && match) {
        call.name = "dismiss";
        call.param = decodeURIComponent(match[1]);
      }
    }
    if (call.name === "") {
      return response(404, { error: "not found" });
    }
    if (deferred[call.name]) {
      deferred[call.name] = false;
      return new Promise((resolve) => {
        pending[call.name] = resolve;
      });
    }
    return handlers[call.name](call);
  }

  return {
    calls,
    fetch: fetchImpl,
    setHandler(name, fn) {
      handlers[name] = fn;
    },
    deferNext(name) {
      deferred[name] = true;
    },
    hasPending(name) {
      return typeof pending[name] === "function";
    },
    resolve(name, status, body) {
      const resolve = pending[name];
      pending[name] = null;
      resolve(response(status, body));
    },
    callsFor(name) {
      return calls.filter((call) => call.name === name);
    },
  };
}

function setup(bridge) {
  const dom = installDOM();
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  if (bridge) {
    configureAPI({ csrf: "csrf-token", fetch: bridge.fetch });
  }
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  return { ...dom, root, view, bridge };
}

async function settle(ticks = 12) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

// captureLongTimers replaces setTimeout for >= 1 s delays so a test can fire
// the 30 s poll tick itself; short 0 ms settle timers still run normally.
function captureLongTimers() {
  const realSetTimeout = globalThis.setTimeout;
  const timers = [];
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (typeof ms === "number" && ms >= 1000) {
      timers.push({ fn, ms, fired: false });
      return timers.length;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  return {
    timers,
    restore() {
      globalThis.setTimeout = realSetTimeout;
    },
    pending(ms) {
      return timers.filter((timer) => !timer.fired && timer.ms === ms);
    },
    async fire(ms) {
      const timer = timers.find(
        (candidate) => !candidate.fired && candidate.ms === ms
      );
      if (!timer) {
        throw new Error(`no pending ${ms} ms timer`);
      }
      timer.fired = true;
      timer.fn();
    },
  };
}

test("poll chain starts once for a user, never for a guest, and navigation does not restart it", async () => {
  const timers = captureLongTimers();
  try {
    const bridge = makeBridge();
    setup(bridge);

    dispatch({ type: "BootstrapLoaded", session: guestSession() });
    await settle();
    assert.equal(bridge.callsFor("activity").length, 0);
    assert.equal(bridge.callsFor("notifications").length, 0);
    assert.equal(state.activityPolling, false);
    assert.equal(timers.timers.length, 0);

    dispatch({ type: "BootstrapLoaded", session: userSession() });
    await settle();
    assert.equal(bridge.callsFor("activity").length, 1);
    assert.equal(bridge.callsFor("activity")[0].since, 0);
    assert.equal(bridge.callsFor("notifications").length, 1);
    assert.equal(state.activityPolling, true);
    assert.equal(timers.pending(ACTIVITY_POLL_MS).length, 1);

    // A repeat bootstrap and navigating to the activity page keep the single
    // chain instead of starting another one.
    dispatch({ type: "BootstrapLoaded", session: userSession() });
    dispatch({ type: "Navigate", hash: "#/activity" });
    await settle();
    assert.equal(bridge.callsFor("activity").length, 1);
    assert.equal(bridge.callsFor("notifications").length, 1);
    assert.equal(timers.timers.filter((t) => t.ms === ACTIVITY_POLL_MS).length, 1);
    assert.equal(state.focus.name, "activity");
  } finally {
    timers.restore();
  }
});

test("second tick uses the next cursor and never overlaps the first", async () => {
  const timers = captureLongTimers();
  try {
    const bridge = makeBridge();
    bridge.setHandler("activity", (call) =>
      response(200, {
        events: [],
        next: call.since === 0 ? 12 : 13,
        unread: 0,
      })
    );
    setup(bridge);

    dispatch({ type: "BootstrapLoaded", session: userSession() });
    await settle();
    assert.equal(bridge.callsFor("activity").length, 1);
    assert.equal(state.activityNext, 12);
    assert.equal(timers.pending(ACTIVITY_POLL_MS).length, 1);

    bridge.deferNext("activity");
    await timers.fire(ACTIVITY_POLL_MS);
    await settle();
    assert.equal(bridge.callsFor("activity").length, 2);
    assert.equal(bridge.callsFor("activity")[1].since, 12);
    assert.equal(bridge.hasPending("activity"), true);
    // The next timer is scheduled only after this tick settles.
    assert.equal(timers.pending(ACTIVITY_POLL_MS).length, 0);

    // A manual tick while one is in flight is refused.
    assert.equal(await pollActivity(12), false);
    await settle();
    assert.equal(bridge.callsFor("activity").length, 2);

    bridge.resolve("activity", 200, { events: [], next: 13, unread: 0 });
    await settle();
    assert.equal(state.activityNext, 13);
    assert.equal(timers.pending(ACTIVITY_POLL_MS).length, 1);

    await timers.fire(ACTIVITY_POLL_MS);
    await settle();
    assert.equal(bridge.callsFor("activity").length, 3);
    assert.equal(bridge.callsFor("activity")[2].since, 13);
  } finally {
    timers.restore();
  }
});

test("a failed activity fetch keeps the cursor and feed while a failed notifications fetch keeps the strip", async () => {
  const timers = captureLongTimers();
  try {
    const bridge = makeBridge();
    const page = entry(1, { grainId: "gA", grainTitle: "Grain A", title: "First" });
    const strip = {
      id: "n1",
      grainId: "gA",
      grainTitle: "Grain A",
      caption: "Recording",
      created: 0,
    };
    let activityTicks = 0;
    let notificationTicks = 0;
    bridge.setHandler("activity", () => {
      activityTicks += 1;
      if (activityTicks === 1) {
        return response(200, { events: [page], next: 10, unread: 2 });
      }
      return response(500, { error: "activity unavailable" });
    });
    bridge.setHandler("notifications", () => {
      notificationTicks += 1;
      if (notificationTicks === 1) {
        return response(200, { notifications: [strip] });
      }
      return response(500, { error: "notifications unavailable" });
    });
    setup(bridge);

    dispatch({ type: "BootstrapLoaded", session: userSession() });
    await settle();
    assert.equal(state.activityNext, 10);
    assert.equal(state.unreadActivity, 2);
    assert.deepEqual(
      state.activityFeed.map((item) => item.id),
      [1]
    );
    assert.deepEqual(
      state.ongoingNotifications.map((item) => item.id),
      ["n1"]
    );

    await timers.fire(ACTIVITY_POLL_MS);
    await settle();
    assert.equal(bridge.callsFor("activity").length, 2);
    assert.equal(bridge.callsFor("activity")[1].since, 10);
    assert.deepEqual(state.errors, ["activity unavailable"]);
    assert.equal(state.activityNext, 10);
    assert.equal(state.unreadActivity, 2);
    assert.deepEqual(
      state.activityFeed.map((item) => item.id),
      [1]
    );
    assert.deepEqual(
      state.ongoingNotifications.map((item) => item.id),
      ["n1"]
    );
    assert.equal(timers.pending(ACTIVITY_POLL_MS).length, 1);

    // The retry still asks for the old cursor, not the failed round's next.
    await timers.fire(ACTIVITY_POLL_MS);
    await settle();
    assert.equal(bridge.callsFor("activity").length, 3);
    assert.equal(bridge.callsFor("activity")[2].since, 10);
  } finally {
    timers.restore();
  }
});

test("since=0 replaces the feed while later ticks merge, dedupe and cap", () => {
  setup();
  dispatch({
    type: "ActivityResult",
    since: 0,
    events: [entry(3), entry(2)],
    next: 3,
    unread: 1,
  });
  assert.deepEqual(
    state.activityFeed.map((item) => item.id),
    [3, 2]
  );
  assert.equal(state.activityLoaded, true);
  assert.equal(state.activityNext, 3);
  assert.equal(state.unreadActivity, 1);

  dispatch({
    type: "ActivityResult",
    since: 3,
    events: [entry(5), entry(3)],
    next: 5,
    unread: -1,
  });
  assert.deepEqual(
    state.activityFeed.map((item) => item.id),
    [5, 3, 2]
  );
  assert.equal(state.activityNext, 5);
  assert.equal(state.unreadActivity, 1);

  dispatch({
    type: "ActivityResult",
    since: 0,
    events: [entry(9)],
    next: 9,
    unread: 0,
  });
  assert.deepEqual(
    state.activityFeed.map((item) => item.id),
    [9]
  );
  assert.equal(state.unreadActivity, 0);

  const base = [];
  for (let id = ACTIVITY_FEED_CAP; id >= 1; id--) {
    base.push(entry(id));
  }
  dispatch({
    type: "ActivityResult",
    since: 0,
    events: base,
    next: ACTIVITY_FEED_CAP,
    unread: 0,
  });
  const incoming = [];
  for (let id = ACTIVITY_FEED_CAP + 10; id > ACTIVITY_FEED_CAP; id--) {
    incoming.push(entry(id));
  }
  incoming.push(entry(ACTIVITY_FEED_CAP + 5));
  dispatch({
    type: "ActivityResult",
    since: ACTIVITY_FEED_CAP,
    events: incoming,
    next: ACTIVITY_FEED_CAP + 10,
    unread: 0,
  });
  assert.equal(state.activityFeed.length, ACTIVITY_FEED_CAP);
  assert.equal(state.activityFeed[0].id, ACTIVITY_FEED_CAP + 10);
  assert.equal(state.activityFeed[ACTIVITY_FEED_CAP - 1].id, 11);
  assert.equal(
    new Set(state.activityFeed.map((item) => item.id)).size,
    ACTIVITY_FEED_CAP
  );
});

test("bell count, loading/empty states and the grouped activity page", () => {
  const { root, view } = setup();
  state.session = userSession();
  state.unreadActivity = 4;

  view.update(state);
  const bell = root
    .querySelectorAll("a")
    .find((a) => a.getAttribute("href") === "#/activity");
  assert.ok(bell);
  assert.equal(bell.textContent, tr("nav.activity_count", 4));
  assert.ok(bell.classList.contains("activity-bell"));

  state.focus = { name: "activity", params: {} };
  state.activityLoaded = false;
  state.activityFeed = [];
  view.update(state);
  assert.match(root.querySelector(".shell-page").textContent, /Loading\.\.\./);

  state.activityLoaded = true;
  state.activityFeed = [];
  view.update(state);
  assert.match(
    root.querySelector(".shell-page").textContent,
    /No activity yet\./
  );

  const created = Math.floor(new Date(2026, 0, 2, 3, 4, 0).getTime() / 1000);
  state.activityFeed = [
    entry(3, {
      grainId: "gA",
      grainTitle: "Grain A",
      path: "/notes/1",
      title: "Comment A1",
      created,
      read: false,
    }),
    entry(2, {
      grainId: "gB",
      grainTitle: "Grain B",
      path: "",
      title: "Comment B1",
      created,
      read: true,
    }),
    entry(1, {
      grainId: "gA",
      grainTitle: "Grain A",
      path: "/more",
      title: "Comment A2",
      created,
      read: false,
    }),
  ];
  view.update(state);

  const header = root.querySelector(".shell-page h2");
  assert.equal(header.textContent, tr("activity.title"));
  const sections = root.querySelectorAll(".activity-grain");
  assert.equal(sections.length, 2);
  assert.equal(sections[0].querySelector("h3").textContent, "Grain A");
  assert.equal(sections[1].querySelector("h3").textContent, "Grain B");

  const aItems = sections[0].querySelectorAll("li.activity-item");
  assert.equal(aItems.length, 2);
  assert.ok(aItems[0].classList.contains("activity-item--unread"));
  assert.ok(aItems[1].classList.contains("activity-item--unread"));
  const aLink = aItems[0].querySelector("a");
  assert.equal(aLink.getAttribute("href"), "#/grain/gA/notes/1");
  assert.equal(aLink.querySelector(".activity-time").textContent, "2026-01-02 03:04");
  assert.ok(aLink.textContent.startsWith("Comment A1"));
  assert.equal(
    aItems[1].querySelector("a").getAttribute("href"),
    "#/grain/gA/more"
  );

  const bItems = sections[1].querySelectorAll("li.activity-item");
  assert.equal(bItems.length, 1);
  assert.ok(!bItems[0].classList.contains("activity-item--unread"));
  const bLink = bItems[0].querySelector("a");
  assert.equal(bLink.getAttribute("href"), "#/grain/gB");
  assert.ok(bLink.textContent.startsWith("Comment B1"));
});

test("clicking an unread activity item marks it read with the endpoint payload and navigates", async () => {
  const previousLocation = globalThis.location;
  globalThis.location = { hash: "" };
  try {
    const bridge = makeBridge();
    bridge.setHandler("read", () => response(200, { unread: 1 }));
    const { root, view } = setup(bridge);
    state.session = userSession();
    state.unreadActivity = 2;
    state.activityLoaded = true;
    state.focus = { name: "activity", params: {} };
    state.activityFeed = [
      entry(7, {
        grainId: "g1",
        grainTitle: "Grain One",
        path: "/p/1",
        title: "Unread item",
        read: false,
      }),
      entry(6, {
        grainId: "g1",
        grainTitle: "Grain One",
        path: "",
        title: "Read item",
        read: true,
      }),
    ];
    view.update(state);

    const unreadLink = root.querySelector(".activity-item--unread a");
    assert.ok(unreadLink);
    assert.equal(unreadLink.getAttribute("href"), "#/grain/g1/p/1");
    unreadLink.click();
    assert.equal(globalThis.location.hash, "#/grain/g1/p/1");

    const readCalls = bridge.callsFor("read");
    assert.equal(readCalls.length, 1);
    assert.equal(readCalls[0].method, "POST");
    assert.equal(readCalls[0].path, "/shell/api/activity/read");
    assert.deepEqual(readCalls[0].body, { ids: [7] });
    assert.equal(readCalls[0].headers["X-Tempest-CSRF"], "csrf-token");

    await settle();
    assert.equal(
      state.activityFeed.find((item) => item.id === 7).read,
      true
    );
    assert.equal(state.unreadActivity, 1);
    view.update(state);
    assert.equal(root.querySelectorAll(".activity-item--unread").length, 0);

    // Clicking an already-read item navigates but sends no second POST.
    const items = root.querySelectorAll("li.activity-item");
    const readLink = items[1].querySelector("a");
    readLink.click();
    assert.equal(globalThis.location.hash, "#/grain/g1");
    await settle();
    assert.equal(bridge.callsFor("read").length, 1);
  } finally {
    if (previousLocation === undefined) {
      delete globalThis.location;
    } else {
      globalThis.location = previousLocation;
    }
  }
});

test("ongoing notification strip renders only when non-empty with caption fallback", () => {
  const { root, view } = setup();
  state.session = userSession();
  view.update(state);
  assert.equal(root.querySelector(".ongoing-notifications"), null);

  state.ongoingNotifications = [
    {
      id: "n1",
      grainId: "g1",
      grainTitle: "Grain One",
      caption: "Recording",
      created: 0,
    },
    {
      id: "n/1",
      grainId: "g2",
      grainTitle: "Grain Two",
      caption: "",
      created: 0,
    },
  ];
  view.update(state);

  const strip = root.querySelector(".ongoing-notifications");
  assert.ok(strip);
  assert.equal(strip.getAttribute("role"), "status");
  const content = root.querySelector(".main-ui__content");
  assert.equal(content.children[0], strip);
  const list = strip.querySelector(".ongoing-notifications__list");
  const rows = list.querySelectorAll("li.ongoing-notification");
  assert.equal(rows.length, 2);

  const firstLink = rows[0].querySelector("a");
  assert.equal(firstLink.getAttribute("href"), "#/grain/g1");
  assert.equal(firstLink.textContent, "Grain One");
  assert.equal(rows[0].children[1].textContent, tr("grain.ongoing_label", "Recording"));
  const firstButton = rows[0].querySelector(
    "button.ongoing-notification__dismiss"
  );
  assert.equal(firstButton.textContent, tr("common.dismiss"));

  const secondLink = rows[1].querySelector("a");
  assert.equal(secondLink.getAttribute("href"), "#/grain/g2");
  assert.equal(secondLink.textContent, "Grain Two");
  assert.equal(
    rows[1].children[1].textContent,
    tr("grain.ongoing_label", tr("grain.ongoing"))
  );

  state.ongoingNotifications = [];
  view.update(state);
  assert.equal(root.querySelector(".ongoing-notifications"), null);
});

test("dismiss removes the strip entry on success and keeps it with an error on failure", async () => {
  const bridge = makeBridge();
  bridge.setHandler("dismiss", (call) => {
    if (call.param === "n1") {
      return response(200, {});
    }
    return response(500, { error: "dismiss failed" });
  });
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.ongoingNotifications = [
    {
      id: "n1",
      grainId: "g1",
      grainTitle: "Grain One",
      caption: "Recording",
      created: 0,
    },
    {
      id: "n/1",
      grainId: "g2",
      grainTitle: "Grain Two",
      caption: "Recording two",
      created: 0,
    },
  ];
  view.update(state);

  const firstDismiss = root.querySelector(
    "button.ongoing-notification__dismiss"
  );
  firstDismiss.click();
  const firstCall = bridge.callsFor("dismiss")[0];
  assert.equal(firstCall.method, "POST");
  assert.equal(firstCall.path, "/shell/api/notifications/n1/dismiss");
  assert.equal(firstCall.headers["X-Tempest-CSRF"], "csrf-token");
  await settle();

  assert.deepEqual(
    state.ongoingNotifications.map((item) => item.id),
    ["n/1"]
  );
  view.update(state);
  let rows = root.querySelectorAll("li.ongoing-notification");
  assert.equal(rows.length, 1);
  assert.equal(rows[0].querySelector("a").getAttribute("href"), "#/grain/g2");

  // The remaining id is encoded in the path; its failure leaves it in place.
  rows[0].querySelector("button.ongoing-notification__dismiss").click();
  await settle();
  const dismissCalls = bridge.callsFor("dismiss");
  assert.equal(dismissCalls.length, 2);
  assert.equal(
    dismissCalls[1].path,
    "/shell/api/notifications/n%2F1/dismiss"
  );
  assert.deepEqual(state.errors, ["dismiss failed"]);
  assert.deepEqual(
    state.ongoingNotifications.map((item) => item.id),
    ["n/1"]
  );
  view.update(state);
  rows = root.querySelectorAll("li.ongoing-notification");
  assert.equal(rows.length, 1);
  assert.equal(
    rows[0].querySelector("button.ongoing-notification__dismiss").textContent,
    tr("common.dismiss")
  );
});
