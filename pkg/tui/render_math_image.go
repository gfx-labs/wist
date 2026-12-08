package tui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/gfx-labs/wist/pkg/termimg"
)

// Display math as images. With kitty graphics, a display math block is
// typeset by LaTeX (latex, then dvipng) and shown through unicode
// placeholder cells, which scroll with the transcript like text. Until the
// image is ready, or when LaTeX fails or is missing, the text layout
// shows. PNGs are cached under $XDG_CACHE_HOME/wist/math.

type mathImage struct {
	id         uint32
	png        []byte
	cols, rows int
	failed     bool
}

type mathImages struct {
	u    *UI
	mu   sync.Mutex
	byID map[string]*mathImage // by cache key; nil entry while rendering
	seq  uint32
}

// enableMathImages installs the render hook when the terminal shows kitty
// graphics and LaTeX is installed.
func (u *UI) enableMathImages() {
	if u.cfg.Math == "text" || u.gfx.proto != termimg.Kitty {
		return
	}
	if _, err := exec.LookPath("latex"); err != nil {
		return
	}
	if _, err := exec.LookPath("dvipng"); err != nil {
		return
	}
	m := &mathImages{u: u, byID: map[string]*mathImage{}}
	render.MathImage = m.lines
}

// inlineImageRows caps the height of an image shown in the transcript.
const inlineImageRows = 12

// enableInlineImages shows images from the session below their cards when
// the terminal shows kitty graphics.
func (u *UI) enableInlineImages() {
	if u.gfx.proto != termimg.Kitty {
		return
	}
	render.InlineImage = func(card string, width int) []render.Line {
		i := u.imgs.byNum(imageNumIn(render.Line{{Text: card}}))
		if i < 0 {
			return nil
		}
		im := u.imgs.list[i]
		g := &u.gfx
		cw, ch := g.cellSize()
		if im.w <= 0 {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(im.data))
			if err != nil {
				return nil
			}
			im.w, im.h = cfg.Width, cfg.Height
		}
		fw, fh := termimg.FitSize(im.w, im.h, width*cw, inlineImageRows*ch)
		cols, rows := max(1, (fw+cw-1)/cw), max(1, (fh+ch-1)/ch)
		// A separate id from the side panel's, whose placement has another size.
		id := 0xFB0800 | uint32(os.Getpid()%64)<<12 | uint32(im.num)&0x7ff
		return g.placeholders(id, cols, rows, func() []byte {
			img, err := termimg.DecodeScaled(im.data, fw, fh)
			if err != nil {
				return nil
			}
			padded, _, _ := termimg.PadToCells(img, cw, ch, 'l')
			return termimg.EncodePNG(padded)
		})
	}
}

// lines returns placeholder lines for tex, or nil while it renders or when
// it cannot. It runs on the UI goroutine.
func (m *mathImages) lines(tex string, width int) []render.Line {
	g := &m.u.gfx
	cw, ch := g.cellSize()
	r, gg, b := render.CText.RGB()
	if r < 0 {
		// The theme uses the terminal's own foreground; assume a dark
		// background.
		r, gg, b = 0xd0, 0xd0, 0xd0
	}
	key := fmt.Sprintf("%s\x00%d\x00%02x%02x%02x", tex, ch, r, gg, b)
	m.mu.Lock()
	im, known := m.byID[key]
	if !known {
		m.byID[key] = nil
		m.seq++
		id := 0xFB0000 | uint32(os.Getpid()%64)<<12 | m.seq&0x7ff
		m.mu.Unlock()
		go m.typeset(key, id, tex, cw, ch, [3]int32{r, gg, b})
		return nil
	}
	m.mu.Unlock()
	if im == nil || im.failed {
		return nil
	}
	cols, rows := im.cols, im.rows
	if cols > width {
		// Too wide: the terminal scales it down to fit.
		rows = max(1, (rows*width+cols-1)/cols)
		cols = width
	}
	return g.placeholders(im.id, cols, rows, func() []byte { return im.png })
}

// placeholders uploads image id (from data, the first time) with a
// cols x rows virtual placement and returns the placeholder lines that
// show it.
func (g *gfxState) placeholders(id uint32, cols, rows int, data func() []byte) []render.Line {
	if !g.uploaded[id] {
		png := data()
		if png == nil {
			return nil
		}
		g.write(termimg.KittyTransmit(id, png)...)
		g.uploaded[id] = true
		delete(g.placed, id)
	}
	if size := fmt.Sprintf("%dx%d", cols, rows); g.placed[id] != size {
		g.write(termimg.KittyPlace(id, cols, rows, true))
		g.placed[id] = size
	}
	cr, cg, cb := termimg.IDColor(id)
	st := tcell.StyleDefault.Foreground(tcell.NewRGBColor(cr, cg, cb))
	out := make([]render.Line, rows)
	for y := range rows {
		var sb strings.Builder
		for x := range cols {
			sb.WriteString(string(termimg.PlaceholderCell(y, x)))
		}
		out[y] = render.Line{{Text: sb.String(), St: st}}
	}
	return out
}

// typeset renders tex to a PNG off the UI goroutine, then redraws.
func (m *mathImages) typeset(key string, id uint32, tex string, cw, ch int, fg [3]int32) {
	im := &mathImage{id: id}
	data, err := typesetMath(tex, ch, fg)
	if err == nil {
		var src image.Image
		src, err = png.Decode(bytes.NewReader(data))
		if err == nil {
			// Whole cells, so the terminal draws the glyphs unscaled.
			padded, cols, rows := termimg.PadToCells(src, cw, ch, 'l')
			im.png, im.cols, im.rows = termimg.EncodePNG(padded), cols, rows
		}
	}
	im.failed = err != nil
	m.mu.Lock()
	m.byID[key] = im
	m.mu.Unlock()
	if im.failed {
		return
	}
	m.u.post(func(u *UI) {
		for _, b := range u.blocks {
			b.dirty()
		}
	})
}

// typesetMath runs latex and dvipng on tex, sized so its text matches a
// cell height of ch pixels, in the color fg. Results are cached on disk.
func typesetMath(tex string, ch int, fg [3]int32) ([]byte, error) {
	dpi := ch * 6
	sum := sha256.Sum256(fmt.Appendf(nil, "alpha\x00%s\x00%d\x00%v", tex, dpi, fg))
	dir := os.Getenv("XDG_CACHE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".cache")
	}
	dir = filepath.Join(dir, "wist", "math")
	cached := filepath.Join(dir, hex.EncodeToString(sum[:12])+".png")
	if data, err := os.ReadFile(cached); err == nil {
		return data, nil
	}
	work, err := os.MkdirTemp("", "wist-math-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	body := `\[` + tex + `\]`
	if strings.HasPrefix(strings.TrimSpace(tex), `\begin{`) {
		body = tex
	}
	doc := `\documentclass[12pt]{article}
\usepackage{amsmath,amssymb}
\pagestyle{empty}
\begin{document}
` + body + `
\end{document}
`
	if err := os.WriteFile(filepath.Join(work, "m.tex"), []byte(doc), 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// -no-shell-escape: the source comes from the agent.
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, lastLines(string(out), 3))
		}
		return nil
	}
	if err := run("latex", "-interaction=nonstopmode", "-halt-on-error", "-no-shell-escape", "m.tex"); err != nil {
		return nil, err
	}
	// dvipng's transparent background antialiases against white, which
	// fringes glyphs on a dark terminal. Render black on white and turn
	// darkness into alpha over the text color instead.
	if err := run("dvipng", "-q", "-T", "tight", "-D", fmt.Sprint(dpi), "-bg", "rgb 1 1 1", "-fg", "rgb 0 0 0", "-o", "m.png", "m.dvi"); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(work, "m.png"))
	if err != nil {
		return nil, err
	}
	src, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := range b.Dy() {
		for x := range b.Dx() {
			gray := color.GrayModel.Convert(src.At(b.Min.X+x, b.Min.Y+y)).(color.Gray).Y
			out.SetNRGBA(x, y, color.NRGBA{uint8(fg[0]), uint8(fg[1]), uint8(fg[2]), 255 - gray})
		}
	}
	data := termimg.EncodePNG(out)
	if err := os.MkdirAll(dir, 0o700); err == nil {
		_ = os.WriteFile(cached, data, 0o600)
	}
	return data, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], " | ")
}
