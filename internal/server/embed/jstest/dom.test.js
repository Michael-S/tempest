import test from "node:test";
import assert from "node:assert/strict";

import { installDOM } from "./dom_stub.js";

const { document } = installDOM();

const { el, setText, clear, on, childrenOf, syncChildren } = await import("../shell/dom.js");

test("el creates a node with tag, attributes, text and children", () => {
  const child = el("span", { id: "inner" }, "child");
  const node = el("button", { class: "primary", disabled: true, "data-x": "1" }, [
    "label",
    child,
  ]);

  assert.equal(node.tagName, "BUTTON");
  assert.equal(node.className, "primary");
  assert.equal(node.getAttribute("data-x"), "1");
  assert.equal(node.getAttribute("disabled"), "");
  assert.equal(node.children.length, 2);
  assert.equal(node.children[0].textContent, "label");
  assert.equal(node.children[1], child);
});

test("setText replaces text", () => {
  const node = el("p", null, "old");
  setText(node, "new");
  assert.equal(node.textContent, "new");
  setText(node, null);
  assert.equal(node.textContent, "");
});

test("on attaches a listener that fires with the event", () => {
  const node = el("button");
  let seen = null;
  const handler = on(node, "click", (ev) => {
    seen = ev;
  });
  assert.equal(typeof handler, "function");
  node.dispatchEvent({ type: "click" });
  assert.ok(seen);
  assert.equal(seen.type, "click");
});

test("clear removes children", () => {
  const node = el("div", null, [el("span"), "text", el("b")]);
  assert.equal(node.children.length, 3);
  clear(node);
  assert.equal(node.children.length, 0);
  assert.equal(node.textContent, "");
});

test("childrenOf and syncChildren accept an HTMLCollection-like children object", () => {
  // A real browser's node.children is an HTMLCollection: indexed and iterable,
  // with no Array.prototype methods such as slice. The stub returns arrays, so
  // this test uses a collection object to keep the shell from regressing to
  // array-only calls that throw in a browser.
  const store = [];
  const collection = () => {
    const items = store.slice();
    const col = {
      length: items.length,
      item(i) {
        return i >= 0 && i < items.length ? items[i] : null;
      },
      [Symbol.iterator]() {
        return items[Symbol.iterator]();
      },
    };
    for (let i = 0; i < items.length; i++) {
      col[i] = items[i];
    }
    return col;
  };
  const node = {
    get childNodes() {
      return collection();
    },
    get children() {
      return collection();
    },
    removeChild(child) {
      const idx = store.indexOf(child);
      assert.ok(idx >= 0, "removeChild called with a missing child");
      store.splice(idx, 1);
    },
    insertBefore(child, ref) {
      const idx = ref ? store.indexOf(ref) : store.length;
      assert.ok(idx >= 0, "insertBefore called with a missing reference");
      store.splice(idx, 0, child);
    },
  };
  const a = { name: "a" };
  const b = { name: "b" };
  const c = { name: "c" };
  const text = { nodeType: 3, textContent: "loading" };
  store.push(a, text, b);

  assert.deepEqual(childrenOf(node), [a, text, b]);
  assert.equal(collection().slice, undefined, "collection must not expose array methods");

  syncChildren(node, [c, a, b]);
  assert.deepEqual(store, [c, a, b], "text nodes not in the desired list are removed");
  syncChildren(node, [a, b]);
  assert.deepEqual(store, [a, b]);
  syncChildren(node, [a, b]);
  assert.deepEqual(store, [a, b]);
  syncChildren(node, [a, text, b]);
  assert.deepEqual(store, [a, text, b], "text nodes stay in order with elements");
});

test("no shell module uses innerHTML", async () => {
  const { readdirSync, readFileSync } = await import("node:fs");
  const { fileURLToPath } = await import("node:url");
  const { dirname, join } = await import("node:path");
  const dir = join(dirname(fileURLToPath(import.meta.url)), "../shell");
  for (const name of readdirSync(dir)) {
    if (!name.endsWith(".js")) continue;
    const raw = readFileSync(join(dir, name), "utf8");
    // Ignore comments: the ban is on assigning innerHTML in code.
    const code = raw
      .replace(/\/\*[\s\S]*?\*\//g, "")
      .replace(/\/\/.*$/gm, "");
    assert.ok(!code.includes("innerHTML"), `${name} must not use innerHTML`);
  }
});
