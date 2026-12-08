package tui

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/rivo/uniseg"
)

// renderState holds per-window rendering feature state (selection, search,
// side panel and rendered transcript geometry).
type renderState struct {
	dragMouse bool

	// Rebuilt on every drawTranscript.
	view  viewGeom
	lines []render.Line // the whole rendered transcript (shared with block caches)
	codes []codeEntry

	sel    selection
	search searchState
	panel  panelState
}

func (r *renderState) resetSession() {
	r.sel = selection{}
	r.search = searchState{}
	r.panel.pinned = ""
	r.panel.scroll = 0
	r.panel.cacheKey = ""
	r.panel.cacheLines = nil
	if r.panel.mode == "image" {
		r.panel.mode = ""
	}
}

type viewGeom struct {
	top, bottom   int // screen rows of the transcript area
	x, w          int // first column and right edge
	start, end    int // visible range of rs.lines
	height, total int
}

type codeEntry struct {
	line    int // index into rs.lines of the header
	endLine int // index into rs.lines of the last line (inclusive)
	ref     render.CodeRef
	num     int // hotkey number when visible, else 0
}

type pos struct{ line, col int }

func (p pos) less(q pos) bool { return p.line < q.line || p.line == q.line && p.col < q.col }

type selection struct {
	active, dragging bool
	a, b             pos
}

const maxCopyBytes = 1 << 20

func (r *renderState) codeAt(li int) *codeEntry {
	for i := range r.codes {
		if r.codes[i].line == li {
			return &r.codes[i]
		}
	}
	return nil
}

// --- cells ---------------------------------------------------------------

// cells splits a rendered line into one string per screen cell. The second
// cell of a wide grapheme is "".
func cells(l render.Line) []string {
	var out []string
	for _, s := range l {
		state := -1
		rest := s.Text
		for rest != "" {
			var g string
			var w int
			g, rest, w, state = uniseg.FirstGraphemeClusterInString(rest, state)
			if w == 0 {
				continue
			}
			out = append(out, g)
			for i := 1; i < w; i++ {
				out = append(out, "")
			}
		}
	}
	return out
}

// gutterCells is how many leading cells of l are decoration (code block,
// quote, thinking or tool-output gutters) that a copy should leave out.
func gutterCells(l render.Line) int {
	if len(l) == 0 {
		return 0
	}
	t := strings.TrimRight(l[0].Text, " ")
	switch t {
	case "│", "┊", "▎", "  │":
		return len(cells(render.Line{l[0]}))
	}
	// Nested blockquote gutters like "▎ ▎ ".
	if strings.ContainsRune(t, '▎') && strings.Trim(t, "▎ ") == "" {
		return len(cells(render.Line{l[0]}))
	}
	return 0
}

// selectedText returns the text between a and b (cell positions, b
// exclusive on its line), trailing spaces trimmed per line.
func selectedText(lines []render.Line, a, b pos) string {
	return selectedTextWithCodes(lines, nil, a, b)
}

// selectedTextWithCodes is selectedText that substitutes any selected display
// math block with its raw LaTeX source instead of the rendered 2D Unicode art.
func selectedTextWithCodes(lines []render.Line, codes []codeEntry, a, b pos) string {
	if b.less(a) {
		a, b = b, a
	}
	var sb strings.Builder
	first := true
	appendLine := func(s string) {
		if !first {
			sb.WriteByte('\n')
		}
		first = false
		sb.WriteString(s)
	}
	for li := max(0, a.line); li <= b.line && li < len(lines); li++ {
		if mc := mathBlockAt(codes, li); mc != nil {
			appendLine("$$\n" + mc.ref.Text + "\n$$")
			li = mc.endLine
			if sb.Len() > maxCopyBytes {
				break
			}
			continue
		}
		cs := cells(lines[li])
		skip := gutterCells(lines[li])
		from, to := skip, len(cs)
		if li == a.line {
			from = max(skip, min(a.col, len(cs)))
		}
		if li == b.line {
			to = min(b.col+1, len(cs))
		}
		var lb strings.Builder
		for _, c := range cs[from:max(from, to)] {
			lb.WriteString(c)
		}
		appendLine(strings.TrimRight(lb.String(), " "))
		if sb.Len() > maxCopyBytes {
			break
		}
	}
	return sb.String()
}

func mathBlockAt(codes []codeEntry, li int) *codeEntry {
	for i := range codes {
		c := &codes[i]
		if c.ref.Closed && strings.EqualFold(c.ref.Lang, "math") && c.endLine >= c.line && li >= c.line && li <= c.endLine {
			return c
		}
	}
	return nil
}

// --- code blocks -----------------------------------------------------------

// numberCodes assigns hotkey numbers to closed code blocks whose header is
// on screen, newest first. With none on screen, all closed blocks count.
func (u *UI) numberCodes() []*codeEntry {
	var vis, all []*codeEntry
	for i := len(u.rs.codes) - 1; i >= 0; i-- {
		c := &u.rs.codes[i]
		c.num = 0
		if !c.ref.Closed {
			continue
		}
		all = append(all, c)
		if c.line >= u.rs.view.start && c.line < u.rs.view.end {
			vis = append(vis, c)
		}
	}
	for i, c := range vis {
		if i < 9 {
			c.num = i + 1
		}
	}
	if len(vis) == 0 {
		return all
	}
	return vis
}

func (u *UI) copyCode(n int) {
	list := u.numberCodes()
	if n < 1 || n > len(list) {
		if len(list) == 0 {
			u.notify("no finished code blocks")
		} else {
			u.notify(fmt.Sprintf("no code block %d (have %d)", n, len(list)))
		}
		return
	}
	u.copyCodeEntry(list[n-1])
}

func (u *UI) copyCodeEntry(c *codeEntry) {
	text := c.ref.Text
	if len(text) > maxCopyBytes {
		text = text[:maxCopyBytes]
	}
	u.setClipboard(text)
	what := "code"
	if c.ref.Lang != "" {
		what = c.ref.Lang
	}
	u.notify(fmt.Sprintf("copied %s block (%d lines)", what, strings.Count(text, "\n")+1))
}

// decorateTranscript draws overlays on the visible transcript: code block
// numbers, search hits and the mouse selection.
func (u *UI) decorateTranscript() {
	sc := u.sc
	v := u.rs.view
	u.numberCodes()
	for _, c := range u.rs.codes {
		if c.num == 0 || c.line < v.start || c.line >= v.end {
			continue
		}
		y := v.top + c.line - v.start
		badge := fmt.Sprintf(" alt+%d ", c.num)
		x := v.x + u.rs.lines[c.line].Width() - uniseg.StringWidth(render.CopyLabel) - uniseg.StringWidth(badge)
		if x > v.x+12 {
			render.DrawStr(sc, x, y, v.w, badge, render.StFaint)
		}
	}
	if u.rs.search.open {
		u.searchMatches()
		for i, m := range u.rs.search.matches {
			if m.line < v.start || m.line >= v.end {
				continue
			}
			cur := i == u.rs.search.cur
			restyle(sc, v.x+m.col, v.top+m.line-v.start, m.n, func(old tcell.Style) tcell.Style {
				if cur {
					return tcell.StyleDefault.Background(render.CYellow).Foreground(tcell.ColorBlack).Bold(true).Underline(tcell.UnderlineStyleDouble, tcell.ColorBlack)
				}
				// Other hits keep their colors, underlined in yellow on the selection tint.
				return old.Background(render.CSelBg).Underline(tcell.UnderlineStyleSolid, render.CYellow)
			})
		}
	}
	if u.rs.sel.active {
		a, b := u.rs.sel.a, u.rs.sel.b
		if b.less(a) {
			a, b = b, a
		}
		useReverse := render.CSelBg == tcell.ColorDefault || render.CPanelBg == tcell.ColorDefault
		for li := max(a.line, v.start); li <= b.line && li < v.end; li++ {
			from, to := 0, v.w-v.x
			if li == a.line {
				from = a.col
			}
			if li == b.line {
				to = b.col + 1
			}
			restyle(sc, v.x+from, v.top+li-v.start, to-from, func(st tcell.Style) tcell.Style {
				if useReverse {
					return st.Reverse(true)
				}
				return st.Background(render.CSelBg)
			})
		}
	}
}

func restyle(sc tcell.Screen, x, y, n int, f func(tcell.Style) tcell.Style) {
	for i := 0; i < n; i++ {
		r, comb, st, _ := sc.GetContent(x+i, y)
		sc.SetContent(x+i, y, r, comb, f(st))
	}
}

// --- search ------------------------------------------------------------------

type match struct{ line, col, n int }

type searchState struct {
	open, editing bool
	query         []rune
	cur           int
	matches       []match
	key           string // query/size the matches were computed for
}

const maxMatches = 2000

func (u *UI) openSearch(q string) {
	u.rs.search.open, u.rs.search.editing = true, true
	if q = strings.TrimSpace(q); q != "" {
		u.rs.search.query = []rune(q)
		u.rs.search.editing = false
		u.rs.search.key = ""
		u.searchMatches()
		u.jumpMatch(0, true)
	}
}

// searchMatches recomputes hits when the query or transcript changed.
func (u *UI) searchMatches() {
	q := strings.ToLower(string(u.rs.search.query))
	key := fmt.Sprintf("%s\x00%d\x00%d", q, len(u.rs.lines), u.rs.view.w)
	if key == u.rs.search.key {
		return
	}
	u.rs.search.key = key
	u.rs.search.matches = u.rs.search.matches[:0]
	if q == "" {
		return
	}
	for li, l := range u.rs.lines {
		var b strings.Builder
		for _, s := range l {
			b.WriteString(s.Text)
		}
		text := strings.ToLower(b.String())
		off := 0
		for {
			i := strings.Index(text[off:], q)
			if i < 0 {
				break
			}
			col := uniseg.StringWidth(text[:off+i])
			u.rs.search.matches = append(u.rs.search.matches, match{li, col, uniseg.StringWidth(q)})
			off += i + len(q)
			if len(u.rs.search.matches) >= maxMatches {
				return
			}
		}
	}
	if u.rs.search.cur >= len(u.rs.search.matches) {
		u.rs.search.cur = max(0, len(u.rs.search.matches)-1)
	}
}

// jumpMatch moves to the next (dir 1) or previous (-1) match and scrolls it
// into view. fromBottom starts at the newest match.
func (u *UI) jumpMatch(dir int, fromBottom bool) {
	ms := u.rs.search.matches
	if len(ms) == 0 {
		u.notify("no matches")
		return
	}
	switch {
	case fromBottom:
		u.rs.search.cur = len(ms) - 1
	default:
		u.rs.search.cur = (u.rs.search.cur + dir + len(ms)) % len(ms)
	}
	m := ms[u.rs.search.cur]
	v := u.rs.view
	if m.line < v.start || m.line >= v.end || fromBottom {
		start := max(0, m.line-v.height/2)
		u.scroll = max(0, v.total-v.height-start)
	}
}

func (u *UI) searchKey(ev *tcell.EventKey) bool {
	s := &u.rs.search
	switch ev.Key() {
	case tcell.KeyEscape:
		*s = searchState{matches: s.matches[:0]}
		return true
	case tcell.KeyEnter:
		if s.editing {
			s.editing = false
			s.key = ""
			u.searchMatches()
			u.jumpMatch(0, true)
			return true
		}
		u.jumpMatch(-1, false)
		return true
	case tcell.KeyUp, tcell.KeyCtrlP:
		u.jumpMatch(-1, false)
		return true
	case tcell.KeyDown, tcell.KeyCtrlN:
		u.jumpMatch(1, false)
		return true
	}
	if s.editing {
		switch ev.Key() {
		case tcell.KeyBackspace, tcell.KeyBackspace2:
			if len(s.query) > 0 {
				s.query = s.query[:len(s.query)-1]
			}
			return true
		case tcell.KeyCtrlU:
			s.query = s.query[:0]
			return true
		case tcell.KeyRune:
			if ev.Modifiers()&tcell.ModAlt == 0 && len(s.query) < 200 {
				s.query = append(s.query, ev.Rune())
				// Live: show the newest match while typing.
				s.key = ""
				u.searchMatches()
				if len(s.matches) > 0 {
					u.jumpMatch(0, true)
				}
				return true
			}
		}
		return false
	}
	if ev.Key() == tcell.KeyRune && ev.Modifiers()&tcell.ModAlt == 0 && len(u.ed.Buf) == 0 {
		switch ev.Rune() {
		case 'n': // older (up the transcript), like less after a ? search
			u.jumpMatch(-1, false)
			return true
		case 'N':
			u.jumpMatch(1, false)
			return true
		case '/':
			s.editing = true
			return true
		}
	}
	return false
}

func (u *UI) drawSearchBar(y, w int) {
	sc := u.sc
	bg := tcell.StyleDefault.Background(render.CPanelBg).Foreground(render.CText)
	render.Fill(sc, 0, y, w, bg)
	x := render.DrawStr(sc, 1, y, w, "⌕ ", bg.Foreground(render.CAccent))
	x = render.DrawStr(sc, x, y, w-30, string(u.rs.search.query), bg.Bold(true))
	if u.rs.search.editing {
		sc.SetContent(x, y, '▏', nil, bg.Foreground(render.CAccent))
	}
	info := "no matches"
	if n := len(u.rs.search.matches); n > 0 {
		info = fmt.Sprintf("%d/%d", u.rs.search.cur+1, n)
		if n >= maxMatches {
			info += "+"
		}
	}
	hint := "  enter next · esc close"
	if !u.rs.search.editing {
		hint = "  n/N enter ↑↓ · / edit · esc"
	}
	if len(u.rs.search.query) == 0 {
		info = "type to search"
	}
	r := info + hint
	render.DrawStr(sc, max(x+2, w-uniseg.StringWidth(r)-1), y, w, r, bg.Foreground(render.CDim))
}
