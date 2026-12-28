import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/account.js");
const {
  avatarSrc,
  formatSessionTime,
} = await import("../shell/views/account.js");
const {
  dispatch,
  resetState,
  resetAccountProfile,
  resetAccountSessions,
  saveAccountProfile,
  revokeAccountSession,
  state,
  uploadAvatar,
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
  const text =
    typeof body === "string" ? body : JSON.stringify(body === undefined ? {} : body);
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => text,
  };
}

const PROFILE = {
  accountId: "acct1",
  displayName: "Alice",
  handle: "alice_1",
  pronouns: "female",
  avatarUrl: "http://example.com/avatar/acct1/64",
  emailNotifications: true,
};

function sessionRow(id, prefix, extra = {}) {
  return {
    id,
    idPrefix: prefix,
    current: false,
    createdAt: "",
    lastSeenAt: "",
    userAgent: "TestBrowser/1.0",
    remoteAddr: "203.0.113.9",
    ...extra,
  };
}

// makeBridge fakes every account page endpoint, records every request and
// lets a test override any endpoint with a handler (including a deferred one).
function makeBridge() {
  const calls = [];
  const handlers = {};
  const defaults = {
    listSessions: () =>
      response(200, {
        sessions: [
          sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
          sessionRow("OTHER-FULL-ID-456", "OTHER-FU"),
        ],
      }),
    revokeOne: () => response(200, { current: false }),
    revokeAll: () => response(200, {}),
    getProfile: () => response(200, PROFILE),
    saveProfile: (call) => response(200, { ...PROFILE, ...(call.jsonBody || {}) }),
    uploadAvatar: () =>
      response(200, {
        avatarUrl: PROFILE.avatarUrl,
        sizes: [64, 256],
      }),
    convertIntent: () => response(200, { ok: true }),
    getConversion: () =>
      response(200, {
        mode: "convert",
        counts: {
          grains: 2,
          keyringEntries: 1,
          grants: 3,
          orgMembers: 0,
          packages: 0,
          apiTokens: 0,
          activity: 4,
          ongoingNotifications: 0,
          publishedSites: 1,
          transfers: 0,
        },
        conflicts: [
          {
            grainId: "g1",
            title: "Grain One",
            kinds: ["keyring", "grant"],
          },
          { grainId: "", title: "Org One", kinds: ["org"] },
        ],
      }),
    confirmConversion: () =>
      response(200, { ok: true, mode: "convert", counts: {} }),
    cancelConversion: () => response(200, { ok: true }),
  };

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const headers = init.headers || {};
    const body = init.body;
    let jsonBody;
    if (typeof body === "string" && body !== "") {
      try {
        jsonBody = JSON.parse(body);
      } catch {
        jsonBody = undefined;
      }
    }
    const call = {
      method,
      path,
      headers,
      body,
      jsonBody,
      name: "",
      param: "",
      credentials: init.credentials,
    };
    calls.push(call);

    const match = path.match(/^\/account\/sessions\/([^/]+)\/revoke$/);
    if (method === "GET" && path === "/account/sessions") {
      call.name = "listSessions";
    } else if (method === "POST" && path === "/account/sessions/revoke-all") {
      call.name = "revokeAll";
    } else if (method === "POST" && match) {
      call.name = "revokeOne";
      call.param = decodeURIComponent(match[1]);
    } else if (method === "GET" && path === "/account/profile") {
      call.name = "getProfile";
    } else if (method === "POST" && path === "/account/profile") {
      call.name = "saveProfile";
    } else if (method === "POST" && path === "/account/avatar") {
      call.name = "uploadAvatar";
    } else if (method === "POST" && path === "/account/convert-intent") {
      call.name = "convertIntent";
    } else if (method === "GET" && path === "/account/conversion") {
      call.name = "getConversion";
    } else if (method === "POST" && path === "/account/conversion/confirm") {
      call.name = "confirmConversion";
    } else if (method === "POST" && path === "/account/conversion/cancel") {
      call.name = "cancelConversion";
    }
    if (call.name === "") {
      return response(404, { error: "not found" });
    }
    const handler = handlers[call.name] || defaults[call.name];
    return handler(call);
  }

  return {
    calls,
    fetch: fetchImpl,
    setHandler(name, fn) {
      handlers[name] = fn;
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

// Enter a route the way main.js does: bootstrap the session, then Navigate.
async function enterRoute(bridge, hash, session = userSession()) {
  dispatch({ type: "BootstrapLoaded", session });
  dispatch({ type: "Navigate", hash });
  await settle();
}

function localISO(...parts) {
  return new Date(...parts).toISOString();
}

function localTime(...parts) {
  const d = new Date(...parts);
  const p = (n) => String(n).padStart(2, "0");
  return (
    `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ` +
    `${p(d.getHours())}:${p(d.getMinutes())}`
  );
}

test("sessions page loads on route enter and renders current row, prefixes, times and revoke controls", async () => {
  const bridge = makeBridge();
  const created = localISO(2026, 0, 2, 3, 4, 0);
  const seen = localISO(2026, 0, 3, 4, 5, 0);
  bridge.setHandler("listSessions", () =>
    response(200, {
      sessions: [
        sessionRow("CURRENT-FULL-ID-123", "CURRENT-", {
          current: true,
          createdAt: created,
          lastSeenAt: seen,
          userAgent: "Firefox",
          remoteAddr: "198.51.100.7",
        }),
        sessionRow("OTHER-FULL-ID-456", "OTHER-FU", {
          createdAt: created,
          lastSeenAt: "",
          userAgent: "",
          remoteAddr: "",
        }),
      ],
    })
  );
  const { root, view } = setup(bridge);

  await enterRoute(bridge, "#/account/sessions");
  assert.equal(state.focus.name, "account/sessions");
  assert.equal(bridge.callsFor("listSessions").length, 1);
  const get = bridge.callsFor("listSessions")[0];
  assert.equal(get.method, "GET");
  assert.equal(get.credentials, "same-origin");
  assert.equal(state.accountSessionsLoaded, true);

  view.update(state);
  const page = root.querySelector(".shell-page .account-sessions");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.active_sessions"));
  const help = page.querySelector(".account-sessions__help");
  assert.equal(help.textContent, tr("sessions.revoke_help"));

  const rows = page.querySelectorAll("li.account-session");
  assert.equal(rows.length, 2);

  const current = rows[0];
  assert.ok(current.classList.contains("account-session--current"));
  assert.equal(
    current.querySelector(".account-session__browser").textContent,
    "Firefox"
  );
  assert.equal(
    current.querySelector(".account-session__id").textContent,
    tr("sessions.session_id", "CURRENT-")
  );
  assert.equal(
    current.querySelector(".account-session__address").textContent,
    "198.51.100.7"
  );
  assert.equal(
    current.querySelector(".account-session__created").textContent,
    tr("sessions.signed_in", localTime(2026, 0, 2, 3, 4, 0))
  );
  assert.equal(
    current.querySelector(".account-session__seen").textContent,
    tr("sessions.last_seen", localTime(2026, 0, 3, 4, 5, 0))
  );
  assert.equal(
    current.querySelector(".account-session__current").textContent,
    tr("sessions.this_device")
  );
  assert.equal(current.querySelector(".account-session__revoke"), null);

  const other = rows[1];
  assert.ok(!other.classList.contains("account-session--current"));
  assert.equal(
    other.querySelector(".account-session__browser").textContent,
    tr("sessions.unknown_browser")
  );
  assert.equal(other.querySelector(".account-session__address"), null);
  assert.equal(other.querySelector(".account-session__created").textContent,
    tr("sessions.signed_in", localTime(2026, 0, 2, 3, 4, 0)));
  assert.equal(other.querySelector(".account-session__seen"), null);
  assert.equal(other.querySelector(".account-session__current"), null);
  const revoke = other.querySelector("button.account-session__revoke");
  assert.ok(revoke);
  assert.equal(revoke.textContent, tr("common.revoke"));

  // Full session ids never appear in the DOM text; only the prefixes do.
  assert.ok(!page.textContent.includes("CURRENT-FULL-ID-123"));
  assert.ok(!page.textContent.includes("OTHER-FULL-ID-456"));
  assert.ok(page.textContent.includes("OTHER-FU"));
});

test("sessions page shows loading and empty states and omits zero or unparseable times", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);

  dispatch({ type: "BootstrapLoaded", session: userSession() });
  state.focus = { name: "account/sessions", params: {} };
  state.accountSessionsLoaded = false;
  view.update(state);
  assert.match(root.querySelector(".shell-page").textContent, /Loading\.\.\./);

  state.accountSessionsLoaded = true;
  state.accountSessions = [];
  view.update(state);
  assert.equal(
    root.querySelector(".shell-page .account-sessions").textContent,
    tr("nav.active_sessions") + tr("sessions.empty")
  );

  state.accountSessions = [
    sessionRow("id1", "pre1", {
      current: true,
      createdAt: "",
      lastSeenAt: "0001-01-01T00:00:00Z",
    }),
    sessionRow("id2", "pre2", {
      createdAt: "not-a-date",
      lastSeenAt: "0001-01-01T00:00:00Z",
    }),
  ];
  view.update(state);
  assert.equal(root.querySelector(".account-session__created"), null);
  assert.equal(root.querySelector(".account-session__seen"), null);

  assert.equal(formatSessionTime(""), "");
  assert.equal(formatSessionTime(null), "");
  assert.equal(formatSessionTime("0001-01-01T00:00:00Z"), "");
  assert.equal(formatSessionTime("garbage"), "");
  assert.equal(
    formatSessionTime(localISO(2026, 4, 6, 7, 8, 0)),
    localTime(2026, 4, 6, 7, 8, 0)
  );
});

test("sessions load failure renders the server error and keeps no stale rows", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.accountSessionsLoaded = true;
  state.accountSessions = [sessionRow("old", "OLDPREFI", { current: true })];

  bridge.setHandler("listSessions", () =>
    response(500, { error: "could not list sessions" })
  );
  dispatch({ type: "Navigate", hash: "#/account/sessions" });
  await settle();
  assert.equal(state.accountSessions.length, 0);
  assert.equal(state.accountSessionsLoaded, false);
  assert.equal(state.accountSessionsError, "could not list sessions");
  view.update(state);
  const page = root.querySelector(".shell-page .account-sessions");
  assert.equal(
    page.querySelector(".account-sessions__error").textContent,
    "could not list sessions"
  );
  assert.equal(page.querySelectorAll("li.account-session").length, 0);

  // A malformed 200 body reports the list-read message, not a generic one.
  bridge.setHandler("listSessions", () => response(200, { sessions: "nope" }));
  dispatch({ type: "Navigate", hash: "#/account/sessions" });
  await settle();
  assert.equal(state.accountSessionsError, tr("errors.session_list_read"));
});

test("revoking one session confirms with the prefix, posts the encoded id, removes locally and reloads", async () => {
  const bridge = makeBridge();
  const { root, view, window } = setup(bridge);
  state.session = userSession();
  state.accountSessionsLoaded = true;
  state.accountSessions = [
    sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
    sessionRow("other/id?x=1", "other/id", { current: false }),
  ];
  state.focus = { name: "account/sessions", params: {} };
  view.update(state);

  const confirms = [];
  window.confirm = (msg) => {
    confirms.push(msg);
    return false;
  };
  root.querySelector("button.account-session__revoke").click();
  assert.deepEqual(confirms, [tr("sessions.revoke_confirm", "other/id")]);
  assert.equal(bridge.callsFor("revokeOne").length, 0);

  window.confirm = (msg) => {
    confirms.push(msg);
    return true;
  };
  let resolveReload;
  let reloadStarted = false;
  bridge.setHandler("listSessions", () => {
    reloadStarted = true;
    // At this point the local removal must already have happened.
    assert.deepEqual(
      state.accountSessions.map((s) => s.id),
      ["CURRENT-FULL-ID-123"]
    );
    return new Promise((resolve) => {
      resolveReload = resolve;
    });
  });

  root.querySelector("button.account-session__revoke").click();
  await settle();
  const posts = bridge.callsFor("revokeOne");
  assert.equal(posts.length, 1);
  assert.equal(posts[0].method, "POST");
  assert.equal(
    posts[0].path,
    "/account/sessions/other%2Fid%3Fx%3D1/revoke"
  );
  assert.equal(posts[0].param, "other/id?x=1");
  assert.equal(posts[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(reloadStarted, true);
  assert.ok(resolveReload);

  resolveReload(
    response(200, {
      sessions: [sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true })],
    })
  );
  await settle();
  assert.equal(state.accountSessions.length, 1);
  assert.equal(state.accountSessions[0].current, true);
  view.update(state);
  assert.equal(root.querySelectorAll("li.account-session").length, 1);
  assert.equal(root.querySelector("button.account-session__revoke"), null);

  // A failed revoke appends the server error and leaves the list in place.
  state.accountSessions = [
    sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
    sessionRow("other-2", "other-2!", { current: false }),
  ];
  view.update(state);
  bridge.setHandler("revokeOne", () =>
    response(404, { error: "no such session" })
  );
  root.querySelector("button.account-session__revoke").click();
  await settle();
  assert.deepEqual(state.errors, ["no such session"]);
  assert.equal(state.accountSessions.length, 2);
});

test("revoke all is shown only with other sessions, confirms and reloads keeping the current one", async () => {
  const bridge = makeBridge();
  const { root, view, window } = setup(bridge);
  state.session = userSession();
  state.accountSessionsLoaded = true;
  state.accountSessions = [
    sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
  ];
  state.focus = { name: "account/sessions", params: {} };
  view.update(state);
  assert.equal(root.querySelector(".account-sessions__revoke-all"), null);

  state.accountSessions = [
    sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
    sessionRow("OTHER-FULL-ID-456", "OTHER-FU", { current: false }),
  ];
  view.update(state);
  const button = root.querySelector("button.account-sessions__revoke-all");
  assert.ok(button);
  assert.equal(button.textContent, tr("sessions.revoke_all"));

  const confirms = [];
  window.confirm = (msg) => {
    confirms.push(msg);
    return false;
  };
  button.click();
  assert.deepEqual(confirms, [tr("sessions.revoke_all_confirm")]);
  assert.equal(bridge.callsFor("revokeAll").length, 0);

  window.confirm = () => true;
  bridge.setHandler("listSessions", () =>
    response(200, {
      sessions: [sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true })],
    })
  );
  button.click();
  await settle();
  const posts = bridge.callsFor("revokeAll");
  assert.equal(posts.length, 1);
  assert.equal(posts[0].path, "/account/sessions/revoke-all");
  assert.equal(posts[0].method, "POST");
  assert.equal(posts[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.accountSessions.length, 1);
  assert.equal(state.accountSessions[0].current, true);
  view.update(state);
  assert.equal(root.querySelectorAll("li.account-session").length, 1);
  assert.equal(root.querySelector(".account-sessions__revoke-all"), null);
});

test("profile page loads on route enter and renders the exact fields, options and avatar", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);

  await enterRoute(bridge, "#/account/profile");
  assert.equal(bridge.callsFor("getProfile").length, 1);
  assert.equal(bridge.callsFor("getProfile")[0].method, "GET");
  assert.equal(state.accountProfileLoaded, true);

  view.update(state);
  const page = root.querySelector(".shell-page .account-profile");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("nav.account_profile"));
  assert.equal(page.querySelector(".account-profile__error"), null);
  assert.equal(page.querySelector(".account-profile__saved"), null);

  const img = page.querySelector("img.account-profile__avatar");
  assert.ok(img);
  assert.equal(img.getAttribute("src"), PROFILE.avatarUrl);
  assert.equal(img.getAttribute("alt"), "Alice");
  assert.equal(img.getAttribute("width"), "64");
  assert.equal(img.getAttribute("height"), "64");

  const display = page.querySelector("#profile-display-name");
  assert.equal(display.getAttribute("name"), "displayName");
  assert.equal(display.getAttribute("maxlength"), "64");
  assert.equal(display.getAttribute("autocomplete"), "name");
  assert.equal(display.value, "Alice");
  assert.ok(page.querySelector('label[for="profile-display-name"]'));

  const handle = page.querySelector("#profile-handle");
  assert.equal(handle.getAttribute("name"), "handle");
  assert.equal(handle.getAttribute("maxlength"), "32");
  assert.equal(handle.getAttribute("autocomplete"), "username");
  assert.equal(handle.value, "alice_1");
  assert.ok(page.querySelector('label[for="profile-handle"]'));

  const select = page.querySelector("#profile-pronouns");
  assert.equal(select.getAttribute("name"), "pronouns");
  const options = select.querySelectorAll("option");
  assert.deepEqual(
    options.map((o) => o.getAttribute("value")),
    ["neutral", "male", "female", "robot"]
  );
  assert.deepEqual(
    options.map((o) => o.textContent),
    [
      tr("profile.pronoun_neutral"),
      tr("profile.pronoun_male"),
      tr("profile.pronoun_female"),
      tr("profile.pronoun_robot"),
    ]
  );
  assert.equal(options[2].hasAttribute("selected"), true);
  assert.equal(options[0].hasAttribute("selected"), false);
  assert.equal(select.value, "female");

  const email = page.querySelector("#profile-email-notifications");
  assert.equal(email.getAttribute("type"), "checkbox");
  assert.equal(email.getAttribute("name"), "emailNotifications");
  assert.equal(email.hasAttribute("checked"), true);

  const avatarInput = page.querySelector("#profile-avatar");
  assert.equal(avatarInput.getAttribute("type"), "file");
  assert.equal(
    avatarInput.getAttribute("accept"),
    "image/png,image/jpeg,image/webp"
  );

  const helps = page.querySelectorAll(".account-profile__help");
  assert.equal(helps.length, 3);
  assert.equal(helps[0].textContent, tr("profile.handle_help"));
  assert.equal(helps[1].textContent, tr("profile.digest_help"));
  assert.equal(helps[2].textContent, tr("profile.avatar_help"));
  const save = page.querySelector("button.account-profile__save");
  assert.equal(save.textContent, tr("common.save"));
  assert.ok(page.querySelector('label[for="profile-pronouns"]'));
  assert.ok(page.querySelector('label[for="profile-email-notifications"]'));
  assert.ok(page.querySelector('label[for="profile-avatar"]'));

  // A profile without an avatar renders no img node.
  state.accountProfile = { ...PROFILE, avatarUrl: "" };
  view.update(state);
  assert.equal(page.querySelector(".account-profile__avatar"), null);

  // Loading state is just the header and the loading text.
  state.accountProfileLoaded = false;
  state.accountProfileError = "";
  view.update(state);
  assert.equal(
    root.querySelector(".shell-page .account-profile").textContent,
    tr("nav.account_profile") + tr("common.loading")
  );
});

test("profile edits update local state and clear saved/error; save posts five fields and refreshes", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.accountProfileLoaded = true;
  state.accountProfile = { ...PROFILE };
  state.accountProfileSaved = true;
  state.accountProfileError = "old error";
  state.focus = { name: "account/profile", params: {} };
  view.update(state);

  // Render one saved flag first so we can watch an edit clear it.
  state.accountProfileError = "";
  view.update(state);
  assert.ok(root.querySelector(".account-profile__saved"));

  const display = root.querySelector("#profile-display-name");
  display.value = "New Name";
  display.dispatchEvent({ type: "input" });
  assert.equal(state.accountProfile.displayName, "New Name");
  assert.equal(state.accountProfileSaved, false);
  assert.equal(state.accountProfileError, "");
  view.update(state);
  assert.equal(root.querySelector(".account-profile__saved"), null);

  const handle = root.querySelector("#profile-handle");
  handle.value = "new_handle";
  handle.dispatchEvent({ type: "input" });
  assert.equal(state.accountProfile.handle, "new_handle");

  const select = root.querySelector("#profile-pronouns");
  select.value = "robot";
  select.dispatchEvent({ type: "change" });
  assert.equal(state.accountProfile.pronouns, "robot");
  view.update(state);
  const options = select.querySelectorAll("option");
  assert.equal(options[3].hasAttribute("selected"), true);
  assert.equal(options[2].hasAttribute("selected"), false);

  const email = root.querySelector("#profile-email-notifications");
  email.checked = false;
  email.dispatchEvent({ type: "change" });
  assert.equal(state.accountProfile.emailNotifications, false);

  // Stable input identity across renders (typing keeps focus and caret).
  const before = root.querySelector("#profile-display-name");
  view.update(state);
  assert.equal(root.querySelector("#profile-display-name"), before);

  bridge.setHandler("saveProfile", (call) =>
    response(200, {
      ...PROFILE,
      ...call.jsonBody,
      handle: String(call.jsonBody.handle).trim(),
    })
  );
  bridge.setHandler("getProfile", () =>
    response(200, {
      ...PROFILE,
      displayName: "New Name",
      handle: "new_handle",
      pronouns: "robot",
      emailNotifications: false,
    })
  );

  root.querySelector("button.account-profile__save").click();
  await settle();
  const saves = bridge.callsFor("saveProfile");
  assert.equal(saves.length, 1);
  assert.equal(saves[0].method, "POST");
  assert.equal(saves[0].headers["Content-Type"], "application/json");
  assert.equal(saves[0].headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(saves[0].jsonBody, {
    displayName: "New Name",
    handle: "new_handle",
    pronouns: "robot",
    avatarUrl: PROFILE.avatarUrl,
    emailNotifications: false,
  });
  assert.equal(bridge.callsFor("getProfile").length, 1);
  assert.equal(state.accountProfileSaved, true);
  assert.equal(state.accountProfileError, "");
  assert.equal(state.accountProfile.displayName, "New Name");
  view.update(state);
  assert.equal(
    root.querySelector(".account-profile__saved").textContent,
    tr("profile.saved")
  );
});

test("profile save failure shows the server message verbatim and clears saved; transport failures fall back", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.accountProfileLoaded = true;
  state.accountProfile = { ...PROFILE };
  state.focus = { name: "account/profile", params: {} };
  view.update(state);

  bridge.setHandler("saveProfile", () =>
    response(400, { error: "handle must not start with a digit" })
  );
  root.querySelector("button.account-profile__save").click();
  await settle();
  assert.equal(state.accountProfileError, "handle must not start with a digit");
  assert.equal(state.accountProfileSaved, false);
  assert.equal(bridge.callsFor("getProfile").length, 0);
  view.update(state);
  assert.equal(
    root.querySelector(".account-profile__error").textContent,
    "handle must not start with a digit"
  );
  assert.equal(root.querySelector(".account-profile__saved"), null);

  // A network failure uses the localized request-failed fallback.
  bridge.setHandler("saveProfile", () => {
    throw new TypeError("network down");
  });
  root.querySelector("button.account-profile__save").click();
  await settle();
  assert.equal(state.accountProfileError, tr("errors.request_failed"));
  assert.equal(state.accountProfileSaved, false);

  // Editing a field clears the inline error again.
  const handle = root.querySelector("#profile-handle");
  handle.value = "ok_handle";
  handle.dispatchEvent({ type: "input" });
  assert.equal(state.accountProfileError, "");
  view.update(state);
  assert.equal(root.querySelector(".account-profile__error"), null);

  // Profile load failure renders inline, and malformed bodies use profile_read.
  state.accountProfileLoaded = false;
  state.accountProfileError = "";
  bridge.setHandler("getProfile", () => response(200, "not-json"));
  dispatch({ type: "Navigate", hash: "#/account/profile" });
  await settle();
  assert.equal(state.accountProfileError, tr("errors.profile_read"));
  view.update(state);
  assert.equal(
    root.querySelector(".account-profile__error").textContent,
    tr("errors.profile_read")
  );
});

test("avatar upload sends FormData field image without Content-Type, bumps version and reloads; failure sets profile error", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.accountProfileLoaded = true;
  state.accountProfile = { ...PROFILE, avatarUrl: "" };
  state.focus = { name: "account/profile", params: {} };
  view.update(state);
  assert.equal(root.querySelector(".account-profile__avatar"), null);

  const input = root.querySelector("#profile-avatar");
  // An empty file list is ignored.
  input.files = [];
  input.dispatchEvent({ type: "change", target: input });
  await settle();
  assert.equal(bridge.callsFor("uploadAvatar").length, 0);

  const file = new Blob(["png-bytes"], { type: "image/png" });
  input.files = [file];
  input.dispatchEvent({ type: "change", target: input });
  await settle();
  const uploads = bridge.callsFor("uploadAvatar");
  assert.equal(uploads.length, 1);
  assert.equal(uploads[0].method, "POST");
  assert.equal(uploads[0].path, "/account/avatar");
  assert.ok(uploads[0].body instanceof FormData);
  const sent = uploads[0].body.get("image");
  assert.ok(sent);
  assert.equal(await sent.text(), "png-bytes");
  assert.equal(
    Object.keys(uploads[0].headers).some(
      (k) => k.toLowerCase() === "content-type"
    ),
    false
  );
  assert.equal(uploads[0].headers["X-Tempest-CSRF"], "csrf-token");

  assert.equal(bridge.callsFor("getProfile").length, 1);
  assert.equal(state.avatarVersion, 1);
  view.update(state);
  const img = root.querySelector("img.account-profile__avatar");
  assert.ok(img);
  assert.equal(img.getAttribute("src"), `${PROFILE.avatarUrl}?v=1`);

  // A second upload bumps the version again and uses "&" for a query URL.
  input.files = [file];
  input.dispatchEvent({ type: "change", target: input });
  await settle();
  assert.equal(state.avatarVersion, 2);
  assert.equal(
    avatarSrc(`${PROFILE.avatarUrl}?x=1`, 2),
    `${PROFILE.avatarUrl}?x=1&v=2`
  );
  assert.equal(avatarSrc("", 3), "");
  assert.equal(avatarSrc(PROFILE.avatarUrl, 0), PROFILE.avatarUrl);

  // A failed upload keeps the version and shows the server's message.
  bridge.setHandler("uploadAvatar", () =>
    response(413, { error: "image is too large (max 1 MiB)" })
  );
  input.files = [file];
  input.dispatchEvent({ type: "change", target: input });
  await settle();
  assert.equal(state.avatarVersion, 2);
  assert.equal(state.accountProfileError, "image is too large (max 1 MiB)");
  assert.equal(state.accountProfileSaved, false);
  view.update(state);
  assert.equal(
    root.querySelector(".account-profile__error").textContent,
    "image is too large (max 1 MiB)"
  );
});

test("visitors get the notice with no request, stale rows/profile are cleared and actions refuse", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();
  state.accountSessionsLoaded = true;
  state.accountSessions = [
    sessionRow("secret-id-123", "secret-i", { current: true }),
  ];
  state.accountProfileLoaded = true;
  state.accountProfile = { ...PROFILE };
  state.focus = { name: "account/sessions", params: {} };
  view.update(state);

  // Switch to a guest identity and enter the sessions route.
  dispatch({ type: "BootstrapLoaded", session: guestSession() });
  dispatch({ type: "Navigate", hash: "#/account/sessions" });
  await settle();
  assert.equal(bridge.callsFor("listSessions").length, 0);
  assert.equal(state.accountSessions.length, 0);
  assert.equal(state.accountSessionsLoaded, false);
  view.update(state);
  const sessionsPage = root.querySelector(".shell-page .account-sessions");
  assert.equal(
    sessionsPage.querySelector(".visitor-notice span").textContent,
    tr("errors.visitor_role")
  );
  assert.equal(
    sessionsPage.querySelector(".visitor-notice .guest-banner__keep").textContent,
    tr("guest.keep_progress")
  );
  assert.equal(sessionsPage.querySelectorAll("li.account-session").length, 0);
  assert.ok(!sessionsPage.textContent.includes("secret-id-123"));

  // The profile route behaves the same and drops the previous user's fields.
  dispatch({ type: "Navigate", hash: "#/account/profile" });
  await settle();
  assert.equal(bridge.callsFor("getProfile").length, 0);
  assert.equal(state.accountProfileLoaded, false);
  assert.equal(state.accountProfile.displayName, "");
  view.update(state);
  const profilePage = root.querySelector(".shell-page .account-profile");
  assert.equal(
    profilePage.querySelector(".visitor-notice span").textContent,
    tr("errors.visitor_role")
  );
  assert.equal(
    profilePage.querySelector(".visitor-notice .guest-banner__keep").textContent,
    tr("guest.keep_progress")
  );
  assert.equal(profilePage.querySelector("#profile-display-name"), null);
  assert.ok(!profilePage.textContent.includes("Alice"));

  // Actions refuse without a user session and make no request.
  resetAccountSessions();
  resetAccountProfile();
  assert.equal(await saveAccountProfile(), false);
  assert.equal(await uploadAvatar(new Blob(["x"])), false);
  assert.equal(await revokeAccountSession("x"), false);
  assert.equal(bridge.calls.length, 0);
});

test("account pages expose alert/status roles and named revoke actions", () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  state.session = userSession();

  state.focus = { name: "account/sessions", params: {} };
  state.accountSessionsLoaded = false;
  state.accountSessionsError = "";
  view.update(state);
  let page = root.querySelector(".account-sessions");
  let loading = page.querySelector("[role='status']");
  assert.ok(loading);
  assert.equal(loading.tagName, "P");
  assert.equal(loading.textContent, tr("common.loading"));

  state.accountSessionsError = "could not list sessions";
  view.update(state);
  const sessionsError = page.querySelector(".account-sessions__error");
  assert.equal(sessionsError.getAttribute("role"), "alert");

  state.accountSessionsError = "";
  state.accountSessionsLoaded = true;
  state.accountSessions = [
    sessionRow("CURRENT-FULL-ID-123", "CURRENT-", { current: true }),
    sessionRow("OTHER-FULL-ID-456", "OTHER-FU", { current: false }),
  ];
  view.update(state);
  const revoke = page.querySelector("button.account-session__revoke");
  assert.equal(
    revoke.getAttribute("aria-label"),
    tr("sessions.revoke_label", "OTHER-FU")
  );

  state.focus = { name: "account/profile", params: {} };
  state.accountProfileLoaded = false;
  state.accountProfileError = "";
  view.update(state);
  page = root.querySelector(".account-profile");
  loading = page.querySelector("[role='status']");
  assert.ok(loading);
  assert.equal(loading.tagName, "P");
  assert.equal(loading.textContent, tr("common.loading"));

  state.accountProfileError = "profile read failed";
  view.update(state);
  assert.equal(
    page.querySelector(".account-profile__error").getAttribute("role"),
    "alert"
  );

  state.accountProfileError = "";
  state.accountProfileLoaded = true;
  state.accountProfile = { ...PROFILE };
  state.accountProfileSaved = true;
  view.update(state);
  assert.equal(
    page.querySelector(".account-profile__saved").getAttribute("role"),
    "status"
  );
});


test("conversion page loads preview, renders counts and conflicts, and confirm reloads", async () => {
  const bridge = makeBridge();
  const { root, view, window } = setup(bridge);
  let assigned = "";
  window.location.assign = (path) => {
    assigned = path;
  };

  await enterRoute(bridge, "#/account/convert");
  assert.equal(state.focus.name, "account/convert");
  assert.equal(bridge.callsFor("getConversion").length, 1);
  view.update(state);

  const page = root.querySelector(".shell-page .account-conversion");
  assert.ok(page);
  assert.equal(page.querySelector("h2").textContent, tr("conversion.heading"));
  assert.equal(
    page.querySelector(".account-conversion__explain").textContent,
    tr("conversion.explain_convert")
  );
  const counts = page.querySelectorAll(".account-conversion__counts li");
  assert.equal(counts.length, 10);
  assert.equal(counts[0].textContent, tr("conversion.count_grains", 2));
  assert.equal(counts[2].textContent, tr("conversion.count_grants", 3));

  const conflicts = page.querySelectorAll(".account-conversion__conflicts li");
  assert.equal(conflicts.length, 2);
  assert.equal(
    conflicts[0].textContent,
    tr("conversion.conflict_item", "Grain One", "keyring entry, grant")
  );
  assert.equal(
    conflicts[1].textContent,
    tr("conversion.conflict_item", "Org One", "organization membership")
  );
  const confirm = page.querySelector("button.account-conversion__confirm");
  assert.equal(confirm.textContent, tr("conversion.convert_button"));

  confirm.click();
  await settle();
  const confirmCall = bridge.callsFor("confirmConversion")[0];
  assert.ok(confirmCall);
  assert.equal(confirmCall.method, "POST");
  assert.equal(confirmCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(assigned, "/");
});

test("conversion page renders merge mode and cancel navigates home", async () => {
  const bridge = makeBridge();
  bridge.setHandler("getConversion", () =>
    response(200, {
      mode: "merge",
      counts: { grains: 1 },
      conflicts: [],
    })
  );
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/account/convert");
  view.update(state);

  const page = root.querySelector(".shell-page .account-conversion");
  assert.equal(
    page.querySelector(".account-conversion__explain").textContent,
    tr("conversion.explain_merge")
  );
  assert.equal(
    page.querySelector("button.account-conversion__confirm").textContent,
    tr("conversion.merge_button")
  );
  assert.equal(page.querySelector(".account-conversion__conflicts"), null);

  page.querySelector("button.account-conversion__cancel").click();
  await settle();
  const cancelCall = bridge.callsFor("cancelConversion")[0];
  assert.ok(cancelCall);
  assert.equal(cancelCall.method, "POST");
  assert.equal(cancelCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.focus.name, "grains");
});

test("missing pending conversion navigates home without showing the page", async () => {
  const bridge = makeBridge();
  bridge.setHandler("getConversion", () =>
    response(404, { error: "no pending conversion" })
  );
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/account/convert");
  view.update(state);

  assert.equal(state.focus.name, "grains");
  assert.equal(root.querySelector(".account-conversion"), null);
  assert.equal(state.accountConversion.loaded, false);
});

test("guest account notice Save your progress records intent then shows login", async () => {
  const bridge = makeBridge();
  const { root, view } = setup(bridge);
  await enterRoute(bridge, "#/account/sessions", guestSession());
  view.update(state);

  const page = root.querySelector(".shell-page .account-sessions");
  assert.ok(page);
  const keep = page.querySelector(".visitor-notice .guest-banner__keep");
  assert.ok(keep);
  assert.equal(keep.hasAttribute("hidden"), false);
  keep.click();
  await settle();

  const intentCall = bridge.callsFor("convertIntent")[0];
  assert.ok(intentCall);
  assert.equal(intentCall.method, "POST");
  assert.equal(intentCall.headers["X-Tempest-CSRF"], "csrf-token");
  assert.equal(state.showLogin, true);
});
