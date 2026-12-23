// Translation catalog loading and formatting for the JavaScript shell.
//
// The catalog comes from GET /shell/api/locale/{locale} (M12-03 R1) and has
// the catalog file's shape: plain strings and {"one": ..., "other": ...} plural
// objects. t() reproduces internal/browser/intl L10N.T semantics:
//   - {0}, {1}, ... bind positional arguments
//   - {name} reads from a single object argument
//   - {count} binds the plural selector (a number argument or an object's
//     "count" entry); plural messages select one when count === 1, other
//     otherwise
//   - a missing key returns the key itself; unresolved placeholders stay
//     literal.

import { apiFetch } from "./api.js";

function isNonEmptyMessage(value) {
  if (typeof value === "string") {
    return value !== "";
  }
  if (value && typeof value === "object") {
    return (
      typeof value.one === "string" && value.one !== "" ||
      typeof value.other === "string" && value.other !== ""
    );
  }
  return false;
}

function lookup(messages, fallback, key) {
  if (
    messages &&
    Object.prototype.hasOwnProperty.call(messages, key) &&
    isNonEmptyMessage(messages[key])
  ) {
    return messages[key];
  }
  if (
    fallback &&
    Object.prototype.hasOwnProperty.call(fallback, key) &&
    isNonEmptyMessage(fallback[key])
  ) {
    return fallback[key];
  }
  return undefined;
}

function toNumber(value) {
  return typeof value === "number" && Number.isFinite(value);
}

// countArg mirrors the Go helper: a single object argument uses its "count"
// entry; otherwise the first positional argument when it is a number.
function countArg(args) {
  if (args.length === 1 && args[0] && typeof args[0] === "object") {
    if (Object.prototype.hasOwnProperty.call(args[0], "count")) {
      const value = args[0].count;
      return { ok: toNumber(value), value };
    }
    return { ok: false, value: 0 };
  }
  if (args.length === 0) {
    return { ok: false, value: 0 };
  }
  const value = args[0];
  return { ok: toNumber(value), value };
}

function stringify(value) {
  if (value === null || value === undefined) {
    return String(value);
  }
  return String(value);
}

function lookupArg(name, args) {
  if (/^\d+$/.test(name)) {
    const index = Number(name);
    if (index >= 0 && index < args.length) {
      return { ok: true, value: stringify(args[index]) };
    }
    return { ok: false, value: "" };
  }
  if (
    args.length === 1 &&
    args[0] &&
    typeof args[0] === "object" &&
    !Array.isArray(args[0]) &&
    Object.prototype.hasOwnProperty.call(args[0], name)
  ) {
    return { ok: true, value: stringify(args[0][name]) };
  }
  if (name === "count" && args.length > 0 && countArg(args).ok) {
    return { ok: true, value: stringify(args[0]) };
  }
  return { ok: false, value: "" };
}

function format(text, args) {
  let out = "";
  let rest = text;
  for (;;) {
    const open = rest.indexOf("{");
    if (open < 0) {
      return out + rest;
    }
    const close = rest.indexOf("}", open + 1);
    if (close < 0) {
      return out + rest;
    }
    out += rest.slice(0, open);
    const name = rest.slice(open + 1, close);
    const arg = lookupArg(name, args);
    if (arg.ok) {
      out += arg.value;
    } else {
      out += rest.slice(open, close + 1);
    }
    rest = rest.slice(close + 1);
  }
}

function translate(messages, fallback, key, args) {
  const value = lookup(messages || {}, fallback || null, key);
  if (value === undefined) {
    return key;
  }
  let text;
  if (value && typeof value === "object") {
    const count = countArg(args);
    let form = value.other;
    if (count.ok && count.value === 1) {
      form = value.one;
    }
    if (form === undefined || form === null || form === "") {
      form = value.one;
    }
    if (form === undefined || form === null || form === "") {
      form = value.other;
    }
    text = form === undefined || form === null ? "" : String(form);
  } else {
    text = String(value);
  }
  if (text === "") {
    return "";
  }
  return format(text, args);
}

// translateKey calls a translator function for key when one is available and
// otherwise falls back to the key itself. It lets pure modules accept an
// injected t without carrying their own fallback logic.
export function translateKey(t, key, ...args) {
  return typeof t === "function" ? t(key, ...args) : key;
}

// makeL10N binds a catalog (and an optional fallback catalog) to a translator.
export function makeL10N(catalog, fallback = null) {
  const messages = catalog || {};
  return {
    t(key, ...args) {
      return translate(messages, fallback, key, args);
    },
  };
}

// loadCatalog fetches GET /shell/api/locale/{locale} and returns the matched
// locale together with its message map.
export async function loadCatalog(locale) {
  const requested = locale || "en";
  const data = await apiFetch(
    `/shell/api/locale/${encodeURIComponent(requested)}`
  );
  const catalog =
    data && data.messages && typeof data.messages === "object"
      ? data.messages
      : {};
  const matched =
    data && typeof data.locale === "string" && data.locale !== ""
      ? data.locale
      : requested;
  return { locale: matched, catalog };
}
