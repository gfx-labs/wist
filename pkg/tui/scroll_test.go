package tui

import (
	"fmt"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
)

// TestScrolledViewStays checks that output arriving while the transcript
// is scrolled up leaves the same lines in view, and that at the bottom the
// view follows the output.
func TestScrolledViewStays(t *testing.T) {
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	sc.SetSize(60, 20)
	u, err := newTestDrawUI(sc)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		u.info(fmt.Sprintf("line %d", i))
	}
	u.draw()
	u.scroll = 10
	u.draw()
	visible := func() string {
		var s string
		for _, l := range u.rs.lines[u.rs.view.start:u.rs.view.end] {
			s += lineText(l) + "\n"
		}
		return s
	}
	before := visible()
	for i := range 5 {
		u.info(fmt.Sprintf("new %d", i))
	}
	u.draw()
	if after := visible(); after != before {
		t.Fatalf("view moved:\n%s\nto:\n%s", before, after)
	}
	u.scroll = 0
	u.draw()
	u.info("tail")
	u.draw()
	if u.scroll != 0 || u.rs.view.end != len(u.rs.lines) {
		t.Fatalf("at the bottom the view did not follow: scroll %d", u.scroll)
	}
}

func lineText(l render.Line) string {
	var s string
	for _, sp := range l {
		s += sp.Text
	}
	return s
}

func newTestDrawUI(sc tcell.Screen) (*UI, error) {
	u := &UI{funcs: make(chan func(*UI), 8), connected: true, focused: true, sc: sc}
	return u, nil
}
