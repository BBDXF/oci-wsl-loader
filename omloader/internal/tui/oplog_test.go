package tui

import "testing"

func TestOpLogStylesAndWarningCount(t *testing.T) {
	lines := []string{"pull: source wsl-distros, mirror tuna", "info: downloading x from tuna (h)", "warning: download from tuna failed: x; no harm done", "note: catalog", "error: boom", "plain", "warning: second"}
	want := []Style{StBold, StDim, StWarn, StDim, StErr, StNormal, StWarn}
	for i, l := range lines {
		if got := opLineStyle(l); got != want[i] {
			t.Errorf("%q: style %v want %v", l, got, want[i])
		}
	}
	if n := opWarnings(lines); n != 2 {
		t.Fatalf("warnings: %d", n)
	}
}
