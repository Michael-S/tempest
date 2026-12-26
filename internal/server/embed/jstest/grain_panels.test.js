import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const { installDOM } = await import("./dom_stub.js");
await import("../shell/views/grain_panels.js");
await import("../shell/views/open_grains.js");
await import("../shell/views/grains.js");
const {
  DEBUG_LOG_MAX_LINES,
  DEBUG_LOG_POLL_MS,
  USAGE_POLL_MS,
  dispatch,
  fetchDebugLog,
  getRouteView,
  installWindowListeners,
  loadGrains,
  pollDebugLog,
  pollGrainUsage,
  resetState,
  state,
  toggleDebugLog,
} = await import("../shell/state.js");
const { createShellView } = await import("../shell/views/shell.js");
const { makeL10N } = await import("../shell/i18n.js");
const { configureAPI, resetAPI } = await import("../shell/api.js");
const { installKeydownListener } = await import("../shell/a11y.js");
const {
  copyTextToClipboard,
  createDebugLogPanel,
  createUsagePanel,
  debugLogCopyText,
} = await import("../shell/views/grain_panels.js");
const format = await import("../shell/views/format.js");

const enCatalog = JSON.parse(
  readFileSync(
    new URL("../../../browser/intl/locales/en.json", import.meta.url),
    "utf8"
  )
);

const BASE64URL =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
function grainID(n) {
  const buf = new Array(16).fill(0);
  for (let i = 0; i < 16; i++) buf[i] = i;
  buf[15] = n & 0xff;
  let out = "";
  for (let i = 0; i < buf.length; i += 3) {
    const a = buf[i];
    const b = i + 1 < buf.length ? buf[i + 1] : 0;
    const c = i + 2 < buf.length ? buf[i + 2] : 0;
    const t = (a << 16) | (b << 8) | c;
    out += BASE64URL[(t >> 18) & 0x3f];
    out += BASE64URL[(t >> 12) & 0x3f];
    if (i + 1 < buf.length) out += BASE64URL[(t >> 6) & 0x3f];
    if (i + 2 < buf.length) out += BASE64URL[t & 0x3f];
  }
  return out;
}

const ID_A = grainID(1);
const TAB_ID = "AAAAAAAAAAAAAAAAAAAAAA";
const PREFIX = "-__-_fz7_wE";

function grain(id, title, extra = {}) {
  return {
    id,
    title,
    sessionToken: "tok-" + id,
    subdomain: id,
    viewInfoKnown: false,
    viewInfo: { permissions: [], roles: [] },
    appVersion: 1,
    updateAvailable: false,
    updateAppVersion: 0,
    updateUpgradable: false,
    ...extra,
  };
}

function response(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    text: async () => JSON.stringify(body),
  };
}

function defaultUsage(overrides = {}) {
  return {
    available: true,
    memoryCurrent: 0,
    memoryMax: 0,
    cpuUsageUsec: 0,
    cpuMaxQuota: 0,
    cpuMaxPeriod: 0,
    pidsCurrent: 0,
    pidsMax: 0,
    diskUsedBytes: 0,
    diskQuotaBytes: 0,
    diskOverQuota: false,
    diskQuotaEnforced: true,
    memoryPeak: 0,
    memoryAnon: 0,
    memoryFile: 0,
    memoryKernel: 0,
    memorySlab: 0,
    memorySock: 0,
    memoryShmem: 0,
    memoryEventsHigh: 0,
    memoryEventsMax: 0,
    memoryEventsOom: 0,
    memoryEventsOomKill: 0,
    sampledAt: "",
    ...overrides,
  };
}

function makeFakeServer(initial = {}) {
  const snapshot = {
    grains: (initial.grains || []).map((g) => ({ ...g })),
    trashed: (initial.trashed || []).map((g) => ({ ...g })),
  };
  const capabilities = initial.capabilities
    ? JSON.parse(JSON.stringify(initial.capabilities))
    : { offered: [], saved: [] };
  const calls = [];
  const opts = {
    usage: initial.usage || defaultUsage(),
    usageSequence: initial.usageSequence || null,
    debugLog: initial.debugLog || new Map(),
    capabilitiesError: null,
    mailbox: initial.mailbox || {
      enabled: true,
      domain: "mail.example.com",
      active: false,
      address: "",
      addresses: [],
    },
    mailboxError: null,
    standby: initial.standby || {
      timeout: "",
      disabled: null,
      serverEnabled: true,
      serverTimeout: "30m",
      isAdmin: false,
      sleeping: false,
    },
    standbyError: null,
    revoke: [],
    revokeMutates: true,
  };
  let usageIndex = 0;

  async function fetchImpl(path, init = {}) {
    const method = (init.method || "GET").toUpperCase();
    const rawBody = init.body;
    let jsonBody;
    if (typeof rawBody === "string" && rawBody !== "") {
      jsonBody = JSON.parse(rawBody);
    }
    calls.push({
      method,
      path,
      headers: init.headers || {},
      credentials: init.credentials,
      body: rawBody,
      jsonBody,
    });

    if (method === "GET" && path === "/shell/api/grains") {
      return response(200, snapshot);
    }

    let match = path.match(/^\/shell\/api\/grains\/([^/?]+)\/usage(?:\?.*)?$/);
    if (method === "GET" && match) {
      if (opts.usageError) {
        return response(opts.usageError.status, { error: opts.usageError.error });
      }
      const u = opts.usageSequence
        ? opts.usageSequence[
            Math.min(usageIndex++, opts.usageSequence.length - 1)
          ]
        : opts.usage;
      return response(200, u);
    }

    match = path.match(/^\/shell\/api\/grains\/([^/?]+)\/debug-log(?:\?(.*))?$/);
    if (method === "GET" && match) {
      const params = new URLSearchParams(match[2] || "");
      const since = Number(params.get("sinceSeq") || 0);
      const entry = opts.debugLog.get(since);
      if (!entry) {
        return response(200, { lines: [], nextSeq: since });
      }
      return response(200, typeof entry === "function" ? entry(since) : entry);
    }

    match = path.match(/^\/shell\/api\/grains\/([^/]+)\/capabilities$/);
    if (method === "GET" && match) {
      if (opts.capabilitiesError) {
        return response(opts.capabilitiesError.status, {
          error: opts.capabilitiesError.error,
        });
      }
      return response(200, capabilities);
    }

    match = path.match(/^\/grain\/([^/]+)\/mailbox$/);
    if (method === "GET" && match) {
      if (opts.mailboxError) {
        return response(opts.mailboxError.status, {
          error: opts.mailboxError.error,
        });
      }
      return response(200, opts.mailbox);
    }

    match = path.match(/^\/grain\/([^/]+)\/standby$/);
    if (method === "GET" && match) {
      if (opts.standbyError) {
        return response(opts.standbyError.status, {
          error: opts.standbyError.error,
        });
      }
      return response(200, opts.standby);
    }

    match = path.match(/^\/shell\/api\/grains\/([^/]+)\/capabilities\/revoke$/);
    if (method === "POST" && match) {
      const next =
        opts.revoke.length > 0 ? opts.revoke.shift() : { ok: true };
      if (next.throw) {
        throw new Error(next.throw);
      }
      if (next.status) {
        return response(next.status, { error: next.error || "error" });
      }
      if (next.ok && opts.revokeMutates) {
        capabilities.saved = capabilities.saved.filter(
          (row) => row.tokenHashPrefix !== jsonBody.tokenHashPrefix
        );
      }
      return response(200, {
        ok: !!next.ok,
        message: next.message || "",
      });
    }

    return response(404, { error: "not found" });
  }

  return { snapshot, capabilities, calls, opts, fetch: fetchImpl };
}

function setup(server, options = {}) {
  const dom = installDOM();
  dom.window.location.protocol = options.protocol || "http:";
  dom.window.location.host = options.host || "example.com";
  dom.window.sessionStorage.setItem("tempest-tab-id", TAB_ID);
  resetState();
  resetAPI();
  state.locale = "en";
  state.catalog = enCatalog;
  state.l10n = makeL10N(enCatalog);
  state.session = {
    hasUser: true,
    isAdmin: false,
    isAnonymous: false,
    locale: "en",
  };
  configureAPI({ csrf: "csrf-token", fetch: server.fetch });
  const root = dom.document.createElement("div");
  root.className = "main-ui";
  dom.document.body.appendChild(root);
  const view = createShellView(root, { dispatch, actions: {} });
  installWindowListeners(dom.window);
  return { ...dom, root, view, server };
}

function render(view) {
  view.update(state);
}

function renderRoute(name) {
  const routeView = getRouteView(name);
  assert.ok(routeView, `route ${name} is registered`);
  return routeView(state, {}, {
    dispatch,
    t: state.l10n.t,
    actions: {},
  });
}

async function settle(ticks = 6) {
  for (let i = 0; i < ticks; i++) {
    await new Promise((resolve) => setTimeout(resolve, 0));
  }
}

function captureLongTimers() {
  const real = globalThis.setTimeout;
  const timers = [];
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (typeof ms === "number" && ms >= 1000) {
      timers.push({ fn, ms });
      return timers.length;
    }
    return real(fn, ms, ...args);
  };
  return {
    timers,
    restore() {
      globalThis.setTimeout = real;
    },
    async fireNext() {
      const timer = timers.shift();
      if (!timer) {
        return false;
      }
      timer.fn();
      await settle();
      return true;
    },
    async fireMs(ms) {
      const index = timers.findIndex((timer) => timer.ms === ms);
      if (index < 0) {
        return false;
      }
      const [timer] = timers.splice(index, 1);
      timer.fn();
      await settle();
      return true;
    },
  };
}

test("format helpers mirror the wasm formatting", () => {
  assert.equal(format.formatBytes(0), "0 KiB");
  assert.equal(format.formatBytes(512 * 1024), "512 KiB");
  assert.equal(format.formatBytes(1024 * 1024), "1.0 MiB");
  assert.equal(
    format.formatBytes(5 * 1024 * 1024 + 512 * 1024),
    "5.5 MiB"
  );
  assert.equal(format.formatCPUSeconds(1234567), "1.2s");
  assert.equal(format.formatCPUSeconds(0), "0.0s");
  assert.equal(format.formatCPUPercent(50000, 100000), "50%");
  assert.equal(format.formatCPUPercent(150000, 100000), "150%");
  assert.equal(format.formatCPUPercent(100, 0), "");

  const localMs = new Date(2026, 0, 2, 3, 4, 5, 678).getTime();
  assert.equal(format.formatDebugLogTime(localMs), "03:04:05");
  assert.equal(format.formatDebugLogTime(0), "");
  assert.equal(
    format.debugLogLineText({
      stream: "stdout",
      time: localMs,
      text: "hello",
    }),
    "03:04:05 stdout: hello"
  );
  assert.equal(
    format.debugLogLineText({
      stream: "stderr",
      time: 0,
      text: "boom",
    }),
    "stderr: boom"
  );

  const localSec = Math.floor(new Date(2026, 0, 15, 12, 0, 0).getTime() / 1000);
  assert.equal(format.formatUnixDate(localSec), "2026-01-15");
  assert.equal(format.formatUnixDate(0), "");

  const t = makeL10N(enCatalog).t;
  assert.equal(format.capabilityKindText("grainObject", t), "App object");
  assert.equal(format.capabilityKindText("grainView", t), "Grain view");
  assert.equal(format.capabilityKindText("nope", t), "Unknown");
});

test("usage panel renders MiB/KiB, CPU, disk, unavailable and nonzero detail rows", () => {
  installDOM();
  resetState();
  state.l10n = makeL10N(enCatalog);
  const t = state.l10n.t;
  const panel = createUsagePanel();

  panel.update(
    {
      usage: {
        available: true,
        memoryCurrent: 3 * 1024 * 1024,
        memoryMax: 0,
        cpuUsageUsec: 2500000,
        cpuMaxQuota: 50000,
        cpuMaxPeriod: 100000,
        pidsCurrent: 4,
        pidsMax: 0,
        diskUsedBytes: 1024 * 1024,
        diskQuotaBytes: 2 * 1024 * 1024,
        diskOverQuota: false,
        diskQuotaEnforced: true,
        memoryPeak: 0,
        memoryAnon: 0,
        memoryFile: 0,
        memoryKernel: 0,
        memorySlab: 0,
        memorySock: 0,
        memoryShmem: 0,
        memoryEventsHigh: 0,
        memoryEventsMax: 0,
        memoryEventsOom: 0,
        memoryEventsOomKill: 0,
      },
    },
    { t }
  );
  assert.equal(
    panel.node.querySelector("h3").textContent,
    "Resource usage"
  );
  const toggle = panel.node.querySelector(".grain-usage__toggle");
  assert.ok(toggle);
  assert.equal(toggle.getAttribute("aria-expanded"), "false");
  assert.equal(toggle.getAttribute("aria-label"), "Toggle resource usage details");
  const details = panel.node.querySelector(".grain-usage__details");
  assert.ok(details.hasAttribute("hidden"));
  toggle.click();
  assert.equal(toggle.getAttribute("aria-expanded"), "true");
  assert.equal(details.hasAttribute("hidden"), false);
  const rows = panel.node.querySelectorAll(".grain-usage__row");
  assert.equal(rows.length, 4);
  assert.match(panel.node.textContent, /Memory: 3\.0 MiB \/ unlimited/);
  assert.match(panel.node.textContent, /CPU: 2\.5s used \/ 50%/);
  assert.match(panel.node.textContent, /PIDs: 4 \/ unlimited/);
  assert.match(panel.node.textContent, /Disk: 1\.0 MiB \/ 2\.0 MiB/);
  assert.equal(panel.node.querySelector(".grain-usage__unavailable"), null);
  assert.equal(panel.node.querySelector(".grain-usage__breakdown"), null);
  assert.equal(panel.node.querySelector(".grain-usage__limit-hit"), null);

  panel.update(
    {
      usage: {
        available: false,
        memoryCurrent: 512 * 1024,
        memoryMax: 2 * 1024 * 1024 * 1024,
        cpuUsageUsec: 0,
        cpuMaxQuota: 0,
        cpuMaxPeriod: 0,
        pidsCurrent: 1,
        pidsMax: 512,
        diskUsedBytes: 0,
        diskQuotaBytes: 0,
        diskOverQuota: true,
        diskQuotaEnforced: true,
        memoryPeak: 4 * 1024 * 1024,
        memoryAnon: 1024 * 1024,
        memoryFile: 512 * 1024,
        memoryKernel: 256 * 1024,
        memorySlab: 0,
        memorySock: 0,
        memoryShmem: 0,
        memoryEventsHigh: 0,
        memoryEventsMax: 2,
        memoryEventsOom: 0,
        memoryEventsOomKill: 1,
      },
    },
    { t }
  );
  assert.ok(panel.node.querySelector(".grain-usage__unavailable"));
  assert.equal(
    panel.node.querySelector(".grain-usage__unavailable").textContent,
    "Live cgroup usage is unavailable (cgroup v2 is unavailable or not delegated, or the grain is not running); showing configured limits."
  );
  assert.match(panel.node.textContent, /Memory: 512 KiB \/ 2048\.0 MiB/);
  assert.match(panel.node.textContent, /CPU: 0\.0s used \/ unlimited/);
  assert.match(panel.node.textContent, /PIDs: 1 \/ 512/);
  assert.match(panel.node.textContent, /Disk: 0 KiB \/ unlimited/);
  assert.match(
    panel.node.textContent,
    /\(over quota: hard limit enforced\)/
  );
  const breakdown = panel.node.querySelector(".grain-usage__breakdown");
  assert.ok(breakdown);
  assert.match(
    breakdown.textContent,
    /Memory breakdown: anon 1\.0 MiB, file 512 KiB, kernel 256 KiB, slab 0 KiB, sock 0 KiB, shmem 0 KiB/
  );
  const limitHit = panel.node.querySelector(".grain-usage__limit-hit");
  assert.ok(limitHit);
  assert.equal(limitHit.textContent, "Memory limit hit: max 2, oom_kill 1");
  assert.ok(
    panel.node
      .querySelectorAll(".grain-usage__row")
      .some((row) => row.textContent === "Peak memory: 4.0 MiB")
  );

  // Soft quota suffix and size-check suffix.
  panel.update(
    {
      usage: {
        available: true,
        memoryCurrent: 0,
        memoryMax: 0,
        cpuUsageUsec: 0,
        cpuMaxQuota: 0,
        cpuMaxPeriod: 0,
        pidsCurrent: 0,
        pidsMax: 0,
        diskUsedBytes: 0,
        diskQuotaBytes: 0,
        diskOverQuota: true,
        diskQuotaEnforced: false,
      },
    },
    { t }
  );
  assert.match(
    panel.node.textContent,
    /\(over quota: new sessions and app writes refused\)/
  );
  panel.update(
    {
      usage: {
        available: true,
        diskOverQuota: false,
        diskQuotaEnforced: false,
      },
    },
    { t }
  );
  assert.match(panel.node.textContent, /\(size check\)/);
  toggle.click();
  assert.equal(toggle.getAttribute("aria-expanded"), "false");
  assert.ok(details.hasAttribute("hidden"));
});

test("usage fetches on focus, polls every 5s, ignores stale replies and stops on blur", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    usage: defaultUsage({ memoryCurrent: 1024 * 1024 }),
  });
  const { view } = setup(server);
  const timers = captureLongTimers();
  try {
    await loadGrains();
    dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
    await settle();

    const usageCalls = () =>
      server.calls.filter((c) => c.path.endsWith("/usage")).length;
    assert.equal(usageCalls(), 1);
    assert.equal(state.openGrains[ID_A].usageEpoch, 1);
    assert.equal(state.openGrains[ID_A].usageLoaded, true);
    assert.equal(state.openGrains[ID_A].usagePolling, true);
    assert.equal(state.openGrains[ID_A].usage.memoryCurrent, 1024 * 1024);

    // A snapshot refresh for the same focus must not start a second chain.
    dispatch({
      type: "GrainsLoaded",
      grains: [grain(ID_A, "Alpha")],
      trashed: [],
    });
    await settle();
    assert.equal(usageCalls(), 1);

    const poll = timers.timers.find((timer) => timer.ms === USAGE_POLL_MS);
    assert.ok(poll, "a 5s usage poll is scheduled");
    await timers.fireNext();
    assert.equal(usageCalls(), 2);

    // A stale epoch reply is ignored.
    dispatch({
      type: "GrainUsageReceived",
      id: ID_A,
      epoch: 0,
      usage: defaultUsage({ memoryCurrent: 999 }),
    });
    assert.equal(state.openGrains[ID_A].usage.memoryCurrent, 1024 * 1024);

    // Leaving the grain page stops the chain on the next tick.
    dispatch({ type: "Navigate", hash: "#/grains" });
    await timers.fireNext();
    assert.equal(usageCalls(), 2);
    assert.equal(state.openGrains[ID_A].usagePolling, false);
    render(view);

    // Refocusing starts a fresh epoch immediately.
    dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
    await settle();
    assert.equal(usageCalls(), 3);
    assert.equal(state.openGrains[ID_A].usageEpoch, 2);

    // Direct poll helper rejects stale epoch.
    assert.equal(await pollGrainUsage(ID_A, 1), false);
    assert.equal(usageCalls(), 3);
  } finally {
    timers.restore();
  }
});

test("debug log opens from sinceSeq 0, polls with captured seq, discards stale epochs and caps at 2000 lines", async () => {
  const localMs = new Date(2026, 0, 2, 3, 4, 5, 0).getTime();
  const debugLog = new Map([
    [
      0,
      {
        lines: [
          { seq: 0, stream: "stdout", time: localMs, text: "hello" },
          { seq: 1, stream: "stderr", time: 0, text: "boom" },
        ],
        nextSeq: 2,
      },
    ],
    [
      2,
      {
        lines: [{ seq: 2, stream: "stdout", time: 0, text: "again" }],
        nextSeq: 3,
      },
    ],
  ]);
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    debugLog,
  });
  setup(server);
  const timers = captureLongTimers();
  try {
    await loadGrains();
    dispatch({ type: "Navigate", hash: "#/grain/" + ID_A });
    await settle();

    toggleDebugLog(ID_A);
    await settle();
    let debugCalls = server.calls.filter((c) =>
      c.path.includes("/debug-log")
    );
    assert.equal(debugCalls.length, 1);
    assert.equal(
      debugCalls[0].path,
      `/shell/api/grains/${ID_A}/debug-log?sinceSeq=0`
    );
    assert.equal(state.openGrains[ID_A].debugLogOpen, true);
    assert.equal(state.openGrains[ID_A].debugLogEpoch, 1);
    assert.equal(state.openGrains[ID_A].debugLog.length, 2);
    assert.equal(state.openGrains[ID_A].debugLogNextSeq, 2);
    assert.ok(
      timers.timers.some((timer) => timer.ms === DEBUG_LOG_POLL_MS),
      "a 2s debug log poll is scheduled"
    );

    await timers.fireMs(DEBUG_LOG_POLL_MS);
    debugCalls = server.calls.filter((c) => c.path.includes("/debug-log"));
    assert.equal(debugCalls.length, 2);
    assert.equal(
      debugCalls[1].path,
      `/shell/api/grains/${ID_A}/debug-log?sinceSeq=2`
    );
    assert.equal(state.openGrains[ID_A].debugLog.length, 3);
    assert.equal(state.openGrains[ID_A].debugLog[2].text, "again");
    assert.equal(state.openGrains[ID_A].debugLogNextSeq, 3);

    // Closing advances the epoch, clears lines and stops the chain; a stale
    // reply or poll is ignored.
    toggleDebugLog(ID_A);
    assert.equal(state.openGrains[ID_A].debugLogOpen, false);
    assert.equal(state.openGrains[ID_A].debugLogEpoch, 2);
    assert.deepEqual(state.openGrains[ID_A].debugLog, []);
    dispatch({
      type: "DebugLogLines",
      id: ID_A,
      epoch: 1,
      lines: [{ seq: 9, stream: "stdout", time: 0, text: "stale" }],
      nextSeq: 10,
    });
    assert.deepEqual(state.openGrains[ID_A].debugLog, []);
    assert.equal(await pollDebugLog(ID_A, 1, 3), false);
    const callsAfterClose = server.calls.filter((c) =>
      c.path.includes("/debug-log")
    ).length;
    await timers.fireMs(DEBUG_LOG_POLL_MS);
    await timers.fireMs(DEBUG_LOG_POLL_MS);
    assert.equal(
      server.calls.filter((c) => c.path.includes("/debug-log")).length,
      callsAfterClose
    );

    // Reopening starts a fresh epoch from sinceSeq 0.
    toggleDebugLog(ID_A);
    await settle();
    assert.equal(state.openGrains[ID_A].debugLogEpoch, 3);
    assert.equal(state.openGrains[ID_A].debugLogOpen, true);
    assert.equal(state.openGrains[ID_A].debugLogNextSeq, 2);

    // While open on epoch 3, a reply/poll from epoch 2 is still discarded
    // (the open flag alone would not catch this).
    const callsBeforeStale = server.calls.filter((c) =>
      c.path.includes("/debug-log")
    ).length;
    assert.equal(await pollDebugLog(ID_A, 2, 3), false);
    assert.equal(
      server.calls.filter((c) => c.path.includes("/debug-log")).length,
      callsBeforeStale
    );
    dispatch({
      type: "DebugLogLines",
      id: ID_A,
      epoch: 2,
      lines: [{ seq: 99, stream: "stdout", time: 0, text: "stale-2" }],
      nextSeq: 100,
    });
    assert.equal(state.openGrains[ID_A].debugLog.length, 2);
    assert.equal(state.openGrains[ID_A].debugLogNextSeq, 2);

    // More than 2000 lines: keep the newest 2000.
    const many = [];
    for (let i = 0; i < 2500; i++) {
      many.push({ seq: i, stream: "stdout", time: 0, text: "line " + i });
    }
    dispatch({
      type: "DebugLogLines",
      id: ID_A,
      epoch: 3,
      lines: many,
      nextSeq: 2500,
    });
    assert.equal(state.openGrains[ID_A].debugLog.length, DEBUG_LOG_MAX_LINES);
    assert.equal(state.openGrains[ID_A].debugLog[0].seq, 500);
    assert.equal(state.openGrains[ID_A].debugLog[1999].seq, 2499);
  } finally {
    timers.restore();
  }
});

test("debug log panel renders lines/empty state, scrolls every render and copies text", () => {
  const dom = installDOM();
  resetState();
  state.l10n = makeL10N(enCatalog);
  const t = state.l10n.t;
  const localMs = new Date(2026, 0, 2, 3, 4, 5, 0).getTime();

  const scheduled = [];
  const realSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (ms === 0) {
      scheduled.push(fn);
      return scheduled.length;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  let panel;
  try {
    panel = createDebugLogPanel();
    const og = { debugLog: [] };
    panel.update(og, { t });
  } finally {
    globalThis.setTimeout = realSetTimeout;
  }
  assert.equal(panel.node.querySelector("h3").textContent, "Debug log");
  assert.equal(
    panel.node.querySelector(".debug-log-panel__copy").textContent,
    "Copy"
  );
  const empty = panel.node.querySelector(".debug-log-line--empty");
  assert.ok(empty);
  assert.equal(empty.textContent, "No output yet.");
  assert.equal(scheduled.length, 1);
  const output = panel.node.querySelector(".debug-log-output");
  output.scrollHeight = 432;
  scheduled[0]();
  assert.equal(output.scrollTop, 432);

  // A panel with a known lines array renders them and scrolls to the newest
  // line on every render, including a poll that arrived with no new lines
  // (the wasm shell also scrolls every render of an open panel).
  const panel2 = createDebugLogPanel();
  const lines = [
    { seq: 0, stream: "stdout", time: localMs, text: "hello" },
    { seq: 1, stream: "stderr", time: 0, text: "boom" },
  ];
  const log = { debugLog: lines };
  const scrolls = [];
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (ms === 0) {
      scrolls.push(fn);
      return scrolls.length;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  try {
    panel2.update(log, { t });
    panel2.update(log, { t });
  } finally {
    globalThis.setTimeout = realSetTimeout;
  }
  assert.equal(scrolls.length, 2, "every render scrolls the open panel");
  const rows = panel2.node.querySelectorAll(".debug-log-line");
  assert.equal(rows.length, 2);
  assert.ok(rows[0].classList.contains("debug-log-line--stdout"));
  assert.ok(rows[1].classList.contains("debug-log-line--stderr"));
  assert.equal(rows[0].textContent, "03:04:05 stdout: hello");
  assert.equal(rows[1].textContent, "stderr: boom");

  // A new batch (new array reference) schedules another scroll.
  log.debugLog = lines.concat([
    { seq: 2, stream: "stdout", time: 0, text: "more" },
  ]);
  const before = scrolls.length;
  globalThis.setTimeout = (fn, ms, ...args) => {
    if (ms === 0) {
      scrolls.push(fn);
      return scrolls.length;
    }
    return realSetTimeout(fn, ms, ...args);
  };
  try {
    panel2.update(log, { t });
  } finally {
    globalThis.setTimeout = realSetTimeout;
  }
  assert.equal(scrolls.length, before + 1);
  assert.equal(
    debugLogCopyText(log),
    "03:04:05 stdout: hello\nstderr: boom\nstdout: more\n"
  );

  // Copy prefers navigator.clipboard.writeText.
  const copied = [];
  dom.window.navigator = {
    clipboard: {
      writeText: async (text) => {
        copied.push(text);
      },
    },
  };
  panel2.node.querySelector(".debug-log-panel__copy").click();
  assert.deepEqual(copied, [
    "03:04:05 stdout: hello\nstderr: boom\nstdout: more\n",
  ]);

  // Fallback uses a temporary textarea and execCommand("copy").
  delete dom.window.navigator;
  const originalNavigator = globalThis.navigator;
  Object.defineProperty(globalThis, "navigator", {
    value: undefined,
    configurable: true,
  });
  try {
    let selectedText = "";
    let execCalls = 0;
    dom.document.execCommand = (cmd) => {
      execCalls++;
      selectedText = dom.document.body.children.at(-1).value;
      return true;
    };
    assert.equal(copyTextToClipboard("fallback text"), true);
    assert.equal(execCalls, 1);
    assert.equal(selectedText, "fallback text");
    assert.ok(
      dom.document.body.children.every(
        (node) => node.tagName !== "TEXTAREA"
      ),
      "temporary textarea is removed"
    );
    assert.equal(copyTextToClipboard(""), false);
  } finally {
    Object.defineProperty(globalThis, "navigator", {
      value: originalNavigator,
      configurable: true,
    });
  }
});

test("grain settings loads capabilities, renders offered/saved tables and empty/error states", async () => {
  const created = Math.floor(new Date(2026, 0, 15, 12, 0, 0).getTime() / 1000);
  const capabilities = {
    offered: [
      {
        quality: "preferred",
        tags: [
          {
            id: "0x0000000000000001",
            interfaceName: "ApiSession",
            canonicalUrl: "https://example.com/api",
            authentication: "oauth",
            oauthRequired: true,
            oauthScopes: ["email", "profile"],
            unreadable: false,
          },
          {
            id: "0xfedcba9876543210",
            interfaceName: "",
            canonicalUrl: "",
            authentication: "",
            oauthRequired: true,
            oauthScopes: [],
            unreadable: true,
          },
        ],
      },
      { quality: "exact", tags: [] },
      {
        quality: "maybe",
        tags: [
          {
            id: "0x0000000000000002",
            interfaceName: "Other",
            canonicalUrl: "",
            authentication: "",
            oauthRequired: false,
            oauthScopes: [],
            unreadable: false,
          },
        ],
      },
    ],
    saved: [
      {
        tokenHashPrefix: PREFIX,
        label: "Calendar",
        kind: "grainObject",
        created,
        providerGrainId: "provider-1",
        providerRole: "",
      },
      {
        tokenHashPrefix: "AAECAwQFBgc",
        label: "",
        kind: "grainView",
        created: 0,
        providerGrainId: "",
        providerRole: "",
      },
      {
        tokenHashPrefix: "AQIDBAUGBwg",
        label: "Mystery",
        kind: "weird",
        created: 0,
        providerGrainId: "provider-2",
        providerRole: "",
      },
    ],
  };
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    capabilities,
  });
  setup(server);
  await loadGrains();

  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  let node = renderRoute("grain-settings");
  assert.equal(node.querySelector("h2").textContent, "Settings for Alpha");
  assert.match(node.textContent, /Loading\.\.\./);
  assert.equal(node.querySelector("table"), null);

  await settle();
  node = renderRoute("grain-settings");
  assert.match(node.textContent, /Settings for Alpha/);
  const sections = node.querySelectorAll(".grain-settings__section");
  assert.equal(sections.length, 4);
  assert.equal(
    sections[0].querySelector("h3").textContent,
    "Inbound email"
  );
  assert.equal(sections[1].querySelector("h3").textContent, "Standby");
  assert.equal(
    sections[2].querySelector("h3").textContent,
    "Offered capabilities"
  );
  assert.equal(
    sections[3].querySelector("h3").textContent,
    "Saved capabilities"
  );

  const offeredTable = sections[2].querySelector(".capabilities-table");
  assert.ok(offeredTable);
  const offeredRows = offeredTable.querySelectorAll("tbody tr");
  assert.equal(offeredRows.length, 4);
  // First descriptor: two tags; quality cell rowspan=2 on the first row.
  assert.equal(offeredRows[0].children.length, 3);
  assert.equal(offeredRows[0].children[2].getAttribute("rowspan"), "2");
  assert.equal(offeredRows[0].children[2].textContent, "preferred");
  assert.equal(offeredRows[1].children.length, 2);
  assert.match(offeredRows[0].textContent, /ApiSession/);
  assert.match(offeredRows[0].textContent, /0x0000000000000001/);
  assert.match(
    offeredRows[0].textContent,
    /Canonical URL: https:\/\/example\.com\/api/
  );
  assert.match(offeredRows[0].textContent, /Authentication: oauth/);
  assert.match(offeredRows[0].textContent, /OAuth scopes: email, profile/);
  assert.match(offeredRows[1].textContent, /Unknown interface/);
  assert.match(offeredRows[1].textContent, /0xfedcba9876543210/);
  assert.match(
    offeredRows[1].textContent,
    /Requires OAuth \(no named scopes\)/
  );
  assert.match(
    offeredRows[1].textContent,
    /The tag value could not be decoded\./
  );
  // Untagged descriptor row uses colspan=2 and its quality value.
  assert.equal(offeredRows[2].children[0].getAttribute("colspan"), "2");
  assert.equal(offeredRows[2].textContent, "Untagged descriptorexact");
  // No decoded details placeholder.
  assert.match(offeredRows[3].textContent, /No decoded details/);

  const savedTable = sections[3].querySelector(".capabilities-table");
  const savedRows = savedTable.querySelectorAll("tbody tr");
  assert.equal(savedRows.length, 3);
  const headers = savedTable.querySelectorAll("th").map((th) => th.textContent);
  assert.deepEqual(headers, [
    "Label",
    "Type",
    "Source",
    "Saved",
    "Actions",
  ]);
  assert.match(savedRows[0].textContent, /Calendar/);
  assert.match(savedRows[0].textContent, /App object/);
  assert.match(savedRows[0].textContent, /provider-1/);
  assert.match(savedRows[0].textContent, /2026-01-15/);
  const revoke = savedRows[0].querySelector(".capabilities-revoke-button");
  assert.equal(revoke.getAttribute("aria-label"), "Revoke Calendar");
  assert.equal(revoke.textContent, "Revoke");
  assert.match(savedRows[1].textContent, /Unlabeled capability/);
  assert.match(savedRows[1].textContent, /Grain view/);
  assert.match(savedRows[1].textContent, /—/);
  assert.match(savedRows[2].textContent, /Unknown/);

  // Empty lists show both empty-state messages.
  const emptyServer = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    capabilities: { offered: [], saved: [] },
  });
  setup(emptyServer);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  await settle();
  const emptyNode = renderRoute("grain-settings");
  const emptyMessages = emptyNode.querySelectorAll(".grain-settings__empty");
  assert.equal(emptyMessages.length, 2);
  assert.equal(
    emptyMessages[0].textContent,
    "This app does not advertise any capabilities."
  );
  assert.equal(
    emptyMessages[1].textContent,
    "This grain has not saved any capabilities."
  );

  // A failed load shows the error alert and no tables.
  const failedServer = makeFakeServer({ grains: [grain(ID_A, "Alpha")] });
  failedServer.opts.capabilitiesError = {
    status: 403,
    error: "permission denied",
  };
  setup(failedServer);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  await settle();
  const errorNode = renderRoute("grain-settings");
  const alert = errorNode.querySelector(".grain-settings__error");
  assert.ok(alert);
  assert.equal(alert.getAttribute("role"), "alert");
  assert.equal(alert.textContent, "permission denied");
  assert.equal(errorNode.querySelector("table"), null);
});

test("grain settings deep link fetches on route enter and updates the heading when the snapshot arrives", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    capabilities: { offered: [], saved: [] },
  });
  setup(server);
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  await settle();
  assert.equal(
    server.calls.filter((c) => c.path.endsWith("/capabilities")).length,
    1
  );
  assert.equal(state.grainSettings.loaded, true);
  let node = renderRoute("grain-settings");
  assert.equal(node.querySelector("h2").textContent, "Settings for " + ID_A);

  await loadGrains();
  node = renderRoute("grain-settings");
  assert.equal(node.querySelector("h2").textContent, "Settings for Alpha");
  // The snapshot arriving did not start a second capabilities request.
  assert.equal(
    server.calls.filter((c) => c.path.endsWith("/capabilities")).length,
    1
  );
});

test("revoke modal opens, closes with cancel/Escape and restores focus to the revoke button", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    capabilities: {
      offered: [],
      saved: [
        {
          tokenHashPrefix: PREFIX,
          label: "Calendar",
          kind: "grainObject",
          created: 0,
          providerGrainId: "provider-1",
          providerRole: "",
        },
      ],
    },
  });
  const { document, view } = setup(server);
  installKeydownListener(document, dispatch);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  await settle();
  render(view);

  let button = document.querySelector(".capabilities-revoke-button");
  assert.ok(button);
  button.click();
  render(view);
  let modal = document.querySelector(".modal-dialog");
  assert.ok(modal);
  assert.equal(modal.getAttribute("role"), "dialog");
  assert.equal(modal.getAttribute("aria-modal"), "true");
  assert.equal(modal.getAttribute("aria-label"), "Revoke capability");
  assert.match(
    modal.textContent,
    /Revoke the saved capability "Calendar"\? The app will no longer be able to restore it\./
  );
  assert.match(
    modal.textContent,
    /This removes the grain's saved reference only\./
  );
  assert.equal(document.activeElement, modal.querySelector(".capabilities-revoke-cancel"));
  assert.equal(
    server.calls.filter((c) => c.path.endsWith("/revoke")).length,
    0
  );

  // Escape closes through the global keydown handler.
  document.body.dispatchEvent({ type: "keydown", key: "Escape" });
  render(view);
  assert.equal(document.querySelector(".modal-dialog"), null);
  assert.equal(document.activeElement, button);

  // Cancel closes and restores focus without posting.
  button.click();
  render(view);
  modal = document.querySelector(".modal-dialog");
  assert.ok(modal);
  modal.querySelector(".capabilities-revoke-cancel").click();
  render(view);
  assert.equal(document.querySelector(".modal-dialog"), null);
  assert.equal(document.activeElement, button);
  assert.equal(
    server.calls.filter((c) => c.path.endsWith("/revoke")).length,
    0
  );

  // The close-button also cancels.
  button.click();
  render(view);
  modal = document.querySelector(".modal-dialog");
  modal.querySelector(".close-button").click();
  render(view);
  assert.equal(document.querySelector(".modal-dialog"), null);
  assert.equal(document.activeElement, button);
});

test("confirming revoke posts the base64url prefix, reloads on ok, and shows refusals/transport errors inline", async () => {
  const server = makeFakeServer({
    grains: [grain(ID_A, "Alpha")],
    capabilities: {
      offered: [],
      saved: [
        {
          tokenHashPrefix: PREFIX,
          label: "Calendar",
          kind: "grainObject",
          created: 0,
          providerGrainId: "provider-1",
          providerRole: "",
        },
        {
          tokenHashPrefix: "AAECAwQFBgc",
          label: "Keep me",
          kind: "grainView",
          created: 0,
          providerGrainId: "provider-2",
          providerRole: "",
        },
      ],
    },
  });
  const { document, view } = setup(server);
  await loadGrains();
  dispatch({ type: "Navigate", hash: "#/grain-settings/" + ID_A });
  await settle();
  render(view);

  const capsCalls = () =>
    server.calls.filter((c) => c.path.endsWith("/capabilities")).length;
  const revokeCalls = () =>
    server.calls.filter((c) => c.path.endsWith("/revoke")).length;
  const revokeButton = () => document.querySelector(".capabilities-revoke-button");

  // Success: removes the row after reloading capabilities.
  let button = revokeButton();
  button.click();
  render(view);
  document.querySelector(".capabilities-revoke-confirm").click();
  render(view);
  assert.equal(document.querySelector(".modal-dialog"), null);
  await settle();
  assert.equal(revokeCalls(), 1);
  const call = server.calls.find((c) => c.path.endsWith("/revoke"));
  assert.equal(call.method, "POST");
  assert.equal(call.headers["X-Tempest-CSRF"], "csrf-token");
  assert.deepEqual(JSON.parse(call.body), { tokenHashPrefix: PREFIX });
  assert.equal(call.jsonBody.tokenHashPrefix, PREFIX);
  assert.ok(!call.jsonBody.tokenHashPrefix.includes("="));
  assert.match(call.jsonBody.tokenHashPrefix, /[-_]/);
  assert.equal(capsCalls(), 2, "ok:true reloads capabilities");
  assert.equal(state.grainSettings.saved.length, 1);
  assert.equal(state.grainSettings.saved[0].label, "Keep me");
  render(view);
  assert.equal(document.querySelectorAll(".capabilities-revoke-button").length, 1);
  assert.equal(state.grainSettings.error, "");

  // ok:false shows the server message inline and does not reload.
  server.opts.revoke.push({
    ok: false,
    message: "two capabilities match that prefix",
  });
  button = revokeButton();
  button.click();
  render(view);
  document.querySelector(".capabilities-revoke-confirm").click();
  render(view);
  await settle();
  render(view);
  assert.equal(revokeCalls(), 2);
  assert.equal(capsCalls(), 2);
  let alert = document.querySelector(".grain-settings__error");
  assert.ok(alert);
  assert.equal(alert.getAttribute("role"), "alert");
  assert.equal(alert.textContent, "two capabilities match that prefix");

  // ok:false with no message falls back to the localized failure text.
  server.opts.revoke.push({ ok: false, message: "" });
  button = revokeButton();
  button.click();
  render(view);
  document.querySelector(".capabilities-revoke-confirm").click();
  render(view);
  await settle();
  render(view);
  alert = document.querySelector(".grain-settings__error");
  assert.equal(alert.textContent, "The capability could not be revoked.");

  // Transport/network failure shows the error inline and does not reload.
  server.opts.revoke.push({ throw: "network down" });
  button = revokeButton();
  button.click();
  render(view);
  document.querySelector(".capabilities-revoke-confirm").click();
  render(view);
  await settle();
  render(view);
  assert.equal(capsCalls(), 2);
  alert = document.querySelector(".grain-settings__error");
  assert.equal(alert.textContent, "network down");

  // Unlabeled capabilities use the fallback label in the modal and aria-label.
  state.grainSettings.saved = [
    {
      tokenHashPrefix: "AQIDBAUGBwg",
      label: "",
      kind: "grainObject",
      created: 0,
      providerGrainId: "",
      providerRole: "",
    },
  ];
  render(view);
  button = revokeButton();
  assert.equal(button.getAttribute("aria-label"), "Revoke Unlabeled capability");
  button.click();
  render(view);
  const modal = document.querySelector(".modal-dialog");
  assert.match(
    modal.textContent,
    /Revoke the saved capability "Unlabeled capability"\?/
  );
});
