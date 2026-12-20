import test from "node:test";
import assert from "node:assert/strict";

// Import first, with no DOM installed: the module must be side-effect free.
const main = await import("../shell/main.js");
const { installDOM } = await import("./dom_stub.js");

test("importing main.js does not throw or touch the DOM", () => {
  assert.equal(typeof main.boot, "function");
  const { document } = installDOM();
  assert.equal(document.body.children.length, 0);
});

test("boot renders the placeholder into the stub body", () => {
  const { document } = installDOM();
  const root = main.boot(document);
  assert.ok(root);
  assert.equal(document.body.children.length, 1);
  const node = document.body.children[0];
  assert.equal(node.tagName, "DIV");
  assert.equal(node.className, "main-ui");
  assert.match(node.textContent, /Loading/);
});
