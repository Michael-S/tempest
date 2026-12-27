import test from "node:test";
import assert from "node:assert/strict";

import {
  MaxBytes,
  MaxPathLen,
  MaxTabs,
  StorageKey,
  TabIDStorageKey,
  Version,
  chooseFocus,
  decode,
  encode,
  filter,
  normalizePath,
  sanitize,
  shouldSave,
  tabID,
  validGrainID,
  validTabID,
} from "../shell/tabs.js";

const BASE64URL =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";

// encodeBase64URL mirrors the Go test helper's base64.RawURLEncoding.
function encodeBase64URL(bytes) {
  let out = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const a = bytes[i];
    const b = i + 1 < bytes.length ? bytes[i + 1] : 0;
    const c = i + 2 < bytes.length ? bytes[i + 2] : 0;
    const triple = (a << 16) | (b << 8) | c;
    out += BASE64URL[(triple >> 18) & 0x3f];
    out += BASE64URL[(triple >> 12) & 0x3f];
    if (i + 1 < bytes.length) out += BASE64URL[(triple >> 6) & 0x3f];
    if (i + 2 < bytes.length) out += BASE64URL[triple & 0x3f];
  }
  return out;
}

// grainID returns a valid 22-character base64url grain id whose last byte is n.
function grainID(n) {
  const buf = new Array(16).fill(0);
  for (let i = 0; i < 16; i++) buf[i] = i;
  buf[15] = n & 0xff;
  return encodeBase64URL(buf);
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    map,
    getItem(key) {
      return map.has(String(key)) ? map.get(String(key)) : null;
    },
    setItem(key, value) {
      map.set(String(key), String(value));
    },
    removeItem(key) {
      map.delete(String(key));
    },
  };
}

test("constants match the Go tabstate package and storage key", () => {
  assert.equal(StorageKey, "tempest-open-grains");
  assert.equal(Version, 1);
  assert.equal(MaxTabs, 100);
  assert.equal(MaxPathLen, 2048);
  assert.equal(MaxBytes, 256 * 1024);
  assert.equal(TabIDStorageKey, "tempest-tab-id");
});

test("validGrainID accepts only 22-character base64url ids", () => {
  const good = grainID(1);
  assert.equal(good.length, 22);
  assert.equal(validGrainID(good), true);
  // Saved-view ids use the same 22-character base64url shape (M17-18).
  assert.equal(validGrainID("AAAAAAAAAAAAAAAAAAAAAB"), true);
  for (const bad of [
    "",
    "short",
    good + "x",
    "!".repeat(22),
    "\n" + good,
    good.slice(0, 21),
  ]) {
    assert.equal(validGrainID(bad), false, `id ${JSON.stringify(bad)}`);
  }
});

test("view-id tabs round-trip through the tab state document", () => {
  const grain = grainID(1);
  const view = "AAAAAAAAAAAAAAAAAAAAAB";
  const encoded = encode(view, [
    { id: grain, path: "grain/path" },
    { id: view, path: "doc/path" },
  ]);
  const got = decode(encoded);
  assert.equal(got.focused, view);
  assert.deepEqual(got.tabs, [
    { id: grain, path: "grain/path" },
    { id: view, path: "doc/path" },
  ]);
  const filtered = filter(got, new Set([view]));
  assert.deepEqual(filtered.tabs, [{ id: view, path: "doc/path" }]);
  assert.equal(filtered.focused, view);
});

test("tab state round-trips and normalizes paths", () => {
  const a = grainID(1);
  const b = grainID(2);
  const encoded = encode(b, [
    { id: a, path: "note/1" },
    { id: b, path: "/note/2" },
  ]);
  assert.notEqual(encoded, "");
  const doc = JSON.parse(encoded);
  assert.equal(doc.v, 1);
  assert.equal(doc.focused, b);
  assert.deepEqual(doc.tabs, [
    { id: a, path: "note/1" },
    { id: b, path: "note/2" },
  ]);

  const got = decode(encoded);
  assert.equal(got.v, Version);
  assert.equal(got.focused, b);
  assert.deepEqual(got.tabs, [
    { id: a, path: "note/1" },
    { id: b, path: "note/2" },
  ]);

  // An empty list encodes and decodes as empty, not as an error.
  const empty = decode(encode("", []));
  assert.deepEqual(empty.tabs, []);
  assert.equal(empty.focused, "");
});

test("decode rejects malformed, wrong-version and oversize documents", () => {
  const good = grainID(1);
  const oversized =
    `{"v":1,"tabs":[{"id":"${good}"}],"pad":"` +
    "x".repeat(MaxBytes) +
    `"}`;
  for (const raw of [
    "",
    "not json",
    "{}",
    `{"v":2,"tabs":[{"id":"${good}"}]}`,
    `{"v":1,"tabs":"nope"}`,
    oversized,
  ]) {
    const got = decode(raw);
    assert.deepEqual(got.tabs, [], `input ${raw.slice(0, 80)}`);
    assert.equal(got.focused, "", `input ${raw.slice(0, 80)}`);
  }
});

test("sanitize drops invalid entries and keeps valid ones", () => {
  const good = grainID(1);
  const state = sanitize("not-a-grain", [
    { id: "short", path: "x" },
    { id: good + "x", path: "x" },
    { id: "!".repeat(22), path: "x" },
    // The length check must reject a newline-padded id.
    { id: "\n" + good, path: "x" },
    { id: good, path: "a".repeat(MaxPathLen + 1) },
    { id: grainID(3), path: "bad\u0000path" },
    { id: grainID(4), path: "bad\npath" },
  ]);
  assert.deepEqual(state.tabs, []);
  assert.equal(state.focused, "");

  const kept = sanitize(good, [
    { id: good, path: "a".repeat(MaxPathLen) },
  ]);
  assert.equal(kept.tabs.length, 1);
  assert.equal(kept.focused, good);
  assert.equal(normalizePath("///leading"), "leading");
  assert.equal(normalizePath("a" + "b".repeat(MaxPathLen)), null);
});

test("sanitize dedupes keeping the first entry and caps the tab count", () => {
  const a = grainID(1);
  const b = grainID(2);
  const deduped = sanitize("", [
    { id: a, path: "first" },
    { id: b, path: "other" },
    { id: a, path: "second" },
  ]);
  assert.deepEqual(deduped.tabs, [
    { id: a, path: "first" },
    { id: b, path: "other" },
  ]);

  const many = [];
  for (let n = 0; n < MaxTabs + 20; n++) {
    // Reuse 256 ids cyclically would dedupe; generate distinct ids by
    // varying two bytes instead.
    const buf = new Array(16).fill(0);
    buf[0] = n & 0xff;
    buf[1] = (n >> 8) & 0xff;
    many.push({ id: encodeBase64URL(buf) });
  }
  assert.equal(sanitize("", many).tabs.length, MaxTabs);
});

test("filter keeps visible tabs in order and drops a lost focus", () => {
  const a = grainID(1);
  const b = grainID(2);
  const c = grainID(3);
  const full = sanitize(c, [
    { id: a, path: "a" },
    { id: b, path: "b" },
    { id: c, path: "c" },
  ]);

  let filtered = filter(full, new Set([b, c]));
  assert.deepEqual(filtered.tabs, [
    { id: b, path: "b" },
    { id: c, path: "c" },
  ]);
  assert.equal(filtered.focused, c);

  filtered = filter(full, new Set([a, b]));
  assert.deepEqual(filtered.tabs, [
    { id: a, path: "a" },
    { id: b, path: "b" },
  ]);
  assert.equal(filtered.focused, "");

  filtered = filter(full, new Set());
  assert.deepEqual(filtered.tabs, []);
  assert.equal(filtered.focused, "");
});

test("chooseFocus prefers a deep link and shouldSave requires >1 tab", () => {
  const a = grainID(1);
  const b = grainID(2);
  const saved = sanitize(b, [{ id: a }, { id: b }]);
  assert.equal(chooseFocus("", saved), b);
  assert.equal(chooseFocus(a, saved), a);
  assert.equal(
    chooseFocus("", { v: Version, focused: "", tabs: [{ id: a, path: "" }] }),
    ""
  );

  assert.equal(shouldSave(0), false);
  assert.equal(shouldSave(1), false);
  assert.equal(shouldSave(2), true);
});

test("validTabID matches the server validation table", () => {
  const cases = [
    ["22-char base64url", "AAAAAAAAAAAAAAAAAAAAAA", true],
    ["minimum 16 chars", "AAAAAAAAAAAAAAAA", true],
    ["maximum 64 chars", "a".repeat(64), true],
    ["url alphabet", "abcdEFGH01234567_-ijkl", true],
    ["empty", "", false],
    ["short", "abc", false],
    ["15 chars", "A".repeat(15), false],
    ["longer than 64", "A".repeat(65), false],
    ["padding", "AAAAAAAAAAAAAAAAAAAAA=", false],
    ["invalid char", "AAAAAAAAAAAAAAAAAAAAA!", false],
    ["leading newline", "\nAAAAAAAAAAAAAAAAAAAAAA", false],
    ["trailing crlf", "AAAAAAAAAAAAAAAAAAAAAA\r\n", false],
  ];
  for (const [name, id, want] of cases) {
    assert.equal(validTabID(id), want, name);
  }
});

test("tabID reads, validates and creates the sessionStorage id", () => {
  const storage = makeStorage();
  const bytes = new Array(16).fill(0).map((_, i) => i);
  const crypto = {
    getRandomValues(arr) {
      for (let i = 0; i < arr.length; i++) arr[i] = bytes[i];
      return arr;
    },
  };
  const id = tabID(storage, crypto);
  assert.equal(id, encodeBase64URL(bytes));
  assert.equal(validTabID(id), true);
  assert.equal(storage.getItem(TabIDStorageKey), id);

  // A valid stored id is reused without calling crypto again.
  const reused = tabID(storage, {
    getRandomValues() {
      throw new Error("must not mint a new id");
    },
  });
  assert.equal(reused, id);

  // An invalid stored value is replaced.
  const badStorage = makeStorage({ [TabIDStorageKey]: "short" });
  const replaced = tabID(badStorage, crypto);
  assert.equal(replaced, id);
  assert.equal(badStorage.getItem(TabIDStorageKey), id);
});
