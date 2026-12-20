// Hash route parsing and navigation for the JavaScript shell.
//
// parseHash mirrors internal/browser/main/message.go's Navigate: it strips
// leading "/" and "#" characters, trims trailing "/" characters and maps every
// documented fragment to a route name with parameters. Unknown fragments fall
// back to the grain list, which is the old shell's InitialFocus.

const FIXED_ROUTES = {
  apps: "apps",
  market: "market",
  grains: "grains",
  trash: "trash",
  sharing: "sharing",
  published: "published",
  "api-tokens": "api-tokens",
  "account/sessions": "account/sessions",
  "account/profile": "account/profile",
  activity: "activity",
};

const GRAIN_LIST = Object.freeze({ name: "grains", params: Object.freeze({}) });

export function parseHash(hash) {
  let loc = hash === null || hash === undefined ? "" : String(hash);
  loc = loc.replace(/^[/#]+/, "");
  loc = loc.replace(/\/+$/, "");

  if (loc === "" || loc === "grains") {
    return { name: "grains", params: {} };
  }
  if (Object.prototype.hasOwnProperty.call(FIXED_ROUTES, loc)) {
    return { name: FIXED_ROUTES[loc], params: {} };
  }
  if (loc.startsWith("grain-settings/")) {
    const rest = loc.slice("grain-settings/".length);
    return { name: "grain-settings", params: { id: rest.split("/")[0] } };
  }
  if (loc.startsWith("share-grain/")) {
    const rest = loc.slice("share-grain/".length);
    return { name: "share-grain", params: { id: rest.split("/")[0] } };
  }
  if (loc.startsWith("grain/")) {
    const rest = loc.slice("grain/".length);
    const slash = rest.indexOf("/");
    if (slash < 0) {
      return { name: "grain", params: { id: rest, path: "" } };
    }
    return {
      name: "grain",
      params: { id: rest.slice(0, slash), path: rest.slice(slash + 1) },
    };
  }
  if (loc.startsWith("shared/")) {
    return {
      name: "shared",
      params: { token: loc.slice("shared/".length) },
    };
  }
  // Unknown hashes behave like the empty hash: the grain list.
  return GRAIN_LIST;
}

// navigate changes the URL fragment, which fires hashchange in a browser.
// Tests pass their own location object.
export function navigate(hash, location = globalThis.location) {
  if (location) {
    location.hash = hash;
  }
  return hash;
}
