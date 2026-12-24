// Accessibility helpers ported from internal/common/a11y/focus.go (M12-03).
//
// FocusTrap is the modal focus-trap state machine: a dialog opens with
// open(trigger, focusableCount), Tab/Shift+Tab consult step(current, backward)
// to wrap focus, and close() releases the trap and returns the trigger to
// restore focus to. The document keydown handler sends EscapeKey when a modal
// is present and wraps Tab focus among the topmost .modal-dialog's visible
// focusable controls.

export function nextIndex(count, current, backward) {
  if (count <= 0) {
    return -1;
  }
  if (current < 0 || current >= count) {
    return backward ? count - 1 : 0;
  }
  if (backward) {
    if (current === 0) {
      return count - 1;
    }
    return current - 1;
  }
  if (current === count - 1) {
    return 0;
  }
  return current + 1;
}

export class FocusTrap {
  constructor() {
    this.active = false;
    this.trigger = "";
    this.count = 0;
  }

  // open activates the trap for a dialog with focusableCount controls.
  // Opening while another trap is active replaces it.
  open(trigger, focusableCount) {
    let count = focusableCount;
    if (!(count > 0)) {
      count = 0;
    }
    this.active = true;
    this.trigger = trigger;
    this.count = count;
  }

  // close releases the trap and reports the trigger to restore focus to.
  // wasActive is false on a second close so focus is not restored twice.
  close() {
    if (!this.active) {
      return { trigger: "", wasActive: false };
    }
    const trigger = this.trigger;
    this.active = false;
    this.trigger = "";
    this.count = 0;
    return { trigger, wasActive: true };
  }

  // step returns the index to focus for Tab (backward=false) or Shift+Tab
  // (backward=true) from current, or -1 when the trap is inactive or empty.
  step(current, backward) {
    if (!this.active) {
      return -1;
    }
    return nextIndex(this.count, current, backward);
  }
}

// topmostModal returns the last .modal-dialog in the document, or null.
export function topmostModal(doc = globalThis.document) {
  if (!doc || typeof doc.querySelectorAll !== "function") {
    return null;
  }
  const list = doc.querySelectorAll(".modal-dialog");
  return list.length > 0 ? list[list.length - 1] : null;
}

function isHidden(node) {
  if (!node || typeof node.hasAttribute !== "function") {
    return false;
  }
  if (node.hasAttribute("hidden")) {
    return true;
  }
  if (node.getAttribute("aria-hidden") === "true") {
    return true;
  }
  if (node.style && node.style.display === "none") {
    return true;
  }
  return false;
}

function isDisabled(node) {
  if (!node || typeof node.hasAttribute !== "function") {
    return false;
  }
  return (
    node.hasAttribute("disabled") || node.getAttribute("aria-disabled") === "true"
  );
}

// focusableElements returns the visible, enabled controls inside modal in DOM
// order. Anchors need an href and tabindex="-1" opts out, matching the CSS
// focusable selector the wasm shell used.
export function focusableElements(modal) {
  if (!modal || typeof modal.querySelectorAll !== "function") {
    return [];
  }
  const candidates = modal.querySelectorAll(
    "button, a[href], input, select, textarea, [tabindex]"
  );
  const out = [];
  for (const node of candidates) {
    if (isHidden(node) || isDisabled(node)) {
      continue;
    }
    if (node.tagName === "A" && !node.hasAttribute("href")) {
      continue;
    }
    if (node.getAttribute("tabindex") === "-1") {
      continue;
    }
    out.push(node);
  }
  return out;
}

// handleKeydown processes one keydown event against the topmost modal. It
// returns true when the event was handled (and preventDefault was called).
export function handleKeydown(event, options = {}) {
  const doc = options.doc || globalThis.document;
  const dispatch = options.dispatch;
  if (!doc || !event) {
    return false;
  }
  const modal = topmostModal(doc);
  if (!modal) {
    return false;
  }
  if (event.key === "Escape") {
    if (typeof event.preventDefault === "function") {
      event.preventDefault();
    }
    if (typeof dispatch === "function") {
      dispatch({ type: "EscapeKey" });
    }
    return true;
  }
  if (event.key === "Tab") {
    const focusables = focusableElements(modal);
    if (focusables.length === 0) {
      return false;
    }
    const current = focusables.indexOf(doc.activeElement || null);
    const backward = !!event.shiftKey;
    const next = nextIndex(focusables.length, current, backward);
    if (next >= 0) {
      if (typeof event.preventDefault === "function") {
        event.preventDefault();
      }
      const target = focusables[next];
      if (target && typeof target.focus === "function") {
        target.focus();
      }
    }
    return true;
  }
  return false;
}

// modalKey identifies the topmost dialog currently on screen, preserving the
// modal precedence order: offer, powerbox request, revoke confirm, share.
// Empty means no modal. Including
// the grain/revoke prefix means switching dialogs counts as close+open.
export function modalKey(st) {
  if (st && Array.isArray(st.offers) && st.offers.length > 0) {
    const token = st.offers[0] && st.offers[0].token;
    if (typeof token === "string") {
      return "offer:" + token;
    }
  }
  if (st && st.powerboxRequest) {
    const grainId =
      typeof st.powerboxRequest.grainId === "string"
        ? st.powerboxRequest.grainId
        : "";
    return "powerbox:" + grainId;
  }
  if (
    st &&
    st.focus &&
    st.focus.name === "grain-settings" &&
    st.grainSettings &&
    st.grainSettings.confirm
  ) {
    const grainId =
      st.grainSettings.grainId || st.focusedGrain || "";
    const prefix =
      st.grainSettings.confirm.prefix === null ||
      st.grainSettings.confirm.prefix === undefined
        ? ""
        : String(st.grainSettings.confirm.prefix);
    return "revoke:" + String(grainId) + ":" + prefix;
  }
  if (st && st.focus && st.focus.name === "share-grain") {
    const grainId =
      st.focusedGrain ||
      (st.focus.params && typeof st.focus.params.id === "string"
        ? st.focus.params.id
        : "");
    return "share:" + String(grainId || "");
  }
  return "";
}

const modalFocusStates = new WeakMap();

let lastInert = [];

// applyBackgroundInert marks every sibling of the modal's ancestor chain as
// inert so screen readers and keyboard focus stay inside the dialog. Restore
// removes only the attributes this helper added.
export function applyBackgroundInert(modal, active, doc = globalThis.document) {
  if (!doc) {
    return;
  }
  if (!active) {
    for (const node of lastInert) {
      if (node && typeof node.removeAttribute === "function") {
        node.removeAttribute("inert");
      }
    }
    lastInert = [];
    return;
  }
  if (!modal) {
    return;
  }
  const marked = [];
  let child = modal;
  let parent = modal.parentNode;
  while (parent && parent !== doc.body && parent !== doc.documentElement) {
    if (parent.children && typeof parent.children.length === "number") {
      for (const sibling of Array.from(parent.children)) {
        if (sibling === child) {
          continue;
        }
        if (!sibling || typeof sibling.setAttribute !== "function") {
          continue;
        }
        if (
          typeof sibling.hasAttribute === "function" &&
          sibling.hasAttribute("inert")
        ) {
          continue;
        }
        sibling.setAttribute("inert", "");
        marked.push(sibling);
      }
    }
    child = parent;
    parent = parent.parentNode;
  }
  lastInert = marked;
}

// syncModalFocus mirrors the wasm shell's syncModalFocus: called after every
// render, it detects the topmost dialog opening (records the trigger and moves
// focus inside) and closing (releases the FocusTrap and restores focus to the
// trigger). Because the JS shell patches the DOM before calling it, the modal
// already exists when we focus the first control.
export function syncModalFocus(doc = globalThis.document, key = "") {
  if (!doc) {
    return;
  }
  const nextKey = key || "";
  let st = modalFocusStates.get(doc);
  if (!st) {
    st = { trap: new FocusTrap(), key: "", trigger: null };
    modalFocusStates.set(doc, st);
  }
  if (st.key === nextKey) {
    return;
  }
  // Restore any previous background inert state before closing or switching
  // dialogs, independent of whether the focus trigger still exists.
  applyBackgroundInert(null, false, doc);
  if (nextKey === "") {
    st.key = "";
    const closed = st.trap.close();
    const trigger = st.trigger;
    st.trigger = null;
    if (
      closed.wasActive &&
      trigger &&
      typeof trigger.focus === "function" &&
      (!("isConnected" in trigger) || trigger.isConnected)
    ) {
      trigger.focus();
    }
    return;
  }
  if (st.trap.active) {
    st.trap.close();
  } else {
    st.trigger = doc.activeElement || null;
  }
  st.key = nextKey;
  st.trap.open(nextKey, 0);
  const modal = topmostModal(doc);
  if (!modal) {
    return;
  }
  applyBackgroundInert(modal, true, doc);
  const focusables = focusableElements(modal);
  st.trap.open(nextKey, focusables.length);
  if (focusables.length > 0) {
    const first = focusables[0];
    if (typeof first.focus === "function") {
      first.focus();
    }
  } else if (typeof modal.querySelector === "function") {
    const popup = modal.querySelector(".modal-dialog__popup");
    if (popup && typeof popup.focus === "function") {
      popup.focus();
    }
  }
}

const installedDocs = new WeakSet();

// installKeydownListener installs the document-level keydown listener once.
export function installKeydownListener(doc, dispatch) {
  if (!doc || typeof doc.addEventListener !== "function") {
    return null;
  }
  if (installedDocs.has(doc)) {
    return null;
  }
  installedDocs.add(doc);
  const handler = (event) => handleKeydown(event, { doc, dispatch });
  doc.addEventListener("keydown", handler);
  return handler;
}
