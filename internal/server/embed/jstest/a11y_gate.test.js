// M12-20 accessibility gate for the JavaScript shell: the shared close-button
// helper, a source scan forbidding close-button creation outside that helper,
// and DOM-stub coverage for the modal focus trap (Tab/Shift+Tab wrap, Escape
// dispatch and focus restore to the trigger).

import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const { installDOM } = await import("./dom_stub.js");
const { closeButton, el } = await import("../shell/dom.js");
const {
  installKeydownListener,
  syncModalFocus,
  topmostModal,
} = await import("../shell/a11y.js");

test("closeButton sets class, type, aria-label and rejects an empty label", () => {
  installDOM();
  let clicks = 0;
  const button = closeButton("Close dialog", () => {
    clicks++;
  });
  assert.equal(button.tagName, "BUTTON");
  assert.equal(button.className, "close-button");
  assert.equal(button.getAttribute("type"), "button");
  assert.equal(button.getAttribute("aria-label"), "Close dialog");
  assert.equal(button.textContent, "Close dialog");
  button.click();
  assert.equal(clicks, 1);

  assert.throws(() => closeButton(""), /non-empty/);
  assert.throws(() => closeButton("   "), /non-empty/);
  assert.throws(() => closeButton(null), /non-empty/);
  assert.throws(() => closeButton(undefined), /non-empty/);
});

function jsFilesUnder(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...jsFilesUnder(full));
    } else if (entry.name.endsWith(".js")) {
      out.push(full);
    }
  }
  return out;
}

test("no shell module creates a close-button literal outside dom.js", () => {
  const shellDir = fileURLToPath(new URL("../shell/", import.meta.url));
  const offenders = [];
  for (const file of jsFilesUnder(shellDir)) {
    const rel = path.relative(shellDir, file).split(path.sep).join("/");
    if (rel === "dom.js") {
      continue;
    }
    const lines = fs.readFileSync(file, "utf8").split("\n");
    lines.forEach((line, index) => {
      const trimmed = line.trim();
      if (trimmed.startsWith("//") || trimmed.startsWith("*")) {
        return;
      }
      if (/["'`]close-button["'`]/.test(line)) {
        offenders.push(`${rel}:${index + 1}: ${trimmed}`);
      }
    });
  }
  assert.deepEqual(
    offenders,
    [],
    `close-button must be created through closeButton() from shell/dom.js:\n${offenders.join("\n")}`
  );
});

test("shell labels reference ids defined in the same module", () => {
  const shellDir = fileURLToPath(new URL("../shell/", import.meta.url));
  const offenders = [];
  let checked = 0;
  for (const file of jsFilesUnder(shellDir)) {
    const rel = path.relative(shellDir, file).split(path.sep).join("/");
    const source = fs.readFileSync(file, "utf8");
    for (const match of source.matchAll(/for:\s*["']([^"']+)["']/g)) {
      checked++;
      const id = match[1];
      const escaped = id.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const hasId =
        new RegExp(`id:\\s*["']${escaped}["']`).test(source) ||
        new RegExp(`["']id["']\\s*,\\s*["']${escaped}["']`).test(source) ||
        new RegExp(
          `setAttr\\([^)]*["']id["']\\s*,\\s*["']${escaped}["']`
        ).test(source);
      if (!hasId) {
        offenders.push(`${rel}: label for "${id}" has no id "${id}" in this module`);
      }
    }
  }
  assert.ok(
    checked >= 20,
    `expected at least 20 label for literals, checked ${checked}`
  );
  assert.deepEqual(
    offenders,
    [],
    `labels must target a same-module id:\n${offenders.join("\n")}`
  );
});

test("shell route view modules declare an h2 page heading", () => {
  const shellDir = fileURLToPath(new URL("../shell/", import.meta.url));
  const offenders = [];
  let routeModules = 0;
  for (const file of jsFilesUnder(shellDir)) {
    const source = fs.readFileSync(file, "utf8");
    // Match a route registration call at the start of a statement, not the
    // registerRoute() definition/export in state.js or prose mentions.
    if (!/^\s*registerRoute\(/m.test(source)) {
      continue;
    }
    routeModules++;
    if (!/el\(\s*["']h2["']/.test(source)) {
      offenders.push(path.relative(shellDir, file).split(path.sep).join("/"));
    }
  }
  assert.ok(
    routeModules >= 9,
    `expected at least 9 route modules, found ${routeModules}`
  );
  assert.deepEqual(
    offenders,
    [],
    `route modules must create an h2 heading:\n${offenders.join("\n")}`
  );
});

test("focus trap wraps Tab/Shift+Tab, Escape dispatches, focus restores to trigger", () => {
  const { document } = installDOM();
  const trigger = el("button", { type: "button" }, "Open dialog");
  document.body.appendChild(trigger);
  trigger.focus();
  assert.equal(document.activeElement, trigger);

  const modal = el(
    "div",
    { class: "modal-dialog", role: "dialog", "aria-modal": "true" },
    [
      el("div", { class: "modal-dialog__popup", tabindex: "-1" }, [
        el("div", { class: "modal-dialog__content" }, [
          el("button", { type: "button", class: "first" }, "First"),
          el("button", { type: "button", class: "second" }, "Second"),
        ]),
      ]),
    ]
  );
  document.body.appendChild(modal);
  const first = modal.querySelector(".first");
  const second = modal.querySelector(".second");

  const sent = [];
  installKeydownListener(document, (msg) => {
    sent.push(msg);
    if (msg.type === "EscapeKey") {
      if (modal.parentNode) {
        modal.parentNode.removeChild(modal);
      }
      syncModalFocus(document, "");
    }
  });

  // Opening the modal records the trigger and moves focus to its first control.
  syncModalFocus(document, "share:g1");
  assert.equal(document.activeElement, first);

  const keydown = (key, shiftKey = false) => {
    const ev = { type: "keydown", key, shiftKey };
    document.body.dispatchEvent(ev);
    return ev;
  };

  // Tab cycles forward and wraps inside the dialog.
  let ev = keydown("Tab");
  assert.equal(ev.defaultPrevented, true);
  assert.equal(document.activeElement, second);
  ev = keydown("Tab");
  assert.equal(document.activeElement, first);
  // Shift+Tab cycles backward and wraps to the last control.
  ev = keydown("Tab", true);
  assert.equal(document.activeElement, second);
  ev = keydown("Tab", true);
  assert.equal(document.activeElement, first);

  // Escape targets the topmost dialog and dispatches EscapeKey.
  assert.equal(topmostModal(document), modal);
  ev = keydown("Escape");
  assert.equal(ev.defaultPrevented, true);
  assert.deepEqual(sent, [{ type: "EscapeKey" }]);
  assert.equal(topmostModal(document) === null, true);
  // Closing releases the trap and restores focus to the recorded trigger.
  assert.equal(document.activeElement, trigger);
});

test("opening a modal marks background siblings inert and restores them on close", () => {
  const { document } = installDOM();
  const app = el("div", { class: "app" });
  document.body.appendChild(app);
  const background = el("button", { type: "button" }, "Background");
  const already = el("button", { type: "button" }, "Authored inert");
  already.setAttribute("inert", "");
  app.appendChild(background);
  app.appendChild(already);
  const modal = el("div", { class: "modal-dialog", role: "dialog" }, [
    el("button", { type: "button" }, "Inside"),
  ]);
  app.appendChild(modal);

  syncModalFocus(document, "share:g1");
  assert.equal(background.hasAttribute("inert"), true);
  assert.equal(already.hasAttribute("inert"), true);
  assert.equal(modal.hasAttribute("inert"), false);
  assert.equal(app.hasAttribute("inert"), false);

  // Closing restores only the nodes this helper marked; an authored inert
  // attribute stays in place.
  app.removeChild(modal);
  syncModalFocus(document, "");
  assert.equal(background.hasAttribute("inert"), false);
  assert.equal(already.hasAttribute("inert"), true);
  assert.equal(app.hasAttribute("inert"), false);
});
