// Minimal in-repo DOM stub for Node's built-in test runner.
//
// It implements only what the JS shell's pure view modules and tests need:
// element creation, attributes, classList, text, children, events and simple
// selectors, plus localStorage/sessionStorage and a few window properties.
// No external packages.

class ClassList {
  constructor(element) {
    this.element = element;
  }
  _tokens() {
    const cls = this.element.getAttribute("class") || "";
    return cls.split(/\s+/).filter(Boolean);
  }
  _write(tokens) {
    this.element.setAttribute("class", tokens.join(" "));
  }
  add(...names) {
    const tokens = this._tokens();
    for (const name of names) {
      if (!tokens.includes(name)) tokens.push(name);
    }
    this._write(tokens);
  }
  remove(...names) {
    this._write(this._tokens().filter((t) => !names.includes(t)));
  }
  contains(name) {
    return this._tokens().includes(name);
  }
  toggle(name) {
    if (this.contains(name)) {
      this.remove(name);
      return false;
    }
    this.add(name);
    return true;
  }
}

class Node {
  constructor(nodeType, tagName = null) {
    this.nodeType = nodeType;
    this.tagName = tagName ? tagName.toUpperCase() : null;
    this.attributes = {};
    this.children = [];
    this.parentNode = null;
    this.ownerDocument = null;
    this.style = {};
    this._textContent = "";
    this._value = undefined;
    this._listeners = new Map();
    this.classList = new ClassList(this);
  }
  get value() {
    if (this._value !== undefined) return this._value;
    const attr = this.getAttribute("value");
    return attr === null ? "" : attr;
  }
  set value(v) {
    this._value = String(v);
  }
  focus() {
    const doc = this.ownerDocument || globalThis.document;
    if (doc) doc.activeElement = this;
    this.dispatchEvent({ type: "focus" });
  }
  blur() {
    const doc = this.ownerDocument || globalThis.document;
    if (doc && doc.activeElement === this) doc.activeElement = null;
    this.dispatchEvent({ type: "blur" });
  }
  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }
  get className() {
    return this.getAttribute("class") || "";
  }
  set className(value) {
    this.setAttribute("class", value);
  }
  get firstChild() {
    return this.children[0] || null;
  }
  get childNodes() {
    return this.children;
  }
  get textContent() {
    if (this.children.length > 0) {
      return this.children.map((c) => c.textContent).join("");
    }
    return this._textContent;
  }
  set textContent(value) {
    const text = value === null || value === undefined ? "" : String(value);
    if (this.children.length > 0) {
      for (const child of this.children) child.parentNode = null;
      this.children = [];
    }
    this._textContent = text;
  }
  setAttribute(name, value) {
    this.attributes[name] = String(value);
  }
  getAttribute(name) {
    if (!(name in this.attributes)) return null;
    return this.attributes[name];
  }
  hasAttribute(name) {
    return name in this.attributes;
  }
  removeAttribute(name) {
    delete this.attributes[name];
  }
  appendChild(child) {
    if (child.parentNode) {
      child.parentNode.removeChild(child);
    }
    child.parentNode = this;
    this.children.push(child);
    return child;
  }
  insertBefore(child, reference) {
    if (reference === null || reference === undefined) {
      return this.appendChild(child);
    }
    const refIdx = this.children.indexOf(reference);
    if (refIdx < 0) {
      return this.appendChild(child);
    }
    if (child.parentNode) {
      child.parentNode.removeChild(child);
    }
    const idx = this.children.indexOf(reference);
    child.parentNode = this;
    this.children.splice(idx < 0 ? this.children.length : idx, 0, child);
    return child;
  }
  replaceChild(newChild, oldChild) {
    const oldIdx = this.children.indexOf(oldChild);
    if (oldIdx < 0) {
      throw new Error("replaceChild: old child is not a child of this node");
    }
    if (newChild.parentNode) {
      newChild.parentNode.removeChild(newChild);
    }
    const idx = this.children.indexOf(oldChild);
    oldChild.parentNode = null;
    newChild.parentNode = this;
    this.children[idx] = newChild;
    return oldChild;
  }
  removeChild(child) {
    const idx = this.children.indexOf(child);
    if (idx < 0) return child;
    this.children.splice(idx, 1);
    child.parentNode = null;
    return child;
  }
  addEventListener(type, fn) {
    if (!this._listeners.has(type)) this._listeners.set(type, []);
    this._listeners.get(type).push(fn);
  }
  removeEventListener(type, fn) {
    const list = this._listeners.get(type);
    if (!list) return;
    const idx = list.indexOf(fn);
    if (idx >= 0) list.splice(idx, 1);
  }
  dispatchEvent(event) {
    const ev = event || {};
    if (!ev.type) ev.type = "event";
    if (!ev.target) ev.target = this;
    if (!ev.preventDefault) {
      ev.preventDefault = () => {
        ev.defaultPrevented = true;
      };
    }
    if (!ev.stopPropagation) {
      ev.stopPropagation = () => {};
    }
    const list = this._listeners.get(ev.type) || [];
    for (const fn of list.slice()) {
      fn.call(this, ev);
    }
    return true;
  }
  click() {
    this.dispatchEvent({ type: "click" });
  }
  submit() {
    this.submitted = true;
    this.dispatchEvent({ type: "submit" });
  }
  querySelector(selector) {
    return this.querySelectorAll(selector)[0] || null;
  }
  querySelectorAll(selector) {
    const selectors = String(selector)
      .split(",")
      .map((part) => part.trim())
      .filter(Boolean);
    const out = [];
    const visit = (node) => {
      for (const child of node.children) {
        if (child.nodeType === 1) {
          if (selectors.some((sel) => matchesSelector(child, sel))) {
            out.push(child);
          }
          visit(child);
        }
      }
    };
    visit(this);
    return out;
  }
}

function matchesSelector(node, selector) {
  const parts = selector.trim().split(/\s+/);
  if (parts.length > 1) {
    // Descendant combinator: walk ancestors for the leading part.
    if (!matchesSelector(node, parts[parts.length - 1])) return false;
    let ancestor = node.parentNode;
    while (ancestor) {
      if (ancestor.nodeType === 1 && matchesSimple(ancestor, parts.slice(0, -1).join(" "))) {
        return true;
      }
      ancestor = ancestor.parentNode;
    }
    return false;
  }
  return matchesSimple(node, selector.trim());
}

function matchesSimple(node, selector) {
  let rest = selector;
  if (rest.startsWith(".")) {
    const m = rest.match(/^\.([\w-]+)/);
    if (!m || !node.classList.contains(m[1])) return false;
    rest = rest.slice(m[0].length);
  } else if (rest.startsWith("#")) {
    const m = rest.match(/^#([\w-]+)/);
    if (!m || node.getAttribute("id") !== m[1]) return false;
    rest = rest.slice(m[0].length);
  } else {
    const m = rest.match(/^([\w-]+)/);
    if (m) {
      if (node.tagName !== m[1].toUpperCase()) return false;
      rest = rest.slice(m[0].length);
    }
  }
  while (rest.length > 0) {
    const attrMatch = rest.match(/^\[([\w-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]*)))?\]/);
    if (attrMatch) {
      const [, name, dq, sq, bare] = attrMatch;
      if (!node.hasAttribute(name)) return false;
      const want = dq ?? sq ?? bare;
      if (want !== undefined && node.getAttribute(name) !== want) return false;
      rest = rest.slice(attrMatch[0].length);
      continue;
    }
    if (rest.startsWith(".")) {
      const m = rest.match(/^\.([\w-]+)/);
      if (!m || !node.classList.contains(m[1])) return false;
      rest = rest.slice(m[0].length);
      continue;
    }
    return false;
  }
  return true;
}

function createStorage() {
  const map = new Map();
  return {
    getItem(key) {
      return map.has(String(key)) ? map.get(String(key)) : null;
    },
    setItem(key, value) {
      map.set(String(key), String(value));
    },
    removeItem(key) {
      map.delete(String(key));
    },
    clear() {
      map.clear();
    },
    get length() {
      return map.size;
    },
  };
}

export function createDocument() {
  const doc = new Node(9, "#document");
  doc.body = new Node(1, "body");
  doc.body.parentNode = doc;
  doc.body.ownerDocument = doc;
  doc.documentElement = doc.body;
  doc.activeElement = null;
  doc.title = "";
  doc.createElement = (tag) => {
    const node = new Node(1, tag);
    node.ownerDocument = doc;
    return node;
  };
  doc.createTextNode = (text) => {
    const node = new Node(3);
    node.ownerDocument = doc;
    node._textContent = String(text);
    return node;
  };
  doc.getElementById = (id) =>
    doc.body.querySelectorAll("[id]").find((n) => n.getAttribute("id") === id) || null;
  doc.addEventListener = (type, fn) => doc.body.addEventListener(type, fn);
  doc.removeEventListener = (type, fn) => doc.body.removeEventListener(type, fn);
  doc.dispatchEvent = (event) => doc.body.dispatchEvent(event);
  doc.querySelector = (selector) => doc.body.querySelector(selector);
  doc.querySelectorAll = (selector) => doc.body.querySelectorAll(selector);
  return doc;
}

export function createWindow() {
  const win = new Node(1, "window");
  win.location = { hash: "", pathname: "/", host: "example.com", protocol: "http:" };
  win.localStorage = createStorage();
  win.sessionStorage = createStorage();
  win.confirm = () => true;
  win.document = null;
  return win;
}

// installDOM installs a stub document and window on globalThis and returns
// both, so a test can call `installDOM()` and inspect `document.body`.
export function installDOM() {
  const doc = createDocument();
  const win = createWindow();
  win.document = doc;
  globalThis.document = doc;
  globalThis.window = win;
  return { document: doc, window: win };
}
