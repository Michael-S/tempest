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
// `disabled`), and null/undefined/false are skipped. `children` may be a
// single string, number or node, or an array of them; strings become text
// nodes.
export function el(tag, attrs, children) {
  const doc = getDocument();
  const node = doc.createElement(tag);
  if (attrs) {
    for (const [name, value] of Object.entries(attrs)) {
      if (value === null || value === undefined || value === false) {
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
