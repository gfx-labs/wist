package tui

import (
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/rivo/uniseg"
)

// The side panel shows, at full height on the right, the pinned or most
// recent mermaid diagram, or else the last tool's output. A plan, when
// present, takes the top part of the panel.

type panelState struct {
	open           bool
	mode           string // "", "diagram", "tool" or "image"
	pinned         string // mermaid source clicked last
	scroll         int
	x, top, bottom int
	cacheKey       string
	cacheLines     []render.Line
}

func (u *UI) togglePanel(mode string) {
	switch mode {
	case "diagram", "tool", "image":
		u.rs.panel.open, u.rs.panel.mode = true, mode
	case "", "toggle":
		u.rs.panel.open = !u.rs.panel.open
	case "off", "close":
		u.rs.panel.open = false
	default:
		u.notify("usage: /panel [diagram|tool|image|off]")
		return
	}
	u.rs.panel.scroll = 0
	if !u.rs.panel.open {
		u.rs.panel.cacheLines, u.rs.panel.cacheKey = nil, ""
	}
}

// panelContent picks what the panel shows and renders it for width w.
func (u *UI) panelContent(w int) (string, []render.Line) {
	mode := u.rs.panel.mode
	src := u.rs.panel.pinned
	if src == "" {
		for i := len(u.blocks) - 1; i >= 0 && src == ""; i-- {
			b := u.blocks[i]
			if b.kind != kindAgent {
				continue
			}
			for j := len(b.codes) - 1; j >= 0; j-- {
				if b.codes[j].Closed && strings.EqualFold(b.codes[j].Lang, "mermaid") {
					src = b.codes[j].Text
					break
				}
			}
		}
	}
	if mode != "tool" && src != "" {
		key := "d\x00" + src
		if u.rs.panel.cacheKey != key {
			ls := render.Mermaid(src)
			if ls == nil {
				for _, s := range strings.Split(src, "\n") {
					ls = append(ls, render.Line{{Text: s, St: render.StDim}})
				}
			}
			u.rs.panel.cacheKey, u.rs.panel.cacheLines = key, ls
		}
		return "diagram", u.rs.panel.cacheLines
	}
	for i := len(u.blocks) - 1; i >= 0; i-- {
		if b := u.blocks[i]; b.kind == kindTool {
			body := b.bodyLines(w, &u.imgs)
			head := b.toolLines(w, false, toolOutputHidden, &u.imgs)[0]
			return "tool", append([]render.Line{head, {}}, body...)
		}
	}
	return "panel", []render.Line{{{Text: "nothing to show yet: ask for a ```mermaid diagram or run a tool", St: render.StFaint.Italic(true)}}}
}

func (u *UI) drawSidePanel(x, top, w, bottom int) {
	sc := u.sc
	u.rs.panel.x, u.rs.panel.top, u.rs.panel.bottom = x-1, top, bottom
	for y := top; y <= bottom; y++ {
		sc.SetContent(x-1, y, '│', nil, render.StFaint)
	}
	if len(u.plan) > 0 && !u.planHidden {
		pl := u.planLines(w - 2)
		pl = pl[:min(len(pl), (bottom-top)/3)]
		for _, l := range pl {
			render.DrawLine(sc, x+1, top, x+w, l)
			top++
		}
		for i := x; i < x+w; i++ {
			sc.SetContent(i, top, '─', nil, render.StFaint)
		}
		top++
	}
	if u.rs.panel.mode == "image" && u.imgs.current() != nil {
		render.DrawStr(sc, x+1, top, x+w, " image · alt+i ", render.StAccent.Bold(true))
		u.drawImagePanel(x+1, top+1, w-2, bottom)
		return
	}
	title, body := u.panelContent(w - 2)
	head := " " + title + " · alt+i "
	render.DrawStr(sc, x+1, top, x+w, head, render.StAccent.Bold(true))
	top++
	h := bottom - top + 1
	if h <= 0 {
		return
	}
	u.rs.panel.scroll = min(u.rs.panel.scroll, max(0, len(body)-h))
	for i, l := range body[u.rs.panel.scroll:] {
		if i >= h {
			break
		}
		render.DrawLine(sc, x+1, top+i, x+w, l)
	}
	if more := len(body) - u.rs.panel.scroll - h; more > 0 {
		msg := " ↓ " + strconv.Itoa(more) + " "
		render.DrawStr(sc, x+w-uniseg.StringWidth(msg)-1, bottom, x+w, msg, tcell.StyleDefault.Foreground(render.CText).Background(render.CSelBg))
	}
}
