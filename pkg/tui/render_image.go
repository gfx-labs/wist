package tui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"strconv"

	"github.com/gfx-labs/wist/pkg/render"
	_ "github.com/gfx-labs/wist/pkg/termimg" // registers PNG/JPEG/GIF/WebP decoders
)

// imagePlaceholder registers an image content block in the image store and
// describes it as a one line card: "🖼 #N mime WxH · click or alt+i".
func imagePlaceholder(s *imageStore, mime, data string) string {
	var n, w, h int
	if s != nil {
		n, w, h = s.addB64("", mime, data)
	} else if raw, err := decodeBase64(data); err == nil {
		w, h = imageSizeBytes(raw)
	}
	out := "\n" + render.ImageMarker
	if n > 0 {
		out += strconv.Itoa(n)
	} else {
		out += "?"
	}
	out += " " + mime
	if w > 0 && h > 0 {
		out += fmt.Sprintf(" %dx%d", w, h)
	}
	return out + " · click or alt+i\n"
}

func decodeBase64(data string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(data)
	}
	return raw, err
}

func imageSizeBytes(b []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

// dimLine fades a rendered line for reasoning text, keeping code colors.
func dimLine(l render.Line) render.Line {
	out := make(render.Line, len(l))
	for i, s := range l {
		fg, _, _ := s.St.Decompose()
		st := s.St
		if fg == render.CText {
			st = st.Foreground(render.CDim)
		}
		out[i] = render.Span{Text: s.Text, St: st}
	}
	return out
}
