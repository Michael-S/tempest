// Entry point for the JavaScript shell. Importing this module is side-effect
// free under Node tests; boot() renders the initial placeholder and start()
// wires the session, locale catalog, routing and a11y listeners. Auto-start
// runs only in a browser (a document body plus a location and fetch).

import { bootstrap } from "./api.js";
import { el } from "./dom.js";
import { loadCatalog, makeL10N } from "./i18n.js";
import { installKeydownListener } from "./a11y.js";
import {
  addWindowListener,
  dispatch,
  installWindowListeners,
  navigateToLoginToken,
  sendLoginEmail,
  setRenderer,
  state,
} from "./state.js";
import { createShellView } from "./views/shell.js";
import { startPowerboxEvents } from "./powerbox.js";
// Feature modules register their routes and message handlers on import.
import "./views/account.js";
import "./views/apitokens.js";
import "./views/activity.js";
import "./views/apps.js";
import "./views/market.js";
import "./views/grain_panels.js";
import "./views/grains.js";
import "./views/open_grains.js";
import "./views/published.js";
import "./views/redeem.js";
import "./views/sharing.js";
import "./views/transfers.js";

const shellActions = { sendLoginEmail, navigateToLoginToken };

// boot creates the shell's root node with a synchronous loading placeholder.
// Tests call it with a stub document and autoStart: false.
export function boot(doc = globalThis.document, options = {}) {
  if (!doc || !doc.body) {
    return null;
  }
  const root = el("div", { class: "main-ui" }, "Loading…");
  doc.body.appendChild(root);
  if (options.autoStart === false) {
    return root;
  }
  if (
    typeof globalThis.fetch === "function" &&
    typeof globalThis.location !== "undefined"
  ) {
    start({ root, doc }).catch((err) =>
      dispatch({ type: "AddError", error: err })
    );
  }
  return root;
}

// start runs the M12-03 boot sequence: bootstrap, locale catalog (English
// fallback), initial hash navigation, hashchange listener, keydown handler.
// Later steps extend it by registering message handlers, routes and window
// listeners (addWindowListener) instead of editing this function.
export async function start(options = {}) {
  const doc = options.doc || globalThis.document;
  const win = options.win || globalThis.window || globalThis;
  const root = options.root || boot(doc, { autoStart: false });
  if (!root) {
    return null;
  }

  let view = null;
  setRenderer((st) => {
    if (!view) {
      view = createShellView(root, { dispatch, actions: shellActions });
    }
    view.update(st);
  });

  installKeydownListener(doc, dispatch);

  addWindowListener("hashchange", () => {
    const loc = (win && win.location) || globalThis.location;
    dispatch({
      type: "Navigate",
      hash: loc && typeof loc.hash === "string" ? loc.hash : "",
    });
  });
  installWindowListeners(
    win && typeof win.addEventListener === "function"
      ? win
      : typeof globalThis.addEventListener === "function"
        ? globalThis
        : null
  );

  try {
    const session = await bootstrap();
    const locale =
      session && typeof session.locale === "string" && session.locale !== ""
        ? session.locale
        : "en";
    let loaded;
    try {
      loaded = await loadCatalog(locale);
    } catch {
      // The locale endpoint is session-gated; after bootstrap a failure is a
      // server/network problem, so fall back to English once.
      try {
        loaded = await loadCatalog("en");
      } catch {
        loaded = { locale: "en", catalog: {} };
      }
    }
    state.locale = loaded.locale;
    state.catalog = loaded.catalog;
    state.l10n = makeL10N(loaded.catalog);
    dispatch({ type: "BootstrapLoaded", session });
    startPowerboxEvents();
  } catch (err) {
    // 401 or network failure: render the login form (and a retry path via the
    // login forms and page reload).
    dispatch({ type: "BootstrapFailed", error: err });
  }

  const loc = (win && win.location) || globalThis.location;
  dispatch({
    type: "Navigate",
    hash: loc && typeof loc.hash === "string" ? loc.hash : "",
  });
  return { root, get view() { return view; } };
}

if (typeof document !== "undefined" && document.body) {
  boot(document);
}
