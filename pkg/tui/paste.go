package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gfx-labs/wist/pkg/editor"
)

// A paste of at least pasteLines lines or pasteRunes characters goes into
// the input as a label such as "[pasted 42 lines]", and sending the input
// puts the text back. Laying out and editing a long buffer on every key
// made large pastes slow. The values follow jcode's five line rule.
const (
	pasteLines = 5
	pasteRunes = 1000
)

// pastedText is a paste the input holds as label.
type pastedText struct {
	label, text string
}

// insertPaste inserts pasted text at the cursor, as a label when it is long.
func (u *UI) insertPaste(text string) {
	lines := strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
	if lines < pasteLines && utf8.RuneCountInString(text) < pasteRunes {
		u.ed.Insert(text)
		return
	}
	noun := "lines"
	if lines == 1 {
		noun = "line"
	}
	base := fmt.Sprintf("[pasted %d %s", lines, noun)
	label := base + "]"
	// Labels stay unique so each expands to its own text.
	for n := 2; u.pasteLabel(label); n++ {
		label = fmt.Sprintf("%s #%d]", base, n)
	}
	u.pastes = append(u.pastes, pastedText{label: label, text: text})
	u.ed.Insert(label)
}

func (u *UI) pasteLabel(label string) bool {
	for _, p := range u.pastes {
		if p.label == label {
			return true
		}
	}
	return false
}

// expandPastes replaces the paste labels in s with their text. The labels
// are kept for the window's life, so a prompt recalled from history still
// expands. One pass, so a label inside pasted text stays as it is.
func (u *UI) expandPastes(s string) string {
	if len(u.pastes) == 0 || !strings.Contains(s, "[pasted ") {
		return s
	}
	pairs := make([]string, 0, 2*len(u.pastes))
	for _, p := range u.pastes {
		pairs = append(pairs, p.label, p.text)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// deletePasteLabel deletes a whole paste label that ends at the cursor, as
// backspace does to an attachment, and reports whether it did.
func (u *UI) deletePasteLabel() bool {
	if u.ed.Mode() == editor.ModeNormal || u.ed.Cur == 0 || u.ed.Buf[u.ed.Cur-1] != ']' {
		return false
	}
	before := string(u.ed.Buf[:u.ed.Cur])
	for _, p := range u.pastes {
		if strings.HasSuffix(before, p.label) {
			n := utf8.RuneCountInString(p.label)
			u.ed.Buf = append(u.ed.Buf[:u.ed.Cur-n], u.ed.Buf[u.ed.Cur:]...)
			u.ed.Cur -= n
			return true
		}
	}
	return false
}
