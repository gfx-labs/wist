package tui

import (
	"strings"
	"testing"
)

func TestFrameSideQuestion(t *testing.T) {
	got := frameSideQuestion("why is the sky blue?")
	if !strings.HasSuffix(got, "why is the sky blue?") {
		t.Errorf("question missing from %q", got)
	}
	for _, want := range []string{"side question", "forked copy", "Do not continue", "no edits"} {
		if !strings.Contains(got, want) {
			t.Errorf("framing lacks %q", want)
		}
	}
}
