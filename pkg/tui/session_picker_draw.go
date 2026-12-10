package tui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/rivo/uniseg"
)

func (u *UI) drawSessionPicker(w, h int) {
	sp := u.sp
	if sp == nil || u.sc == nil {
		return
	}
	sc := u.sc
	wide := w >= 88 && h >= 14

	if wide {
		cardW := min(max(w*42/100, 38), 58)
		leftW := w - cardW - 1
		u.drawSessionPreview(0, 0, leftW, h)
		for y := 0; y < h; y++ {
			sc.SetContent(leftW, y, '│', nil, render.StFaint)
		}
		u.drawSessionCard(leftW+1, 0, cardW, h, true)
		return
	}

	sp.previewRect = spRect{}
	sp.previewMaxScroll = 0
	x0, cardW := 0, w
	if w >= 44 {
		x0, cardW = 1, w-2
	}
	u.drawSessionCard(x0, 0, cardW, h, false)
}

func (u *UI) drawSessionCard(x0, y0, cardW, cardH int, wide bool) {
	sp := u.sp
	sc := u.sc
	if cardW < 10 || cardH < 6 {
		sp.listRect = spRect{}
		sp.tabHits = sp.tabHits[:0]
		sp.rowHits = sp.rowHits[:0]
		return
	}
	now := sp.clock()
	isTerminalTheme := render.CPanelBg == tcell.ColorDefault

	cardBg := render.CPanelBg
	baseSt := tcell.StyleDefault.Background(cardBg).Foreground(render.CText)
	borderSt := baseSt.Foreground(render.CAccent)
	zebraBg := spZebraBg()

	searchBg := render.CCodeBg
	if isTerminalTheme {
		searchBg = tcell.ColorDefault
	}
	searchSt := tcell.StyleDefault.Background(searchBg).Foreground(render.CText)

	ix0 := x0 + 1
	ix1 := x0 + cardW - 1
	innerW := cardW - 2

	// Fill card interior and draw rounded border.
	for y := y0; y < y0+cardH; y++ {
		render.Fill(sc, x0, y, x0+cardW, baseSt)
		sc.SetContent(x0, y, '│', nil, borderSt)
		sc.SetContent(x0+cardW-1, y, '│', nil, borderSt)
	}
	for x := x0; x < x0+cardW; x++ {
		sc.SetContent(x, y0, '─', nil, borderSt)
		sc.SetContent(x, y0+cardH-1, '─', nil, borderSt)
	}
	sc.SetContent(x0, y0, '╭', nil, borderSt)
	sc.SetContent(x0+cardW-1, y0, '╮', nil, borderSt)
	sc.SetContent(x0, y0+cardH-1, '╰', nil, borderSt)
	sc.SetContent(x0+cardW-1, y0+cardH-1, '╯', nil, borderSt)

	// Top border title + count + delayed loading spinner.
	titleX := render.DrawStr(sc, x0+2, y0, ix1-1, " resume session ", borderSt.Bold(true))
	var rightTop string
	if sp.showLoadingChrome() {
		rightTop = fmt.Sprintf(" %s loading ", spinner())
	} else if sp.allCount > 0 || len(sp.matches) > 0 {
		rightTop = fmt.Sprintf(" %d/%d ", len(sp.matches), sp.allCount)
	}
	if rightTop != "" {
		rw := uniseg.StringWidth(rightTop)
		if titleX+1+rw <= ix1 {
			render.DrawStr(sc, ix1-rw, y0, ix1, rightTop, baseSt.Foreground(render.CDim))
		}
	}

	y := y0 + 1

	// Row 1: Search bar.
	render.Fill(sc, ix0, y, ix1, searchSt)
	sx := render.DrawStr(sc, ix0, y, ix1, " ⌕ ", searchSt.Foreground(render.CAccent))
	if len(sp.query) == 0 {
		if sp.mode == spModeSearch && sx < ix1 {
			sc.SetContent(sx, y, '▏', nil, searchSt.Foreground(render.CAccent))
			sx++
		}
		ph := render.Truncate("Search title, prompt, path, transcript…", max(0, ix1-sx-1))
		if ph != "" {
			render.DrawStr(sc, sx, y, ix1, ph, searchSt.Foreground(render.CFaint))
		}
	} else {
		drawEditableLine(sc, sx, y, ix1-1, sp.query, sp.cursor, sp.mode == spModeSearch, searchSt.Bold(true), searchSt.Foreground(render.CAccent))
	}
	y++

	// Row 2: Scope pill bar.
	render.Fill(sc, ix0, y, ix1, baseSt)
	sp.tabHits = sp.tabHits[:0]
	type tabDef struct {
		scope   sessionScope
		full    string
		compact string
	}
	tabs := [3]tabDef{
		{scopeHere, fmt.Sprintf(" 📁 here (%d) ", sp.hereCount), fmt.Sprintf(" here (%d) ", sp.hereCount)},
		{scopeAll, fmt.Sprintf(" all (%d) ", sp.allCount), fmt.Sprintf(" all (%d) ", sp.allCount)},
		{scopeActive, fmt.Sprintf(" ⚡ active (%d) ", sp.activeCount), fmt.Sprintf(" active (%d) ", sp.activeCount)},
	}
	fullTotal := uniseg.StringWidth(tabs[0].full) + uniseg.StringWidth(tabs[1].full) + uniseg.StringWidth(tabs[2].full) + 2
	useCompact := fullTotal > innerW-2
	tx := ix0 + 1
	for _, tab := range tabs {
		label := tab.full
		if useCompact {
			label = tab.compact
		}
		if tx >= ix1 {
			break
		}
		var tst tcell.Style
		if sp.scope == tab.scope {
			if isTerminalTheme {
				tst = tcell.StyleDefault.Foreground(render.CAccent).Bold(true).Reverse(true)
			} else {
				tst = tcell.StyleDefault.Foreground(render.CAccent).Background(render.CSelBg).Bold(true)
			}
		} else {
			tst = baseSt.Foreground(render.CDim)
		}
		endX := render.DrawStr(sc, tx, y, ix1, label, tst)
		sp.tabHits = append(sp.tabHits, spTabHit{scope: tab.scope, x0: tx, x1: endX, y: y})
		tx = endX + 1
	}
	y++

	// Optional inline prompt bar (delete confirmation / rename).
	switch sp.mode {
	case spModeDeleteConfirm:
		delBg := render.CDelBg
		if isTerminalTheme {
			delBg = tcell.ColorDefault
		}
		dst := tcell.StyleDefault.Background(delBg).Foreground(render.CRed).Bold(true)
		render.Fill(sc, ix0, y, ix1, dst)
		suffix := `"? [y/enter] yes · [n/esc] no`
		if innerW < 44 {
			suffix = `"? [y/n]`
		}
		prefix := ` Delete "`
		room := innerW - uniseg.StringWidth(prefix) - uniseg.StringWidth(suffix) - 1
		if room < 4 {
			render.DrawStr(sc, ix0, y, ix1, " Delete? [y/n]", dst)
		} else {
			title := render.Truncate(sp.actionTitle, room)
			px := render.DrawStr(sc, ix0, y, ix1, prefix, dst)
			px = render.DrawStr(sc, px, y, ix1, title, dst.Foreground(render.CText))
			render.DrawStr(sc, px, y, ix1, suffix, dst.Bold(false))
		}
		y++
	case spModeRename:
		rst := tcell.StyleDefault.Background(searchBg).Foreground(render.CText)
		render.Fill(sc, ix0, y, ix1, rst)
		px := render.DrawStr(sc, ix0, y, ix1, " Rename: ", rst.Foreground(render.CAccent).Bold(true))
		hint := " · enter · esc "
		hintW := uniseg.StringWidth(hint)
		inputMax := ix1 - 1
		if inputMax-px > hintW+10 {
			inputMax = ix1 - hintW
			render.DrawStr(sc, ix1-hintW, y, ix1, hint, rst.Foreground(render.CDim))
		}
		drawEditableLine(sc, px, y, inputMax, sp.renameBuf, sp.renameCur, true, rst.Bold(true), rst.Foreground(render.CAccent))
		y++
	}

	// Separator rule.
	if y < y0+cardH-1 {
		sc.SetContent(x0, y, '├', nil, borderSt)
		sc.SetContent(x0+cardW-1, y, '┤', nil, borderSt)
		for x := ix0; x < ix1; x++ {
			sc.SetContent(x, y, '─', nil, baseSt.Foreground(render.CFaint))
		}
		y++
	}

	// Virtualized session list.
	listTop := y
	listBottom := y0 + cardH - 1
	listH := max(0, listBottom-listTop)
	sp.listRect = spRect{x0: ix0, y0: listTop, x1: ix1, y1: listBottom}
	sp.lastListHeight = listH
	sp.ensureSelVisible(listH)
	sp.rowHits = sp.rowHits[:0]

	if listH > 0 {
		if len(sp.matches) == 0 {
			u.drawSessionEmpty(ix0, listTop, innerW, listH, baseSt)
		} else {
			tokens := queryTokens(string(sp.query))
			sessionIdx := 0
			for _, r := range sp.rows {
				rowEnd := r.yOffset + r.lineHeight
				if rowEnd <= sp.scrollTop {
					if r.kind == spRowSession {
						sessionIdx++
					}
					continue
				}
				if r.yOffset >= sp.scrollTop+listH {
					break
				}
				if r.kind == spRowHeader {
					sy := listTop + (r.yOffset - sp.scrollTop)
					if sy >= listTop && sy < listBottom {
						hx := render.DrawStr(sc, ix0+1, sy, ix1-1, r.header+" ", baseSt.Foreground(render.CDim).Bold(true))
						for x := hx; x < ix1-1; x++ {
							sc.SetContent(x, sy, '─', nil, baseSt.Foreground(render.CFaint))
						}
					}
					continue
				}

				m := sp.matches[r.matchIdx]
				e := &sp.entries[m.Index]
				selected := r.matchIdx == sp.sel
				rowBg := cardBg
				if selected && !isTerminalTheme {
					rowBg = render.CSelBg
				} else if !selected && sessionIdx%2 == 1 {
					rowBg = zebraBg
				}
				sessionIdx++

				sy0 := listTop + (r.yOffset - sp.scrollTop)
				hitY0 := max(listTop, sy0)
				hitY1 := min(listBottom, sy0+r.lineHeight)
				if hitY1 > hitY0 {
					sp.rowHits = append(sp.rowHits, spRowHit{matchIdx: r.matchIdx, y0: hitY0, y1: hitY1})
				}

				u.drawSessionRow(ix0, ix1, listTop, listBottom, sy0, m, e, selected, rowBg, tokens, now)
			}
		}
	}

	// Right-border scrollbar when total lines exceed visible height.
	if listH > 0 && sp.totalListLines > listH {
		thumbH := max(1, listH*listH/sp.totalListLines)
		maxScroll := max(1, sp.totalListLines-listH)
		thumbTop := (sp.scrollTop * (listH - thumbH)) / maxScroll
		for i := 0; i < listH; i++ {
			ch := '│'
			st := baseSt.Foreground(render.CFaint)
			if i >= thumbTop && i < thumbTop+thumbH {
				ch = '┃'
				st = baseSt.Foreground(render.CAccent)
			}
			sc.SetContent(x0+cardW-1, listTop+i, ch, nil, st)
		}
	}

	// Bottom border footer (notice or capability-aware shortcuts).
	footY := y0 + cardH - 1
	if sp.notice != "" && now.Sub(sp.noticeAt) < spNoticeDuration {
		msg := " " + render.Truncate(sp.notice, max(0, innerW-2)) + " "
		render.DrawStr(sc, x0+2, footY, ix1-1, msg, baseSt.Foreground(render.CYellow).Bold(true))
	} else {
		caps := u.init.AgentCapabilities.SessionCapabilities
		segs := []string{"enter open", "tab scope"}
		if caps.Title != nil {
			segs = append(segs, "^r rename")
		}
		if caps.Archive != nil {
			segs = append(segs, "^a archive")
		}
		if caps.Delete != nil {
			segs = append(segs, "^d delete")
		}
		segs = append(segs, "^y copy")
		if wide {
			segs = append(segs, "S-↑↓ preview")
		}
		if len(sp.query) > 0 {
			segs = append(segs, "esc clear")
		} else {
			segs = append(segs, "esc close")
		}
		if foot := fitFooterHelp(segs, max(0, innerW-4)); foot != "" {
			render.DrawStr(sc, x0+2, footY, ix1-1, " "+foot+" ", baseSt.Foreground(render.CDim))
		}
	}
}

func (u *UI) drawSessionRow(
	ix0, ix1, listTop, listBottom, sy0 int,
	m sessionMatch,
	e *sessionEntry,
	selected bool,
	rowBg tcell.Color,
	tokens []string,
	now time.Time,
) {
	sp := u.sp
	sc := u.sc
	rowSt := tcell.StyleDefault.Background(rowBg).Foreground(render.CText)
	railCh := ' '
	railSt := rowSt
	if selected {
		railCh = '▌'
		railSt = rowSt.Foreground(render.CAccent)
	}
	hlSt := rowSt.Foreground(render.CYellow).Bold(true)

	// Sub-line 0: [rail][status glyph] [displayTitle with highlights] ... [status/age]
	if sy := sy0; sy >= listTop && sy < listBottom {
		render.Fill(sc, ix0, sy, ix1, rowSt)
		sc.SetContent(ix0, sy, railCh, nil, railSt)

		var glyph string
		var gst tcell.Style
		switch {
		case e.Waiting > 0:
			glyph, gst = "⚠ ", rowSt.Foreground(render.CRed).Bold(true)
		case e.Busy:
			glyph, gst = "⚡ ", rowSt.Foreground(render.CYellow).Bold(true)
		case e.Current:
			glyph, gst = "● ", rowSt.Foreground(render.CGreen)
		case e.Viewers > 0:
			glyph, gst = "◉ ", rowSt.Foreground(render.CCyan)
		default:
			glyph, gst = "  ", rowSt.Foreground(render.CFaint)
		}
		titleX := render.DrawStr(sc, ix0+1, sy, ix1-1, glyph, gst)

		var rightText string
		var rightSt tcell.Style
		switch {
		case e.Waiting > 0:
			rightText, rightSt = "waiting", rowSt.Foreground(render.CRed).Bold(true)
		case e.Busy:
			rightText, rightSt = "running", rowSt.Foreground(render.CYellow).Bold(true)
		default:
			rightText, rightSt = compactAge(e.UpdatedAt, now), rowSt.Foreground(render.CDim)
		}
		rightReserve := 1
		if rightText != "" {
			rightReserve = uniseg.StringWidth(rightText) + 2 // gap + right padding
		}
		titleAvail := max(4, ix1-rightReserve-titleX)
		titleSt := rowSt
		if selected {
			titleSt = titleSt.Bold(true)
			if render.CPanelBg == tcell.ColorDefault {
				titleSt = titleSt.Underline(true)
			}
		}
		drawHighlighted(sc, titleX, sy, ix1-rightReserve, render.Truncate(e.displayTitle(), titleAvail), tokens, titleSt, hlSt)
		if rightText != "" {
			rx := ix1 - uniseg.StringWidth(rightText) - 1
			if rx > titleX {
				render.DrawStr(sc, rx, sy, ix1, rightText, rightSt)
			}
		}
	}

	// Sub-line 1: [rail]  [dir/branch + optional ▸ here + msgs/viewers] ... [shortID / · transcript]
	if sy := sy0 + 1; sy >= listTop && sy < listBottom {
		render.Fill(sc, ix0, sy, ix1, rowSt)
		sc.SetContent(ix0, sy, railCh, nil, railSt)

		var rightText string
		var rightSt tcell.Style
		if m.TranscriptOnly {
			rightText, rightSt = "· transcript", rowSt.Foreground(render.CCyan)
		} else {
			rightText, rightSt = shortSessionID(string(e.ID)), rowSt.Foreground(render.CFaint)
		}
		rightW := uniseg.StringWidth(rightText)
		rightLimit := ix1 - rightW - 2

		x := ix0 + 3
		dimSt := rowSt.Foreground(render.CDim)
		faintSt := rowSt.Foreground(render.CFaint)

		// Another profile's session comes first: enter opens it in a pane there.
		if p := u.foreignProfile(e); p != "" && x < rightLimit {
			x = render.DrawStr(sc, x, sy, rightLimit, render.Truncate(p, max(1, rightLimit-x)), rowSt.Foreground(render.COrange).Bold(true))
			if x+3 <= rightLimit {
				x = render.DrawStr(sc, x, sy, rightLimit, " · ", faintSt)
			}
		}

		if x < rightLimit {
			isHere := sp.scope != scopeHere && sameProject(u.opts.Cwd, e.Cwd, sp.gitCache)
			hereBadge := ""
			hereW := 0
			if isHere {
				hereBadge = " ▸ here"
				hereW = uniseg.StringWidth(hereBadge)
			}

			var locText string
			var locSt tcell.Style
			if sp.scope == scopeHere && e.Branch != "" {
				locText = "⎇ " + e.Branch
				locSt = rowSt.Foreground(render.CCyan)
			} else if e.Cwd != "" {
				locAvail := max(6, rightLimit-x-hereW-3)
				locText = "📁 " + compactDir(e.Cwd, locAvail)
				locSt = dimSt
			} else if e.Branch != "" {
				locText = "⎇ " + e.Branch
				locSt = rowSt.Foreground(render.CCyan)
			}

			if locText != "" {
				maxLocX := rightLimit - hereW
				if maxLocX > x {
					x = render.DrawStr(sc, x, sy, maxLocX, render.Truncate(locText, maxLocX-x), locSt)
				}
			}
			if isHere && x+hereW <= rightLimit {
				x = render.DrawStr(sc, x, sy, rightLimit, hereBadge, rowSt.Foreground(render.CGreen))
			}

			// Optional branch in non-here scopes if room remains.
			if sp.scope != scopeHere && e.Branch != "" {
				br := " · ⎇ " + e.Branch
				if x+uniseg.StringWidth(br) <= rightLimit {
					x = render.DrawStr(sc, x, sy, rightLimit, br, faintSt)
				}
			}

			// Optional message count & viewer count if room remains.
			if e.MessageCount > 0 {
				mc := fmt.Sprintf(" · %d msgs", e.MessageCount)
				if e.MessageCount == 1 {
					mc = " · 1 msg"
				}
				if x+uniseg.StringWidth(mc) <= rightLimit {
					x = render.DrawStr(sc, x, sy, rightLimit, mc, faintSt)
				}
			}
			if e.Viewers > 0 {
				vc := fmt.Sprintf(" · %d viewers", e.Viewers)
				if e.Viewers == 1 {
					vc = " · 1 viewer"
				}
				if x+uniseg.StringWidth(vc) <= rightLimit {
					render.DrawStr(sc, x, sy, rightLimit, vc, rowSt.Foreground(render.CCyan))
				}
			}
		}

		if rightText != "" && ix1-rightW-1 > ix0+2 {
			render.DrawStr(sc, ix1-rightW-1, sy, ix1, rightText, rightSt)
		}
	}

	// Sub-line 2 (optional): [rail]  ↳ <label>: <snippet with gold highlights>,
	// or without a match the last message, marked ❯ when the user wrote it.
	if m.Snippet == "" && e.LastMessage != "" {
		if sy := sy0 + 2; sy >= listTop && sy < listBottom {
			render.Fill(sc, ix0, sy, ix1, rowSt)
			sc.SetContent(ix0, sy, railCh, nil, railSt)
			x := ix0 + 3
			if e.LastKind == "user" {
				x = render.DrawStr(sc, x, sy, ix1-1, "❯ ", rowSt.Foreground(render.CUser).Bold(true))
			}
			if avail := ix1 - 1 - x; avail > 0 {
				render.DrawStr(sc, x, sy, ix1-1, render.Truncate(cleanSingleLine(e.LastMessage), avail), rowSt.Foreground(render.CDim))
			}
		}
	}
	if m.Snippet != "" {
		if sy := sy0 + 2; sy >= listTop && sy < listBottom {
			render.Fill(sc, ix0, sy, ix1, rowSt)
			sc.SetContent(ix0, sy, railCh, nil, railSt)
			label := m.SnippetLabel
			if label == "" {
				label = "match"
			}
			x := render.DrawStr(sc, ix0+3, sy, ix1-1, "↳ "+label+": ", rowSt.Foreground(render.CFaint))
			avail := max(0, ix1-1-x)
			if avail > 0 {
				drawHighlighted(sc, x, sy, ix1-1, render.Truncate(m.Snippet, avail), tokens, rowSt.Foreground(render.CDim), hlSt)
			}
		}
	}
}

func (u *UI) drawSessionEmpty(x0, y0, w, h int, baseSt tcell.Style) {
	sp := u.sp
	sc := u.sc
	var line1, line2 string
	switch {
	case sp.localLoading || sp.upstreamLoading:
		if !sp.showLoadingChrome() {
			return // anti-flicker hold during first 150ms
		}
		line1 = spinner() + " Loading sessions…"
	case sp.loadErr != "":
		line1 = "Could not load sessions"
		line2 = sp.loadErr
	case len(sp.query) > 0:
		line1 = fmt.Sprintf("No sessions match %q", string(sp.query))
		if sp.scope != scopeAll && sp.allCount > 0 {
			line2 = "Press Tab to search all sessions · Esc to clear"
		} else {
			line2 = "Press Esc to clear search"
		}
	case sp.scope == scopeHere && sp.allCount > 0:
		line1 = "No sessions in this project"
		line2 = fmt.Sprintf("Press Tab to view all %d sessions", sp.allCount)
	case sp.scope == scopeActive:
		line1 = "No active sessions right now"
		line2 = "Press Tab to view other scopes"
	default:
		line1 = "No stored sessions yet"
	}

	cy := y0 + max(0, h/2-1)
	if line1 != "" && cy < y0+h {
		t := render.Truncate(line1, max(4, w-4))
		tx := x0 + max(1, (w-uniseg.StringWidth(t))/2)
		render.DrawStr(sc, tx, cy, x0+w-1, t, baseSt.Foreground(render.CDim).Bold(true))
	}
	if line2 != "" && cy+2 < y0+h {
		t := render.Truncate(line2, max(4, w-4))
		tx := x0 + max(1, (w-uniseg.StringWidth(t))/2)
		render.DrawStr(sc, tx, cy+2, x0+w-1, t, baseSt.Foreground(render.CFaint))
	}
}

// --- left conversation preview pane -------------------------------------

func (u *UI) drawSessionPreview(x0, y0, w, h int) {
	sp := u.sp
	sc := u.sc
	sp.previewRect = spRect{x0: x0, y0: y0, x1: x0 + w, y1: y0 + h}
	if w < 12 || h < 6 {
		return
	}
	now := sp.clock()
	px0 := x0 + 1
	px1 := x0 + w - 1
	pw := max(4, w-2)

	// Decide whether to hold the previous preview during the 150ms anti-flicker window.
	entry := sp.selectedEntry()
	held := false
	if sp.previewLoading && now.Before(sp.previewHoldUntil) && sp.previewID != "" && sp.previewLoaded {
		if prev := sp.entryByID(sp.previewID); prev != nil {
			entry = prev
			held = true
		}
	}

	if entry == nil {
		msg := "Select a session to preview"
		tx := x0 + max(1, (w-uniseg.StringWidth(msg))/2)
		render.DrawStr(sc, tx, y0+h/2, px1, msg, render.StFaint)
		sp.previewMaxScroll = 0
		return
	}

	// Header row 0: Title (bold) + right-aligned live status pill or age.
	var pill string
	var pillSt tcell.Style
	switch {
	case entry.Waiting > 0:
		pill = "⚠ waiting"
		pillSt = render.StRed.Bold(true)
	case entry.Busy:
		pill = "⚡ running"
		pillSt = render.StYellow.Bold(true)
	case entry.Current:
		pill = "● current"
		pillSt = render.StGreen.Bold(true)
	case entry.Viewers > 0:
		if entry.Viewers == 1 {
			pill = "◉ 1 viewer"
		} else {
			pill = fmt.Sprintf("◉ %d viewers", entry.Viewers)
		}
		pillSt = render.StCyan
	default:
		pill = compactAge(entry.UpdatedAt, now)
		pillSt = render.StDim
	}

	pillReserve := 0
	if pill != "" {
		pillReserve = uniseg.StringWidth(pill) + 2
	}
	titleAvail := max(4, pw-pillReserve)
	render.DrawStr(sc, px0, y0, px1-pillReserve, render.Truncate(entry.displayTitle(), titleAvail), render.StBase.Bold(true))
	if pill != "" {
		rx := px1 - uniseg.StringWidth(pill)
		if rx > px0 {
			render.DrawStr(sc, rx, y0, px1, pill, pillSt)
		}
	}

	// Header row 1: Metadata strip (profile · dir · branch · N msgs · last activity · id:<shortID>).
	var metaParts []string
	if entry.Profile != "" {
		metaParts = append(metaParts, "profile "+entry.Profile)
	}
	if entry.Cwd != "" {
		metaParts = append(metaParts, "📁 "+compactDir(entry.Cwd, max(12, pw/2)))
	}
	if entry.Branch != "" {
		metaParts = append(metaParts, "⎇ "+entry.Branch)
	}
	if entry.MessageCount > 0 {
		if entry.MessageCount == 1 {
			metaParts = append(metaParts, "1 msg")
		} else {
			metaParts = append(metaParts, fmt.Sprintf("%d msgs", entry.MessageCount))
		}
	}
	if at := exactTime(entry.UpdatedAt, now); at != "" {
		metaParts = append(metaParts, at)
	}
	metaParts = append(metaParts, "id:"+shortSessionID(string(entry.ID)))
	metaLine := strings.Join(metaParts, " · ")
	render.DrawStr(sc, px0, y0+1, px1, render.Truncate(metaLine, pw), render.StDim)

	// Header row 2: Separator rule.
	for x := x0; x < x0+w; x++ {
		sc.SetContent(x, y0+2, '─', nil, render.StFaint)
	}

	bodyTop := y0 + 3
	bodyBottom := y0 + h
	bodyH := bodyBottom - bodyTop
	if bodyH <= 0 {
		return
	}

	// Loading state after 150ms hold expires.
	if sp.previewLoading && !held {
		sp.previewMaxScroll = 0
		if !now.Before(sp.previewHoldUntil) {
			render.DrawStr(sc, px0, bodyTop+1, px1, spinner()+" Loading preview…", render.StDim)
		}
		return
	}

	blocks := sp.previewBlocks
	if entry.ID == u.session && u.session != "" {
		blocks = u.blocks
	}

	if len(blocks) == 0 {
		sp.previewMaxScroll = 0
		cy := bodyTop + 1
		// The stored first prompt and last message stand in for the transcript.
		para := func(text string, st tcell.Style, first, rest render.Line, maxLines int) {
			if cy >= bodyBottom-2 {
				return
			}
			wrapped := render.Wrap([]render.Span{{Text: text, St: st}}, pw, first, rest)
			if len(wrapped) > maxLines {
				wrapped = wrapped[:maxLines]
			}
			for _, l := range wrapped {
				if cy >= bodyBottom-2 {
					break
				}
				render.DrawLine(sc, px0, cy, px1, l)
				cy++
			}
			cy++
		}
		userFirst := render.Line{{Text: "❯ ", St: render.StUser.Bold(true)}}
		indent := render.Line{{Text: "  ", St: render.StUser}}
		fp := cleanSingleLine(entry.FirstPrompt)
		last := cleanSingleLine(entry.LastMessage)
		if fp != "" {
			para(fp, render.StBase.Bold(true), userFirst, indent, max(1, (bodyH-4)/2))
		}
		if last != "" && last != fp {
			if entry.MessageCount > 2 && fp != "" {
				para(fmt.Sprintf("… %d more messages …", entry.MessageCount-2), render.StFaint, nil, nil, 1)
			}
			if entry.LastKind == "user" {
				para(last, render.StBase.Bold(true), userFirst, indent, max(1, bodyH-4))
			} else {
				para(last, render.StBase, nil, nil, max(1, bodyH-4))
			}
		}
		hint := "No local transcript cached yet — press enter to load"
		if entry.ID == u.session && u.session != "" {
			hint = "Current session — no messages yet"
		}
		for _, l := range render.Wrap([]render.Span{{Text: hint, St: render.StDim.Italic(true)}}, pw, nil, nil) {
			if cy >= bodyBottom {
				break
			}
			render.DrawLine(sc, px0, cy, px1, l)
			cy++
		}
		return
	}

	// Render conversation blocks using wist's own block renderer (compact tool output).
	var all []render.Line
	for i, b := range blocks {
		ls := b.lines(pw, false, false, toolOutputHidden, nil)
		if len(ls) == 0 {
			continue
		}
		if i > 0 && spaced(blocks[i-1], b) {
			all = append(all, render.Line{})
		}
		all = append(all, ls...)
	}

	// Search match highlighting + auto-scroll to latest match when searching.
	tokens := queryTokens(string(sp.query))
	lastMatchLine := -1
	if len(tokens) > 0 {
		for li := range all {
			hl, matched := highlightRenderLine(all[li], tokens)
			if matched {
				all[li] = hl
				lastMatchLine = li
			}
		}
		if !sp.previewManual && (sp.previewAutoID != entry.ID || sp.previewAutoQuery != string(sp.query)) {
			sp.previewAutoID = entry.ID
			sp.previewAutoQuery = string(sp.query)
			if lastMatchLine >= 0 && len(all) > bodyH {
				wantStart := min(max(0, lastMatchLine-bodyH/2), len(all)-bodyH)
				sp.previewScroll = max(0, len(all)-bodyH-wantStart)
			} else {
				sp.previewScroll = 0
			}
		}
	}

	maxScroll := max(0, len(all)-bodyH)
	sp.previewMaxScroll = maxScroll
	sp.previewScroll = min(max(0, sp.previewScroll), maxScroll)

	start := max(0, len(all)-bodyH-sp.previewScroll)
	end := min(len(all), start+bodyH)
	for i, l := range all[start:end] {
		render.DrawLine(sc, px0, bodyTop+i, px1, l)
	}

	// Subtle scroll indicators.
	pillBg := tcell.StyleDefault.Foreground(render.CText).Background(render.CSelBg)
	if render.CPanelBg == tcell.ColorDefault {
		pillBg = render.StDim.Reverse(true)
	}
	if start > 0 {
		msg := fmt.Sprintf(" ↑ %d earlier ", start)
		mw := uniseg.StringWidth(msg)
		if px1-mw >= px0 {
			render.DrawStr(sc, px1-mw, bodyTop, px1, msg, pillBg)
		}
	}
	if sp.previewScroll > 0 {
		msg := fmt.Sprintf(" ↓ %d more lines ", sp.previewScroll)
		mw := uniseg.StringWidth(msg)
		if px1-mw >= px0 {
			render.DrawStr(sc, px1-mw, bodyBottom-1, px1, msg, pillBg)
		}
	}
}

// --- drawing & highlight utilities --------------------------------------

func spZebraBg() tcell.Color {
	if render.CPanelBg == tcell.ColorDefault {
		return tcell.ColorDefault
	}
	if render.CPanelBg&tcell.ColorIsRGB == 0 || render.CCodeBg&tcell.ColorIsRGB == 0 {
		return render.CPanelBg
	}
	r1, g1, b1 := render.CPanelBg.RGB()
	r2, g2, b2 := render.CCodeBg.RGB()
	return render.FitColor(tcell.NewRGBColor(
		(r1+r2)/2,
		(g1+g2)/2,
		(b1+b2)/2,
	))
}

func queryTokens(q string) []string {
	trimmed := strings.TrimSpace(strings.ToLower(q))
	if trimmed == "" {
		return nil
	}
	return dedupeTokens(strings.Fields(trimmed))
}

func drawHighlighted(sc tcell.Screen, x, y, maxX int, text string, tokens []string, base, hl tcell.Style) int {
	if len(tokens) == 0 || text == "" {
		return render.DrawStr(sc, x, y, maxX, text, base)
	}
	mask := highlightMask(text, tokens)
	hasAny := false
	for _, b := range mask {
		if b {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return render.DrawStr(sc, x, y, maxX, text, base)
	}

	state := -1
	rest := text
	ri := 0
	for rest != "" && x < maxX {
		var g string
		var w int
		g, rest, w, state = uniseg.FirstGraphemeClusterInString(rest, state)
		rc := utf8.RuneCountInString(g)
		hit := false
		for k := 0; k < rc && ri+k < len(mask); k++ {
			if mask[ri+k] {
				hit = true
				break
			}
		}
		ri += rc
		if w == 0 {
			continue
		}
		if x+w > maxX {
			break
		}
		st := base
		if hit {
			st = hl
		}
		rs := []rune(g)
		sc.SetContent(x, y, rs[0], rs[1:], st)
		for i := 1; i < w; i++ {
			sc.SetContent(x+i, y, ' ', nil, st)
		}
		x += w
	}
	return x
}

func highlightRenderLine(l render.Line, tokens []string) (render.Line, bool) {
	if len(l) == 0 || len(tokens) == 0 {
		return l, false
	}
	var plain strings.Builder
	for _, sp := range l {
		plain.WriteString(sp.Text)
	}
	mask := highlightMask(plain.String(), tokens)
	hasAny := false
	for _, b := range mask {
		if b {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return l, false
	}

	out := make(render.Line, 0, len(l)+4)
	ri := 0
	for _, sp := range l {
		rs := []rune(sp.Text)
		if len(rs) == 0 {
			continue
		}
		runStart := 0
		runHit := ri < len(mask) && mask[ri]
		for i := 1; i <= len(rs); i++ {
			curHit := i < len(rs) && ri+i < len(mask) && mask[ri+i]
			if i == len(rs) || curHit != runHit {
				st := sp.St
				if runHit {
					st = st.Foreground(render.CYellow).Bold(true)
				}
				out = append(out, render.Span{Text: string(rs[runStart:i]), St: st})
				runStart = i
				runHit = curHit
			}
		}
		ri += len(rs)
	}
	return out, true
}

func drawEditableLine(sc tcell.Screen, x, y, maxX int, buf []rune, cur int, showCursor bool, textSt, curSt tcell.Style) {
	if x >= maxX {
		return
	}
	cur = min(max(cur, 0), len(buf))
	avail := maxX - x
	if showCursor {
		avail-- // room for '▏'
	}
	if avail <= 0 {
		if showCursor && x < maxX {
			sc.SetContent(x, y, '▏', nil, curSt)
		}
		return
	}

	// Scroll left edge so cursor stays visible.
	start := 0
	before := string(buf[:cur])
	if uniseg.StringWidth(before) > avail {
		w := 0
		start = cur
		for start > 0 {
			rw := uniseg.StringWidth(string(buf[start-1 : start]))
			if w+rw > avail {
				break
			}
			w += rw
			start--
		}
	}

	cx := render.DrawStr(sc, x, y, maxX, string(buf[start:cur]), textSt)
	if showCursor && cx < maxX {
		sc.SetContent(cx, y, '▏', nil, curSt)
		cx++
	}
	if cur < len(buf) && cx < maxX {
		render.DrawStr(sc, cx, y, maxX, string(buf[cur:]), textSt)
	}
}
