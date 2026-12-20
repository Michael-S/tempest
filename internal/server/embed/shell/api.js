// HTTP client for the JavaScript shell.
//
// apiFetch wraps fetch with same-origin credentials, JSON bodies and error
// parsing, and echoes the bootstrap CSRF token in X-Tempest-CSRF on every
// non-GET request. The token is held in memory only (never localStorage), so
// a stale token from another session is impossible. The fetch implementation
// is injectable through configureAPI for Node tests; nothing here touches
// window at import time.

let configuredFetch = null;
let csrf = "";

function resolveFetch() {
  if (configuredFetch) {
    return configuredFetch;
  }
  if (typeof globalThis.fetch === "function") {
    return globalThis.fetch.bind(globalThis);
  }
  throw new Error("fetch is not available");
}

function hasHeader(headers, name) {
  const lower = name.toLowerCase();
  return Object.keys(headers).some((key) => key.toLowerCase() === lower);
}

// configureAPI injects a fetch implementation and/or a CSRF token for tests.
// resetAPI restores the defaults.
export function configureAPI(options = {}) {
  if (options.fetch !== undefined) {
    configuredFetch = options.fetch;
  }
  if (options.csrf !== undefined) {
    csrf = options.csrf || "";
  }
}

export function resetAPI() {
  configuredFetch = null;
  csrf = "";
}

export function setCSRFToken(token) {
  csrf = token || "";
}

export function getCSRFToken() {
  return csrf;
}

// apiFetch performs one JSON request. A JSON response with ok:false throws an
// Error whose message is the server's {"error": ...} string and whose status
// is the HTTP status. A 200 with an empty body returns null.
export async function apiFetch(path, options = {}) {
  const fetchImpl = options.fetch || resolveFetch();
  const method = (options.method || "GET").toUpperCase();
  const headers = { ...(options.headers || {}) };
  const init = {
    method,
    credentials: options.credentials || "same-origin",
    headers,
  };

  const body = options.body;
  if (body !== undefined && body !== null) {
    const isObject =
      typeof body === "object" &&
      !(body instanceof String) &&
      !(typeof FormData !== "undefined" && body instanceof FormData) &&
      !(typeof Blob !== "undefined" && body instanceof Blob) &&
      !(typeof URLSearchParams !== "undefined" &&
        body instanceof URLSearchParams);
    if (isObject) {
      if (!hasHeader(headers, "Content-Type")) {
        headers["Content-Type"] = "application/json";
      }
      init.body = JSON.stringify(body);
    } else {
      init.body = body;
    }
  }

  const readOnly =
    method === "GET" || method === "HEAD" || method === "OPTIONS";
  if (!readOnly && csrf && !hasHeader(headers, "X-Tempest-CSRF")) {
    headers["X-Tempest-CSRF"] = csrf;
  }

  const response = await fetchImpl(path, init);
  let text = "";
  if (typeof response.text === "function") {
    text = await response.text();
  }
  let data = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  const ok =
    typeof response.ok === "boolean"
      ? response.ok
      : response.status >= 200 && response.status < 300;
  if (!ok) {
    const message =
      data && typeof data.error === "string" && data.error !== ""
        ? data.error
        : `request failed (${response.status})`;
    const err = new Error(message);
    err.status = response.status;
    err.body = data;
    throw err;
  }
  return data;
}

// rawFetch performs one fetch without JSON parsing, using the same injectable
// implementation as apiFetch. It is for raw-body uploads such as
// POST /grain/restore whose success and failure bodies are not JSON.
export async function rawFetch(path, init = {}) {
  const fetchImpl = resolveFetch();
  return fetchImpl(path, init);
}

// bootstrap fetches GET /shell/api/bootstrap and stores its CSRF token in
// memory for later mutations.
export async function bootstrap(options = {}) {
  const session = await apiFetch("/shell/api/bootstrap", options);
  if (session && typeof session.csrf === "string") {
    setCSRFToken(session.csrf);
  }
  return session;
}

// ShellAPI is the small named surface shared by shell modules.
export const ShellAPI = {
  apiFetch,
  rawFetch,
  bootstrap,
  configureAPI,
  resetAPI,
  setCSRFToken,
  getCSRFToken,
};
