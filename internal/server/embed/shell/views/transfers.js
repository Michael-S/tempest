// Grain transfers page (M17-09).
//
// One page for outgoing authorizations (pick owned live grains, create a
// token shown once with copy buttons, cancel), incoming pulls (paste source
// URL + token, preview the remote list, select grains, confirm, per-grain
// progress and retry/cancel) and the incoming/outgoing history. Per-grain
// progress comes from the server's status rows; the shell polls only while a
// transfer still has work. Dynamic values are assigned with textContent/el,
// never innerHTML.

import {
  el,
  replaceChildren,
  setAttr,
  setHidden,
  setText,
  syncChildren,
} from "../dom.js";
import { pad2 } from "./format.js";
import { copyTextToClipboard } from "./grain_panels.js";
import {
  cancelTransfer,
  confirmTransferIncoming,
  createOutgoingTransfer,
  dispatch,
  hasUserSession,
  loadTransfersPage,
  previewTransferIncoming,
  registerMessage,
  registerRoute,
  resetTransfers,
  retryTransfer,
  state,
  transferIsActive,
} from "../state.js";

const RFC3339_RE =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;

// transferDisplayTime renders an RFC3339 timestamp as "YYYY-MM-DD HH:MM UTC";
// anything else is shown as-is.
export function transferDisplayTime(value, t) {
  const s = value === null || value === undefined ? "" : String(value);
  if (s === "") {
    return t("transfers.never");
  }
  if (RFC3339_RE.test(s)) {
    const d = new Date(s);
    if (!Number.isNaN(d.getTime())) {
      return (
        `${String(d.getUTCFullYear()).padStart(4, "0")}-${pad2(d.getUTCMonth() + 1)}-` +
        `${pad2(d.getUTCDate())} ${pad2(d.getUTCHours())}:` +
        `${pad2(d.getUTCMinutes())} UTC`
      );
    }
  }
  return s;
}

function transferStatusText(t, status) {
  switch (status) {
    case "active":
      return t("transfers.status_active");
    case "pending":
      return t("transfers.status_pending");
    case "running":
      return t("transfers.status_running");
    case "completed":
      return t("transfers.status_completed");
    case "failed":
      return t("transfers.status_failed");
    case "cancelled":
      return t("transfers.status_cancelled");
    case "expired":
      return t("transfers.status_expired");
    default:
      return t("transfers.status_unknown");
  }
}

function transferGrainStatusText(t, status) {
  switch (status) {
    case "available":
      return t("transfers.grain_status_available");
    case "pending":
      return t("transfers.grain_status_pending");
    case "downloading":
      return t("transfers.grain_status_downloading");
    case "restoring":
      return t("transfers.grain_status_restoring");
    case "done":
      return t("transfers.grain_status_done");
    case "failed":
      return t("transfers.grain_status_failed");
    case "cancelled":
      return t("transfers.grain_status_cancelled");
    default:
      return t("transfers.status_unknown");
  }
}

function transferDirectionText(t, direction) {
  return direction === "outgoing"
    ? t("transfers.direction_outgoing")
    : t("transfers.direction_incoming");
}

function peerHost(raw) {
  const s = String(raw ?? "");
  if (s === "") {
    return "";
  }
  try {
    const u = new URL(s);
    return u.host || s;
  } catch {
    return s;
  }
}

function transferHeading(tr) {
  const first = Array.isArray(tr.grains) && tr.grains[0] ? tr.grains[0] : null;
  const title = first ? String(first.title ?? "") || String(first.grainId ?? "") : "";
  return title !== "" ? title : tr.id;
}

function createTransferItem(tr, st, t) {
  const kids = [];
  const heading = el("h4", { class: "transfers__item-title" }, [
    transferDirectionText(t, tr.direction),
    " · ",
    el("span", { class: "transfers__status" }, transferStatusText(t, tr.status)),
  ]);
  kids.push(heading);

  const metaParts = [];
  if (tr.direction === "outgoing") {
    if (tr.destination !== "") {
      metaParts.push(t("transfers.destination_to", peerHost(tr.destination)));
    } else {
      metaParts.push(t("transfers.destination_any"));
    }
    metaParts.push(t("transfers.expires_at", transferDisplayTime(tr.expiresAt, t)));
  } else if (tr.source !== "") {
    metaParts.push(t("transfers.source_from", peerHost(tr.source)));
  }
  metaParts.push(t("transfers.created_at", transferDisplayTime(tr.createdAt, t)));
  kids.push(el("p", { class: "transfers__meta" }, metaParts.join(" · ")));

  if (tr.error !== "") {
    kids.push(
      el(
        "p",
        { class: "transfers__item-error", role: "alert" },
        t("transfers.error_label", tr.error)
      )
    );
  }

  if (Array.isArray(tr.grains) && tr.grains.length > 0) {
    const grainItems = tr.grains.map((g) => {
      const title = String(g.title ?? "") || String(g.grainId ?? "");
      const grainKids = [
        el("span", { class: "transfers__grain-title" }, title),
        " — ",
        el(
          "span",
          { class: "transfers__grain-status" },
          transferGrainStatusText(t, g.status)
        ),
      ];
      if (g.reason !== "") {
        grainKids.push(
          el(
            "span",
            { class: "transfers__grain-reason" },
            " · " + t("transfers.grain_failed", g.reason)
          )
        );
      }
      if (tr.direction === "incoming" && g.status === "failed") {
        const retry = el(
          "button",
          {
            type: "button",
            class: "transfers__retry",
            "aria-label": t("transfers.retry_label", title),
          },
          t("transfers.retry_button")
        );
        retry.addEventListener("click", () => {
          void retryTransfer(tr.id, g.grainId);
        });
        grainKids.push(" ", retry);
      }
      return el("li", { class: "transfers__grain" }, grainKids);
    });
    kids.push(el("ul", { class: "transfers__grains" }, grainItems));
  }

  if (transferIsActive(tr)) {
    const cancel = el(
      "button",
      {
        type: "button",
        class: "transfers__cancel",
        "aria-label": t("transfers.cancel_aria", transferHeading(tr)),
      },
      t("transfers.cancel_button")
    );
    cancel.addEventListener("click", () => {
      void cancelTransfer(tr.direction, tr.id);
    });
    kids.push(cancel);
  }
  return el("li", { class: "transfers__item" }, kids);
}

function createTransfersView() {
  const doc = globalThis.document;
  const root = el("div", { class: "transfers" });
  const header = el("h2");
  const explain = el("p", { class: "transfers__explain" });
  const disabledNotice = el("p", { class: "transfers__disabled", role: "status" });
  const visitorText = doc.createTextNode("");

  // Outgoing section.
  const outgoingTitle = el("h3", { id: "transfers-outgoing-title" });
  const outgoingHelp = el("p", { class: "transfers__help" });
  const shownBox = el("div", { class: "transfers__shown" });
  const shownTitle = el("h4");
  const onceNote = el("p", { class: "transfers__once" });
  const copyStatus = el("p", { class: "transfers__copy-status", role: "status" });
  const tokenLabel = el("strong");
  const tokenCode = el("code", { class: "transfers__token", role: "status" });
  const listUrlLabel = el("strong");
  const listUrlCode = el("code", { class: "transfers__url" });
  const backupUrlLabel = el("strong");
  const backupUrlCode = el("code", { class: "transfers__url" });
  const shownExpiry = el("p", { class: "transfers__expiry" });
  const copyTokenButton = el("button", {
    type: "button",
    class: "transfers__copy-token",
  });
  copyTokenButton.addEventListener("click", () => {
    const shown = state.transferShown;
    const ok = copyTextToClipboard(shown ? shown.token : "");
    setText(
      copyStatus,
      currentT(ok ? "transfers.copied" : "transfers.copy_failed")
    );
  });
  const copyUrlButton = el("button", {
    type: "button",
    class: "transfers__copy-url",
  });
  copyUrlButton.addEventListener("click", () => {
    const shown = state.transferShown;
    const value = shown
      ? shown.destination !== ""
        ? shown.destination
        : shown.listUrl
      : "";
    const ok = copyTextToClipboard(value);
    setText(
      copyStatus,
      currentT(ok ? "transfers.copied" : "transfers.copy_failed")
    );
  });
  const dismissButton = el("button", {
    type: "button",
    class: "transfers__dismiss",
  });
  dismissButton.addEventListener("click", () => {
    dispatch({ type: "DismissTransferShown" });
  });
  syncChildren(shownBox, [
    shownTitle,
    onceNote,
    el("p", null, [tokenLabel, " ", tokenCode]),
    el("p", null, [listUrlLabel, " ", listUrlCode]),
    el("p", null, [backupUrlLabel, " ", backupUrlCode]),
    shownExpiry,
    el("p", null, [copyTokenButton, " ", copyUrlButton, " ", dismissButton]),
    copyStatus,
  ]);

  const outgoingForm = el("div", { class: "transfers__outgoing-form" });
  const destinationLabel = el("label", { for: "transfers-destination" });
  const destinationInput = el("input", {
    id: "transfers-destination",
    name: "destination",
    type: "text",
    autocomplete: "off",
  });
  destinationInput.addEventListener("input", () => {
    dispatch({
      type: "EditTransferDestination",
      value: destinationInput.value || "",
    });
  });
  const destinationField = el("p", null, [destinationLabel, " ", destinationInput]);

  const grainsLabel = el("strong");
  const grainsEmpty = el("p", { class: "transfers__no-grains" });
  const grainsList = el("div", { class: "transfers__owned-grains" });
  const selectAllButton = el("button", {
    type: "button",
    class: "transfers__select-all",
  });
  selectAllButton.addEventListener("click", () => {
    dispatch({ type: "SelectAllTransferGrains" });
  });
  const clearSelectionButton = el("button", {
    type: "button",
    class: "transfers__clear-selection",
  });
  clearSelectionButton.addEventListener("click", () => {
    dispatch({ type: "ClearTransferGrains" });
  });
  const allGrainsHint = el("p", { class: "transfers__hint" });
  const createButton = el("button", {
    type: "button",
    class: "transfers__create",
  });
  createButton.addEventListener("click", () => {
    void createOutgoingTransfer();
  });
  syncChildren(outgoingForm, [
    destinationField,
    el("p", null, [grainsLabel]),
    grainsEmpty,
    grainsList,
    el("p", null, [selectAllButton, " ", clearSelectionButton]),
    allGrainsHint,
    el("p", null, [createButton]),
  ]);

  const outgoingSection = el(
    "section",
    { class: "transfers__outgoing", "aria-labelledby": "transfers-outgoing-title" },
    [outgoingTitle, outgoingHelp, shownBox, outgoingForm]
  );

  // Incoming section.
  const incomingTitle = el("h3", { id: "transfers-incoming-title" });
  const incomingHelp = el("p", { class: "transfers__help" });
  const incomingOffline = el("p", { class: "transfers__offline", role: "status" });
  const incomingErrorNode = el("p", { class: "transfers__incoming-error", role: "alert" });
  const incomingForm = el("div", { class: "transfers__incoming-form" });
  const sourceLabel = el("label", { for: "transfers-source" });
  const sourceInput = el("input", {
    id: "transfers-source",
    name: "source",
    type: "text",
    autocomplete: "off",
  });
  sourceInput.addEventListener("input", () => {
    dispatch({
      type: "EditTransferIncomingSource",
      value: sourceInput.value || "",
    });
  });
  const tokenInputLabel = el("label", { for: "transfers-token" });
  const tokenInput = el("input", {
    id: "transfers-token",
    name: "token",
    type: "text",
    autocomplete: "off",
    spellcheck: "false",
  });
  tokenInput.addEventListener("input", () => {
    dispatch({
      type: "EditTransferIncomingToken",
      value: tokenInput.value || "",
    });
  });
  const previewButton = el("button", {
    type: "button",
    class: "transfers__preview",
  });
  previewButton.addEventListener("click", () => {
    void previewTransferIncoming();
  });
  syncChildren(incomingForm, [
    el("p", null, [sourceLabel, " ", sourceInput]),
    el("p", null, [tokenInputLabel, " ", tokenInput]),
    el("p", null, [previewButton]),
  ]);

  const previewBox = el("div", { class: "transfers__preview-box" });
  const previewTitle = el("h4");
  const previewHelp = el("p");
  const previewEmpty = el("p", { class: "transfers__preview-empty" });
  const previewList = el("div", { class: "transfers__preview-grains" });
  const confirmDestination = el("p", { class: "transfers__confirm-destination" });
  const confirmButton = el("button", {
    type: "button",
    class: "transfers__confirm",
  });
  confirmButton.addEventListener("click", () => {
    void confirmTransferIncoming();
  });
  const backButton = el("button", {
    type: "button",
    class: "transfers__back",
  });
  backButton.addEventListener("click", () => {
    dispatch({ type: "TransferIncomingBack" });
  });
  syncChildren(previewBox, [
    previewTitle,
    previewHelp,
    previewList,
    previewEmpty,
    confirmDestination,
    el("p", null, [confirmButton, " ", backButton]),
  ]);

  const incomingSection = el(
    "section",
    { class: "transfers__incoming", "aria-labelledby": "transfers-incoming-title" },
    [incomingTitle, incomingHelp, incomingOffline, incomingErrorNode, incomingForm, previewBox]
  );

  // History section.
  const historyTitle = el("h3", { id: "transfers-history-title" });
  const progressText = el("p", {
    class: "transfers__progress",
    role: "status",
    "aria-live": "polite",
  });
  const loadingText = el("p", { role: "status" });
  const emptyText = el("p", { class: "transfers__empty" });
  const historyList = el("ul", { class: "transfers__list" });
  const historySection = el(
    "section",
    { class: "transfers__history", "aria-labelledby": "transfers-history-title" },
    [historyTitle, progressText, loadingText, emptyText, historyList]
  );

  function update(st, ctx) {
    const t = ctx.t;
    setText(header, t("nav.transfers"));
    if (!hasUserSession(st)) {
      setText(visitorText, t("transfers.visitor_notice"));
      syncChildren(root, [header, visitorText]);
      return;
    }

    const policy = st.transfersPolicy || { enabled: true, offline: false };
    const enabled = policy.enabled !== false;
    const offline = !!policy.offline;

    setText(explain, t("transfers.explain"));
    setText(disabledNotice, t("transfers.disabled_notice"));
    setHidden(disabledNotice, enabled);

    // Outgoing.
    setText(outgoingTitle, t("transfers.outgoing_title"));
    setText(outgoingHelp, t("transfers.outgoing_help"));
    setHidden(outgoingForm, !enabled);
    const shown =
      st.transferShown && typeof st.transferShown === "object"
        ? st.transferShown
        : null;
    setHidden(shownBox, !shown);
    if (shown) {
      setText(shownTitle, t("transfers.token_title"));
      setText(onceNote, t("transfers.token_once_note"));
      setText(tokenLabel, t("transfers.token_label"));
      setText(tokenCode, String(shown.token ?? ""));
      setText(listUrlLabel, t("transfers.list_url_label"));
      setText(listUrlCode, String(shown.listUrl ?? ""));
      setText(backupUrlLabel, t("transfers.backup_url_label"));
      setText(backupUrlCode, String(shown.backupUrl ?? ""));
      setText(
        shownExpiry,
        t("transfers.expires_at", transferDisplayTime(shown.expiresAt, t))
      );
      setText(copyTokenButton, t("transfers.copy_token"));
      setText(copyUrlButton, t("transfers.copy_url"));
      setText(dismissButton, t("transfers.token_dismiss"));
    } else {
      // Never leave a token or its URLs in the DOM after the once-only box is
      // dismissed or replaced.
      setText(tokenCode, "");
      setText(listUrlCode, "");
      setText(backupUrlCode, "");
      setText(shownExpiry, "");
      setText(copyStatus, "");
    }
    setText(destinationLabel, t("transfers.destination_label"));
    setAttr(destinationInput, "placeholder", t("transfers.destination_placeholder"));
    const destination = String(st.transferDestination ?? "");
    if (destinationInput.value !== destination) {
      destinationInput.value = destination;
    }
    setText(grainsLabel, t("transfers.owned_grains_label"));
    const owned = Array.isArray(st.transferOwnedGrains)
      ? st.transferOwnedGrains
      : [];
    setHidden(grainsEmpty, owned.length !== 0);
    setText(grainsEmpty, t("transfers.owned_grains_empty"));
    const selectedMap = st.transferSelectedGrains || {};
    replaceChildren(
      grainsList,
      owned.map((g) => {
        const id = String(g.id ?? "");
        const title = String(g.title ?? "") || id;
        const box = el("input", {
          type: "checkbox",
          class: "transfers__owned-grain",
          name: "grainIds",
          value: id,
        });
        box.checked = !!selectedMap[id];
        box.addEventListener("change", () => {
          dispatch({ type: "ToggleTransferGrain", grainId: id });
        });
        return el("label", { class: "transfers__owned-grain-row" }, [
          box,
          " " + title,
        ]);
      })
    );
    setText(selectAllButton, t("transfers.select_all"));
    setText(clearSelectionButton, t("transfers.clear_selection"));
    setText(allGrainsHint, t("transfers.all_grains_hint"));
    setText(
      createButton,
      st.transferOutgoingBusy ? t("transfers.creating") : t("transfers.create_button")
    );
    setAttr(createButton, "disabled", !enabled || !!st.transferOutgoingBusy);

    // Incoming.
    setText(incomingTitle, t("transfers.incoming_title"));
    setText(incomingHelp, t("transfers.incoming_help"));
    setHidden(incomingOffline, !(enabled && offline));
    setText(incomingOffline, t("transfers.incoming_offline"));
    const incomingAllowed = enabled && !offline;
    const preview = Array.isArray(st.transferIncomingPreview)
      ? st.transferIncomingPreview
      : [];
    const previewed = !!st.transferIncomingPreviewed;
    setHidden(incomingForm, !incomingAllowed || previewed);
    setHidden(previewBox, !incomingAllowed || !previewed);
    const incomingError = String(st.transferIncomingError ?? "");
    setText(incomingErrorNode, incomingError);
    setHidden(incomingErrorNode, incomingError === "");

    setText(sourceLabel, t("transfers.source_label"));
    setAttr(sourceInput, "placeholder", t("transfers.source_placeholder"));
    const source = String(st.transferIncomingSource ?? "");
    if (sourceInput.value !== source) {
      sourceInput.value = source;
    }
    setText(tokenInputLabel, t("transfers.token_input_label"));
    const token = String(st.transferIncomingToken ?? "");
    if (tokenInput.value !== token) {
      tokenInput.value = token;
    }
    setText(
      previewButton,
      st.transferIncomingBusy
        ? t("transfers.previewing")
        : t("transfers.preview_button")
    );
    setAttr(
      previewButton,
      "disabled",
      !incomingAllowed || !!st.transferIncomingBusy
    );

    if (previewed) {
      setText(previewTitle, t("transfers.preview_title"));
      setText(previewHelp, t("transfers.preview_help"));
      const selectedIncoming = st.transferIncomingSelected || {};
      replaceChildren(
        previewList,
        preview.map((g) => {
          const id = String(g.id ?? "");
          const title = String(g.title ?? "") || id;
          const box = el("input", {
            type: "checkbox",
            class: "transfers__preview-grain",
            name: "previewGrains",
            value: id,
          });
          box.checked = !!selectedIncoming[id];
          box.addEventListener("change", () => {
            dispatch({ type: "ToggleTransferIncomingGrain", grainId: id });
          });
          return el("label", { class: "transfers__preview-grain-row" }, [
            box,
            " " + title,
          ]);
        })
      );
      setText(previewEmpty, t("transfers.preview_empty"));
      setText(confirmDestination, t("transfers.confirm_destination"));
      setText(confirmButton, t("transfers.confirm_button"));
      setText(backButton, t("transfers.back_button"));
      setAttr(confirmButton, "disabled", !!st.transferIncomingBusy);
      setAttr(backButton, "disabled", !!st.transferIncomingBusy);
    }
    setHidden(confirmButton, !previewed || preview.length === 0);
    setHidden(backButton, !previewed);
    setHidden(previewEmpty, !previewed || preview.length !== 0);
    setHidden(previewList, !previewed || preview.length === 0);
    setHidden(confirmDestination, !previewed || preview.length === 0);

    // History.
    setText(historyTitle, t("transfers.history_title"));
    const transfers = Array.isArray(st.transfers) ? st.transfers : [];
    const activeCount = transfers.filter(transferIsActive).length;
    setText(
      progressText,
      activeCount > 0
        ? t("transfers.progress_summary", activeCount)
        : t("transfers.progress_idle")
    );
    if (!st.transfersLoaded) {
      setText(loadingText, t("common.loading"));
      setHidden(loadingText, false);
      setHidden(emptyText, true);
      setHidden(historyList, true);
    } else {
      setHidden(loadingText, true);
      if (transfers.length === 0) {
        setText(emptyText, t("transfers.history_empty"));
        setHidden(emptyText, false);
        setHidden(historyList, true);
      } else {
        setHidden(emptyText, true);
        replaceChildren(
          historyList,
          transfers.map((tr) => createTransferItem(tr, st, t))
        );
        setHidden(historyList, false);
      }
    }

    syncChildren(root, [
      header,
      explain,
      disabledNotice,
      outgoingSection,
      incomingSection,
      historySection,
    ]);
  }

  // incomingErrorNode aliases the inline error node so update can toggle it.
  return { node: root, update };
}

// currentT translates with the live catalog; it is named for the i18n scanner
// so the copy-status keys are extracted even though they are used in listeners.
function currentT(key, ...args) {
  return state.l10n && typeof state.l10n.t === "function"
    ? state.l10n.t(key, ...args)
    : key;
}

const transferViews = new WeakMap();

registerRoute("transfers", function renderTransfers(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? transferViews.get(doc) : null;
  if (!view) {
    view = createTransfersView();
    if (doc) {
      transferViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});

function maybeLoadTransfers(st) {
  if (!st.session) {
    return;
  }
  const name = st.focus && st.focus.name;
  if (name !== "transfers") {
    return;
  }
  if (st.session.hasUser) {
    void loadTransfersPage();
  } else {
    resetTransfers(st);
  }
}

registerMessage("Navigate", (st) => {
  maybeLoadTransfers(st);
});

registerMessage("BootstrapLoaded", (st) => {
  maybeLoadTransfers(st);
});
