// Small DOM helper module for the JavaScript shell.
//
// Everything here builds nodes with createElement/textContent; nothing
// assigns innerHTML, so app- or user-supplied strings can never be parsed as
// markup. The functions take the document from globalThis at call time so
// importing this module has no side effects under Node tests.

function getDocument() {
  const doc = globalThis.document;
  if (!doc) {
    throw new Error("dom.js: no document available");
  }
  return doc;
}

// el(tag, attrs, children) creates an element with attributes and children.
// `attrs` is an object of attribute names to values: a `class` entry sets
// className, `true` sets an empty attribute (boolean attributes such as
// `disabled`), and null/undefined/false are skipped. An `on*` entry with a
// function value attaches an event listener (`onclick`, `oninput`, ...).
// `children` may be a single string, number or node, or an array of them;
// strings become text nodes.
export function el(tag, attrs, children) {
  const doc = getDocument();
  const node = doc.createElement(tag);
  if (attrs) {
    for (const [name, value] of Object.entries(attrs)) {
      if (value === null || value === undefined || value === false) {
        continue;
      }
      if (typeof value === "function" && /^on[a-z]+$/.test(name)) {
        node.addEventListener(name.slice(2).toLowerCase(), value);
        continue;
      }
      if (name === "class") {
        node.className = String(value);
      } else if (value === true) {
        node.setAttribute(name, "");
      } else {
        node.setAttribute(name, String(value));
      }
    }
  }
  if (children !== undefined && children !== null) {
    const list = Array.isArray(children) ? children : [children];
    for (const child of list) {
      if (child === null || child === undefined) {
        continue;
      }
      if (typeof child === "string" || typeof child === "number") {
        node.appendChild(doc.createTextNode(String(child)));
      } else {
        node.appendChild(child);
      }
    }
  }
  return node;
}

// h is the concise alias for el used by view modules.
export const h = el;

// closeButton creates an icon-only modal close button. label is the translated
// label (used as both visible text and aria-label); an empty label throws so an
// unlabeled icon button cannot be rendered. onClick is optional.
export function closeButton(label, onClick) {
  const text = label === null || label === undefined ? "" : String(label);
  if (text.trim() === "") {
    throw new Error("closeButton requires a non-empty aria-label");
  }
  return el(
    "button",
    {
      type: "button",
      class: "close-button",
      "aria-label": text,
      onclick: onClick,
    },
    text
  );
}

// setText replaces a node's text content.
export function setText(node, text) {
  node.textContent = text === null || text === undefined ? "" : String(text);
  return node;
}

// clear removes every child of a node.
export function clear(node) {
  while (node.firstChild) {
    node.removeChild(node.firstChild);
  }
  return node;
}

// on attaches an event listener and returns the listener.
export function on(node, event, fn) {
  node.addEventListener(event, fn);
  return fn;
}

// setAttr sets or removes an attribute. false/null/undefined remove it; true
// sets an empty attribute (the HTML boolean-attribute form).
export function setAttr(node, name, value) {
  if (value === null || value === undefined || value === false) {
    node.removeAttribute(name);
  } else if (value === true) {
    node.setAttribute(name, "");
  } else {
    node.setAttribute(name, String(value));
  }
  return node;
}

// setClass replaces the element's class list.
export function setClass(node, className) {
  node.className = className || "";
  return node;
}

// setHidden toggles the HTML hidden attribute.
export function setHidden(node, hidden) {
  return setAttr(node, "hidden", !!hidden);
}

// replaceChildren removes every child and appends the new list. Strings and
// numbers become text nodes. Existing node references are kept (appended, not
// cloned), so stable nodes remain usable across updates.
export function replaceChildren(node, children) {
  clear(node);
  const list =
    children === undefined || children === null
      ? []
      : Array.isArray(children)
        ? children
        : [children];
  const doc = getDocument();
  for (const child of list) {
    if (child === null || child === undefined) {
      continue;
    }
    if (typeof child === "string" || typeof child === "number") {
      node.appendChild(doc.createTextNode(String(child)));
    } else {
      node.appendChild(child);
    }
  }
  return node;
}

// childrenOf returns the node's child nodes (elements and text nodes) as a
// plain array. In a real browser both childNodes and children are collections
// (indexed and iterable, but no Array.prototype methods such as slice), and
// children omits Text nodes; the test DOM stub exposes arrays. Prefer
// childNodes so text placeholders are reconciled too, falling back to children
// for minimal test doubles.
export function childrenOf(node) {
  if (!node) {
    return [];
  }
  if (node.childNodes) {
    return Array.from(node.childNodes);
  }
  if (node.children) {
    return Array.from(node.children);
  }
  return [];
}

// syncChildren reconciles a container's children to the desired list without
// recreating nodes that are already in place, so stable inputs keep focus and
// caret across renders. It works with both real DOM collections and the test
// stub's arrays.
export function syncChildren(node, nodes) {
  const current = childrenOf(node);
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
    const at = childrenOf(node)[i] || null;
    if (at === child) {
      continue;
    }
    node.insertBefore(child, at);
  }
}

// confirmMessage shows the browser's modal confirm dialog and returns whether
// the user accepted. It finds the dialog through globalThis so tests can
// replace window.confirm on the DOM stub.
export function confirmMessage(text) {
  const win = globalThis.window;
  if (win && typeof win.confirm === "function") {
    return !!win.confirm(text);
  }
  if (typeof globalThis.confirm === "function") {
    return !!globalThis.confirm(text);
  }
  return false;
}

// isChecked reads a checkbox-like input's checked state, supporting both the
// property form and the attribute form used by minimal test doubles.
export function isChecked(input) {
  if (input && typeof input.checked === "boolean") {
    return input.checked;
  }
  if (input && typeof input.hasAttribute === "function") {
    return input.hasAttribute("checked");
  }
  return false;
}

// currentLocation returns the page's Location object, or a minimal fallback
// when running without a browser (unit tests).
export function currentLocation() {
  if (globalThis.window && globalThis.window.location) {
    return globalThis.window.location;
  }
  if (typeof globalThis.location !== "undefined") {
    return globalThis.location;
  }
  return { host: "", protocol: "http:" };
}
