// Package render turns text into styled screen lines: spans and lines,
// wrapping and truncation, a streaming markdown renderer, syntax
// highlighting, an ASCII mermaid renderer, LaTeX math rendering, and the
// color theme.
package render

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"
)

// Theme colors loosely follow jcode's dark palette. ApplyTheme replaces
// them; the C prefix marks a color, St a style built from one.
var (
	CText    = tcell.NewRGBColor(0xd8, 0xdb, 0xe2)
	CDim     = tcell.NewRGBColor(0x7a, 0x80, 0x8c)
	CFaint   = tcell.NewRGBColor(0x4a, 0x4f, 0x5a)
	CAccent  = tcell.NewRGBColor(0x8a, 0xb4, 0xf8)
	CUser    = tcell.NewRGBColor(0xc3, 0xa6, 0xff)
	CGreen   = tcell.NewRGBColor(0x8b, 0xd5, 0x8b)
	CRed     = tcell.NewRGBColor(0xf2, 0x8b, 0x82)
	CYellow  = tcell.NewRGBColor(0xf0, 0xc6, 0x74)
	CCyan    = tcell.NewRGBColor(0x7d, 0xd3, 0xe0)
	COrange  = tcell.NewRGBColor(0xf5, 0xa9, 0x7f)
	CCodeBg  = tcell.NewRGBColor(0x1e, 0x21, 0x27)
	CPanelBg = tcell.NewRGBColor(0x23, 0x26, 0x2d)
	CSelBg   = tcell.NewRGBColor(0x33, 0x3a, 0x4a)
	CAddBg   = tcell.NewRGBColor(0x1c, 0x33, 0x23)
	CDelBg   = tcell.NewRGBColor(0x3b, 0x1f, 0x22)
)

// Base styles derived from the theme colors, rebuilt by ApplyTheme.
var (
	StBase   = tcell.StyleDefault.Foreground(CText)
	StDim    = tcell.StyleDefault.Foreground(CDim)
	StFaint  = tcell.StyleDefault.Foreground(CFaint)
	StAccent = tcell.StyleDefault.Foreground(CAccent)
	StUser   = tcell.StyleDefault.Foreground(CUser)
	StGreen  = tcell.StyleDefault.Foreground(CGreen)
	StRed    = tcell.StyleDefault.Foreground(CRed)
	StYellow = tcell.StyleDefault.Foreground(CYellow)
	StCyan   = tcell.StyleDefault.Foreground(CCyan)
	StCode   = tcell.StyleDefault.Foreground(COrange)
)

// CodeRef locates a fenced code block or display math block in a rendered
// message: the index of its header line, its last line, its language and its
// raw source. Only closed blocks get a copy button.
type CodeRef struct {
	Line    int    // index of the header line
	EndLine int    // index of the last rendered line (inclusive)
	Lang    string // fence info string (or "math" for display math blocks)
	Text    string // code or LaTeX without fences/delimiters
	Closed  bool   // the closing fence/delimiter has arrived
}

// CopyLabel is the clickable copy button on a code block header.
const CopyLabel = "⧉ copy"

// Markdown renders md into lines of at most width cells. It is a line
// oriented renderer that copes with partial input, so it can be run on a
// message while it streams.
func Markdown(md string, width int, base tcell.Style) []Line {
	out, _ := MarkdownDoc(md, width, base)
	return out
}

// listCtx tracks one level of an open list so numbering continues across
// blank lines and code blocks.
type listCtx struct {
	indent  int
	num     int
	ordered bool
}

var bullets = []string{"• ", "◦ ", "▪ ", "‣ "}

// MarkdownDoc is Markdown that also reports the fenced code blocks.
func MarkdownDoc(md string, width int, base tcell.Style) ([]Line, []CodeRef) {
	if width < 4 {
		width = 4
	}
	var out []Line
	var codes []CodeRef
	lines := strings.Split(md, "\n")
	refs := linkRefs(lines)
	inCode := false
	fence := ""
	lang := ""
	var code []string
	codeStart := 0
	hlState := 0
	inMath := false
	mathEnd := ""
	var mathLines []string
	mathStart := 0
	var lists []listCtx
	contIndent := -1 // indent of text continuing the last list item or footnote
	contPad := 0

	codeBar := Line{{"│ ", StFaint}}
	header := func(lang string, closed bool) Line {
		label := "╭─"
		if lang != "" {
			label += " " + lang + " "
		}
		l := Line{{label, StFaint}}
		if closed {
			pad := width - l.Width() - uniseg.StringWidth(CopyLabel)
			if pad < 1 {
				return l
			}
			l = append(l, Span{strings.Repeat("─", pad-1) + " ", StFaint}, Span{CopyLabel, StAccent})
		}
		return l
	}
	emitMath := func(src string) {
		eq := displayMath(src, max(width-codeBar.Width(), 8))
		if eq == nil {
			return
		}
		start := len(out)
		out = append(out, header("math", true))
		for _, d := range eq {
			out = append(out, cutLine(append(append(Line{}, codeBar...), d...), width))
		}
		out = append(out, Line{{"╰─", StFaint}})
		codes = append(codes, CodeRef{
			Line:    start,
			EndLine: len(out) - 1,
			Lang:    "math",
			Text:    src,
			Closed:  true,
		})
	}
	closeCode := func(closed bool) {
		src := strings.Join(code, "\n")
		if closed {
			out[codeStart] = header(lang, true)
			if strings.EqualFold(lang, "mermaid") {
				if dia := Mermaid(src); dia != nil {
					out = out[:codeStart+1]
					for _, d := range dia {
						out = append(out, cutLine(append(append(Line{}, codeBar...), d...), width))
					}
				}
			} else if strings.EqualFold(lang, "math") {
				if eq := displayMath(src, max(width-codeBar.Width(), 8)); eq != nil {
					out = out[:codeStart+1]
					for _, d := range eq {
						out = append(out, cutLine(append(append(Line{}, codeBar...), d...), width))
					}
				}
			}
			out = append(out, Line{{"╰─", StFaint}})
		}
		codes = append(codes, CodeRef{
			Line:    codeStart,
			EndLine: len(out) - 1,
			Lang:    lang,
			Text:    src,
			Closed:  closed,
		})
		code = nil
	}

	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		trimmed := strings.TrimSpace(raw)

		if inCode {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
				inCode = false
				closeCode(true)
				continue
			}
			// Strip the fence's own indentation (list-nested code).
			code = append(code, raw)
			var hl []Span
			hl, hlState = highlightLine(raw, lang, hlState)
			out = append(out, Wrap(hl, width, codeBar, codeBar)...)
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			n := len(trimmed) - len(strings.TrimLeft(trimmed, trimmed[:1]))
			fence = trimmed[:n]
			inCode, hlState = true, 0
			lang = strings.TrimSpace(trimmed[n:])
			codeStart = len(out)
			out = append(out, header(lang, false))
			continue
		}

		if inMath {
			if idx := strings.Index(trimmed, mathEnd); idx >= 0 {
				if before := strings.TrimSpace(trimmed[:idx]); before != "" {
					mathLines = append(mathLines, before)
				}
				inMath = false
				out = out[:mathStart]
				emitMath(strings.Join(mathLines, "\n"))
				mathLines = nil
				if after := strings.TrimSpace(trimmed[idx+len(mathEnd):]); after != "" {
					out = append(out, Wrap(inlineRefs(after, base, refs), width, nil, nil)...)
				}
				continue
			}
			mathLines = append(mathLines, raw)
			if trimmed != "" {
				out = append(out, Wrap([]Span{{trimmed, StDim}}, width, codeBar, codeBar)...)
			}
			continue
		}
		if open, closeDelim, ok := displayMathOpen(trimmed); ok {
			rest := trimmed[len(open):]
			if strings.HasSuffix(rest, closeDelim) {
				body := strings.TrimSpace(rest[:len(rest)-len(closeDelim)])
				if body != "" && !strings.Contains(body, closeDelim) {
					emitMath(body)
					continue
				}
			} else if !strings.Contains(rest, closeDelim) {
				inMath = true
				mathEnd = closeDelim
				mathStart = len(out)
				mathLines = nil
				out = append(out, header("math", false))
				if body := strings.TrimSpace(rest); body != "" {
					mathLines = append(mathLines, body)
					out = append(out, Wrap([]Span{{body, StDim}}, width, codeBar, codeBar)...)
				}
				continue
			}
		}

		if trimmed == "" {
			if len(out) > 0 && len(out[len(out)-1]) != 0 {
				out = append(out, Line{})
			}
			continue
		}
		if _, ok := refDef(trimmed); ok {
			continue
		}

		indent := len(raw) - len(strings.TrimLeft(raw, " "))

		// Headings, ATX and setext.
		if h := headingLevel(trimmed); h > 0 {
			lists, contIndent = nil, -1
			out = append(out, headingLines(strings.TrimRight(strings.TrimSpace(trimmed[h:]), "# "), h, width, base, refs)...)
			continue
		}
		if i+1 < len(lines) && indent < 4 && !strings.HasPrefix(trimmed, ">") && !strings.HasPrefix(trimmed, "|") {
			if _, _, isList := listItem(trimmed); !isList {
				if lvl := setextLevel(strings.TrimSpace(lines[i+1])); lvl > 0 {
					lists, contIndent = nil, -1
					out = append(out, headingLines(trimmed, lvl, width, base, refs)...)
					i++
					continue
				}
			}
		}

		if isRule(trimmed) {
			out = append(out, Line{{strings.Repeat("─", min(width, 40)), StFaint}})
			continue
		}

		if strings.HasPrefix(trimmed, "|") {
			j := i
			for j < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[j]), "|") {
				j++
			}
			out = append(out, table(lines[i:j], width, base, refs)...)
			i = j - 1
			continue
		}

		if depth, text := quoteDepth(trimmed); depth > 0 {
			bar := Line{{strings.Repeat("▎ ", min(depth, 6)), StFaint}}
			if text == "" {
				out = append(out, bar)
				continue
			}
			out = append(out, Wrap(inlineRefs(text, base.Italic(true).Foreground(CDim), refs), width, bar, bar)...)
			continue
		}

		if label, body, ok := footnoteDef(trimmed); ok {
			lists = nil
			marker := "[^" + label + "]: "
			first := Line{{marker, StAccent}}
			next := Line{{strings.Repeat(" ", uniseg.StringWidth(marker)), base}}
			contIndent, contPad = indent+1, next.Width()
			out = append(out, Wrap(inlineRefs(body, base.Foreground(CDim), refs), width, first, next)...)
			continue
		}

		if card, ok := imageCard(trimmed); ok {
			out = append(out, card)
			if InlineImage != nil {
				out = append(out, InlineImage(trimmed, width)...)
			}
			continue
		}

		if marker, rest, ok := listItem(trimmed); ok {
			for len(lists) > 0 && lists[len(lists)-1].indent > indent {
				lists = lists[:len(lists)-1]
			}
			if len(lists) == 0 || lists[len(lists)-1].indent < indent {
				lists = append(lists, listCtx{indent: indent})
			}
			lv := len(lists) - 1
			cur := &lists[lv]
			ordered := marker != "• "
			if ordered {
				n := atoiPrefix(marker)
				if cur.ordered && cur.num > 0 && n <= cur.num {
					n = cur.num + 1 // models often write 1. 1. 1. or restart after code
				}
				cur.num, cur.ordered = n, true
				marker = itoa(n) + ". "
			} else {
				cur.ordered = false
				marker = bullets[min(lv, len(bullets)-1)]
			}
			pad := strings.Repeat("  ", min(lv, 6))
			mst := StAccent
			if lv > 0 {
				mst = StDim
			}
			first := Line{{pad + marker, mst}}
			next := Line{{pad + strings.Repeat(" ", uniseg.StringWidth(marker)), base}}
			if strings.HasPrefix(rest, "[ ] ") {
				first = Line{{pad + "☐ ", StDim}}
				rest = rest[4:]
			} else if strings.HasPrefix(rest, "[x] ") || strings.HasPrefix(rest, "[X] ") {
				first = Line{{pad + "☑ ", StGreen}}
				rest = rest[4:]
			}
			contIndent, contPad = indent+1, next.Width()
			out = append(out, Wrap(inlineRefs(rest, base, refs), width, first, next)...)
			continue
		}

		// Paragraph text. Indented text after a list item continues it.
		if contIndent >= 0 && indent >= contIndent {
			p := Line{{strings.Repeat(" ", contPad), base}}
			out = append(out, Wrap(inlineRefs(trimmed, base, refs), width, p, p)...)
			continue
		}
		if indent == 0 {
			lists, contIndent = nil, -1
		}
		// Model output means its single newlines, so each source line
		// starts a new screen line.
		out = append(out, Wrap(inlineRefs(trimmed, base, refs), width, nil, nil)...)
	}
	if inCode {
		closeCode(false)
	}
	if inMath {
		codes = append(codes, CodeRef{
			Line:    mathStart,
			EndLine: len(out) - 1,
			Lang:    "math",
			Text:    strings.Join(mathLines, "\n"),
			Closed:  false,
		})
	}
	for len(out) > 0 && len(out[len(out)-1]) == 0 {
		out = out[:len(out)-1]
	}
	return out, codes
}

func headingLines(text string, level, width int, base tcell.Style, refs map[string]string) []Line {
	st := base.Bold(true).Foreground(CAccent)
	if level > 2 {
		st = base.Bold(true)
	}
	if level == 1 {
		st = st.Underline(true)
	}
	return Wrap(inlineRefs(text, st, refs), width, nil, nil)
}

func setextLevel(s string) int {
	if len(s) < 2 {
		return 0
	}
	switch {
	case strings.Trim(s, "=") == "":
		return 1
	case strings.Trim(s, "-") == "":
		return 2
	}
	return 0
}

// CutLine truncates a rendered line to w cells.
func CutLine(l Line, w int) Line { return cutLine(l, w) }

// cutLine truncates a rendered line to w cells.
func cutLine(l Line, w int) Line {
	var out Line
	used := 0
	for _, s := range l {
		sw := uniseg.StringWidth(s.Text)
		if used+sw <= w {
			out = append(out, s)
			used += sw
			continue
		}
		if t := Truncate(s.Text, w-used); t != "" {
			out = append(out, Span{t, s.St})
		}
		break
	}
	return out
}

func atoiPrefix(s string) int {
	n := 0
	for i := 0; i < len(s) && s[i] >= '0' && s[i] <= '9'; i++ {
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func itoa(n int) string { return strconv.Itoa(n) }

// refDef parses a reference link definition `[id]: url "title"`.
func refDef(s string) ([2]string, bool) {
	if !strings.HasPrefix(s, "[") || strings.HasPrefix(s, "[^") {
		return [2]string{}, false
	}
	end := strings.Index(s, "]:")
	if end < 2 {
		return [2]string{}, false
	}
	url := strings.TrimSpace(s[end+2:])
	if url == "" {
		return [2]string{}, false
	}
	if f := strings.Fields(url); len(f) > 0 {
		url = strings.Trim(f[0], "<>")
	}
	return [2]string{strings.ToLower(s[1:end]), url}, true
}

func linkRefs(lines []string) map[string]string {
	var refs map[string]string
	for _, l := range lines {
		if d, ok := refDef(strings.TrimSpace(l)); ok {
			if refs == nil {
				refs = map[string]string{}
			}
			refs[d[0]] = d[1]
		}
	}
	return refs
}

// InlineImage, when set, returns lines that show the image named by an
// image card (ImageMarker, number, name) below it, in at most width cells.
var InlineImage func(card string, width int) []Line

// imageCard renders the image placeholder produced for image content
// blocks as a clickable card.
func imageCard(s string) (Line, bool) {
	if !strings.HasPrefix(s, ImageMarker) {
		return nil, false
	}
	return Line{{" " + s + " ", tcell.StyleDefault.Foreground(CText).Background(CPanelBg)}}, true
}

func headingLevel(s string) int {
	n := 0
	for n < len(s) && n < 6 && s[n] == '#' {
		n++
	}
	if n > 0 && n < len(s) && s[n] == ' ' {
		return n
	}
	return 0
}

func isRule(s string) bool {
	if len(s) < 3 {
		return false
	}
	c := s[0]
	if c != '-' && c != '*' && c != '_' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != c && s[i] != ' ' {
			return false
		}
	}
	return true
}

func listItem(s string) (marker, rest string, ok bool) {
	if len(s) >= 2 && (s[0] == '-' || s[0] == '*' || s[0] == '+') && s[1] == ' ' {
		return "• ", s[2:], true
	}
	i := 0
	for i < len(s) && i < 4 && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(s) && (s[i] == '.' || s[i] == ')') && s[i+1] == ' ' {
		return s[:i+1] + " ", s[i+2:], true
	}
	return "", "", false
}

// inline styles `code`, **bold**, *italic*, ~~strike~~ and [links](url).
func inline(s string, base tcell.Style) []Span {
	var out []Span
	var b strings.Builder
	st := base
	bold, italic, strike := false, false, false
	emit := func() {
		if b.Len() > 0 {
			out = append(out, Span{b.String(), st})
			b.Reset()
		}
	}
	restyle := func() {
		st = base.Bold(bold).Italic(italic).StrikeThrough(strike)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '`':
			end := strings.IndexByte(s[i+1:], '`')
			if end < 0 {
				b.WriteByte(c)
				continue
			}
			emit()
			out = append(out, Span{s[i+1 : i+1+end], StCode})
			i += end + 1
		case c == '\\' && i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '['):
			closer := `\)`
			if s[i+1] == '[' {
				closer = `\]`
			}
			if end := findTeXClose(s, i+2, closer); end > i+2 {
				emit()
				out = append(out, MathInline(s[i+2:end], st)...)
				i = end + 1
				continue
			}
			b.WriteByte(s[i+1])
			i++
		case c == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_[]()#+-.!~|$", s[i+1]) >= 0:
			b.WriteByte(s[i+1])
			i++
		case c == '$' && i+1 < len(s) && s[i+1] == '$':
			if end := findTeXClose(s, i+2, "$$"); end > i+2 {
				emit()
				out = append(out, MathInline(s[i+2:end], st)...)
				i = end + 1
				continue
			}
			b.WriteByte(c)
		case c == '$':
			if end := findInlineDollar(s, i); end > i+1 {
				emit()
				out = append(out, MathInline(s[i+1:end], st)...)
				i = end
				continue
			}
			b.WriteByte(c)
		case c == '*' && i+1 < len(s) && s[i+1] == '*', c == '_' && i+1 < len(s) && s[i+1] == '_':
			emit()
			bold = !bold
			restyle()
			i++
		case c == '~' && i+1 < len(s) && s[i+1] == '~':
			emit()
			strike = !strike
			restyle()
			i++
		case (c == '*' || c == '_') && emphasisEdge(s, i):
			emit()
			italic = !italic
			restyle()
		case c == '!' && i+1 < len(s) && s[i+1] == '[':
			close := strings.Index(s[i+1:], "](")
			if close < 0 {
				b.WriteByte(c)
				continue
			}
			end := strings.IndexByte(s[i+1+close:], ')')
			if end < 0 {
				b.WriteByte(c)
				continue
			}
			emit()
			alt := strings.TrimSpace(s[i+2 : i+1+close])
			if alt == "" {
				alt = "image"
			}
			url := strings.TrimSpace(s[i+1+close+2 : i+1+close+end])
			imgSt := StDim
			if url != "" {
				imgSt = linkStyle(StDim, url)
			}
			out = append(out, Span{"[🖼 " + alt + "]", imgSt})
			if url != "" && url != alt {
				out = append(out, Span{" (" + url + ")", StFaint})
			}
			i += 1 + close + end
		case c == '[':
			if i+2 < len(s) && s[i+1] == '^' {
				if end := strings.IndexByte(s[i+2:], ']'); end > 0 {
					label := s[i+2 : i+2+end]
					after := i + 2 + end + 1
					if !strings.ContainsAny(label, " \t[]") && (after >= len(s) || (s[after] != '(' && s[after] != ':')) {
						emit()
						out = append(out, Span{"[^" + label + "]", StAccent})
						i = after - 1
						continue
					}
				}
			}
			close := strings.Index(s[i:], "](")
			if close < 0 {
				b.WriteByte(c)
				continue
			}
			end := strings.IndexByte(s[i+close:], ')')
			if end < 0 {
				b.WriteByte(c)
				continue
			}
			emit()
			text := s[i+1 : i+close]
			url := s[i+close+2 : i+close+end]
			out = append(out, Span{text, linkStyle(base.Foreground(CAccent), url)})
			if url != text {
				out = append(out, Span{" (" + url + ")", StFaint})
			}
			i += close + end
		default:
			b.WriteByte(c)
		}
	}
	emit()
	return Linkify(out)
}

// emphasisEdge reports whether a single * or _ at i opens or closes
// emphasis rather than sitting inside a word or standing alone.
func emphasisEdge(s string, i int) bool {
	prevSpace := i == 0 || s[i-1] == ' '
	nextSpace := i+1 >= len(s) || s[i+1] == ' '
	if prevSpace && nextSpace {
		return false
	}
	if s[i] == '_' && !prevSpace && !nextSpace {
		return false // snake_case
	}
	if prevSpace || nextSpace {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:i])
	next, _ := utf8.DecodeRuneInString(s[i+1:])
	return !isWord(next) || !isWord(prev)
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func quoteDepth(s string) (int, string) {
	depth := 0
	i := 0
	for i < len(s) {
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i < len(s) && s[i] == '>' {
			depth++
			i++
			if i < len(s) && s[i] == ' ' {
				i++
			}
			continue
		}
		break
	}
	return depth, strings.TrimSpace(s[i:])
}

func footnoteDef(s string) (label, body string, ok bool) {
	if !strings.HasPrefix(s, "[^") {
		return "", "", false
	}
	end := strings.Index(s[2:], "]:")
	if end <= 0 {
		return "", "", false
	}
	label = s[2 : 2+end]
	if strings.ContainsAny(label, " \t[]") {
		return "", "", false
	}
	return label, strings.TrimSpace(s[2+end+2:]), true
}

func splitTableRow(r string) []string {
	r = strings.TrimSpace(r)
	r = strings.TrimPrefix(r, "|")
	if strings.HasSuffix(r, "|") && !strings.HasSuffix(r, `\|`) {
		r = strings.TrimSuffix(r, "|")
	}
	var parts []string
	var b strings.Builder
	for i := 0; i < len(r); i++ {
		if r[i] == '\\' && i+1 < len(r) && r[i+1] == '|' {
			b.WriteByte('|')
			i++
			continue
		}
		if r[i] == '|' {
			parts = append(parts, strings.TrimSpace(b.String()))
			b.Reset()
			continue
		}
		b.WriteByte(r[i])
	}
	parts = append(parts, strings.TrimSpace(b.String()))
	return parts
}

func isTableSep(r []string) bool {
	if len(r) == 0 {
		return false
	}
	hasDash := false
	for _, c := range r {
		if c == "" || strings.Trim(c, "-: ") != "" {
			return false
		}
		if strings.ContainsRune(c, '-') {
			hasDash = true
		}
	}
	return hasDash
}

func parseTableAligns(r []string, cols int) []byte {
	aligns := make([]byte, cols)
	for k := range cols {
		aligns[k] = 'l'
		if k >= len(r) {
			continue
		}
		c := strings.TrimSpace(r[k])
		left := strings.HasPrefix(c, ":")
		right := strings.HasSuffix(c, ":")
		switch {
		case left && right:
			aligns[k] = 'c'
		case right:
			aligns[k] = 'r'
		}
	}
	return aligns
}

// wrapCell wraps spans to at most w cells, handling narrow widths (<4) where
// Wrap clamps to 4.
func wrapCell(spans []Span, w int) []Line {
	if w <= 0 {
		return []Line{{}}
	}
	if Line(spans).Width() <= w {
		return []Line{Line(spans)}
	}
	if w >= 4 {
		return Wrap(spans, w, nil, nil)
	}
	var out []Line
	var cur Line
	curW := 0
	for _, s := range spans {
		state := -1
		rest := s.Text
		for rest != "" {
			var g string
			var gw int
			g, rest, gw, state = uniseg.FirstGraphemeClusterInString(rest, state)
			if gw == 0 {
				continue
			}
			if curW+gw > w && curW > 0 {
				out = append(out, trimRight(cur))
				cur, curW = nil, 0
			}
			if gw > w {
				continue
			}
			if n := len(cur); n > 0 && cur[n-1].St == s.St {
				cur[n-1].Text += g
			} else {
				cur = append(cur, Span{g, s.St})
			}
			curW += gw
		}
	}
	if len(cur) > 0 || len(out) == 0 {
		out = append(out, trimRight(cur))
	}
	return out
}

func table(rows []string, width int, base tcell.Style, refs map[string]string) []Line {
	cells := make([][]string, 0, len(rows))
	for _, r := range rows {
		cells = append(cells, splitTableRow(r))
	}
	cols := 0
	for _, r := range cells {
		cols = max(cols, len(r))
	}
	if cols == 0 {
		return nil
	}
	widths := make([]int, cols)
	aligns := make([]byte, cols)
	for k := range aligns {
		aligns[k] = 'l'
	}
	hasAligns := false
	for _, r := range cells {
		if isTableSep(r) {
			if !hasAligns {
				aligns = parseTableAligns(r, cols)
				hasAligns = true
			}
			continue
		}
		for k, c := range r {
			widths[k] = max(widths[k], Line(inlineRefs(c, base, refs)).Width())
		}
	}
	for k := range widths {
		if widths[k] == 0 {
			widths[k] = 1
		}
	}

	avail := width - (cols*3 + 1)
	if avail < cols {
		// Terminal is too narrow for even 1-cell bordered columns.
		var out []Line
		for _, r := range cells {
			if isTableSep(r) {
				continue
			}
			out = append(out, Wrap(inlineRefs(strings.Join(r, " │ "), base, refs), width, nil, nil)...)
		}
		return out
	}

	sumW := 0
	for _, w := range widths {
		sumW += w
	}
	if sumW > avail {
		minCol := max(1, min(5, avail/cols))
		for sumW > avail {
			widest := -1
			for k, w := range widths {
				if w > minCol && (widest < 0 || w > widths[widest]) {
					widest = k
				}
			}
			if widest < 0 {
				// All columns are <= minCol; shrink the largest above 1.
				for k, w := range widths {
					if w > 1 && (widest < 0 || w > widths[widest]) {
						widest = k
					}
				}
			}
			if widest < 0 {
				break
			}
			widths[widest]--
			sumW--
		}
	}

	var out []Line
	for ri, r := range cells {
		if isTableSep(r) {
			var b strings.Builder
			b.WriteString("├")
			for k, w := range widths {
				b.WriteString(strings.Repeat("─", w+2))
				if k < cols-1 {
					b.WriteString("┼")
				}
			}
			b.WriteString("┤")
			out = append(out, Line{{b.String(), StFaint}})
			continue
		}
		st := base
		if ri == 0 {
			st = base.Bold(true)
		}
		wrapped := make([][]Line, cols)
		rowHeight := 1
		for k := range cols {
			c := ""
			if k < len(r) {
				c = r[k]
			}
			wrapped[k] = wrapCell(inlineRefs(c, st, refs), widths[k])
			rowHeight = max(rowHeight, len(wrapped[k]))
		}
		for sub := range rowHeight {
			l := Line{{"│", StFaint}}
			for k := range cols {
				var cl Line
				if sub < len(wrapped[k]) {
					cl = wrapped[k][sub]
				}
				pad := max(0, widths[k]-cl.Width())
				leftPad := 0
				switch aligns[k] {
				case 'r':
					leftPad = pad
				case 'c':
					leftPad = pad / 2
				}
				rightPad := pad - leftPad
				l = append(l, Span{strings.Repeat(" ", leftPad+1), base})
				l = append(l, cl...)
				l = append(l, Span{strings.Repeat(" ", rightPad+1), base}, Span{"│", StFaint})
			}
			out = append(out, l)
		}
	}
	return out
}

var (
	htmlTagRE = regexp.MustCompile(`</?[a-zA-Z][a-zA-Z0-9-]*(\s[^<>]*)?/?>|<!--.*?-->`)
	refLinkRE = regexp.MustCompile(`\[([^\[\]]+)\]\[([^\[\]]*)\]`)
	brRE      = regexp.MustCompile(`(?i)<br\s*/?>`)
)

// inlineRefs is inline with reference links resolved and inline HTML tags
// stripped (outside code spans).
func inlineRefs(s string, base tcell.Style, refs map[string]string) []Span {
	if strings.IndexByte(s, '<') >= 0 || strings.IndexByte(s, '[') >= 0 {
		s = mapOutsideCode(s, func(t string) string {
			if strings.IndexByte(t, '<') >= 0 {
				t = brRE.ReplaceAllString(t, " ")
				t = htmlTagRE.ReplaceAllStringFunc(t, func(tag string) string {
					// Keep autolinks like <https://x> visible.
					if strings.Contains(tag, "://") && !strings.Contains(tag, " ") {
						return tag[1 : len(tag)-1]
					}
					return ""
				})
			}
			if len(refs) > 0 && strings.IndexByte(t, '[') >= 0 {
				t = refLinkRE.ReplaceAllStringFunc(t, func(m string) string {
					sm := refLinkRE.FindStringSubmatch(m)
					id := sm[2]
					if id == "" {
						id = sm[1]
					}
					if u, ok := refs[strings.ToLower(id)]; ok {
						return "[" + sm[1] + "](" + u + ")"
					}
					return m
				})
				// Shortcut form [text] with a definition, skipping [text](...) and [text][...].
				t = expandShortcutRefs(t, refs)
			}
			return t
		})
	}
	return inline(s, base)
}

func expandShortcutRefs(s string, refs map[string]string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '[' {
			if close := strings.IndexByte(s[i+1:], ']'); close > 0 {
				end := i + 1 + close
				next := byte(0)
				if end+1 < len(s) {
					next = s[end+1]
				}
				label := s[i+1 : end]
				if next != '(' && next != '[' && !strings.ContainsRune(label, '[') {
					if u, ok := refs[strings.ToLower(label)]; ok {
						b.WriteString("[" + label + "](" + u + ")")
						i = end + 1
						continue
					}
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// mapOutsideCode applies f to the parts of s that are not `code spans` or
// inline math spans ($...$, $$...$$, \(...\), \[...\]).
func mapOutsideCode(s string, f func(string) string) string {
	if !strings.ContainsAny(s, "`$\\") {
		return f(s)
	}
	var b strings.Builder
	segStart := 0
	flush := func(end int) {
		if end > segStart {
			b.WriteString(f(s[segStart:end]))
		}
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '`':
			end := strings.IndexByte(s[i+1:], '`')
			if end < 0 {
				continue
			}
			flush(i)
			b.WriteString(s[i : i+end+2])
			i += end + 1
			segStart = i + 1
		case '\\':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '[') {
				closer := `\)`
				if s[i+1] == '[' {
					closer = `\]`
				}
				if end := findTeXClose(s, i+2, closer); end > i+2 {
					flush(i)
					b.WriteString(s[i : end+2])
					i = end + 1
					segStart = i + 1
					continue
				}
			}
			if i+1 < len(s) {
				i++
			}
		case '$':
			if i+1 < len(s) && s[i+1] == '$' {
				if end := findTeXClose(s, i+2, "$$"); end > i+2 {
					flush(i)
					b.WriteString(s[i : end+2])
					i = end + 1
					segStart = i + 1
					continue
				}
				i++
				continue
			}
			if end := findInlineDollar(s, i); end > i+1 {
				flush(i)
				b.WriteString(s[i : end+1])
				i = end
				segStart = i + 1
			}
		}
	}
	flush(len(s))
	return b.String()
}

func displayMathOpen(trimmed string) (open, closeDelim string, ok bool) {
	if strings.HasPrefix(trimmed, "$$") && !strings.HasPrefix(trimmed, "$$$") {
		return "$$", "$$", true
	}
	if strings.HasPrefix(trimmed, `\[`) {
		return `\[`, `\]`, true
	}
	return "", "", false
}

// findTeXClose finds the index of closer starting at start, skipping escaped
// characters and backtick code spans.
func findTeXClose(s string, start int, closer string) int {
	for i := start; i <= len(s)-len(closer); i++ {
		if s[i] == '`' {
			return -1
		}
		if strings.HasPrefix(s[i:], closer) {
			return i
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
	}
	return -1
}

// findInlineDollar returns the closing '$' index for an inline math span
// starting at open, or -1 if open does not begin valid inline math (avoiding
// currency amounts such as "$5" or "$5 and $10").
func findInlineDollar(s string, open int) int {
	if open > 0 && (isAlphaNumByte(s[open-1]) || s[open-1] == '$') {
		return -1
	}
	if open+1 >= len(s) || s[open+1] == ' ' || s[open+1] == '\t' || s[open+1] == '$' {
		return -1
	}
	for i := open + 1; i < len(s); i++ {
		switch s[i] {
		case '`':
			return -1
		case '\\':
			if i+1 < len(s) {
				i++
			}
		case '$':
			if s[i-1] == ' ' || s[i-1] == '\t' {
				return -1
			}
			if i+1 < len(s) && ((s[i+1] >= '0' && s[i+1] <= '9') || s[i+1] == '$') {
				return -1
			}
			return i
		}
	}
	return -1
}

func isAlphaNumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// ImageMarker is the token placeholders start with.
const ImageMarker = "🖼 #"
