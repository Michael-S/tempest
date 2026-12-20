// Entry point for the JavaScript shell. Importing this module is side-effect
// free under Node tests; boot() renders the initial placeholder, and boot only
// runs automatically when a browser document with a body already exists.

import { el } from "./dom.js";

export function boot(doc = globalThis.document) {
  if (!doc || !doc.body) {
    return null;
  }
  const root = el("div", { class: "main-ui" }, "Loading…");
  doc.body.appendChild(root);
  return root;
}

if (typeof document !== "undefined" && document.body) {
  boot(document);
}
