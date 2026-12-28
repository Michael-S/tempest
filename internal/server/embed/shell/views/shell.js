// Core shell view (M12-03): sidebar, banners, login form, error notices and
// the placeholder page for the current route.
//
// The view builds its nodes once and updates text/attributes/children in
// place. Inputs are never recreated while a user is typing, and dynamic text
// is always assigned through textContent/createTextNode, never innerHTML.
// Later feature steps register real pages with registerRoute from state.js;
// the core view swaps the page area only when the route node or kind changes.

import {
  clear,
  el,
  replaceChildren,
  setAttr,
  setClass,
  setHidden,
  setText,
} from "../dom.js";
import { modalKey, syncModalFocus } from "../a11y.js";
import { getRouteView } from "../state.js";
import {
  createGrainFrames,
  createOpenGrainSidebar,
} from "./open_grains.js";
import { createNotificationStrip } from "./notifications.js";
import { createPowerboxDialogs } from "./powerbox.js";

function pageTitle(st, t) {
  const route = st.focus || { name: "grains", params: {} };
  switch (route.name) {
    case "apps":
      return t("title.apps");
    case "market":
      return t("title.market");
    case "grains":
      return t("title.grains");
    case "trash":
      return t("title.trash");
    case "sharing":
      return t("title.shared_links");
    case "published":
      return t("title.published_sites");
    case "api-tokens":
      return t("title.api_tokens");
    case "transfers":
      return t("title.transfers");
    case "account/sessions":
      return t("title.active_sessions");
    case "account/profile":
      return t("title.account_profile");
    case "account/convert":
      return t("title.account_convert");
    case "activity":
      return t("title.activity");
    case "shared":
      return t("title.loading_shared");
    case "grain":
    case "view":
    case "share-grain": {
      const id =
        (route.params && typeof route.params.id === "string"
          ? route.params.id
          : "") || st.focusedGrain;
      let grain = id && st.grains ? st.grains[id] : null;
      let viewTitle = "";
      if (route.name === "view") {
        const view = id && st.views ? st.views[id] : null;
        if (view) {
          viewTitle = view.title ? String(view.title) : "";
          grain = grain || (view.grainId && st.grains ? st.grains[view.grainId] : null);
        }
      }
      const title = viewTitle || (grain && grain.title ? grain.title : id);
      return t("title.grain", title);
    }
    default:
      return t("title.default");
  }
}

function navItem(href, label, attrs = {}, current = false) {
  const link = el("a", { ...attrs, href }, label);
  if (current) {
    setAttr(link, "aria-current", "page");
  }
  return el("li", null, link);
}

// currentNavHref maps the focused route to the primary sidebar link it
// belongs to, so the nav can mark the active page with aria-current.
function currentNavHref(st) {
  const name = st.focus && st.focus.name;
  switch (name) {
    case "apps":
      return "#/apps";
    case "market":
      return "#/market";
    case "grains":
      return "#/grains";
    case "trash":
      return "#/trash";
    case "activity":
      return "#/activity";
    case "sharing":
      return "#/sharing";
    case "published":
      return "#/published";
    case "api-tokens":
      return "#/api-tokens";
    case "transfers":
      return "#/transfers";
    case "account/sessions":
      return "#/account/sessions";
    case "account/profile":
      return "#/account/profile";
    default:
      return "";
  }
}

export function createShellView(root, options = {}) {
  const dispatch = options.dispatch || (() => {});
  const actions = options.actions || {};

  clear(root);
  setClass(root, "main-ui");

  // Skip link and route announcer (M16-01). Both must exist before the main UI
  // so the skip link is the first focusable element in DOM order.
  const skipLink = el("a", { class: "skip-link", href: "#main" });
  const routeAnnouncer = el("div", {
    class: "route-announcer visually-hidden",
    role: "status",
    "aria-live": "polite",
  });

  // Sidebar structure.
  const sidebar = el("aside", { class: "main-ui__sidebar" });
  const titleLink = el("a", { href: "#" });
  const header = el("div", { class: "main-ui__sidebar-header" }, [
    el("h1", null, titleLink),
    el("button", {
      type: "button",
      class: "nav-toggle",
      "aria-controls": "main-sidebar-nav",
      "aria-expanded": "true",
      onclick: () => dispatch({ type: "ToggleSidebar" }),
    }),
  ]);
  const navToggle = header.children[1];

  const sidebarNav = el("div", {
    id: "main-sidebar-nav",
    class: "main-ui__sidebar-nav",
  });
  const topNav = el("nav");
  const topNavList = el("ul", { class: "nav-links" });
  topNav.appendChild(topNavList);

  const logoutForm = el(
    "form",
    { action: "/logout", method: "post", class: "logout-form" },
    el("button", { type: "submit" })
  );
  const logoutButton = logoutForm.children[0];

  // Guest login link: the shell mints a guest session on first visit, so
  // without this there is no way to reach the login form.
  const sidebarLoginButton = el("button", {
    type: "button",
    class: "login-link",
    onclick: () => dispatch({ type: "ShowLogin" }),
  });

  const grainsHeading = el("h2");
  const activeNav = el("nav");
  const activeNavList = el("ul", { class: "nav-links" });
  activeNav.appendChild(activeNavList);

  sidebarNav.appendChild(topNav);
  sidebarNav.appendChild(sidebarLoginButton);
  sidebarNav.appendChild(logoutForm);
  sidebarNav.appendChild(grainsHeading);
  sidebarNav.appendChild(activeNav);
  sidebar.appendChild(header);
  sidebar.appendChild(sidebarNav);

  // Content: banners, the page area, and error notices below the main block.
  const content = el("main", { id: "main", class: "main-ui__content" });
  const demoBanner = el("div", { class: "demo-banner", role: "status" });
  const guestBanner = el("div", { class: "guest-banner", role: "status" });
  const guestBannerText = el("span");
  const guestBannerLoginButton = el("button", {
    type: "button",
    class: "guest-banner__login",
    onclick: () => dispatch({ type: "ShowLogin" }),
  });
  const guestBannerKeepButton = el("button", {
    type: "button",
    class: "guest-banner__keep",
    onclick: () => dispatch({ type: "StartGuestConversion" }),
  });
  guestBanner.appendChild(guestBannerText);
  guestBanner.appendChild(guestBannerKeepButton);
  guestBanner.appendChild(guestBannerLoginButton);
  const pageArea = el("div", { class: "shell-page" });
  const notificationStrip = createNotificationStrip();
  const powerboxDialogs = createPowerboxDialogs(root, { dispatch });
  content.appendChild(demoBanner);
  content.appendChild(guestBanner);
  content.appendChild(pageArea);

  const mainEl = el("div", { class: "main-ui__main" }, [sidebar, content]);
  root.appendChild(skipLink);
  root.appendChild(routeAnnouncer);
  root.appendChild(mainEl);

  // Open-grain sidebar tabs and iframe slots (M12-06). The iframe host
  // appends nodes directly to .main-ui__content after the page content.
  const openGrainSidebar = createOpenGrainSidebar(activeNavList, { dispatch });
  const grainFrames = createGrainFrames(content, { dispatch });

  const loadingNode = el("div", { class: "shell-loading", role: "status" });
  // The grain page's own page area is empty while its iframe is showing.
  const grainPageEmpty = el("div", { class: "dummy-node" });

  // Login form: stable nodes so typing keeps focus and caret across renders.
  const loginForm = el("div", { class: "shell-login-form" });
  const devForm = el("form", { action: "/login/dev", method: "post" });
  const devLabel = el("label", { for: "name" });
  const devInput = el("input", {
    id: "name",
    name: "name",
    autocomplete: "username",
  });
  const devSubmit = el("button", { type: "submit" });
  devForm.appendChild(devLabel);
  devForm.appendChild(devInput);
  devForm.appendChild(devSubmit);

  function submitEmail() {
    const address = emailInput.value || "";
    if (!address.includes("@")) {
      return;
    }
    if (typeof actions.sendLoginEmail === "function") {
      const result = actions.sendLoginEmail(address);
      if (result && typeof result.catch === "function") {
        result.catch((err) => dispatch({ type: "AddError", error: err }));
      }
    }
  }
  const emailSection = el("form", { class: "login-email" });
  const emailLabel = el("label", { for: "address" });
  const emailInput = el("input", {
    id: "address",
    name: "address",
    type: "email",
    autocomplete: "email",
    "aria-describedby": "login-email-help",
  });
  const emailHelp = el("p", {
    class: "login-help",
    id: "login-email-help",
  });
  const sendButton = el("button", { type: "submit" });
  emailSection.addEventListener("submit", (event) => {
    if (event && typeof event.preventDefault === "function") {
      event.preventDefault();
    }
    submitEmail();
  });
  emailInput.addEventListener("input", () => {
    dispatch({ type: "LoginEmailInput", value: emailInput.value || "" });
  });
  emailSection.appendChild(emailLabel);
  emailSection.appendChild(emailInput);
  emailSection.appendChild(emailHelp);
  emailSection.appendChild(sendButton);

  function submitToken() {
    const token = tokenInput.value || "";
    if (token === "") {
      return;
    }
    if (typeof actions.navigateToLoginToken === "function") {
      actions.navigateToLoginToken(token);
    }
  }
  const tokenSection = el("form", { class: "login-token" });
  const tokenLabel = el("label", { for: "token" });
  const tokenInput = el("input", {
    id: "token",
    name: "token",
    autocomplete: "one-time-code",
  });
  const loginButton = el("button", { type: "submit" });
  tokenSection.addEventListener("submit", (event) => {
    if (event && typeof event.preventDefault === "function") {
      event.preventDefault();
    }
    submitToken();
  });
  tokenInput.addEventListener("input", () => {
    dispatch({ type: "LoginTokenInput", value: tokenInput.value || "" });
  });
  tokenSection.appendChild(tokenLabel);
  tokenSection.appendChild(tokenInput);
  tokenSection.appendChild(loginButton);

  // Generic/OAuth provider buttons (M17-01): links start /login/<type>.
  // The server lists only providers whose settings are configured.
  const providerSection = el("div", { class: "login-providers" });
  const providerHeading = el("p", { class: "login-providers__heading" });
  const providerList = el("ul", { class: "login-providers__list" });
  providerSection.appendChild(providerHeading);
  providerSection.appendChild(providerList);

  loginForm.appendChild(providerSection);
  loginForm.appendChild(devForm);
  loginForm.appendChild(emailSection);
  loginForm.appendChild(tokenSection);

  // Render caches: rebuild only what changed, preserving input nodes.
  let navKey = null;
  let lastL10n = null;
  let demoBannerSig = null;
  let providerSig = null;
  let pageKind = null;
  let pageNode = null;
  let placeholderText = null;
  let errorNodes = [];
  let errorSig = "";
  let lastRouteName = null;
  let lastAnnouncedTitle = "";

  // announceRoute reveals the new page title through the polite live region
  // only when the focused route changed, never on same-route re-renders.
  function announceRoute(st, title) {
    const name = (st.focus && st.focus.name) || "grains";
    if (lastRouteName === null) {
      lastRouteName = name;
      return;
    }
    if (name === lastRouteName) {
      return;
    }
    lastRouteName = name;
    if (title !== lastAnnouncedTitle) {
      lastAnnouncedTitle = title;
      setText(routeAnnouncer, title);
    }
  }

  function updateLoginForm(st, t) {
    const lf = st.loginForm || { emailInput: "", tokenInput: "", tokenSent: false };
    setText(devLabel, t("login.dev_account"));
    setAttr(devInput, "placeholder", t("login.dev_placeholder"));
    setText(devSubmit, t("common.submit"));
    setText(emailLabel, t("login.email_address"));
    setAttr(emailInput, "placeholder", t("login.email_placeholder"));
    setText(sendButton, t("login.send_token"));
    setText(tokenLabel, t("login.token"));
    setText(loginButton, t("login.log_in"));

    if (emailInput.value !== lf.emailInput) {
      emailInput.value = lf.emailInput;
    }
    if (tokenInput.value !== lf.tokenInput) {
      tokenInput.value = lf.tokenInput;
    }
    const address = String(lf.emailInput || "");
    const invalid = address !== "" && !address.includes("@");
    setText(emailHelp, t(invalid ? "login.email_invalid" : "login.email_help"));
    setAttr(emailInput, "aria-invalid", invalid ? "true" : false);
    setHidden(emailSection, !!lf.tokenSent);
    setHidden(tokenSection, !lf.tokenSent);
    setHidden(devForm, !st.devLoginEnabled);
    setAttr(sendButton, "disabled", !address.includes("@"));

    const providers =
      st.session && Array.isArray(st.session.providers)
        ? st.session.providers.filter((p) => p && p.type)
        : [];
    const providerKey =
      JSON.stringify(providers.map((p) => [String(p.type), String(p.label || "")])) +
      "|" +
      (st.locale || "");
    if (providerKey !== providerSig) {
      providerSig = providerKey;
      setText(providerHeading, t("login.or_providers"));
      replaceChildren(
        providerList,
        providers.map((p) => {
          const label = p.label || String(p.type);
          const link = el(
            "a",
            { href: "/login/" + encodeURIComponent(p.type) },
            t("login.continue_with", label)
          );
          return el("li", null, link);
        })
      );
    }
    setHidden(providerSection, providers.length === 0);
    setAttr(loginButton, "disabled", (lf.tokenInput || "") === "");
  }

  function updateNav(st, t) {
    const trashCount = st.trashedGrains
      ? Object.keys(st.trashedGrains).length
      : 0;
    const unread =
      typeof st.unreadActivity === "number" ? st.unreadActivity : 0;
    const isAdmin = !!(st.session && (st.session.isAdmin || st.session.hasAdmin));
    const hasUser = !!(st.session && st.session.hasUser);
    const currentHref = currentNavHref(st);
    const key =
      JSON.stringify([
        hasUser,
        isAdmin,
        trashCount,
        unread,
        st.locale,
        currentHref,
      ]) + (lastL10n === st.l10n ? "" : "-l10n");
    if (key === navKey) {
      return;
    }
    navKey = key;
    lastL10n = st.l10n;

    const item = (href, label, attrs = {}) =>
      navItem(href, label, attrs, href === currentHref);
    const items = [
      item("#/apps", t("nav.apps")),
      item("#/market", t("nav.market")),
      item("#/grains", t("nav.grains")),
      item("#/trash", t("nav.trash_count", trashCount)),
    ];
    if (hasUser) {
      items.push(
        item("#/activity", t("nav.activity_count", unread), {
          class: "activity-bell",
        }),
        item("#/sharing", t("nav.shared_links")),
        item("#/published", t("nav.published_sites")),
        item("#/api-tokens", t("nav.api_tokens")),
        item("#/transfers", t("nav.transfers")),
        item("#/account/sessions", t("nav.active_sessions")),
        item("#/account/profile", t("nav.account_profile"))
      );
    }
    if (isAdmin) {
      items.push(item("/admin", t("nav.administration")));
    }
    replaceChildren(topNavList, items);
  }

  function updateBanners(st, t) {
    const text = st.session ? String(st.session.demoBannerText || "") : "";
    const interval = st.session
      ? String(st.session.demoResetInterval || "")
      : "";
    const showDemo = !!st.session && (text !== "" || interval !== "");
    setHidden(demoBanner, !showDemo);
    const sig = showDemo
      ? text + "\u0000" + interval + "\u0000" + t("demo.reset_banner", interval)
      : "";
    if (sig !== demoBannerSig) {
      demoBannerSig = sig;
      if (!showDemo) {
        replaceChildren(demoBanner, []);
      } else {
        const kids = [];
        if (text !== "") {
          kids.push(el("strong", null, text));
        }
        if (interval !== "") {
          kids.push(el("div", null, t("demo.reset_banner", interval)));
        }
        replaceChildren(demoBanner, kids);
      }
    }

    // Only an anonymous guest session gets a Log In affordance; a signed-in
    // user must not see it on the left (or in the guest banner).
    const showGuest = !!(
      st.session &&
      st.session.isAnonymous &&
      !st.session.hasUser
    );
    setHidden(guestBanner, !showGuest);
    setText(guestBannerText, showGuest ? t("guest.banner") : "");
    setText(guestBannerKeepButton, t("guest.keep_progress"));
    setHidden(guestBannerKeepButton, !showGuest);
    setText(guestBannerLoginButton, t("login.log_in"));
    setHidden(guestBannerLoginButton, !showGuest);
    setText(sidebarLoginButton, t("login.log_in"));
    setHidden(sidebarLoginButton, !showGuest);
  }

  function updatePage(st, t) {
    const route = st.focus || { name: "grains", params: {} };

    if (!st.session && !st.sessionFailed && !st.showLogin) {
      if (pageKind !== "loading" || pageNode !== loadingNode) {
        pageKind = "loading";
        pageNode = loadingNode;
        placeholderText = null;
        replaceChildren(pageArea, loadingNode);
      }
      setText(loadingNode, t("common.loading"));
      return;
    }

    if (st.showLogin || !st.session) {
      if (pageKind !== "login" || pageNode !== loginForm) {
        pageKind = "login";
        pageNode = loginForm;
        placeholderText = null;
        replaceChildren(pageArea, loginForm);
      }
      updateLoginForm(st, t);
      return;
    }

    if (route.name === "grain" || route.name === "view") {
      const id =
        (route.params && typeof route.params.id === "string" && route.params.id) ||
        (route.name === "view" ? st.focusedView : st.focusedGrain);
      if (id && st.openGrains && st.openGrains[id]) {
        if (pageKind !== "grain-open" || pageNode !== grainPageEmpty) {
          pageKind = "grain-open";
          pageNode = grainPageEmpty;
          placeholderText = null;
          replaceChildren(pageArea, grainPageEmpty);
        }
        return;
      }
    }

    const custom = getRouteView(route.name);
    if (custom) {
      const node = custom(st, route.params || {}, {
        dispatch,
        actions,
        t,
      });
      if (pageKind !== "route:" + route.name || pageNode !== node) {
        pageKind = "route:" + route.name;
        pageNode = node;
        placeholderText = null;
        replaceChildren(pageArea, node);
      }
      return;
    }

    const kind = "route:" + route.name;
    if (pageKind !== kind || !placeholderText) {
      const p = el("p", null, "");
      const container = el("div", {
        class: "shell-placeholder",
        "data-route": route.name,
      });
      container.appendChild(p);
      pageKind = kind;
      pageNode = container;
      placeholderText = p;
      replaceChildren(pageArea, container);
    }
    setText(
      placeholderText,
      t(route.name === "grain" ? "grains.placeholder" : "common.loading")
    );
  }

  function updateErrors(st) {
    const texts = (st.errors || []).map((entry) => {
      if (entry && typeof entry.message === "string") {
        return entry.message;
      }
      return String(entry === null || entry === undefined ? "" : entry);
    });
    const sig = JSON.stringify(texts);
    if (sig === errorSig) {
      return;
    }
    errorSig = sig;
    for (const node of errorNodes) {
      if (node.parentNode) {
        node.parentNode.removeChild(node);
      }
    }
    errorNodes = texts.map((text) =>
      el("div", { class: "error-notice", role: "alert" }, text)
    );
    for (const node of errorNodes) {
      content.appendChild(node);
    }
  }

  function updateNotificationStrip(st, ctx) {
    notificationStrip.update(st, ctx);
    const hasNotifications =
      Array.isArray(st.ongoingNotifications) &&
      st.ongoingNotifications.length > 0;
    const attached = notificationStrip.node.parentNode === content;
    if (hasNotifications && !attached) {
      content.insertBefore(notificationStrip.node, content.firstChild);
    } else if (!hasNotifications && attached) {
      content.removeChild(notificationStrip.node);
    }
  }

  function update(st) {
    const t = st.l10n.t;

    setText(titleLink, t("common.tempest"));
    setText(skipLink, t("nav.skip_to_main"));
    setAttr(topNav, "aria-label", t("nav.primary"));
    setAttr(activeNav, "aria-label", t("nav.active_grains"));
    setText(navToggle, t("nav.menu"));
    setAttr(navToggle, "aria-expanded", String(!st.sidebarCollapsed));
    setClass(
      sidebar,
      "main-ui__sidebar" +
        (st.sidebarCollapsed ? " main-ui__sidebar--collapsed" : "")
    );

    updateNav(st, t);

    setText(logoutButton, t("auth.logout"));
    setHidden(logoutForm, !st.session);
    setText(grainsHeading, t("nav.active_grains"));

    updateBanners(st, t);
    updateNotificationStrip(st, { dispatch, actions, t });
    updatePage(st, t);
    openGrainSidebar.update(st, { dispatch, actions, t });
    grainFrames.update(st, { dispatch, actions, t });
    updateErrors(st);
    powerboxDialogs.update(st, { dispatch, actions, t });

    const doc = globalThis.document;
    if (doc) {
      syncModalFocus(doc, modalKey(st));
      const title = pageTitle(st, t);
      if (doc.title !== title) {
        doc.title = title;
      }
      setAttr(doc.documentElement, "lang", String(st.locale || "en"));
      announceRoute(st, title);
    }
  }

  return { root, update };
}
