// Pure formatting helpers for the shell pages (grain debug-log, usage and
// settings panels, activity and account times). They mirror the wasm shell's
// Go formatting exactly and take no DOM or state dependency so they can be
// unit-tested directly.

export function numberOrZero(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

// formatBytes matches viewGrainUsagePanel: >= 1 MiB is "%.1f MiB", otherwise
// integer "N KiB".
export function formatBytes(value) {
  const n = numberOrZero(value);
  const mib = 1024 * 1024;
  if (n >= mib) {
    const m = n / mib;
    return `${m.toFixed(1)} MiB`;
  }
  return `${Math.floor(n / 1024)} KiB`;
}

// formatCPUSeconds formats microseconds as "%.1fs".
export function formatCPUSeconds(usec) {
  const n = numberOrZero(usec);
  return `${(n / 1e6).toFixed(1)}s`;
}

// formatCPUPercent formats quota/period as "%.0f%%".
export function formatCPUPercent(quota, period) {
  const q = numberOrZero(quota);
  const p = numberOrZero(period);
  if (p === 0) {
    return "";
  }
  return `${((q * 100) / p).toFixed(0)}%`;
}

export function pad2(n) {
  return String(n).padStart(2, "0");
}

// formatLocalDateTime formats a Date as local "YYYY-MM-DD HH:MM", the layout
// used by the activity feed and account session rows. Invalid dates return "".
export function formatLocalDateTime(date) {
  if (!(date instanceof Date) || Number.isNaN(date.getTime())) {
    return "";
  }
  return (
    `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())} ` +
    `${pad2(date.getHours())}:${pad2(date.getMinutes())}`
  );
}

// formatDebugLogTime formats Unix milliseconds as local 24-hour HH:MM:SS.
// Zero/absent time returns "" so the panel omits a misleading epoch time.
export function formatDebugLogTime(ms) {
  const n = numberOrZero(ms);
  if (n === 0) {
    return "";
  }
  const d = new Date(n);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

// debugLogLineText renders one line: "HH:MM:SS <stream>: <text>" when the line
// has a timestamp, else "<stream>: <text>".
export function debugLogLineText(line) {
  const ln = line || {};
  const stream = ln.stream === null || ln.stream === undefined ? "" : String(ln.stream);
  const text = ln.text === null || ln.text === undefined ? "" : String(ln.text);
  const time = formatDebugLogTime(ln.time);
  if (time !== "") {
    return `${time} ${stream}: ${text}`;
  }
  return `${stream}: ${text}`;
}

// formatUnixDate formats Unix seconds as a local YYYY-MM-DD date; 0/absent
// returns "" so callers can show the no-value placeholder.
export function formatUnixDate(seconds) {
  const n = numberOrZero(seconds);
  if (n === 0) {
    return "";
  }
  const d = new Date(n * 1000);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

// versionText renders an app version, showing "0" for a missing value.
export function versionText(value) {
  if (value === null || value === undefined || value === "") {
    return "0";
  }
  return String(value);
}

// capabilityKindText translates the server's kind string for display.
export function capabilityKindText(kind, t) {
  const translate = typeof t === "function" ? t : (key) => key;
  switch (kind) {
    case "grainObject":
      return translate("capabilities.kind_grain_object");
    case "grainView":
      return translate("capabilities.kind_grain_view");
    default:
      return translate("capabilities.kind_unknown");
  }
}
