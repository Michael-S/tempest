// Published sites page (M12-19b).
//
// The DOM shape, class names, text keys and controls mirror the wasm shell's
// publish.go (viewPublishedSites / viewPublishedGrainRow). The page uses the
// existing root-host JSON routes with same-origin credentials; dynamic values
// are assigned with textContent/el, never innerHTML. Importing this module
// registers the route and the route-enter load.

import { el, replaceChildren, setText } from "../dom.js";
import {
  dispatch,
  hasUserSession,
  loadPublishedSites,
  publishSite,
  registerMessage,
  registerRoute,
  resetPublishedSites,
  state,
  unpublishSite,
} from "../state.js";

function createPublishedRow(grain, site, st, t) {
  const id = String(grain.id ?? "");
  const title = String(grain.title ?? "") || id;
  const kids = [el("h3", null, title)];
  const hasSite = !!site;
  const url = hasSite ? String(site.url ?? "") : "";
  if (url !== "") {
    kids.push(
      el(
        "p",
        { class: "published-sites__url" },
        el(
          "a",
          { href: url, rel: "noopener noreferrer" },
          url
        )
      )
    );
  }
  if (hasSite && site.published) {
    const status = site.allowScripts
      ? t("publish.published_scripts")
      : t("publish.published");
    kids.push(el("p", { class: "published-sites__status" }, status));
    const unpublish = el(
      "button",
      {
        type: "button",
        class: "published-sites__unpublish",
        "aria-label": t("publish.unpublish_label", title),
      },
      t("publish.unpublish")
    );
    unpublish.addEventListener("click", () => {
      void unpublishSite(site.publicId);
    });
    kids.push(unpublish);
    return el("li", { class: "published-sites__grain" }, kids);
  }

  kids.push(
    el("p", { class: "published-sites__status" }, t("publish.not_published"))
  );
  const allow = !!(st.publishedAllowScripts && st.publishedAllowScripts[id]);
  const checkbox = el("input", {
    type: "checkbox",
    class: "published-sites__allow-scripts",
    checked: allow,
  });
  checkbox.checked = allow;
  checkbox.addEventListener("change", () => {
    dispatch({ type: "TogglePublishedAllowScripts", grainId: id });
  });
  kids.push(el("label", null, [checkbox, t("publish.allow_scripts")]));
  const publish = el(
    "button",
    {
      type: "button",
      class: "published-sites__publish",
      "aria-label": t("publish.publish_label", title),
    },
    t("publish.publish")
  );
  publish.addEventListener("click", () => {
    const allowScripts = !!(
      state.publishedAllowScripts && state.publishedAllowScripts[id]
    );
    void publishSite(id, allowScripts);
  });
  kids.push(publish);
  return el("li", { class: "published-sites__grain" }, kids);
}

function createPublishedView() {
  const doc = globalThis.document;
  const root = el("div", { class: "published-sites" });
  const header = el("h2");
  const warning = el("p", { class: "published-sites__warning" });
  const visitorText = doc.createTextNode("");
  const loadingText = el("p", { role: "status" });
  const emptyText = doc.createTextNode("");
  const list = el("ul", { class: "published-sites__list" });

  function update(st, ctx) {
    const t = ctx.t;
    setText(header, t("nav.published_sites"));
    if (!hasUserSession(st)) {
      setText(visitorText, t("publish.visitor_notice"));
      replaceChildren(root, [header, visitorText]);
      return;
    }
    setText(warning, t("publish.warning"));
    if (!st.publishedSitesLoaded) {
      setText(loadingText, t("common.loading"));
      replaceChildren(root, [header, warning, loadingText]);
      return;
    }
    const grains = Array.isArray(st.publishedOwnedGrains)
      ? st.publishedOwnedGrains
      : [];
    if (grains.length === 0) {
      setText(emptyText, t("publish.no_grains"));
      replaceChildren(root, [header, warning, emptyText]);
      return;
    }
    const sitesByGrain = new Map();
    for (const site of Array.isArray(st.publishedSites)
      ? st.publishedSites
      : []) {
      if (site && typeof site.grainId === "string") {
        sitesByGrain.set(site.grainId, site);
      }
    }
    const rows = grains.map((grain) =>
      createPublishedRow(grain, sitesByGrain.get(grain.id), st, t)
    );
    replaceChildren(list, rows);
    replaceChildren(root, [header, warning, list]);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical across
// renders while Node tests with a fresh stub document start clean.
const publishedViews = new WeakMap();

registerRoute("published", function renderPublishedSites(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? publishedViews.get(doc) : null;
  if (!view) {
    view = createPublishedView();
    if (doc) {
      publishedViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});

// Load on entering #/published. A visitor gets the notice and no request (the
// actions also refuse without a user session); both messages are handled
// because a deep link can resolve the route before or after bootstrap.
function maybeLoadPublished(st) {
  if (!st.session) {
    return;
  }
  const name = st.focus && st.focus.name;
  if (name !== "published") {
    return;
  }
  if (st.session.hasUser) {
    void loadPublishedSites();
  } else {
    resetPublishedSites(st);
  }
}

registerMessage("Navigate", (st) => {
  maybeLoadPublished(st);
});

registerMessage("BootstrapLoaded", (st) => {
  maybeLoadPublished(st);
});
