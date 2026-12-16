package browsermain

import (
	"syscall/js"

	"zenhack.net/go/tempest/internal/common/a11y"
)

// This file wires the pure focus-trap state machine in internal/common/a11y
// into the wasm shell's DOM (M7-03b R1/R2). It is compiled only for wasm; the
// pure cycling/release logic is unit-tested on the host.
const focusableSelector = "button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex=\"-1\"])"

var (
	modalTrap       a11y.FocusTrap
	modalTrigger    js.Value
	hasModalTrigger bool
	lastModalKey    string
	a11yKeyHandler  js.Func
)

// modalKey identifies the topmost dialog currently on screen; empty means no
// modal. Including the grain/offer token means navigating from one share
// dialog to another (or advancing the offer queue) counts as a close+reopen.
func (m Model) modalKey() string {
	if len(m.Offers) > 0 {
		return "offer:" + m.Offers[0].Token
	}
	if m.PowerboxRequest != nil {
		return "powerbox:" + string(m.PowerboxRequest.GrainID)
	}
	if m.CurrentFocus == FocusGrainSettings && m.GrainSettings.Confirm != nil {
		return "revoke:" + string(m.GrainSettings.GrainID) + ":" + string(m.GrainSettings.Confirm.Prefix)
	}
	if m.CurrentFocus == FocusShareGrain {
		return "share:" + string(m.FocusedGrain)
	}
	return ""
}

func activeModal() js.Value {
	doc := js.Global().Get("document")
	list := doc.Call("querySelectorAll", ".modal-dialog")
	n := list.Length()
	if n == 0 {
		return js.Null()
	}
	return list.Index(n - 1)
}

func modalFocusables(modal js.Value) []js.Value {
	list := modal.Call("querySelectorAll", focusableSelector)
	out := make([]js.Value, 0, list.Length())
	for i := 0; i < list.Length(); i++ {
		el := list.Index(i)
		// Skip elements hidden by CSS (offsetParent is null); js check is
		// best-effort and only filters obviously invisible controls.
		if el.Truthy() {
			out = append(out, el)
		}
	}
	return out
}

// syncModalFocus is called from View on every render. It detects the topmost
// dialog opening (record the trigger and move focus inside) and closing
// (release the trap and restore focus to the trigger). Because View runs for
// route changes too, navigating away from a dialog also releases its trap.
func syncModalFocus(m Model) {
	key := m.modalKey()
	if key == lastModalKey {
		return
	}
	if key == "" {
		lastModalKey = ""
		if _, was := modalTrap.Close(); was && hasModalTrigger {
			trigger := modalTrigger
			hasModalTrigger = false
			modalTrigger = js.Undefined()
			// Defer until the render that removed the dialog has committed.
			afterDOM(func() {
				if trigger.Truthy() && trigger.Get("isConnected").Bool() {
					trigger.Call("focus")
				}
			})
		}
		return
	}
	if modalTrap.Active() {
		// Switching directly between two dialogs: keep the original trigger
		// so closing the second still returns focus to the opener.
		_, _ = modalTrap.Close()
	} else {
		doc := js.Global().Get("document")
		modalTrigger = doc.Get("activeElement")
		hasModalTrigger = modalTrigger.Truthy()
	}
	lastModalKey = key
	modalTrap.Open(key, 0)
	afterDOM(func() {
		if !modalTrap.Active() || lastModalKey != key {
			return
		}
		modal := activeModal()
		if modal.IsNull() {
			return
		}
		focusables := modalFocusables(modal)
		modalTrap.Open(key, len(focusables))
		if len(focusables) > 0 {
			focusables[0].Call("focus")
		} else if popup := modal.Call("querySelector", ".modal-dialog__popup"); !popup.IsNull() && popup.Truthy() {
			popup.Call("focus")
		}
	})
}

// afterDOM runs f after the pending vdom render has patched the document.
func afterDOM(f func()) {
	var cb js.Func
	cb = js.FuncOf(func(js.Value, []js.Value) any {
		defer cb.Release()
		f()
		return nil
	})
	js.Global().Call("setTimeout", cb, 0)
}

// installA11yKeyHandler registers the document-level keydown listener that
// makes a modal keyboard-modal: Escape asks the model to close it, and Tab /
// Shift+Tab wrap focus among the dialog's focusable controls (R1/R2).
func installA11yKeyHandler(send func(Msg)) {
	a11yKeyHandler = js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) == 0 {
			return nil
		}
		ev := args[0]
		modal := activeModal()
		if modal.IsNull() {
			return nil
		}
		switch ev.Get("key").String() {
		case "Escape":
			ev.Call("preventDefault")
			send(EscapeKey{})
		case "Tab":
			focusables := modalFocusables(modal)
			if len(focusables) == 0 {
				return nil
			}
			doc := js.Global().Get("document")
			active := doc.Get("activeElement")
			current := -1
			for i, el := range focusables {
				if el.Equal(active) {
					current = i
					break
				}
			}
			backward := ev.Get("shiftKey").Bool()
			// Keep the trap's focusable count in sync with the live DOM.
			modalTrap.Open(lastModalKey, len(focusables))
			next := modalTrap.Step(current, backward)
			if next < 0 {
				next = a11y.NextIndex(len(focusables), current, backward)
			}
			if next >= 0 {
				ev.Call("preventDefault")
				focusables[next].Call("focus")
			}
		}
		return nil
	})
	js.Global().Get("document").Call("addEventListener", "keydown", a11yKeyHandler)
}
