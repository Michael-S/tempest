package a11y

import "testing"

func TestModalFocusTrapReleases(t *testing.T) {
	var trap FocusTrap
	if trap.Active() {
		t.Fatal("zero-value trap is active")
	}
	if got := trap.Step(0, false); got != -1 {
		t.Fatalf("inactive Step = %d, want -1", got)
	}
	if trigger, was := trap.Close(); was || trigger != "" {
		t.Fatalf("inactive Close = (%q, %v), want (\"\", false)", trigger, was)
	}

	trap.Open("share-trigger", 3)
	if !trap.Active() {
		t.Fatal("trap not active after Open")
	}
	if got := trap.Trigger(); got != "share-trigger" {
		t.Fatalf("Trigger = %q, want share-trigger", got)
	}
	// Forward cycling wraps at the end; Shift+Tab wraps at the start; a
	// negative current (focus on the dialog itself) enters at either end.
	if got := trap.Step(-1, false); got != 0 {
		t.Errorf("Step(-1, forward) = %d, want 0", got)
	}
	if got := trap.Step(0, false); got != 1 {
		t.Errorf("Step(0, forward) = %d, want 1", got)
	}
	if got := trap.Step(2, false); got != 0 {
		t.Errorf("Step(2, forward) = %d, want 0 (wrap)", got)
	}
	if got := trap.Step(-1, true); got != 2 {
		t.Errorf("Step(-1, backward) = %d, want 2", got)
	}
	if got := trap.Step(0, true); got != 2 {
		t.Errorf("Step(0, backward) = %d, want 2 (wrap)", got)
	}
	if got := trap.Step(1, true); got != 0 {
		t.Errorf("Step(1, backward) = %d, want 0", got)
	}

	trigger, was := trap.Close()
	if !was || trigger != "share-trigger" {
		t.Fatalf("Close = (%q, %v), want (\"share-trigger\", true)", trigger, was)
	}
	if trap.Active() {
		t.Fatal("trap still active after Close")
	}
	if trap.Trigger() != "" {
		t.Fatalf("trigger not cleared after Close: %q", trap.Trigger())
	}
	if got := trap.Step(1, false); got != -1 {
		t.Fatalf("Step after Close = %d, want -1 (trap released)", got)
	}
	if trigger, was := trap.Close(); was || trigger != "" {
		t.Fatalf("second Close = (%q, %v), want (\"\", false)", trigger, was)
	}

	// Reopening for the next dialog uses the new trigger, not the old one.
	trap.Open("offer-trigger", 2)
	if got := trap.Trigger(); got != "offer-trigger" {
		t.Fatalf("Trigger after reopen = %q, want offer-trigger", got)
	}
	if got := trap.Step(1, false); got != 0 {
		t.Errorf("Step after reopen = %d, want 0", got)
	}

	// A dialog with no focusables releases nothing to Tab into: Step reports
	// -1 so the DOM handler lets the browser move focus normally.
	trap.Open("empty-dialog", 0)
	if got := trap.Step(0, false); got != -1 {
		t.Errorf("Step with zero focusables = %d, want -1", got)
	}
}
