// Package a11y holds accessibility helpers that are pure enough to unit-test
// on the host (the wasm shell cannot run under `go test`). The shell wraps
// these in thin DOM adapters.
package a11y

// FocusTrap is the state machine behind the shell's modal focus trap
// (M7-03b R2). A modal opens by calling Open with its trigger and the number
// of focusable controls inside the dialog; Tab/Shift+Tab consult Step to wrap
// focus inside the dialog; Close releases the trap and returns the trigger so
// the caller can restore focus to it.
type FocusTrap struct {
	active  bool
	trigger string
	count   int
}

// Open activates the trap for a dialog with focusableCount focusable elements.
// Opening while another trap is active replaces it (the previous trigger is
// not returned; callers close a trap before opening the next modal).
func (t *FocusTrap) Open(trigger string, focusableCount int) {
	if focusableCount < 0 {
		focusableCount = 0
	}
	t.active = true
	t.trigger = trigger
	t.count = focusableCount
}

// Active reports whether focus is currently trapped.
func (t *FocusTrap) Active() bool {
	return t.active
}

// Trigger returns the descriptor recorded at Open (empty once closed).
func (t *FocusTrap) Trigger() string {
	return t.trigger
}

// Close releases the trap and returns the trigger to restore focus to. The
// second result is false when no trap was active, so a double close does not
// restore focus twice.
func (t *FocusTrap) Close() (trigger string, wasActive bool) {
	if !t.active {
		return "", false
	}
	trigger = t.trigger
	t.active = false
	t.trigger = ""
	t.count = 0
	return trigger, true
}

// Step returns the index of the element to focus for a Tab (backward=false) or
// Shift+Tab (backward=true) from current. It returns -1 when the trap is
// inactive or the dialog has no focusable elements (the caller must not
// preventDefault in that case, so focus can still leave a dialog that has
// nothing to focus).
func (t *FocusTrap) Step(current int, backward bool) int {
	if !t.active {
		return -1
	}
	return NextIndex(t.count, current, backward)
}

// NextIndex computes the wrapped focus index for a list of count elements.
// current may be -1 when focus is not currently on a list element (e.g. it is
// on the dialog container itself).
func NextIndex(count, current int, backward bool) int {
	if count <= 0 {
		return -1
	}
	if current < 0 || current >= count {
		if backward {
			return count - 1
		}
		return 0
	}
	if backward {
		if current == 0 {
			return count - 1
		}
		return current - 1
	}
	if current == count-1 {
		return 0
	}
	return current + 1
}
