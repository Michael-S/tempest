// Share dialog and shared-links page (M12-12).
//
// The DOM shape, class names and text keys mirror the wasm shell's
// view_dialogs.go (viewShareGrainDialog/viewShareForm/viewSharePeople/
// viewShareLink) and view_sharing.go (viewSharedLinks). Dynamic values (grain
// titles, app permission labels, grant names, notes, links) are assigned with
// textContent/el, never innerHTML. Importing this module registers the
// share-grain and sharing routes.

import {
  closeButton,
  confirmMessage,
  el,
  isChecked,
  replaceChildren,
  setAttr,
  setText,
  syncChildren,
} from "../dom.js";
import { registerRoute } from "../state.js";
import { formatUnixDate } from "./format.js";
import { copyTextToClipboard } from "./grain_panels.js";
import {
  MAX_SHARE_NOTE_LEN,
  SHARE_ROLE_CUSTOM,
  SHARE_ROLE_FULL_ACCESS,
  anyChecked,
  describeGrant,
  grantLabel,
  matchLabel,
  permissionLabel,
  roleLabel,
  sharePermissionSummary,
} from "./sharing_format.js";



const EXPIRY_OPTIONS = [
  [0],
  [24 * 60 * 60],
  [7 * 24 * 60 * 60],
  [30 * 24 * 60 * 60],
];

function expiryOptionLabel(t, seconds) {
  switch (seconds) {
    case 0:
      return t("share.expiry_never");
    case 24 * 60 * 60:
      return t("share.expiry_1day");
    case 7 * 24 * 60 * 60:
      return t("share.expiry_7days");
    default:
      return t("share.expiry_30days");
  }
}

function createPeopleSection() {
  const node = el("div", { class: "share-people" });
  const heading = el("h3", { class: "share-people__heading" });
  const loading = el("p", { class: "share-people__loading", role: "status" });
  const empty = el("p", { class: "share-people__empty" });
  const list = el("ul", { class: "share-people__list" });
  const addInput = el("input", { id: "share-add-person", name: "share-add-person" });
  const matchesBox = el("div", { class: "share-people__matches" });
  let listSig = null;
  let matchesSig = null;
  let ctxRef = null;
  let grainId = "";

  addInput.addEventListener("input", () => {
    if (ctxRef && typeof ctxRef.dispatch === "function") {
      ctxRef.dispatch({ type: "EditGrantQuery", query: addInput.value || "" });
    }
  });

  function update(t, dialog, grain, id, ctx) {
    ctxRef = ctx;
    grainId = String(id);
    setText(heading, t("share.people"));
    setText(loading, t("common.loading"));
    setText(empty, t("share.no_people"));
    setAttr(addInput, "placeholder", t("share.add_placeholder"));
    setAttr(addInput, "aria-label", t("share.add_label"));
    const query =
      dialog.addQuery === null || dialog.addQuery === undefined
        ? ""
        : String(dialog.addQuery);
    if (addInput.value !== query) {
      addInput.value = query;
    }

    const grants = Array.isArray(dialog.grants) ? dialog.grants : [];
    let statusNode;
    if (!dialog.grantsLoaded) {
      statusNode = loading;
    } else if (grants.length === 0) {
      statusNode = empty;
    } else {
      const rows = grants.map((grant) => {
        const g = grant || {};
        return {
          accountId:
            g.accountId === null || g.accountId === undefined
              ? ""
              : String(g.accountId),
          label: grantLabel(g),
          perms: describeGrant(t, grain, g.permissions),
        };
      });
      const sig = JSON.stringify([grainId, rows, t("common.remove")]);
      if (sig !== listSig) {
        listSig = sig;
        replaceChildren(
          list,
          rows.map((row) => {
            const remove = el(
              "button",
              {
                type: "button",
                class: "share-people__remove",
                "aria-label": t("share.remove_label", row.label),
              },
              t("common.remove")
            );
            remove.addEventListener("click", () => {
              const c = ctxRef;
              if (c && typeof c.dispatch === "function") {
                c.dispatch({
                  type: "RemoveGrant",
                  id: grainId,
                  accountId: row.accountId,
                });
              }
            });
            return el("li", { class: "share-people__row" }, [
              el("span", { class: "share-people__name" }, row.label),
              el("span", { class: "share-people__perms" }, row.perms),
              remove,
            ]);
          })
        );
      }
      statusNode = list;
    }

    const matches = Array.isArray(dialog.addMatches) ? dialog.addMatches : [];
    const kids = [heading, statusNode, addInput];
    if (matches.length > 0) {
      const entries = matches.map((match) => ({
        id:
          match && match.id !== null && match.id !== undefined
            ? String(match.id)
            : "",
        label: matchLabel(match),
      }));
      const sig = JSON.stringify(entries);
      if (sig !== matchesSig) {
        matchesSig = sig;
        replaceChildren(
          matchesBox,
          entries.map((entry) => {
            const button = el(
              "button",
              { type: "button", class: "share-people__match" },
              entry.label
            );
            button.addEventListener("click", () => {
              const c = ctxRef;
              if (c && typeof c.dispatch === "function") {
                c.dispatch({
                  type: "AddGrant",
                  id: grainId,
                  accountId: entry.id,
                });
              }
            });
            return button;
          })
        );
      }
      kids.push(matchesBox);
    } else {
      matchesSig = null;
    }
    syncChildren(node, kids);
  }

  return { node, update };
}

function createShareForm() {
  const root = el("div", { class: "share-dialog" });
  const heading = el("h2");
  const noPermissions = el("p", { class: "share-dialog__no-permissions" });

  const roleLabelNode = el("label", { for: "share-role" });
  const roleSelect = el("select", { id: "share-role", name: "share-role" });
  const roleSection = el("div", { class: "share-role" }, [
    roleLabelNode,
    roleSelect,
  ]);
  let rolesSig = null;

  const permissionsList = el("ul", { class: "share-permissions" });
  let permissionsSig = null;
  let permissionRows = [];

  const people = createPeopleSection();

  const noteLabel = el("label", { for: "share-note" });
  const noteInput = el("input", { id: "share-note", name: "share-note" });
  const noteSection = el("div", { class: "share-note" }, [
    noteLabel,
    noteInput,
  ]);

  const expiryLabel = el("label", { for: "share-expiry" });
  const expirySelect = el("select", { id: "share-expiry", name: "share-expiry" });
  const expiryNodes = EXPIRY_OPTIONS.map(([seconds]) =>
    el("option", { value: String(seconds) })
  );
  for (const option of expiryNodes) {
    expirySelect.appendChild(option);
  }
  const expirySection = el("div", { class: "share-expiry" }, [
    expiryLabel,
    expirySelect,
  ]);

  const createButton = el("button", { type: "button", class: "share-create" });
  const scopeNote = el("p", { class: "share-view-scope-note", role: "note" });

  const form = {
    node: root,
    grainId: "",
    scopeText: "",
    ctx: null,
    update(st, dialog, grain, id, ctx) {
      form.grainId = String(id);
      form.ctx = ctx;
      const t = ctx.t;
      const title = grain && grain.title ? String(grain.title) : String(id);
      setText(heading, t("share.title", title));

      const viewInfo = (grain && grain.viewInfo) || {};
      const permissions = Array.isArray(viewInfo.permissions)
        ? viewInfo.permissions
        : [];
      const roles = Array.isArray(viewInfo.roles) ? viewInfo.roles : [];
      const checked = Array.isArray(dialog.checked) ? dialog.checked : [];
      const role =
        typeof dialog.role === "number" ? dialog.role : SHARE_ROLE_FULL_ACCESS;

      // Role dropdown: Full access is always offered; Custom only while the
      // checkboxes no longer match a role; obsolete roles are skipped.
      const roleDefs = [
        { value: SHARE_ROLE_FULL_ACCESS, label: t("share.role_full") },
      ];
      if (role === SHARE_ROLE_CUSTOM) {
        roleDefs.push({
          value: SHARE_ROLE_CUSTOM,
          label: t("share.role_custom"),
        });
      }
      for (let i = 0; i < roles.length; i++) {
        const def = roles[i] || {};
        if (def.obsolete) {
          continue;
        }
        roleDefs.push({ value: i, label: roleLabel(t, def, i) });
      }
      const roleSig = JSON.stringify(roleDefs.map((d) => [d.value, d.label]));
      if (roleSig !== rolesSig) {
        rolesSig = roleSig;
        replaceChildren(
          roleSelect,
          roleDefs.map((d) => el("option", { value: String(d.value) }, d.label))
        );
      }
      setText(roleLabelNode, t("share.role"));
      for (const option of roleSelect.children) {
        const value = parseInt(option.getAttribute("value"), 10);
        setAttr(option, "selected", value === role);
      }
      if (roleSelect.value !== String(role)) {
        roleSelect.value = String(role);
      }

      // Permission checkboxes: obsolete permissions are hidden but their bits
      // stay in dialog.checked, so later permissions keep their indexes.
      const visible = [];
      for (let i = 0; i < permissions.length; i++) {
        const def = permissions[i] || {};
        if (def.obsolete) {
          continue;
        }
        visible.push({
          index: i,
          label: permissionLabel(t, def, i),
          description:
            def.description === null || def.description === undefined
              ? ""
              : String(def.description),
        });
      }
      const permsSig = JSON.stringify(
        visible.map((v) => [v.index, v.label, v.description])
      );
      if (permsSig !== permissionsSig) {
        permissionsSig = permsSig;
        permissionRows = visible.map((v) => {
          const input = el("input", {
            type: "checkbox",
            name: "share-permission-" + v.index,
            value: "on",
          });
          const labelNode = el("label", { class: "share-permission" }, [
            input,
            v.label,
          ]);
          setAttr(labelNode, "title", v.description !== "" ? v.description : false);
          input.addEventListener("change", () => {
            const c = form.ctx;
            if (c && typeof c.dispatch === "function") {
              c.dispatch({
                type: "EditSharePermission",
                index: v.index,
                checked: isChecked(input),
              });
            }
          });
          return { li: el("li", null, labelNode), input, index: v.index };
        });
        replaceChildren(
          permissionsList,
          permissionRows.map((row) => row.li)
        );
      }
      setText(noPermissions, t("share.no_permissions_full"));
      for (const row of permissionRows) {
        const on = row.index < checked.length && !!checked[row.index];
        row.input.checked = on;
        setAttr(row.input, "checked", on);
      }

      people.update(t, dialog, grain, id, ctx);

      setText(noteLabel, t("share.note"));
      setAttr(noteInput, "maxlength", String(MAX_SHARE_NOTE_LEN));
      setAttr(noteInput, "placeholder", t("share.note_placeholder"));
      const note =
        dialog.note === null || dialog.note === undefined
          ? ""
          : String(dialog.note);
      if (noteInput.value !== note) {
        noteInput.value = note;
      }

      setText(expiryLabel, t("share.link_expires"));
      const expiry = Number(dialog.expiry) || 0;
      for (let i = 0; i < expiryNodes.length; i++) {
        const option = expiryNodes[i];
        const [seconds] = EXPIRY_OPTIONS[i];
        setText(option, expiryOptionLabel(t, seconds));
        setAttr(option, "selected", seconds === expiry);
      }
      if (expirySelect.value !== String(expiry)) {
        expirySelect.value = String(expiry);
      }

      setText(createButton, t("share.create_link"));
      const disabled = permissions.length > 0 && !anyChecked(checked);
      setAttr(createButton, "disabled", disabled ? true : false);

      const kids = [heading];
      if (form.scopeText !== "") {
        setText(scopeNote, form.scopeText);
        kids.push(scopeNote);
      }
      if (permissions.length === 0) {
        kids.push(noPermissions);
      } else {
        kids.push(roleSection, permissionsList);
      }
      kids.push(people.node, noteSection, expirySection, createButton);
      syncChildren(root, kids);
    },
  };

  roleSelect.addEventListener("change", () => {
    const value = parseInt(String(roleSelect.value ?? ""), 10);
    if (Number.isNaN(value)) {
      return;
    }
    const c = form.ctx;
    if (c && typeof c.dispatch === "function") {
      c.dispatch({ type: "EditShareRole", role: value });
    }
  });

  noteInput.addEventListener("input", () => {
    const c = form.ctx;
    if (c && typeof c.dispatch === "function") {
      c.dispatch({ type: "EditShareNote", note: noteInput.value || "" });
    }
  });

  expirySelect.addEventListener("change", () => {
    const seconds = parseInt(String(expirySelect.value ?? "0"), 10);
    if (Number.isNaN(seconds)) {
      return;
    }
    const c = form.ctx;
    if (c && typeof c.dispatch === "function") {
      c.dispatch({ type: "EditShareExpiry", seconds });
    }
  });

  createButton.addEventListener("click", () => {
    const c = form.ctx;
    if (!c || typeof c.dispatch !== "function" || form.grainId === "") {
      return;
    }
    c.dispatch({ type: "ConfirmShare", id: form.grainId });
  });

  return form;
}

export function createShareDialogView() {
  const modal = el("div", {
    class: "modal-dialog",
    role: "dialog",
    "aria-modal": "true",
  });
  const popup = el("div", { class: "modal-dialog__popup", tabindex: "-1" });
  const content = el("div", { class: "modal-dialog__content" });
  const closeWrapper = el("div", { class: "modal-dialog__close" });
  let closeBtn = null;
  popup.appendChild(content);
  popup.appendChild(closeWrapper);
  modal.appendChild(popup);

  const form = createShareForm();
  let notRunNode = null;
  let notRunSig = null;
  let linkNode = null;
  let linkSig = null;

  const view = {
    node: modal,
    currentId: "",
    currentCtx: null,
    currentLink: "",
    update(st, params, ctx) {
      view.currentCtx = ctx;
      const t = ctx.t;
      const id =
        (st.share && st.share.grainId) ||
        (params && typeof params.id === "string" ? params.id : "") ||
        st.focusedGrain ||
        "";
      view.currentId = String(id);
      const grain = id && st.grains ? st.grains[id] : null;
      const title = grain && grain.title ? String(grain.title) : String(id);
      const dialog = st.share || {};
      // A saved view's share dialog labels that sharing stays grain-level
      // (M17-18 R3): the note appears only when the dialog's viewId is one
      // of the caller's views of this grain.
      let scopeText = "";
      const requestedView = typeof dialog.viewId === "string" ? dialog.viewId : "";
      if (requestedView !== "") {
        const view = st.views && st.views[requestedView];
        if (view && view.grainId === String(id)) {
          const viewTitle = view.title ? String(view.title) : title;
          scopeText = t("share.view_grain_scope", viewTitle);
        }
      }

      const modalTitle = t("share.title", title);
      setAttr(modal, "aria-label", modalTitle);
      const closeLabel = t("share.close");
      if (!closeBtn) {
        closeBtn = closeButton(closeLabel);
        closeBtn.addEventListener("click", () => {
          const ctx = view.currentCtx;
          if (ctx && typeof ctx.dispatch === "function" && view.currentId !== "") {
            ctx.dispatch({ type: "CloseShareDialog", id: view.currentId });
          }
        });
        closeWrapper.appendChild(closeBtn);
      } else {
        setText(closeBtn, closeLabel);
        setAttr(closeBtn, "aria-label", closeLabel);
      }

      let modeNode;
      if (dialog.link) {
        const link = String(dialog.link);
        view.currentLink = link;
        const note =
          dialog.note === null || dialog.note === undefined
            ? ""
            : String(dialog.note);
        const sig = JSON.stringify([
          t("share.link_created"),
          t("share.copy_hint", title),
          link,
          t("share.copy_link"),
          t("share.single_show_warning"),
          note !== "" ? t("share.note_value", note) : "",
          scopeText,
        ]);
        if (sig !== linkSig) {
          linkSig = sig;
          const copyButton = el(
            "button",
            { type: "button", class: "share-link__copy" },
            t("share.copy_link")
          );
          copyButton.addEventListener("click", () => {
            copyTextToClipboard(view.currentLink);
          });
          const kids = [
            el("h2", null, t("share.link_created")),
            el("p", null, t("share.copy_hint", title)),
            el("div", { class: "share-link" }, [
              el("input", {
                type: "text",
                readonly: true,
                class: "share-link__url",
                value: link,
                "aria-label": t("share.link_url_label"),
              }),
              copyButton,
            ]),
            el("p", { class: "share-link__warning" }, t("share.single_show_warning")),
          ];
          if (note !== "") {
            kids.push(el("p", null, t("share.note_value", note)));
          }
          if (scopeText !== "") {
            kids.push(
              el("p", { class: "share-view-scope-note", role: "note" }, scopeText)
            );
          }
          linkNode = el("div", { class: "share-dialog" }, kids);
        }
        notRunSig = null;
        modeNode = linkNode;
      } else if (!grain || !grain.viewInfoKnown) {
        const sig = JSON.stringify([
          t("share.title", title),
          t("share.not_run"),
          t("share.not_run_help"),
          scopeText,
        ]);
        if (sig !== notRunSig) {
          notRunSig = sig;
          const kids = [
            el("h2", null, t("share.title", title)),
            el("p", null, t("share.not_run")),
            el("p", null, t("share.not_run_help")),
          ];
          if (scopeText !== "") {
            kids.push(
              el("p", { class: "share-view-scope-note", role: "note" }, scopeText)
            );
          }
          notRunNode = el("div", { class: "share-dialog" }, kids);
        }
        linkSig = null;
        modeNode = notRunNode;
      } else {
        form.scopeText = scopeText;
        form.update(st, dialog, grain, id, ctx);
        notRunSig = null;
        linkSig = null;
        modeNode = form.node;
      }

      if (content.children.length !== 1 || content.children[0] !== modeNode) {
        replaceChildren(content, [modeNode]);
      }
    },
  };

  return view;
}

export function createSharedLinksView() {
  const root = el("div", { class: "shared-links" });
  let lastSig = null;

  function update(st, ctx) {
    const t = ctx.t;
    const hasUser = !!(st.session && st.session.hasUser);
    const loaded = !!st.sharingLinksLoaded;
    const groups = Array.isArray(st.sharingLinks) ? st.sharingLinks : [];
    const grainViews = groups.map((group) => {
      const grain =
        group && st.grains ? st.grains[group.grainId] : null;
      return grain
        ? {
            title: grain.title,
            viewInfoKnown: grain.viewInfoKnown,
            viewInfo: grain.viewInfo,
          }
        : null;
    });
    const sig = JSON.stringify([
      hasUser,
      loaded,
      groups,
      grainViews,
      t("nav.shared_links"),
      t("share.visitor_notice"),
      t("share.full_only_once"),
      t("share.revoke_help"),
      t("common.loading"),
      t("share.no_links"),
      t("share.no_note"),
      t("common.unknown"),
      t("common.revoke"),
    ]);
    if (sig === lastSig) {
      return;
    }
    lastSig = sig;

    const header = el("h2", null, t("nav.shared_links"));
    if (!hasUser) {
      replaceChildren(root, [header, t("share.visitor_notice")]);
      return;
    }
    const help = [
      el("p", { class: "shared-links__help" }, t("share.full_only_once")),
      el("p", { class: "shared-links__help" }, t("share.revoke_help")),
    ];
    if (!loaded) {
      replaceChildren(root, [header, t("common.loading"), help[0], help[1]]);
      return;
    }
    if (groups.length === 0) {
      replaceChildren(root, [header, t("share.no_links"), help[0], help[1]]);
      return;
    }

    const sections = groups.map((group) => {
      const grain =
        group && st.grains ? st.grains[group.grainId] : null;
      let title =
        group && group.grainTitle !== null && group.grainTitle !== undefined
          ? String(group.grainTitle)
          : "";
      if (title === "") {
        title = grain && grain.title ? String(grain.title) : "";
      }
      const tokens = group && Array.isArray(group.tokens) ? group.tokens : [];
      const rows = tokens.map((token) => {
        const rawNote =
          token && token.note !== null && token.note !== undefined
            ? String(token.note)
            : "";
        const note = rawNote !== "" ? rawNote : t("share.no_note");
        const createdDate = formatUnixDate(token ? token.created : 0);
        const created = createdDate !== "" ? createdDate : t("common.unknown");
        const perms =
          token && Array.isArray(token.permissions) ? token.permissions : [];
        const tokenId =
          token && token.id !== null && token.id !== undefined
            ? String(token.id)
            : "";
        const grainId =
          group && group.grainId !== null && group.grainId !== undefined
            ? String(group.grainId)
            : "";
        const revoke = el(
          "button",
          {
            type: "button",
            class: "shared-link__revoke",
            "aria-label": t("share.revoke_link_label", note, created),
          },
          t("common.revoke")
        );
        revoke.addEventListener("click", () => {
          const message = ctx.t("share.revoke_confirm", note, title);
          if (confirmMessage(message)) {
            ctx.dispatch({
              type: "RevokeSharingToken",
              id: grainId,
              tokenId,
            });
          }
        });
        return el("li", { class: "shared-link" }, [
          el("span", { class: "shared-link__note" }, note),
          el(
            "span",
            { class: "shared-link__permissions" },
            sharePermissionSummary(
              t,
              grain || { viewInfoKnown: false, viewInfo: { permissions: [] } },
              perms
            )
          ),
          el(
            "span",
            { class: "shared-link__created" },
            t("share.created_at", created)
          ),
          revoke,
        ]);
      });
      return el("li", { class: "shared-links__grain" }, [
        el("h3", null, title),
        el("ul", { class: "shared-links__tokens" }, rows),
      ]);
    });
    replaceChildren(root, [
      header,
      help[0],
      help[1],
      el("ul", { class: "shared-links__list" }, sections),
    ]);
  }

  return { node: root, update };
}

// Route views are cached per document so the page node stays identical
// across renders while Node tests with a fresh stub document start clean.
const shareDialogViews = new WeakMap();
const sharedLinksViews = new WeakMap();

registerRoute("share-grain", function renderShareGrain(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? shareDialogViews.get(doc) : null;
  if (!view) {
    view = createShareDialogView();
    if (doc) {
      shareDialogViews.set(doc, view);
    }
  }
  view.update(st, params || {}, ctx);
  return view.node;
});

registerRoute("sharing", function renderSharedLinks(st, params, ctx) {
  const doc = globalThis.document;
  let view = doc ? sharedLinksViews.get(doc) : null;
  if (!view) {
    view = createSharedLinksView();
    if (doc) {
      sharedLinksViews.set(doc, view);
    }
  }
  view.update(st, ctx);
  return view.node;
});
