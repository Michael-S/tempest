// Pure open-grain tab persistence and per-tab id logic for the JS shell
// (M12-06 R1). Mirrors internal/common/tabstate/tabstate.go and
// internal/browser/main/tabid.go so saved tab lists from the wasm shell keep
// working and Node tests need no globals: storage and crypto are injectable.
//
// Stored JSON uses the exact field names of tabstate.State ("v", "focused",
// "tabs" with "id"/"path") so a list written by either shell is readable by
// the other.

export const StorageKey = "tempest-open-grains";
export const Version = 1;
export const MaxTabs = 100;
export const MaxPathLen = 2048;
export const MaxBytes = 256 * 1024;
export const TabIDStorageKey = "tempest-tab-id";

const BASE64URL_ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

function byteLength(text) {
  if (typeof TextEncoder !== "undefined") {
    return new TextEncoder().encode(text).length;
  }
  let n = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code < 0x80) {
      n += 1;
    } else if (code < 0x800) {
      n += 2;
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      n += 4;
      i++;
    } else {
      n += 3;
    }
  }
  return n;
}

function encodeBase64URL(bytes) {
  let out = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const a = bytes[i];
    const b = i + 1 < bytes.length ? bytes[i + 1] : 0;
    const c = i + 2 < bytes.length ? bytes[i + 2] : 0;
    const triple = (a << 16) | (b << 8) | c;
    out += BASE64URL_ALPHABET[(triple >> 18) & 0x3f];
    out += BASE64URL_ALPHABET[(triple >> 12) & 0x3f];
    if (i + 1 < bytes.length) {
      out += BASE64URL_ALPHABET[(triple >> 6) & 0x3f];
    }
    if (i + 2 < bytes.length) {
      out += BASE64URL_ALPHABET[triple & 0x3f];
    }
  }
  return out;
}

// validGrainID reports whether id has the 22-character unpadded base64url
// shape types.GrainID uses (16 bytes). Stored data is user-modifiable, so
// every id read back is checked before it is used as a map key or URL
// component.
export function validGrainID(id) {
  if (typeof id !== "string" || id.length !== 22) {
    return false;
  }
  return /^[A-Za-z0-9_-]+$/.test(id);
}

// normalizePath trims leading slashes (the shell stores paths without them)
// and rejects control characters and paths that are too long. Returns null
// when the path is invalid.
export function normalizePath(path) {
  let value = path === null || path === undefined ? "" : String(path);
  value = value.replace(/^\/+/, "");
  if (byteLength(value) > MaxPathLen) {
    return null;
  }
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return null;
    }
  }
  return value;
}

// sanitize returns a bounded, deduplicated state in the original tab order,
// dropping invalid entries (bad id or path). The first valid entry wins on a
// duplicate id, and focused is kept only when it names a surviving tab.
export function sanitize(focused, tabs) {
  const out = { v: Version, focused: "", tabs: [] };
  const seen = new Set();
  const list = Array.isArray(tabs) ? tabs : [];
  for (const tab of list) {
    if (out.tabs.length >= MaxTabs) {
      break;
    }
    if (!tab || typeof tab !== "object") {
      continue;
    }
    const id = tab.id;
    if (!validGrainID(id) || seen.has(id)) {
      continue;
    }
    const path = normalizePath(
      typeof tab.path === "string" ? tab.path : ""
    );
    if (path === null) {
      continue;
    }
    seen.add(id);
    out.tabs.push({ id, path });
  }
  if (typeof focused === "string" && seen.has(focused)) {
    out.focused = focused;
  }
  return out;
}

// encode serialises focused and tabs (sanitised) into the stored JSON form.
export function encode(focused, tabs) {
  const s = sanitize(focused, tabs);
  const doc = { v: Version };
  if (s.focused !== "") {
    doc.focused = s.focused;
  }
  doc.tabs = s.tabs.map((tab) =>
    tab.path !== "" ? { id: tab.id, path: tab.path } : { id: tab.id }
  );
  return JSON.stringify(doc);
}

function emptyState() {
  return { v: 0, focused: "", tabs: [] };
}

// decode parses a stored blob. Malformed, wrong-version, wrong-shape or
// oversize input yields the zero state, so corrupt storage never breaks
// startup.
export function decode(data) {
  if (typeof data !== "string" || data.length === 0) {
    return emptyState();
  }
  if (byteLength(data) > MaxBytes) {
    return emptyState();
  }
  let raw;
  try {
    raw = JSON.parse(data);
  } catch {
    return emptyState();
  }
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return emptyState();
  }
  if (raw.v !== Version) {
    return emptyState();
  }
  if (raw.tabs !== undefined && !Array.isArray(raw.tabs)) {
    return emptyState();
  }
  if (
    raw.focused !== undefined &&
    (typeof raw.focused !== "string" || raw.focused === null)
  ) {
    return emptyState();
  }
  const rawTabs = Array.isArray(raw.tabs) ? raw.tabs : [];
  for (const tab of rawTabs) {
    if (!tab || typeof tab !== "object" || Array.isArray(tab)) {
      return emptyState();
    }
    if (tab.id !== undefined && typeof tab.id !== "string") {
      return emptyState();
    }
    if (tab.path !== undefined && typeof tab.path !== "string") {
      return emptyState();
    }
  }
  return sanitize(
    typeof raw.focused === "string" ? raw.focused : "",
    rawTabs.map((tab) => ({
      id: typeof tab.id === "string" ? tab.id : "",
      path: typeof tab.path === "string" ? tab.path : "",
    }))
  );
}

function visibleHas(visible, id) {
  if (visible instanceof Set) {
    return visible.has(id);
  }
  if (visible && typeof visible === "object") {
    return Object.prototype.hasOwnProperty.call(visible, id) && !!visible[id];
  }
  return false;
}

// filter keeps only tabs whose id is in visible, preserving saved order. The
// focused id is dropped unless that tab survived.
export function filter(s, visible) {
  const out = { v: Version, focused: "", tabs: [] };
  const tabs = s && Array.isArray(s.tabs) ? s.tabs : [];
  for (const tab of tabs) {
    if (visibleHas(visible, tab.id)) {
      out.tabs.push({ id: tab.id, path: typeof tab.path === "string" ? tab.path : "" });
    }
  }
  if (s && typeof s.focused === "string" && s.focused !== "") {
    if (visibleHas(visible, s.focused)) {
      for (const tab of out.tabs) {
        if (tab.id === s.focused) {
          out.focused = s.focused;
          break;
        }
      }
    }
  }
  return out;
}

// chooseFocus returns the grain to focus after a restore. A non-empty
// deepLink (the grain named by the URL hash) wins; otherwise the saved
// focused grain is used when it is one of the restored tabs.
export function chooseFocus(deepLink, s) {
  if (typeof deepLink === "string" && deepLink !== "") {
    return deepLink;
  }
  const focused = s && typeof s.focused === "string" ? s.focused : "";
  if (focused === "") {
    return "";
  }
  const tabs = s && Array.isArray(s.tabs) ? s.tabs : [];
  for (const tab of tabs) {
    if (tab.id === focused) {
      return focused;
    }
  }
  return "";
}

// shouldSave reports whether the open-tab set should be persisted: only when
// more than one grain is open.
export function shouldSave(openCount) {
  return openCount > 1;
}

// validTabID matches the server's validation: base64url, 16..64 characters,
// with no CR/LF (Go's base64 decoder silently ignores newlines, so a length
// check plus decoder acceptance alone would allow them).
export function validTabID(tab) {
  if (typeof tab !== "string") {
    return false;
  }
  if (tab.length < 16 || tab.length > 64) {
    return false;
  }
  if (!/^[A-Za-z0-9_-]+$/.test(tab)) {
    return false;
  }
  // RawURLEncoding rejects a length that leaves one dangling character.
  return tab.length % 4 !== 1;
}

function defaultStorage() {
  if (
    globalThis.window &&
    typeof globalThis.window.sessionStorage !== "undefined"
  ) {
    return globalThis.window.sessionStorage;
  }
  if (typeof globalThis.sessionStorage !== "undefined") {
    return globalThis.sessionStorage;
  }
  return null;
}

function defaultCrypto() {
  if (globalThis.window && typeof globalThis.window.crypto !== "undefined") {
    return globalThis.window.crypto;
  }
  if (typeof globalThis.crypto !== "undefined") {
    return globalThis.crypto;
  }
  return null;
}

function randomTabID(cryptoImpl) {
  if (
    !cryptoImpl ||
    typeof cryptoImpl.getRandomValues !== "function" ||
    typeof Uint8Array === "undefined"
  ) {
    throw new Error("crypto.getRandomValues is not available");
  }
  const buf = new Uint8Array(16);
  cryptoImpl.getRandomValues(buf);
  return encodeBase64URL(buf);
}

// tabID returns an id for this browser tab, reading the sessionStorage value
// when it is valid and minting (and storing) a random one otherwise. Storage
// and crypto are injectable for tests; the defaults use the browser globals.
export function tabID(storage, cryptoImpl) {
  const store = storage === undefined ? defaultStorage() : storage;
  const crypto = cryptoImpl === undefined ? defaultCrypto() : cryptoImpl;
  if (store && typeof store.getItem === "function") {
    try {
      const existing = store.getItem(TabIDStorageKey);
      if (existing && validTabID(existing)) {
        return existing;
      }
    } catch {
      // Storage access can throw (disabled storage or a sandboxed iframe);
      // fall through and mint a fresh id for this page.
    }
  }
  const id = randomTabID(crypto);
  if (store && typeof store.setItem === "function") {
    try {
      store.setItem(TabIDStorageKey, id);
    } catch {
      // A full quota or disabled storage still leaves a usable id.
    }
  }
  return id;
}
