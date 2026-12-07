package tui

import (
	"testing"

	"github.com/gfx-labs/wist/pkg/render"
)

func TestRuneFallbacks(t *testing.T) {
	for _, r := range []rune{'⧉', '⠋', '⠏', '▰', '▱', '❯', '🖼', '✓', '✗', '✻', '⎇', '╭', '╮', '╰', '╯', '│', '─', '┊', '▎', '⚑', '⏳', '⌕', '●', '○', '▸', '☐', '☑'} {
		s, ok := runeFallbacks[r]
		if !ok || s == "" {
			t.Errorf("no fallback for %q", r)
		}
		for _, c := range s {
			if c > 0x7e {
				t.Errorf("fallback for %q not ASCII: %q", r, s)
			}
		}
	}
}

func TestImageStoreEviction(t *testing.T) {
	var s imageStore
	for i := 0; i < maxStoredImages+2; i++ {
		s.add("x", "image/png", make([]byte, 10))
	}
	if len(s.list) != maxStoredImages || s.list[0].num != 3 || s.byNum(1) != -1 {
		t.Errorf("eviction: %d first #%d", len(s.list), s.list[0].num)
	}
	s.add("big", "image/png", make([]byte, maxStoredImageBytes))
	if len(s.list) != 1 || s.list[0].name != "big" {
		t.Errorf("byte cap: %d", len(s.list))
	}
	if n := imageNumIn(render.Line{{Text: " 🖼 #12 image/png", St: render.StBase}}); n != 12 {
		t.Errorf("imageNumIn %d", n)
	}
}
