// Active sessions and account profile pages (M12-19a).
//
// The DOM shape, class names, text keys and confirmations mirror the wasm
// shell's view_account.go (viewAccountSessions), profile.go
// (viewAccountProfile) and messages_account.go. Both pages use the existing
// root-host JSON routes with same-origin credentials; dynamic values are
// assigned with textContent/el, never innerHTML. Importing this module
// registers the routes and the route-enter loads.
//
// The profile form keeps one stable node per field (cached per document), so
// editing text never loses focus or caret and a server value update is written
// into the existing input.

import { el, replaceChildren, setAttr, setText } from "../dom.js";
import {
  dispatch,
  loadAccountProfile,
  loadAccountSessions,
  registerMessage,
  registerRoute,
  resetAccountProfile,
  resetAccountSessions,
  revokeAccountSession,
  revokeAllAccountSessions,
  saveAccountProfile,
  uploadAvatar,
} from "../state.js";

function pad2(n) {
  return String(n).padStart(2, "0");
}

// formatSessionTime formats an RFC3339 timestamp as local "YYYY-MM-DD HH:MM".
// An empty, zero (Go's 0001-01-01T00:00:00Z) or unparseable value returns ""
// so the row omits the line instead of rendering "Invalid Date".
export function formatSessionTime(value) {
  const text = value === null || value === undefined ? "" : String(value);
  if (text === "" || text.startsWith("0001-01-01T00:00:00")) {
    return "";
  }
  const d = new Date(text);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  return (
    `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ` +
    `${pad2(d.getHours())}:${pad2(d.getMinutes())}`
  );
}

// avatarSrc appends the cache-busting query only when an avatar exists and a
// version has been bumped, choosing "?" or "&" based on the URL.
export function avatarSrc(url, version) {
  const base = url === null || url === undefined ? "" : String(url);
  if (base === "") {
    return "";
  }
  const n = Number(version);
  if (!Number.isFinite(n) || n <= 0) {
    return base;
  }
  const sep = base.includes("?") ? "&" : "?";
  return `${base}${sep}v=${Math.trunc(n)}`;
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

function isChecked(input) {
  if (input && typeof input.checked === "boolean") {
    return input.checked;
  }
  if (input && typeof input.hasAttribute === "function") {
    return input.hasAttribute("checked");
  }
  return false;
}

// syncChildren reconciles a container's children to the desired list without
// recreating nodes that are already in place, so stable inputs keep focus and
// caret across renders.
function syncChildren(node, nodes) {
  const current = node.children.slice();
  if (
    current.length === nodes.length &&
    nodes.every((child, i) => current[i] === child)
  ) {
    return;
  }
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

function hasUserSession(st) {
  return !!(st.session && st.session.hasUser);
}

// --- Active sessions page ---------------------------------------------------

function createSessionRow(sess, t) {
  const browser =
    sess.userAgent !== ""
      ? sess.userAgent
      : t("sessions.unknown_browser");
  const parts = [
    el("span", { class: "account-session__browser" }, browser),
    el("span", { class: "account-session__id" }, t("sessions.session_id", sess.idPrefix)),
  ];
  if (sess.remoteAddr !== "") {
    parts.push(
      el("span", { class: "account-session__address" }, sess.remoteAddr)
    );
  }
  const created = formatSessionTime(sess.createdAt);
  if (created !== "") {
    parts.push(
      el(
        "span",
        { class: "account-session__created" },
        t("sessions.signed_in", created)
      )
    );
  }
  const seen = formatSessionTime(sess.lastSeenAt);
  if (seen !== "") {
    parts.push(
      el(
        "span",
        { class: "account-session__seen" },
        t("sessions.last_seen", seen)
      )
    );
  }
  if (sess.current) {
    parts.push(
      el("span", { class: "account-session__current" }, t("sessions.this_device"))
    );
    return el(
      "li",
      { class: "account-session account-session--current" },
      parts
    );
  }
  const revoke = el(
    "button",
    { type: "button", class: "account-session__revoke" },
    t("common.revoke")
  );
  revoke.addEventListener("click", () => {
    if (!confirmMessage(t("sessions.revoke_confirm", sess.idPrefix))) {
      return;
    }
    void revokeAccountSession(sess.id);
  });
  parts.push(revoke);
  return el("li", { class: "account-session" }, parts);
}

function createSessionsView() {
  const doc = globalThis.document;
  const root = el("div", { class: "account-sessions" });
  const header = el("h2");
  const help = el("p", { class: "account-sessions__help" });
  const errorNotice = el("div", {
    class: "error-notice account-sessions__error",
  });
  const visitorNotice = el("div", { class: "visitor-notice" });
  const list = el("ul", { class: "account-sessions__list" });
  const revokeAllButton = el("button", {
    type: "button",
    class: "account-sessions__revoke-all",
  });
  // Old view renders bare text nodes for loading/empty.
  const loadingText = doc.createTextNode("");
  const emptyText = doc.createTextNode("");
  let currentT = (key, ...args) => key;

  revokeAllButton.addEventListener("click", () => {
    if (!confirmMessage(currentT("sessions.revoke_all_confirm"))) {
      return;
    }
    void revokeAllAccountSessions();
  });

  function update(st, ctx) {
    const t = ctx.t;
    currentT = t;
    setText(header, t("nav.active_sessions"));
    if (!hasUserSession(st)) {
      setText(visitorNotice, t("errors.visitor_role"));
      syncChildren(root, [header, visitorNotice]);
      return;
    }
    const error = String(st.accountSessionsError ?? "");
    if (error !== "") {
      setText(errorNotice, error);
      syncChildren(root, [header, errorNotice]);
      return;
    }
    if (!st.accountSessionsLoaded) {
      setText(loadingText, t("common.loading"));
      syncChildren(root, [header, loadingText]);
      return;
    }
    const sessions = Array.isArray(st.accountSessions) ? st.accountSessions : [];
    if (sessions.length === 0) {
      setText(emptyText, t("sessions.empty"));
      syncChildren(root, [header, emptyText]);
      return;
    }
    setText(help, t("sessions.revoke_help"));
    replaceChildren(
      list,
      sessions.map((sess) => createSessionRow(sess, t))
    );
    const hasOthers = sessions.some((sess) => !sess.current);
    const children = [header, help, list];
    if (hasOthers) {
      setText(revokeAllButton, t("sessions.revoke_all"));
      children.push(revokeAllButton);
    }
    syncChildren(root, children);
  }

  return { node: root, update };
}

// --- Account profile page ---------------------------------------------------

const PRONOUN_VALUES = ["neutral", "male", "female", "robot"];

function createProfileView() {
  const doc = globalThis.document;
  const root = el("div", { class: "account-profile" });
  const header = el("h2");
  const loadingText = doc.createTextNode("");
  const visitorNotice = el("div", { class: "visitor-notice" });
  const errorNotice = el("div", {
    class: "error-notice account-profile__error",
  });
  const savedNode = el("div", { class: "account-profile__saved" });
  const avatar = el("img", {
    class: "account-profile__avatar",
    width: "64",
    height: "64",
  });

  const displayLabel = el("label", { for: "profile-display-name" });
  const displayInput = el("input", {
    id: "profile-display-name",
    name: "displayName",
    maxlength: "64",
  });
  displayInput.addEventListener("input", () => {
    dispatch({
      type: "EditAccountProfileField",
      field: "displayName",
      value: displayInput.value || "",
    });
  });
  const displayField = el("div", { class: "account-profile__field" }, [
    displayLabel,
    displayInput,
  ]);

  const handleLabel = el("label", { for: "profile-handle" });
  const handleInput = el("input", {
    id: "profile-handle",
    name: "handle",
    maxlength: "32",
  });
  handleInput.addEventListener("input", () => {
    dispatch({
      type: "EditAccountProfileField",
      field: "handle",
      value: handleInput.value || "",
    });
  });
  const handleHelp = el("p", { class: "account-profile__help" });
  const handleField = el("div", { class: "account-profile__field" }, [
    handleLabel,
    handleInput,
    handleHelp,
  ]);

  const pronounsLabel = el("label", { for: "profile-pronouns" });
  const pronounsSelect = el("select", {
    id: "profile-pronouns",
    name: "pronouns",
  });
  const pronounOptions = PRONOUN_VALUES.map((value) => {
    const option = el("option", { value });
    pronounsSelect.appendChild(option);
    return { value, node: option };
  });
  pronounsSelect.addEventListener("change", () => {
    dispatch({
      type: "EditAccountProfileField",
      field: "pronouns",
      value: pronounsSelect.value || "",
    });
  });
  const pronounsField = el("div", { class: "account-profile__field" }, [
    pronounsLabel,
    pronounsSelect,
  ]);

  const emailLabel = el("label", { for: "profile-email-notifications" });
  const emailInput = el("input", {
    id: "profile-email-notifications",
    name: "emailNotifications",
    type: "checkbox",
  });
  emailInput.addEventListener("change", () => {
    dispatch({
      type: "EditAccountProfileField",
      field: "emailNotifications",
      value: isChecked(emailInput),
    });
  });
  const emailHelp = el("p", { class: "account-profile__help" });
  const emailField = el("div", { class: "account-profile__field" }, [
    emailLabel,
    emailInput,
    emailHelp,
  ]);

  const avatarLabel = el("label", { for: "profile-avatar" });
  const avatarInput = el("input", {
    id: "profile-avatar",
    type: "file",
    accept: "image/png,image/jpeg,image/webp",
  });
  avatarInput.addEventListener("change", (event) => {
    const target = (event && event.target) || avatarInput;
    const files = target.files || avatarInput.files;
    const file = files && files.length > 0 ? files[0] : null;
    if (file) {
      void uploadAvatar(file);
    }
  });
  const avatarHelp = el("p", { class: "account-profile__help" });
  const avatarField = el("div", { class: "account-profile__field" }, [
    avatarLabel,
    avatarInput,
    avatarHelp,
  ]);

  const saveButton = el(
    "button",
    { type: "button", class: "account-profile__save" },
    ""
  );
  saveButton.addEventListener("click", () => {
    void saveAccountProfile();
  });

  function update(st, ctx) {
    const t = ctx.t;
    setText(header, t("nav.account_profile"));
    if (!hasUserSession(st)) {
      setText(visitorNotice, t("errors.visitor_role"));
      syncChildren(root, [header, visitorNotice]);
      return;
    }
    const error = String(st.accountProfileError ?? "");
    if (!st.accountProfileLoaded) {
      if (error !== "") {
        setText(errorNotice, error);
        syncChildren(root, [header, errorNotice]);
      } else {
        setText(loadingText, t("common.loading"));
        syncChildren(root, [header, loadingText]);
      }
      return;
    }

    const profile = st.accountProfile || {};
    const displayName = String(profile.displayName ?? "");
    const handle = String(profile.handle ?? "");
    const pronouns = String(profile.pronouns ?? "");
    const avatarUrl = String(profile.avatarUrl ?? "");
    const emailNotifications = !!profile.emailNotifications;

    setText(displayLabel, t("profile.display_name"));
    setText(handleLabel, t("profile.handle"));
    setText(handleHelp, t("profile.handle_help"));
    setText(pronounsLabel, t("profile.pronouns"));
    for (const option of pronounOptions) {
      setText(option.node, t(`profile.pronoun_${option.value}`));
      setAttr(option.node, "selected", option.value === pronouns);
    }
    if (pronounsSelect.value !== pronouns) {
      pronounsSelect.value = pronouns;
    }
    setText(emailLabel, t("profile.email_mentions"));
    setText(emailHelp, t("profile.digest_help"));
    setText(avatarLabel, t("profile.picture"));
    setText(avatarHelp, t("profile.avatar_help"));
    setText(saveButton, t("common.save"));

    if (displayInput.value !== displayName) {
      displayInput.value = displayName;
    }
    if (handleInput.value !== handle) {
      handleInput.value = handle;
    }
    setAttr(emailInput, "checked", emailNotifications);
    emailInput.checked = emailNotifications;

    const children = [header];
    if (error !== "") {
      setText(errorNotice, error);
      children.push(errorNotice);
    }
    if (st.accountProfileSaved) {
      setText(savedNode, t("profile.saved"));
      children.push(savedNode);
    }
    const src = avatarSrc(avatarUrl, st.avatarVersion);
    if (src !== "") {
      setAttr(avatar, "src", src);
      setAttr(avatar, "alt", displayName);
      children.push(avatar);
    }
    children.push(
      displayField,
      handleField,
      pronounsField,
      emailField,
      avatarField,
      saveButton
    );
    syncChildren(root, children);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical across
// renders while Node tests with a fresh stub document start clean.
const sessionsViews = new WeakMap();
const profileViews = new WeakMap();

registerRoute("account/sessions", function renderAccountSessions(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? sessionsViews.get(doc) : null;
  if (!view) {
    view = createSessionsView();
    if (doc) {
      sessionsViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});

registerRoute("account/profile", function renderAccountProfile(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? profileViews.get(doc) : null;
  if (!view) {
    view = createProfileView();
    if (doc) {
      profileViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});

// Load on entering #/account/sessions or #/account/profile. A visitor gets the
// notice and no request (the actions also refuse without a user session); both
// messages are handled because a deep link can resolve the route before or
// after bootstrap.
function maybeLoadAccountRoute(st) {
  if (!st.session) {
    return;
  }
  const name = st.focus && st.focus.name;
  if (name === "account/sessions") {
    if (st.session.hasUser) {
      void loadAccountSessions();
    } else {
      resetAccountSessions(st);
    }
  } else if (name === "account/profile") {
    if (st.session.hasUser) {
      void loadAccountProfile();
    } else {
      resetAccountProfile(st);
    }
  }
}

registerMessage("Navigate", (st) => {
  maybeLoadAccountRoute(st);
});

registerMessage("BootstrapLoaded", (st) => {
  maybeLoadAccountRoute(st);
});
