package browsermain

// This file contains shell view builders for view_helpers.go.
// It was split out of view.go; builders are unchanged.

import (
	"syscall/js"

	"zenhack.net/go/tea/vdom"
)

// anyChecked reports whether at least one permission is requested.
func anyChecked(perms []bool) bool {
	for _, ok := range perms {
		if ok {
			return true
		}
	}
	return false
}

// copyTextToClipboard copies text, falling back to the legacy execCommand path
// when the async Clipboard API is unavailable (e.g. a plain-http dev server).
func copyTextToClipboard(text string) {
	nav := js.Global().Get("navigator")
	if js.Global().Get("isSecureContext").Bool() && nav.Get("clipboard").Truthy() {
		nav.Get("clipboard").Call("writeText", text)
		return
	}
	doc := js.Global().Get("document")
	el := doc.Call("createElement", "textarea")
	el.Set("value", text)
	doc.Get("body").Call("appendChild", el)
	el.Call("select")
	doc.Call("execCommand", "copy")
	doc.Get("body").Call("removeChild", el)
}

// viewModal renders a modal dialog; the argument is centered over a semi-transparent
// background covering the parent element. title is the accessible name of the
// dialog (R2); the overlay carries role="dialog" and aria-modal so screen
// readers announce it as a modal.
func viewModal(title string, dialog, closeBtn vdom.VNode) vdom.VNode {
	return h("div", a{
		"class":      "modal-dialog",
		"role":       "dialog",
		"aria-modal": "true",
		"aria-label": title,
	}, nil,
		h("div", a{"class": "modal-dialog__popup", "tabindex": "-1"},
			nil,
			h("div", a{"class": "modal-dialog__content"}, nil, dialog),
			h("div", a{"class": "modal-dialog__close"}, nil, closeBtn),
		),
	)
}
