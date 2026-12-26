// Grain resource-usage and debug-log panels in the focused sidebar tab, plus
// the grain settings page and its revoke confirmation modal (M12-10).
//
// The DOM shape, class names and text keys mirror the wasm shell's
// view_grains.go / view_dialogs.go. All dynamic strings (grain titles,
// capability labels, log lines) are assigned with textContent/el, never
// innerHTML. Importing this module registers the grain-settings route.

import {
  closeButton,
  confirmMessage,
  el,
  replaceChildren,
  setAttr,
  setHidden,
  setText,
} from "../dom.js";
import { registerRoute } from "../state.js";
import {
  capabilityKindText,
  debugLogLineText,
  formatBytes,
  formatCPUSeconds,
  formatCPUPercent,
  formatUnixDate,
  numberOrZero,
} from "./format.js";

function resolveNavigator() {
  const win = globalThis.window;
  if (win && win.navigator) {
    return win.navigator;
  }
  if (typeof globalThis.navigator !== "undefined") {
    return globalThis.navigator;
  }
  return null;
}

// copyTextToClipboard uses the Clipboard API when available and falls back to
// a temporary textarea + execCommand("copy"), matching copyTextToClipboard in
// view_helpers.go. Absent APIs are guarded and never throw.
export function copyTextToClipboard(text) {
  const value = text === null || text === undefined ? "" : String(text);
  if (value === "") {
    return false;
  }
  const nav = resolveNavigator();
  if (nav && nav.clipboard && typeof nav.clipboard.writeText === "function") {
    try {
      const result = nav.clipboard.writeText(value);
      if (result && typeof result.catch === "function") {
        result.catch(() => {});
      }
      return true;
    } catch {
      // Fall through to the textarea fallback.
    }
  }
  const doc = globalThis.document;
  if (!doc || !doc.body || typeof doc.createElement !== "function") {
    return false;
  }
  let area = null;
  try {
    area = doc.createElement("textarea");
    area.value = value;
    doc.body.appendChild(area);
    if (typeof area.select === "function") {
      area.select();
    }
    if (typeof doc.execCommand === "function") {
      doc.execCommand("copy");
      return true;
    }
    return false;
  } catch {
    return false;
  } finally {
    if (area && area.parentNode === doc.body) {
      doc.body.removeChild(area);
    }
  }
}

// debugLogCopyText joins the rendered lines with a trailing newline per line,
// matching the wasm shell's strings.Builder loop.
export function debugLogCopyText(og) {
  const lines = og && Array.isArray(og.debugLog) ? og.debugLog : [];
  let out = "";
  for (const line of lines) {
    out += debugLogLineText(line) + "\n";
  }
  return out;
}

function countText(value) {
  const n = numberOrZero(value);
  return String(n);
}

// createUsagePanel builds the focused grain's live cgroup usage panel. The
// update method rebuilds the rows from an openGrain object; the outer node is
// stable. The panel starts collapsed to its "Resource usage" heading; the
// toggle button beside the heading expands the details.
export function createUsagePanel() {
  const heading = el("h3");
  const toggle = el("button", {
    type: "button",
    class: "grain-usage__toggle",
  });
  const header = el("div", { class: "grain-usage__header" }, [
    heading,
    toggle,
  ]);
  const details = el("div", { class: "grain-usage__details" });
  const root = el("div", { class: "grain-usage" }, [header, details]);
  let expanded = false;

  function applyExpanded() {
    setAttr(toggle, "aria-expanded", String(expanded));
    setHidden(details, !expanded);
  }

  toggle.addEventListener("click", () => {
    expanded = !expanded;
    applyExpanded();
  });
  applyExpanded();

  function update(og, ctx) {
    const t = ctx.t;
    const u = (og && og.usage) || {};
    setText(heading, t("grain.resource_usage"));
    setAttr(toggle, "aria-label", t("grain.usage_toggle"));

    const children = [];
    if (!u.available) {
      children.push(
        el(
          "div",
          { class: "grain-usage__unavailable" },
          t("grain.cgroup_unavailable")
        )
      );
    }

    const unlimited = t("grain.unlimited");
    const memLimit =
      numberOrZero(u.memoryMax) !== 0
        ? formatBytes(u.memoryMax)
        : unlimited;
    let cpuLimit = unlimited;
    if (
      numberOrZero(u.cpuMaxQuota) !== 0 &&
      numberOrZero(u.cpuMaxPeriod) !== 0
    ) {
      cpuLimit = formatCPUPercent(u.cpuMaxQuota, u.cpuMaxPeriod);
    }
    const pidsLimit =
      numberOrZero(u.pidsMax) !== 0 ? countText(u.pidsMax) : unlimited;
    const diskLimit =
      numberOrZero(u.diskQuotaBytes) !== 0
        ? formatBytes(u.diskQuotaBytes)
        : unlimited;
    let diskRow = t(
      "grain.disk_usage",
      formatBytes(u.diskUsedBytes),
      diskLimit
    );
    if (u.diskOverQuota) {
      diskRow += t(
        u.diskQuotaEnforced ? "grain.disk_over_hard" : "grain.disk_over_soft"
      );
    } else if (!u.diskQuotaEnforced) {
      diskRow += t("grain.disk_size_check");
    }

    children.push(
      el(
        "div",
        { class: "grain-usage__row" },
        t("grain.memory_usage", formatBytes(u.memoryCurrent), memLimit)
      ),
      el(
        "div",
        { class: "grain-usage__row" },
        t("grain.cpu_usage", formatCPUSeconds(u.cpuUsageUsec), cpuLimit)
      ),
      el(
        "div",
        { class: "grain-usage__row" },
        t("grain.pids_usage", countText(u.pidsCurrent), pidsLimit)
      ),
      el("div", { class: "grain-usage__row" }, diskRow)
    );

    if (numberOrZero(u.memoryPeak) !== 0) {
      children.push(
        el(
          "div",
          { class: "grain-usage__row" },
          t("grain.memory_peak", formatBytes(u.memoryPeak))
        )
      );
    }

    const breakdown = [
      u.memoryAnon,
      u.memoryFile,
      u.memoryKernel,
      u.memorySlab,
      u.memorySock,
      u.memoryShmem,
    ];
    if (breakdown.some((value) => numberOrZero(value) !== 0)) {
      children.push(
        el(
          "div",
          { class: "grain-usage__row grain-usage__breakdown" },
          t("grain.memory_breakdown", ...breakdown.map((v) => formatBytes(v)))
        )
      );
    }

    if (
      numberOrZero(u.memoryEventsMax) > 0 ||
      numberOrZero(u.memoryEventsOomKill) > 0
    ) {
      children.push(
        el(
          "div",
          { class: "grain-usage__row grain-usage__limit-hit" },
          t(
            "grain.memory_limit_hit",
            countText(u.memoryEventsMax),
            countText(u.memoryEventsOomKill)
          )
        )
      );
    }

    replaceChildren(details, children);
    applyExpanded();
  }

  return { node: root, update };
}

function streamClass(line) {
  const stream = line && line.stream;
  return stream === null || stream === undefined ? "" : String(stream);
}

// createDebugLogPanel builds the grain's debug log panel (header, copy button
// and .debug-log-output). Scroll-to-bottom is deferred with setTimeout(0) and
// only when the lines array changed (a new batch arrived).
export function createDebugLogPanel() {
  const title = el("h3");
  const copyButton = el("button", {
    type: "button",
    class: "debug-log-panel__copy",
  });
  const header = el("div", { class: "debug-log-panel__header" }, [
    title,
    copyButton,
  ]);
  const output = el("div", { class: "debug-log-output" });
  const root = el("div", { class: "debug-log-panel" }, [header, output]);

  let current = null;

  copyButton.addEventListener("click", () => {
    const text = debugLogCopyText(current);
    if (text === "") {
      return;
    }
    copyTextToClipboard(text);
  });

  function update(og, ctx) {
    const t = ctx.t;
    current = og;
    setText(title, t("grain.debug_log"));
    setText(copyButton, t("common.copy"));
    const lines =
      og && Array.isArray(og.debugLog) ? og.debugLog : [];
    const rows =
      lines.length === 0
        ? [
            el(
              "div",
              { class: "debug-log-line debug-log-line--empty" },
              t("grain.no_output")
            ),
          ]
        : lines.map((line) =>
            el(
              "div",
              {
                class: `debug-log-line debug-log-line--${streamClass(line)}`,
              },
              debugLogLineText(line)
            )
          );
    replaceChildren(output, rows);
    // Scroll to the newest line on every render of an open panel, matching
    // the wasm shell; polling re-renders even when the line list is unchanged.
    const schedule = globalThis.setTimeout;
    if (typeof schedule === "function") {
      schedule(() => {
        output.scrollTop = output.scrollHeight;
      }, 0);
    }
  }

  return { node: root, update };
}

// mailboxStatusText translates a known mailbox status key with literal t()
// calls so the i18n extractor sees every key.
function mailboxStatusText(key, t) {
  if (key === "mailbox.rotated") {
    return t("mailbox.rotated");
  }
  if (key === "mailbox.enabled_status") {
    return t("mailbox.enabled_status");
  }
  if (key === "mailbox.disabled_status") {
    return t("mailbox.disabled_status");
  }
  return "";
}

// standbyStatusText translates a known standby status key with literal t()
// calls so the i18n extractor sees every key.
function standbyStatusText(key, t) {
  if (key === "grain.standby_saved") {
    return t("grain.standby_saved");
  }
  if (key === "grain.standby_cleared") {
    return t("grain.standby_cleared");
  }
  return "";
}

// buildStandbySection renders the grain's standby controls (M17-11 R1): the
// runtime running/asleep state, the server-wide defaults it inherits, the
// per-grain timeout and disable overrides with save/clear buttons, and an
// admin-only link to the server-wide settings page. A non-owner gets the
// owner-only notice, matching the inbound-mail panel.
function buildStandbySection(sb, grainId, t, dispatch) {
  const section = el("section", {
    class: "grain-settings__section grain-settings__standby",
  });
  section.appendChild(el("h3", null, t("grain.standby_title")));
  const state = sb || {};

  if (state.forbidden) {
    section.appendChild(
      el(
        "p",
        { class: "standby__owner-only" },
        t("grain.standby_owner_only")
      )
    );
    return section;
  }
  if (state.loadFailed) {
    const message =
      typeof state.error === "string" && state.error !== ""
        ? state.error
        : t("grain.standby_load_failed");
    section.appendChild(
      el("p", { class: "standby__error", role: "alert" }, message)
    );
    return section;
  }
  if (!state.loaded) {
    section.appendChild(el("p", { class: "standby__loading" }, t("common.loading")));
    return section;
  }

  section.appendChild(el("p", { class: "standby__help" }, t("grain.standby_help")));
  section.appendChild(
    el(
      "p",
      { class: "standby__state" },
      t(
        state.sleeping
          ? "grain.standby_state_sleeping"
          : "grain.standby_state_running"
      )
    )
  );
  const serverDefaultMode = state.serverEnabled
    ? t("grain.standby_enabled")
    : t("grain.standby_disabled");
  const serverTimeout =
    typeof state.serverTimeout === "string" ? state.serverTimeout : "";
  section.appendChild(
    el(
      "p",
      { class: "standby__server-default" },
      t("grain.standby_server_defaults", serverDefaultMode, serverTimeout)
    )
  );

  if (typeof state.error === "string" && state.error !== "") {
    section.appendChild(
      el("p", { class: "standby__error", role: "alert" }, state.error)
    );
  }
  if (typeof state.statusKey === "string" && state.statusKey !== "") {
    section.appendChild(
      el(
        "p",
        {
          class: "standby__status",
          role: "status",
          "aria-live": "polite",
        },
        standbyStatusText(state.statusKey, t)
      )
    );
  }

  const idBase = String(grainId);
  const timeoutId = `standby-timeout-${idBase}`;
  const disabledId = `standby-disabled-${idBase}`;
  const timeoutInput = el("input", {
    type: "text",
    id: timeoutId,
    name: "standbyTimeout",
    class: "standby__timeout",
  });
  timeoutInput.value =
    typeof state.timeoutDraft === "string" ? state.timeoutDraft : "";
  setAttr(timeoutInput, "placeholder", serverTimeout);
  timeoutInput.addEventListener("input", () => {
    dispatch({
      type: "StandbyTimeoutDraft",
      id: grainId,
      value: timeoutInput.value || "",
    });
  });

  const disabledSelect = el("select", {
    id: disabledId,
    name: "standbyDisabled",
    class: "standby__disabled",
  });
  const optionInherit = el("option", { value: "" }, t("grain.standby_inherit"));
  const optionDisable = el(
    "option",
    { value: "disabled" },
    t("grain.standby_disable")
  );
  const optionEnable = el(
    "option",
    { value: "enabled" },
    t("grain.standby_enable")
  );
  disabledSelect.appendChild(optionInherit);
  disabledSelect.appendChild(optionDisable);
  disabledSelect.appendChild(optionEnable);
  disabledSelect.value =
    typeof state.disabledDraft === "string" ? state.disabledDraft : "";
  disabledSelect.addEventListener("change", () => {
    dispatch({
      type: "StandbyDisabledDraft",
      id: grainId,
      value: disabledSelect.value || "",
    });
  });

  const timeoutLabel = el(
    "label",
    { for: timeoutId, class: "standby__field" },
    t("grain.standby_timeout_label")
  );
  const disabledLabel = el(
    "label",
    { for: disabledId, class: "standby__field" },
    t("grain.standby_disabled_label")
  );
  section.appendChild(timeoutLabel);
  section.appendChild(timeoutInput);
  section.appendChild(disabledLabel);
  section.appendChild(disabledSelect);

  const actions = el("div", { class: "standby__actions" });
  const save = el(
    "button",
    { type: "button", class: "standby__save" },
    t("grain.standby_save")
  );
  save.addEventListener("click", () => {
    dispatch({ type: "SaveStandby", id: grainId });
  });
  const clear = el(
    "button",
    { type: "button", class: "standby__clear" },
    t("grain.standby_clear")
  );
  clear.addEventListener("click", () => {
    dispatch({ type: "ClearStandby", id: grainId });
  });
  if (state.saving) {
    setAttr(save, "disabled", true);
    setAttr(clear, "disabled", true);
  }
  actions.appendChild(save);
  actions.appendChild(clear);
  section.appendChild(actions);

  if (state.isAdmin) {
    section.appendChild(
      el(
        "p",
        { class: "standby__admin" },
        [
          t("grain.standby_admin_hint") + " ",
          el(
            "a",
            { href: "/admin/settings", class: "standby__admin-link" },
            t("grain.standby_admin_link")
          ),
        ]
      )
    );
  }
  return section;
}

// buildMailboxSection renders the grain's inbound-mail controls (M17-06 R1/R2):
// the current address with a copy button and accessible live status, rotate
// (with confirmation), and disable/enable. Shared viewers who cannot manage
// the mailbox only see the owner-only notice; when inbound mail is disabled
// server-wide the controls are replaced by an explanation.
function buildMailboxSection(mb, grainId, t, dispatch) {
  const section = el("section", {
    class: "grain-settings__section grain-settings__mailbox",
  });
  section.appendChild(el("h3", null, t("mailbox.title")));
  const state = mb || {};

  if (state.forbidden) {
    section.appendChild(
      el("p", { class: "mailbox__owner-only" }, t("mailbox.owner_only"))
    );
    return section;
  }
  if (state.loadFailed) {
    const message =
      typeof state.error === "string" && state.error !== ""
        ? state.error
        : t("mailbox.load_failed");
    section.appendChild(
      el("p", { class: "mailbox__error", role: "alert" }, message)
    );
    return section;
  }
  if (!state.loaded) {
    section.appendChild(el("p", { class: "mailbox__loading" }, t("common.loading")));
    return section;
  }
  if (!state.enabled) {
    section.appendChild(
      el("p", { class: "mailbox__disabled" }, t("mailbox.disabled_server"))
    );
    return section;
  }

  section.appendChild(
    el("p", { class: "mailbox__help" }, t("mailbox.explanation"))
  );
  if (typeof state.error === "string" && state.error !== "") {
    section.appendChild(
      el("p", { class: "mailbox__error", role: "alert" }, state.error)
    );
  }
  if (typeof state.statusKey === "string" && state.statusKey !== "") {
    section.appendChild(
      el(
        "p",
        {
          class: "mailbox__status",
          role: "status",
          "aria-live": "polite",
        },
        mailboxStatusText(state.statusKey, t)
      )
    );
  }

  if (!state.active || state.address === "") {
    section.appendChild(
      el("p", { class: "mailbox__none" }, t("mailbox.no_address"))
    );
    const enable = el(
      "button",
      { type: "button", class: "mailbox__enable" },
      t("mailbox.enable")
    );
    enable.addEventListener("click", () => {
      dispatch({ type: "EnableMailbox", id: grainId });
    });
    section.appendChild(enable);
    return section;
  }

  const address = String(state.address);
  const row = el("div", { class: "mailbox__address-row" }, [
    el("code", { class: "mailbox__address" }, address),
  ]);
  const copyStatus = el("p", {
    class: "mailbox__copy-status",
    role: "status",
    "aria-live": "polite",
  });
  const copy = el(
    "button",
    {
      type: "button",
      class: "mailbox__copy",
      "aria-label": t("mailbox.copy_aria", address),
    },
    t("mailbox.copy")
  );
  copy.addEventListener("click", () => {
    const ok = copyTextToClipboard(address);
    setText(copyStatus, t(ok ? "mailbox.copied" : "mailbox.copy_failed"));
  });
  row.appendChild(copy);
  row.appendChild(copyStatus);
  section.appendChild(row);

  const actions = el("div", { class: "mailbox__actions" });
  const rotate = el(
    "button",
    {
      type: "button",
      class: "mailbox__rotate",
      "aria-label": t("mailbox.rotate_aria", address),
    },
    t("mailbox.rotate")
  );
  rotate.addEventListener("click", () => {
    if (confirmMessage(t("mailbox.rotate_confirm"))) {
      dispatch({ type: "RotateMailbox", id: grainId });
    }
  });
  const disable = el(
    "button",
    {
      type: "button",
      class: "mailbox__disable",
      "aria-label": t("mailbox.disable_aria", address),
    },
    t("mailbox.disable")
  );
  disable.addEventListener("click", () => {
    dispatch({ type: "DisableMailbox", id: grainId });
  });
  actions.appendChild(rotate);
  actions.appendChild(disable);
  section.appendChild(actions);
  return section;
}

function buildOfferedSection(offered, t) {
  const section = el("section", { class: "grain-settings__section" });
  section.appendChild(el("h3", null, t("capabilities.offered")));
  if (!Array.isArray(offered) || offered.length === 0) {
    section.appendChild(
      el(
        "p",
        { class: "grain-settings__empty" },
        t("capabilities.offered_empty")
      )
    );
    return section;
  }

  const rows = [];
  for (const offer of offered) {
    const raw = offer || {};
    const quality =
      raw.quality === null || raw.quality === undefined
        ? ""
        : String(raw.quality);
    const tags = Array.isArray(raw.tags) ? raw.tags : [];
    if (tags.length === 0) {
      rows.push(
        el("tr", null, [
          el("td", { colspan: "2" }, t("capabilities.untagged")),
          el("td", null, quality),
        ])
      );
      continue;
    }
    for (let j = 0; j < tags.length; j++) {
      const tag = tags[j] || {};
      const nameCell = el("td");
      const interfaceName =
        tag.interfaceName === null || tag.interfaceName === undefined
          ? ""
          : String(tag.interfaceName);
      nameCell.appendChild(
        el(
          "div",
          null,
          interfaceName !== ""
            ? interfaceName
            : t("capabilities.unknown_interface")
        )
      );
      const tagID =
        tag.id === null || tag.id === undefined ? "" : String(tag.id);
      nameCell.appendChild(
        el("small", null, el("code", null, tagID))
      );

      const detailsCell = el("td");
      const details = [];
      if (tag.canonicalUrl) {
        details.push(
          el(
            "div",
            null,
            t("capabilities.canonical_url", String(tag.canonicalUrl))
          )
        );
      }
      if (tag.authentication) {
        details.push(
          el(
            "div",
            null,
            t("capabilities.authentication", String(tag.authentication))
          )
        );
      }
      if (tag.oauthRequired) {
        const scopes = Array.isArray(tag.oauthScopes) ? tag.oauthScopes : [];
        if (scopes.length === 0) {
          details.push(
            el("div", null, t("capabilities.oauth_no_scopes"))
          );
        } else {
          details.push(
            el(
              "div",
              null,
              t("capabilities.oauth_scopes", scopes.map(String).join(", "))
            )
          );
        }
      }
      if (tag.unreadable) {
        details.push(el("div", null, t("capabilities.unreadable")));
      }
      if (details.length === 0) {
        details.push(el("div", null, t("capabilities.no_details")));
      }
      for (const node of details) {
        detailsCell.appendChild(node);
      }

      const cells = [nameCell, detailsCell];
      if (j === 0) {
        cells.push(el("td", { rowspan: String(tags.length) }, quality));
      }
      rows.push(el("tr", null, cells));
    }
  }

  const table = el("table", { class: "capabilities-table" }, [
    el(
      "thead",
      null,
      el("tr", null, [
        el("th", { scope: "col" }, t("capabilities.tags")),
        el("th", { scope: "col" }, t("capabilities.details")),
        el("th", { scope: "col" }, t("capabilities.quality")),
      ])
    ),
    el("tbody", null, rows),
  ]);
  section.appendChild(
    el("div", { class: "grain-settings__table-scroll" }, table)
  );
  return section;
}

// Saved capability rows are cached by hash prefix so the revoke button node
// stays in the DOM across renders (focus is restored to it when the modal
// closes).
function createSavedRowCache() {
  const rows = new Map();

  function rowFor(key) {
    let row = rows.get(key);
    if (row) {
      return row;
    }
    const labelCell = el("td");
    const kindCell = el("td");
    const sourceCell = el("td");
    const dateCell = el("td");
    const actionCell = el("td");
    const button = el("button", {
      type: "button",
      class: "capabilities-revoke-button",
    });
    actionCell.appendChild(button);
    const tr = el("tr", null, [
      labelCell,
      kindCell,
      sourceCell,
      dateCell,
      actionCell,
    ]);
    row = {
      key,
      tr,
      labelCell,
      kindCell,
      sourceCell,
      dateCell,
      button,
      current: null,
      ctx: null,
      grainId: "",
    };
    button.addEventListener("click", () => {
      if (!row.current || !row.ctx) {
        return;
      }
      if (typeof button.focus === "function") {
        button.focus();
      }
      row.ctx.dispatch({
        type: "RequestRevokeCapability",
        id: row.grainId,
        prefix:
          row.current.tokenHashPrefix === null ||
          row.current.tokenHashPrefix === undefined
            ? ""
            : String(row.current.tokenHashPrefix),
        label:
          row.current.label === null || row.current.label === undefined
            ? ""
            : String(row.current.label),
      });
    });
    rows.set(key, row);
    return row;
  }

  function update(saved, grainId, ctx) {
    const t = ctx.t;
    const list = Array.isArray(saved) ? saved : [];
    const counts = new Map();
    const seen = new Set();
    const nodes = [];
    for (const cap of list) {
      const raw = cap || {};
      const prefix =
        raw.tokenHashPrefix === null || raw.tokenHashPrefix === undefined
          ? ""
          : String(raw.tokenHashPrefix);
      const occurrence = counts.get(prefix) || 0;
      counts.set(prefix, occurrence + 1);
      const key = `${prefix}#${occurrence}`;
      seen.add(key);
      const row = rowFor(key);
      row.current = raw;
      row.ctx = ctx;
      row.grainId = grainId;
      const rawLabel =
        raw.label === null || raw.label === undefined
          ? ""
          : String(raw.label);
      const label =
        rawLabel !== "" ? rawLabel : t("capabilities.unlabeled");
      const source = raw.providerGrainId
        ? String(raw.providerGrainId)
        : t("capabilities.no_value");
      const when =
        formatUnixDate(raw.created) || t("capabilities.no_value");
      setText(row.labelCell, label);
      setText(row.kindCell, capabilityKindText(raw.kind, t));
      setText(row.sourceCell, source);
      setText(row.dateCell, when);
      setText(row.button, t("capabilities.revoke"));
      setAttr(
        row.button,
        "aria-label",
        t("capabilities.revoke_aria", label)
      );
      nodes.push(row.tr);
    }
    for (const key of Array.from(rows.keys())) {
      if (!seen.has(key)) {
        rows.delete(key);
      }
    }
    return nodes;
  }

  return { update };
}

function buildSavedSection(nodes, t, empty) {
  const section = el("section", { class: "grain-settings__section" });
  section.appendChild(el("h3", null, t("capabilities.saved")));
  if (empty) {
    section.appendChild(
      el(
        "p",
        { class: "grain-settings__empty" },
        t("capabilities.saved_empty")
      )
    );
    return section;
  }
  const table = el("table", { class: "capabilities-table" }, [
    el(
      "thead",
      null,
      el("tr", null, [
        el("th", { scope: "col" }, t("capabilities.label")),
        el("th", { scope: "col" }, t("capabilities.type")),
        el("th", { scope: "col" }, t("capabilities.source")),
        el("th", { scope: "col" }, t("capabilities.saved_at")),
        el("th", { scope: "col" }, t("capabilities.actions")),
      ])
    ),
    el("tbody", null, nodes),
  ]);
  section.appendChild(
    el("div", { class: "grain-settings__table-scroll" }, table)
  );
  return section;
}

function buildRevokeModal(confirm, grainId, t, dispatch) {
  const rawLabel =
    confirm && confirm.label ? String(confirm.label) : "";
  const label =
    rawLabel !== "" ? rawLabel : t("capabilities.unlabeled");
  const content = el("div", { class: "capabilities-revoke-dialog" }, [
    el("p", null, t("capabilities.revoke_confirm", label)),
    el(
      "p",
      { class: "capabilities-revoke-dialog__note" },
      t("capabilities.revoke_confirm_note")
    ),
    el("div", { class: "capabilities-revoke-dialog__actions" }, [
      el(
        "button",
        {
          type: "button",
          class: "capabilities-revoke-cancel",
          onclick: () => dispatch({ type: "CancelRevokeCapability" }),
        },
        t("common.cancel")
      ),
      el(
        "button",
        {
          type: "button",
          class: "capabilities-revoke-confirm",
          onclick: () =>
            dispatch({ type: "ConfirmRevokeCapability", id: grainId }),
        },
        t("capabilities.revoke")
      ),
    ]),
  ]);
  const closeBtn = closeButton(t("common.cancel"), () =>
    dispatch({ type: "CancelRevokeCapability" })
  );
  return el(
    "div",
    {
      class: "modal-dialog",
      role: "dialog",
      "aria-modal": "true",
      "aria-label": t("capabilities.revoke_title"),
    },
    [
      el("div", { class: "modal-dialog__popup", tabindex: "-1" }, [
        el("div", { class: "modal-dialog__content" }, content),
        el("div", { class: "modal-dialog__close" }, closeBtn),
      ]),
    ]
  );
}

export function createGrainSettingsView() {
  const root = el("div", { class: "grain-settings" });
  const heading = el("h2");
  const savedRows = createSavedRowCache();
  let modalKey = "";
  let modalNode = null;

  function update(st, ctx) {
    const t = ctx.t;
    const dispatch = ctx.dispatch;
    const gs = (st && st.grainSettings) || {};
    const grainId = gs.grainId || (st && st.focusedGrain) || "";
    const grain =
      grainId && st && st.grains ? st.grains[grainId] : null;
    const title =
      grain && grain.title ? String(grain.title) : String(grainId);
    setText(heading, t("grain.settings_title", title));

    const kids = [heading];
    if (gs.error) {
      kids.push(
        el(
          "p",
          { class: "grain-settings__error", role: "alert" },
          String(gs.error)
        )
      );
    }
    kids.push(buildMailboxSection(gs.mailbox, grainId, t, dispatch));
    kids.push(buildStandbySection(gs.standby, grainId, t, dispatch));
    if (!gs.loaded) {
      kids.push(t("common.loading"));
    } else if (!gs.loadFailed) {
      kids.push(buildOfferedSection(gs.offered, t));
      const savedNodes = savedRows.update(gs.saved, grainId, ctx);
      const empty = !Array.isArray(gs.saved) || gs.saved.length === 0;
      kids.push(buildSavedSection(savedNodes, t, empty));
    }
    if (gs.confirm) {
      const key = `${grainId}:${gs.confirm.prefix || ""}:${
        gs.confirm.label || ""
      }`;
      if (!modalNode || modalKey !== key) {
        modalNode = buildRevokeModal(gs.confirm, grainId, t, dispatch);
        modalKey = key;
      }
      kids.push(modalNode);
    } else {
      modalNode = null;
      modalKey = "";
    }
    replaceChildren(root, kids);
  }

  return { node: root, update };
}

const grainSettingsViews = new WeakMap();

registerRoute("grain-settings", function renderGrainSettings(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? grainSettingsViews.get(doc) : null;
  if (!view) {
    view = createGrainSettingsView();
    if (doc) {
      grainSettingsViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});
