import test from "node:test";
import assert from "node:assert/strict";

const { installDOM } = await import("./dom_stub.js");
const {
  FocusTrap,
  installKeydownListener,
  nextIndex,
} = await import("../shell/a11y.js");
const { el } = await import("../shell/dom.js");

test("FocusTrap mirrors the Go focus trap cases", () => {
  const trap = new FocusTrap();
  assert.equal(trap.active, false);
  assert.equal(trap.step(0, false), -1);
  assert.deepEqual(trap.close(), { trigger: "", wasActive: false });

  trap.open("share-trigger", 3);
  assert.equal(trap.active, true);
  assert.equal(trap.trigger, "share-trigger");
  assert.equal(trap.step(-1, false), 0);
  assert.equal(trap.step(0, false), 1);
  assert.equal(trap.step(2, false), 0);
  assert.equal(trap.step(-1, true), 2);
  assert.equal(trap.step(0, true), 2);
  assert.equal(trap.step(1, true), 0);

  assert.deepEqual(trap.close(), {
    trigger: "share-trigger",
    wasActive: true,
  });
  assert.equal(trap.active, false);
  assert.equal(trap.trigger, "");
  assert.equal(trap.step(1, false), -1);
  assert.deepEqual(trap.close(), { trigger: "", wasActive: false });

  trap.open("offer-trigger", 2);
  assert.equal(trap.trigger, "offer-trigger");
  assert.equal(trap.step(1, false), 0);

  // A dialog with no focusables reports -1 so the browser can move focus.
  trap.open("empty-dialog", 0);
  assert.equal(trap.step(0, false), -1);
});

test("nextIndex wraps and handles invalid current indexes", () => {
  assert.equal(nextIndex(0, 0, false), -1);
  assert.equal(nextIndex(3, -1, false), 0);
  assert.equal(nextIndex(3, -1, true), 2);
  assert.equal(nextIndex(3, 3, false), 0);
  assert.equal(nextIndex(3, 3, true), 2);
  assert.equal(nextIndex(3, 0, false), 1);
  assert.equal(nextIndex(3, 2, false), 0);
  assert.equal(nextIndex(3, 0, true), 2);
  assert.equal(nextIndex(3, 1, true), 0);
});

test("keydown handler traps Tab, sends EscapeKey and skips without a modal", () => {
  const { document } = installDOM();
  const sent = [];

  // No modal: nothing happens.
  assert.equal(
    document.body.dispatchEvent({ type: "keydown", key: "Escape" }),
    true
  );
  const keydown = (key, shiftKey = false) => {
    const ev = { type: "keydown", key, shiftKey };
    document.body.dispatchEvent(ev);
    return ev;
  };
  // install a listener via a throwaway modal-less check through the helper.
  installKeydownListener(document, (msg) => sent.push(msg));
  keydown("Escape");
  assert.deepEqual(sent, []);

  const modal = el("div", { class: "modal-dialog", role: "dialog" });
  const first = el("button", null, "first");
  const disabled = el("button", { disabled: true }, "disabled");
  const hidden = el("button", { hidden: true }, "hidden");
  const link = el("a", { href: "#/x" }, "link");
  const noHref = el("a", null, "no href");
  const last = el("input", { name: "field" });
  modal.appendChild(first);
  modal.appendChild(disabled);
  modal.appendChild(hidden);
  modal.appendChild(link);
  modal.appendChild(noHref);
  modal.appendChild(last);
  document.body.appendChild(modal);

  // Forward Tab from outside the dialog enters at the first focusable.
  let ev = keydown("Tab");
  assert.equal(ev.defaultPrevented, true);
  assert.equal(document.activeElement, first);

  ev = keydown("Tab");
  assert.equal(document.activeElement, link);
  ev = keydown("Tab");
  assert.equal(document.activeElement, last);
  // Wraps back to the start.
  ev = keydown("Tab");
  assert.equal(document.activeElement, first);
  // Shift+Tab wraps to the last focusable.
  ev = keydown("Tab", true);
  assert.equal(document.activeElement, last);

  // Escape dispatches EscapeKey and prevents the default.
  ev = keydown("Escape");
  assert.equal(ev.defaultPrevented, true);
  assert.deepEqual(sent, [{ type: "EscapeKey" }]);
});
