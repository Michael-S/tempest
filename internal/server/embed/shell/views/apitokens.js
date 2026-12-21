// API tokens page (M12-19b).
//
// The DOM shape, class names, text keys, form attributes and confirm-free
// revoke control mirror the wasm shell's apitokens.go (viewAPITokens,
// apiTokenCreateForm, viewAPITokenRow). The page uses the existing root-host
// JSON routes with same-origin credentials; dynamic values are assigned with
// textContent/el, never innerHTML. Importing this module registers the route,
// the route-enter load and the show-once token navigation cleanup.

import { el, replaceChildren, setAttr, setText } from "../dom.js";
import {
  dispatch,
  createAPIToken,
  loadAPITokens,
  registerMessage,
  registerRoute,
  resetAPITokens,
  revokeAPIToken,
  state,
} from "../state.js";

function pad2(n) {
  return String(n).padStart(2, "0");
}

const RFC3339_RE =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

// apiTokenDisplayTime mirrors the wasm shell's apiTokenDisplayTime: an empty
// value renders the localized "never", an RFC3339 timestamp renders as
// "YYYY-MM-DD HH:MM UTC", and anything else falls back to the raw string.
export function apiTokenDisplayTime(value, t) {
  const s = value === null || value === undefined ? "" : String(value);
  if (s === "") {
    return t("apitokens.never");
  }
  if (RFC3339_RE.test(s)) {
    const d = new Date(s);
    if (!Number.isNaN(d.getTime())) {
      return (
        `${String(d.getUTCFullYear()).padStart(4, "0")}-${pad2(d.getUTCMonth() + 1)}-` +
        `${pad2(d.getUTCDate())} ${pad2(d.getUTCHours())}:` +
        `${pad2(d.getUTCMinutes())} UTC`
      );
    }
  }
  return s;
}

function hasUserSession(st) {
  return !!(st.session && st.session.hasUser);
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

// sortedGrains mirrors the wasm shell's grain selector: every keyring grain
// sorted by title then id (a missing title falls back to the id for display).
function sortedGrains(st) {
  const grains = st.grains && typeof st.grains === "object" ? st.grains : {};
  const entries = Object.entries(grains).filter(
    ([id, grain]) => id !== "" && grain && typeof grain === "object"
  );
  entries.sort((a, b) => {
    const ta = String(a[1].title ?? "");
    const tb = String(b[1].title ?? "");
    if (ta !== tb) {
      return ta < tb ? -1 : 1;
    }
    return a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0;
  });
  return entries;
}

function createScopeNodes(st, t) {
  const grainId = String(st.apiTokenGrainId ?? "");
  if (grainId === "") {
    return [
      el(
        "p",
        { class: "api-tokens__help" },
        t("apitokens.account_wide_help")
      ),
    ];
  }
  const grain = st.grains && st.grains[grainId];
  if (grain && grain.viewInfoKnown) {
    const nodes = [
      el("p", { class: "api-tokens__help" }, t("apitokens.permissions_help")),
    ];
    const info = grain.viewInfo || {};
    const perms = Array.isArray(info.permissions) ? info.permissions : [];
    const checked = Array.isArray(st.apiTokenPermissions)
      ? st.apiTokenPermissions
      : [];
    perms.forEach((perm, i) => {
      const def = perm && typeof perm === "object" ? perm : {};
      const name =
        String(def.title ?? "") ||
        String(def.name ?? "") ||
        t("share.permission_index", i + 1);
      const on = !!checked[i];
      const box = el("input", {
        type: "checkbox",
        class: "api-tokens__permission",
        name: "permissions",
        checked: on,
      });
      box.checked = on;
      box.addEventListener("change", () => {
        dispatch({ type: "ToggleAPITokenPermission", index: i });
      });
      nodes.push(el("label", null, [box, name]));
    });
    return nodes;
  }
  return [
    el(
      "p",
      { class: "api-tokens__help api-tokens__unknown-permissions" },
      t("apitokens.unknown_permissions")
    ),
  ];
}

function createAPITokenRow(tok, t) {
  const scope = tok.accountWide
    ? t("apitokens.account_wide")
    : String(tok.grainTitle ?? "") || String(tok.grainId ?? "");
  const meta = t(
    "apitokens.meta",
    tok.hashPrefix,
    scope,
    tok.delivery,
    apiTokenDisplayTime(tok.createdAt, t),
    apiTokenDisplayTime(tok.expiresAt, t),
    apiTokenDisplayTime(tok.lastUsedAt, t)
  );
  const revoke = el(
    "button",
    { type: "button", class: "api-tokens__revoke" },
    t("common.revoke")
  );
  revoke.addEventListener("click", () => {
    void revokeAPIToken(tok.id);
  });
  return el("li", { class: "api-tokens__item" }, [
    el("h3", null, String(tok.label ?? "")),
    el("p", { class: "api-tokens__meta" }, meta),
    revoke,
  ]);
}

function createAPITokensView() {
  const doc = globalThis.document;
  const root = el("div", { class: "api-tokens" });
  const header = el("h2");
  const help = el("p", { class: "api-tokens__help" });
  const errorNotice = el("div", {
    class: "error-notice api-tokens__error",
  });
  const visitorText = doc.createTextNode("");
  const loadingText = doc.createTextNode("");
  const emptyNode = el("p", { class: "api-tokens__empty" });
  const list = el("ul", { class: "api-tokens__list" });

  // Show-once token box.
  const shownBox = el("div", { class: "api-tokens__shown" });
  const copyNow = el("p");
  const tokenCode = el("code", { class: "api-tokens__token" });
  const dismissButton = el("button", {
    type: "button",
    class: "api-tokens__dismiss",
  });
  dismissButton.addEventListener("click", () => {
    dispatch({ type: "DismissAPIToken" });
  });
  shownBox.appendChild(copyNow);
  shownBox.appendChild(tokenCode);
  shownBox.appendChild(dismissButton);

  // Create form with stable inputs/selects so typing keeps focus and caret.
  const form = el("div", { class: "api-tokens__create-form" });
  const formTitle = el("h3");

  const labelLabel = el("label", { for: "api-token-label" });
  const labelInput = el("input", {
    id: "api-token-label",
    name: "label",
    maxlength: "80",
  });
  labelInput.addEventListener("input", () => {
    dispatch({
      type: "EditAPITokenLabel",
      value: labelInput.value || "",
    });
  });
  const labelField = el("div", { class: "api-tokens__field" }, [
    labelLabel,
    labelInput,
  ]);

  const grainLabel = el("label", { for: "api-token-grain" });
  const grainSelect = el("select", {
    id: "api-token-grain",
    name: "grainId",
  });
  grainSelect.addEventListener("change", () => {
    dispatch({
      type: "EditAPITokenGrain",
      grainId: grainSelect.value || "",
    });
  });
  const grainField = el("div", { class: "api-tokens__field" }, [
    grainLabel,
    grainSelect,
  ]);

  const expiryLabel = el("label", { for: "api-token-expiry" });
  const expiryInput = el("input", {
    id: "api-token-expiry",
    name: "expiresInDays",
    type: "number",
    min: "0",
    max: "3650",
  });
  expiryInput.addEventListener("input", () => {
    dispatch({
      type: "EditAPITokenExpiry",
      value: expiryInput.value || "",
    });
  });
  const expiryField = el("div", { class: "api-tokens__field" }, [
    expiryLabel,
    expiryInput,
  ]);

  const deliveryLabel = el("label", { for: "api-token-delivery" });
  const deliverySelect = el("select", {
    id: "api-token-delivery",
    name: "delivery",
  });
  const deliveryHostOption = el("option", { value: "host" });
  const deliveryBearerOption = el("option", { value: "bearer" });
  deliverySelect.appendChild(deliveryHostOption);
  deliverySelect.appendChild(deliveryBearerOption);
  deliverySelect.addEventListener("change", () => {
    dispatch({
      type: "EditAPITokenDelivery",
      value: deliverySelect.value || "",
    });
  });
  const deliveryField = el("div", { class: "api-tokens__field" }, [
    deliveryLabel,
    deliverySelect,
  ]);

  const createButton = el("button", {
    type: "button",
    class: "api-tokens__create",
  });
  createButton.addEventListener("click", () => {
    void createAPIToken();
  });

  function update(st, ctx) {
    const t = ctx.t;
    setText(header, t("nav.api_tokens"));
    if (!hasUserSession(st)) {
      setText(visitorText, t("apitokens.visitor_notice"));
      syncChildren(root, [header, visitorText]);
      return;
    }

    setText(help, t("apitokens.help"));
    setText(copyNow, t("apitokens.copy_now"));
    setText(dismissButton, t("apitokens.copied"));

    const rootChildren = [header, help];
    const error = String(st.apiTokenError ?? "");
    if (error !== "") {
      setText(errorNotice, error);
      rootChildren.push(errorNotice);
    }
    const shown = String(st.apiTokenShown ?? "");
    if (shown !== "") {
      setText(tokenCode, shown);
      rootChildren.push(shownBox);
    }

    setText(formTitle, t("apitokens.create_title"));
    setText(labelLabel, t("apitokens.label"));
    const label = String(st.apiTokenLabel ?? "");
    if (labelInput.value !== label) {
      labelInput.value = label;
    }

    setText(grainLabel, t("apitokens.grain"));
    const grainId = String(st.apiTokenGrainId ?? "");
    const grainOptions = [
      el(
        "option",
        { value: "", selected: grainId === "" },
        t("apitokens.account_wide")
      ),
    ];
    for (const [id, grain] of sortedGrains(st)) {
      const title = String(grain.title ?? "") || id;
      grainOptions.push(
        el(
          "option",
          { value: id, selected: grainId === id },
          title
        )
      );
    }
    replaceChildren(grainSelect, grainOptions);
    if (grainSelect.value !== grainId) {
      grainSelect.value = grainId;
    }

    const scopeNodes = createScopeNodes(st, t);

    setText(expiryLabel, t("apitokens.expires_days"));
    const expiry = String(st.apiTokenExpiryDays ?? "");
    if (expiryInput.value !== expiry) {
      expiryInput.value = expiry;
    }
    setAttr(expiryInput, "placeholder", t("apitokens.never"));

    setText(deliveryLabel, t("apitokens.delivery"));
    const delivery = String(st.apiTokenDelivery ?? "") || "host";
    setText(deliveryHostOption, t("apitokens.delivery_host"));
    setText(deliveryBearerOption, t("apitokens.delivery_bearer"));
    setAttr(deliveryHostOption, "selected", delivery === "host");
    setAttr(deliveryBearerOption, "selected", delivery === "bearer");
    if (deliverySelect.value !== delivery) {
      deliverySelect.value = delivery;
    }
    setText(createButton, t("apitokens.create_button"));

    syncChildren(form, [
      formTitle,
      labelField,
      grainField,
      ...scopeNodes,
      expiryField,
      deliveryField,
      createButton,
    ]);
    rootChildren.push(form);

    if (!st.apiTokensLoaded) {
      setText(loadingText, t("common.loading"));
      rootChildren.push(loadingText);
    } else {
      const tokens = Array.isArray(st.apiTokens) ? st.apiTokens : [];
      if (tokens.length === 0) {
        setText(emptyNode, t("apitokens.empty"));
        rootChildren.push(emptyNode);
      } else {
        replaceChildren(
          list,
          tokens.map((tok) => createAPITokenRow(tok, t))
        );
        rootChildren.push(list);
      }
    }
    syncChildren(root, rootChildren);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical across
// renders while Node tests with a fresh stub document start clean.
const apiTokenViews = new WeakMap();

registerRoute("api-tokens", function renderAPITokens(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? apiTokenViews.get(doc) : null;
  if (!view) {
    view = createAPITokensView();
    if (doc) {
      apiTokenViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});

// Load on entering #/api-tokens. A visitor gets the notice and no request (the
// actions also refuse without a user session); both messages are handled
// because a deep link can resolve the route before or after bootstrap.
function maybeLoadAPITokens(st) {
  if (!st.session) {
    return;
  }
  const name = st.focus && st.focus.name;
  if (name !== "api-tokens") {
    return;
  }
  if (st.session.hasUser) {
    void loadAPITokens();
  } else {
    resetAPITokens(st);
  }
}

registerMessage("Navigate", (st) => {
  maybeLoadAPITokens(st);
});

registerMessage("BootstrapLoaded", (st) => {
  maybeLoadAPITokens(st);
});
