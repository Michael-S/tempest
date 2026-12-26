// Powerbox dialogs for the JavaScript shell (M12-17): the offer modal and the
// app-request picker modal. Both are global modals appended to the shell root
// like the wasm shell's viewOfferDialog/viewPowerboxRequestDialog. Nothing
// here autofocuses; the dialogs use the shared .modal-dialog markup so
// a11y.js's focus trap and Escape handler find them.

import { closeButton, el, setAttr, setText } from "../dom.js";
import { parseHostList } from "../powerbox.js";

function modal(title, content, close) {
  return el(
    "div",
    {
      class: "modal-dialog",
      role: "dialog",
      "aria-modal": "true",
      "aria-label": title,
    },
    [
      el("div", { class: "modal-dialog__popup", tabindex: "-1" }, [
        el("div", { class: "modal-dialog__content" }, content),
        el("div", { class: "modal-dialog__close" }, close),
      ]),
    ]
  );
}

function offerTitle(offer, st, t) {
  if (offer && typeof offer.title === "string" && offer.title !== "") {
    return offer.title;
  }
  const grainId =
    offer && typeof offer.grainId === "string" ? offer.grainId : "";
  const grain = grainId && st.grains ? st.grains[grainId] : null;
  if (grain && typeof grain.title === "string" && grain.title !== "") {
    return grain.title;
  }
  return t("offer.default_title");
}

function buildOfferModal(offer, st, ctx) {
  const t = ctx.t;
  const dispatch = ctx.dispatch;
  const token = offer.token;
  const grainId = typeof offer.grainId === "string" ? offer.grainId : "";

  const heading = el("h2", null, offerTitle(offer, st, t));
  const kids = [heading];
  if (typeof offer.verbPhrase === "string" && offer.verbPhrase !== "") {
    kids.push(el("p", { class: "offer-dialog__verb" }, offer.verbPhrase));
  }
  if (typeof offer.description === "string" && offer.description !== "") {
    kids.push(
      el("p", { class: "offer-dialog__description" }, offer.description)
    );
  }

  // Cross-grain target picker (M17-13): only owned live grains other than the
  // offering grain can receive the offered view. A grain the user only has a
  // grant on is refused by the server, so it is not offered here.
  const targetGrains = Object.values(st.grains || {}).filter(
    (grain) => grain && grain.owned === true && grain.id !== grainId
  );
  let targetSelect = null;
  if (targetGrains.length > 0) {
    const options = [el("option", { value: "" }, t("offer.target_none"))];
    for (const grain of targetGrains) {
      options.push(
        el(
          "option",
          { value: grain.id },
          typeof grain.title === "string" && grain.title !== ""
            ? grain.title
            : grain.id
        )
      );
    }
    targetSelect = el(
      "select",
      { class: "offer-dialog__target", id: "offer-target" },
      options
    );
    kids.push(
      el("div", { class: "offer-dialog__target-field" }, [
        el(
          "label",
          { class: "offer-dialog__target-label", for: "offer-target" },
          t("offer.target_label")
        ),
        targetSelect,
      ])
    );
  }

  const actionButton = (className, label, action) =>
    el(
      "button",
      {
        type: "button",
        class: className,
        onclick: () => {
          const message = {
            type: "AcceptOffer",
            token,
            grainId,
            action,
          };
          if (
            (action === "add" || action === "save") &&
            targetSelect &&
            targetSelect.value !== ""
          ) {
            message.targetGrainId = targetSelect.value;
          }
          dispatch(message);
        },
      },
      label
    );

  const buttons = [
    actionButton("offer-dialog__add", t("offer.add"), "add"),
  ];
  if (grainId !== "") {
    buttons.push(actionButton("offer-dialog__open", t("offer.open"), "open"));
  }
  buttons.push(
    actionButton("offer-dialog__save", t("offer.save"), "save"),
    actionButton("offer-dialog__dismiss", t("common.dismiss"), "dismiss")
  );
  kids.push(el("div", { class: "offer-dialog__actions" }, buttons));

  const choices =
    st.offerChoices && typeof st.offerChoices === "object"
      ? st.offerChoices[token]
      : null;
  if (Array.isArray(choices) && choices.length > 0) {
    const rows = [];
    for (const choice of choices) {
      if (
        !choice ||
        typeof choice !== "object" ||
        choice.quality === "unacceptable"
      ) {
        continue;
      }
      const label = choiceLabel(choice);
      rows.push(
        el("li", { class: "offer-dialog__choice" }, [
          el(
            "button",
            {
              type: "button",
              class: "offer-dialog__use-with",
              onclick: () =>
                dispatch({
                  type: "PowerboxSelectOfferProvider",
                  token,
                  providerId: String(choice.providerId ?? ""),
                }),
            },
            choice.actionLabel ? label + " — " + choice.actionLabel : label
          ),
        ])
      );
    }
    if (rows.length > 0) {
      kids.push(
        el("div", { class: "offer-dialog__use-with-list" }, [
          el("p", { class: "offer-dialog__use-with-title" }, t("powerbox.use_with")),
          el("ul", { class: "offer-dialog__choices" }, rows),
        ])
      );
    }
  }

  const content = el("div", { class: "offer-dialog" }, kids);
  const close = closeButton(t("offer.dismiss_close"), () =>
    dispatch({ type: "AcceptOffer", token, grainId, action: "dismiss" })
  );
  const node = modal(offerTitle(offer, st, t), content, close);
  return { node, heading, offer, content };
}

function grainLabel(candidate) {
  if (candidate && typeof candidate.title === "string" && candidate.title !== "") {
    return candidate.title;
  }
  return candidate && candidate.grainId ? String(candidate.grainId) : "";
}

function choiceLabel(candidate) {
  if (candidate && typeof candidate.label === "string" && candidate.label !== "") {
    return candidate.label;
  }
  if (candidate && typeof candidate.title === "string" && candidate.title !== "") {
    return candidate.title;
  }
  return candidate && candidate.grainId ? String(candidate.grainId) : "";
}

function buildPickerModal(req, st, ctx) {
  const t = ctx.t;
  const dispatch = ctx.dispatch;

  const heading = el("h2", null, t("powerbox.select_capability"));
  const fromNode = el(
    "p",
    { class: "powerbox-request__from" },
    pickerFromText(req, st, t)
  );
  const kids = [heading, fromNode];

  let errorNode = null;
  let emptyNode = null;
  if (req.error) {
    errorNode = el("p", { class: "powerbox-request__error" }, String(req.error));
    kids.push(errorNode);
  } else if (!Array.isArray(req.candidates) || req.candidates.length === 0) {
    emptyNode = el(
      "p",
      { class: "powerbox-request__empty" },
      t("powerbox.no_candidates")
    );
    kids.push(emptyNode);
  } else {
    const rows = [];
    const providerOpen = !!st.powerboxProvider;
    req.candidates.forEach((candidate, index) => {
      if (!candidate || typeof candidate !== "object") {
        return;
      }
      if (candidate.network) {
        rows.push(buildNetworkCandidate(candidate, req, ctx));
        return;
      }
      if (candidate.quality === "unacceptable") {
        return;
      }
      const label = choiceLabel(candidate);
      const text = candidate.actionLabel
        ? label + " — " + candidate.actionLabel
        : label;
      const attrs = {
        type: "button",
        class: "powerbox-request__pick",
        onclick: () => dispatch({ type: "PowerboxSelectCandidate", index }),
      };
      if (providerOpen) {
        attrs.disabled = true;
      }
      const children = [text];
      const qualityKey =
        candidate.quality === "preferred"
          ? "powerbox.quality_preferred"
          : candidate.quality === "acceptable"
            ? "powerbox.quality_acceptable"
            : "";
      if (qualityKey !== "") {
        children.push(
          el(
            "span",
            { class: "powerbox-request__quality" },
            t(qualityKey)
          )
        );
      }
      rows.push(
        el("li", { class: "powerbox-request__candidate" }, [
          el("button", attrs, children),
        ])
      );
    });
    kids.push(el("ul", { class: "powerbox-request__candidates" }, rows));
  }

  kids.push(
    el("div", { class: "powerbox-request__actions" }, [
      el(
        "button",
        {
          type: "button",
          class: "powerbox-request__cancel",
          onclick: () => dispatch({ type: "PowerboxCancelRequest" }),
        },
        t("common.cancel")
      ),
    ])
  );

  const content = el("div", { class: "powerbox-request" }, kids);
  const close = closeButton(t("powerbox.cancel_request"), () =>
    dispatch({ type: "PowerboxCancelRequest" })
  );
  const node = modal(t("powerbox.select_capability"), content, close);
  let networkInput = null;
  let networkGrant = null;
  const network = content.querySelector(".powerbox-request__candidate--network");
  if (network) {
    networkInput = network.querySelector(".powerbox-request__hosts");
    networkGrant = network.querySelector(".powerbox-request__grant");
  }
  return {
    node,
    heading,
    fromNode,
    errorNode,
    emptyNode,
    networkInput,
    networkGrant,
  };
}

function buildNetworkCandidate(candidate, req, ctx) {
  const t = ctx.t;
  const dispatch = ctx.dispatch;
  const input = el("input", {
    type: "text",
    class: "powerbox-request__hosts",
    name: "hosts",
    value: req.hosts || "",
    placeholder: t("powerbox.network_placeholder"),
    "aria-label": t("powerbox.network_hosts_label"),
    "aria-describedby": "powerbox-network-explain",
  });
  input.addEventListener("input", () => {
    dispatch({ type: "EditPowerboxHosts", value: input.value || "" });
  });
  const grant = el(
    "button",
    {
      type: "button",
      class: "powerbox-request__grant",
      onclick: () => dispatch({ type: "PowerboxGrantNetworkRequest" }),
    },
    t("powerbox.grant_network")
  );
  if (parseHostList(req.hosts || "").length === 0) {
    setAttr(grant, "disabled", true);
  }
  return el(
    "li",
    {
      class: "powerbox-request__candidate powerbox-request__candidate--network",
    },
    [
      el("p", { class: "powerbox-request__network-title" }, t("powerbox.network_title")),
      el(
        "p",
        {
          class: "powerbox-request__network-explain",
          id: "powerbox-network-explain",
        },
        t("powerbox.network_explain")
      ),
      input,
      grant,
    ]
  );
}

function pickerFromText(req, st, t) {
  const grainId = req && typeof req.grainId === "string" ? req.grainId : "";
  const grain = grainId && st.grains ? st.grains[grainId] : null;
  const title =
    grain && typeof grain.title === "string" && grain.title !== ""
      ? grain.title
      : grainId;
  return t("share.requesting_capability", title);
}

function pickerSignature(req) {
  const candidates = Array.isArray(req.candidates) ? req.candidates : [];
  return JSON.stringify([
    req.grainId,
    req.origin,
    String(req.rpcId),
    req.query,
    req.error,
    candidates.map((c) => [
      c && c.network ? "n" : "g",
      c && c.grainId,
      c && c.title,
      c && c.queryIndex,
      c && c.kind,
      c && c.providerId,
      c && c.label,
      c && c.actionLabel,
      c && c.quality,
    ]),
  ]);
}

function buildProviderModal(provider, ctx) {
  const t = ctx.t;
  const dispatch = ctx.dispatch;
  const iframe = el("iframe", {
    class: "powerbox-provider__frame",
    src: provider.sessionUrl,
    title: t("powerbox.provider_title"),
  });
  const content = el("div", { class: "powerbox-provider" }, [
    el("h2", null, t("powerbox.provider_title")),
    iframe,
  ]);
  const close = closeButton(t("powerbox.provider_close"), () =>
    dispatch({ type: "ClosePowerboxProvider" })
  );
  const node = modal(t("powerbox.provider_title"), content, close);
  return { node, provider };
}

function updateOfferModal(entry, offer, st, t) {
  const title = offerTitle(offer, st, t);
  setText(entry.heading, title);
  setAttr(entry.node, "aria-label", title);
}

function updatePickerModal(entry, req, st, t) {
  setText(entry.fromNode, pickerFromText(req, st, t));
  if (entry.errorNode && typeof req.error === "string") {
    setText(entry.errorNode, req.error);
  }
  if (entry.emptyNode) {
    setText(entry.emptyNode, t("powerbox.no_candidates"));
  }
  if (entry.networkInput) {
    const hosts = req.hosts || "";
    if (entry.networkInput.value !== hosts) {
      entry.networkInput.value = hosts;
    }
  }
  if (entry.networkGrant) {
    setAttr(
      entry.networkGrant,
      "disabled",
      parseHostList(req.hosts || "").length === 0
    );
  }
}

// createPowerboxDialogs returns the update function the core shell view calls
// after its page update. It keeps the modal nodes stable across renders (so
// typing in the hosts field keeps focus/caret) and appends only the active
// dialogs in order: offer first, then the picker.
export function createPowerboxDialogs(root, options = {}) {
  const dispatch = options.dispatch || (() => {});
  let offerEntry = null;
  let offerKey = "";
  let pickerEntry = null;
  let pickerKey = "";
  let providerEntry = null;
  let providerKey = "";
  let tracked = [];

  function reconcile(nodes) {
    const same =
      tracked.length === nodes.length &&
      tracked.every((node, i) => node === nodes[i]);
    if (same) {
      return;
    }
    for (const node of tracked) {
      if (node.parentNode === root) {
        root.removeChild(node);
      }
    }
    for (const node of nodes) {
      root.appendChild(node);
    }
    tracked = nodes;
  }

  function update(st, ctx) {
    const t = ctx.t;
    const active = [];
    const offers = Array.isArray(st.offers) ? st.offers : [];
    const offer = offers.length > 0 ? offers[0] : null;
    if (offer && typeof offer.token === "string") {
      if (!offerEntry || offerKey !== offer.token) {
        offerEntry = buildOfferModal(offer, st, {
          dispatch: ctx.dispatch || dispatch,
          t,
        });
        offerKey = offer.token;
      } else {
        offerEntry.offer = offer;
      }
      updateOfferModal(offerEntry, offer, st, t);
      active.push(offerEntry.node);
    } else {
      offerEntry = null;
      offerKey = "";
    }

    const req = st.powerboxRequest || null;
    if (req) {
      const key = pickerSignature(req);
      if (!pickerEntry || pickerKey !== key) {
        pickerEntry = buildPickerModal(req, st, {
          dispatch: ctx.dispatch || dispatch,
          t,
        });
        pickerKey = key;
      }
      updatePickerModal(pickerEntry, req, st, t);
      active.push(pickerEntry.node);
    } else {
      pickerEntry = null;
      pickerKey = "";
    }

    const provider = st.powerboxProvider || null;
    if (provider && typeof provider.sessionUrl === "string") {
      const key = String(provider.sessionId || "") + "|" + provider.sessionUrl;
      if (!providerEntry || providerKey !== key) {
        providerEntry = buildProviderModal(provider, {
          dispatch: ctx.dispatch || dispatch,
          t,
        });
        providerKey = key;
      } else {
        providerEntry.provider = provider;
      }
      active.push(providerEntry.node);
    } else {
      providerEntry = null;
      providerKey = "";
    }

    reconcile(active);
  }

  return { update };
}
