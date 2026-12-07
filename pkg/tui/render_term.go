package tui

import (
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/editor"
	"github.com/gfx-labs/wist/pkg/render"
)

// Terminal capability handling: rune fallbacks, 256-color palette mapping
// and the mode-tinted cursor. Done lazily on the first draw.

type termCapState struct {
	inited    bool
	cursorKey string
	w, h      int
}

// runeFallbacks are ASCII stand-ins for the glyphs wist draws, used when
// the terminal's encoding cannot show them.
var runeFallbacks = map[rune]string{
	'⧉': "#", '⠋': "|", '⠙': "/", '⠹': "-", '⠸': "\\", '⠼': "|", '⠴': "/", '⠦': "-", '⠧': "\\", '⠇': "|", '⠏': "/",
	'▰': "#", '▱': "-", '❯': ">", '🖼': "I", '✓': "v", '✗': "x", '✻': "*", '⎇': "b",
	'╭': "+", '╮': "+", '╰': "+", '╯': "+", '│': "|", '─': "-", '┊': ":", '▎': "|",
	'⚑': "!", '⏳': "~", '⌕': "?", '●': "*", '○': "o", '▸': ">", '☐': "[ ]", '☑': "[x]",
	'◆': "*", '⚠': "!", '↑': "^", '↓': "v", '…': "...", '⋯': "...", '•': "*", '⇣': "v",
	'⇄': "<>", '✎': "e", '⚙': "*", '📖': "r", '🗑': "d", '🌐': "w", '▀': "#", '▏': "|",
	'┬': "+", '┌': "+", '┐': "+", '└': "+", '┘': "+", '┴': "+", '·': ".",
}

func (u *UI) termInit() {
	sc := u.sc
	if !u.term.inited {
		u.term.inited = true
		for r, s := range runeFallbacks {
			if !sc.CanDisplay(r, false) {
				sc.RegisterRuneFallback(r, s)
			}
		}
	}
	render.SetColors(sc.Colors())
	if w, h := sc.Size(); w != u.term.w || h != u.term.h {
		u.term.w, u.term.h = w, h
		u.gfx.invalidate()
	}
}

// cursorTint colors the cursor by the session mode: accent when the
// agent asks, yellow in auto mode. It is a bar, or a block in vim normal
// and visual mode.
func (u *UI) cursorTint() {
	c := render.CAccent
	if strings.EqualFold(currentName(u.modeOption()), "auto") {
		c = render.CYellow
	}
	shape := tcell.CursorStyleSteadyBar
	if u.ed.Mode() >= editor.ModeNormal {
		shape = tcell.CursorStyleSteadyBlock
	}
	key := strconv.Itoa(int(c)) + "/" + strconv.Itoa(int(shape))
	if key == u.term.cursorKey {
		return
	}
	u.term.cursorKey = key
	u.sc.SetCursorStyle(shape, c)
}

// errorStyle is a red curly underline for the key text of failures.
func errorStyle(st tcell.Style) tcell.Style {
	return st.Underline(tcell.UnderlineStyleCurly, render.CRed)
}

// fileURL makes a percent-encoded file:// link for a tool location path.
func fileURL(p string) string {
	if p == "" || !strings.HasPrefix(p, "/") {
		return ""
	}
	host, _ := os.Hostname()
	return (&url.URL{Scheme: "file", Host: host, Path: p}).String()
}
