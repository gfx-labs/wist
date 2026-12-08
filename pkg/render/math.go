package render

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"
)

// Math renderer: recursive-descent LaTeX parser with an inline Unicode
// renderer (for $...$ and \(...\)) and a 2D box-layout renderer (for $$...$$,
// \[...\] and ```math blocks).

// --- AST -----------------------------------------------------------------

type mathNode interface{ mathNode() }

type mSeq struct {
	items []mathNode
}

type mText struct {
	text       string
	kind       mathAtomKind
	limitsOp   bool // display-mode limits above/below (\sum, \prod, \lim, ...)
	integralOp bool // tall 3-row integral glyph in display mode
}

type mScript struct {
	base mathNode
	sub  mathNode
	sup  mathNode
}

type mFrac struct {
	num, den mathNode
	binom    bool
}

type mSqrt struct {
	index mathNode // optional [n]
	body  mathNode
}

type mDelim struct {
	left, right string
	body        mathNode
}

type mAccent struct {
	cmd  string
	body mathNode
}

type mStyle struct {
	cmd  string // mathbf, mathbb, mathcal, text, textbf, textit, mathrm, ...
	body mathNode
	raw  string // non-empty for literal text commands (\text, \textrm, ...)
}

type mEnv struct {
	name string
	rows [][]mathNode
}

type mStack struct {
	top, base, bot mathNode
}

func (*mSeq) mathNode()    {}
func (*mText) mathNode()   {}
func (*mScript) mathNode() {}
func (*mFrac) mathNode()   {}
func (*mSqrt) mathNode()   {}
func (*mDelim) mathNode()  {}
func (*mAccent) mathNode() {}
func (*mStyle) mathNode()  {}
func (*mEnv) mathNode()    {}
func (*mStack) mathNode()  {}

// --- Parser --------------------------------------------------------------

type mathParser struct {
	src   string
	pos   int
	depth int
}

const maxMathDepth = 64

func parseMath(src string) mathNode {
	p := &mathParser{src: stripTeXComments(src)}
	return p.parseSeq("")
}

func stripTeXComments(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			b.WriteByte(s[i])
			b.WriteByte(s[i+1])
			i++
			continue
		}
		if s[i] == '%' {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (p *mathParser) eof() bool { return p.pos >= len(p.src) }

func (p *mathParser) skipWS() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\n' || p.src[p.pos] == '\r') {
		p.pos++
	}
}

// readCmd reads a TeX control sequence starting after '\'.
func (p *mathParser) readCmd() string {
	if p.eof() {
		return ""
	}
	start := p.pos
	r, sz := utf8.DecodeRuneInString(p.src[p.pos:])
	if !unicode.IsLetter(r) {
		p.pos += sz
		return p.src[start:p.pos]
	}
	for p.pos < len(p.src) {
		r, sz = utf8.DecodeRuneInString(p.src[p.pos:])
		if !unicode.IsLetter(r) {
			break
		}
		p.pos += sz
	}
	// Handle starred variants like \operatorname*
	if p.pos < len(p.src) && p.src[p.pos] == '*' && p.src[start:p.pos] == "operatorname" {
		p.pos++
	}
	return p.src[start:p.pos]
}

// readRawGroup reads `{...}` preserving whitespace and nested braces, or a
// single character if no brace follows.
func (p *mathParser) readRawGroup() string {
	p.skipWS()
	if p.eof() {
		return ""
	}
	if p.src[p.pos] != '{' {
		r, sz := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += sz
		return string(r)
	}
	p.pos++ // skip '{'
	depth := 1
	var b strings.Builder
	for p.pos < len(p.src) && depth > 0 {
		c := p.src[p.pos]
		if c == '\\' && p.pos+1 < len(p.src) {
			next := p.src[p.pos+1]
			switch next {
			case '{', '}', '$', '%', '&', '#', '_', ' ':
				b.WriteByte(next)
				p.pos += 2
				continue
			}
		}
		switch c {
		case '{':
			depth++
			b.WriteByte(c)
		case '}':
			depth--
			if depth > 0 {
				b.WriteByte(c)
			}
		case '\n', '\r', '\t':
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
		p.pos++
	}
	return b.String()
}

// readBracketArg reads an optional `[...]` argument.
func (p *mathParser) readBracketArg() (mathNode, bool) {
	p.skipWS()
	if p.eof() || p.src[p.pos] != '[' {
		return nil, false
	}
	p.pos++
	start := p.pos
	depth := 1
	for p.pos < len(p.src) && depth > 0 {
		switch p.src[p.pos] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				inner := p.src[start:p.pos]
				p.pos++
				sub := &mathParser{src: inner, depth: p.depth + 1}
				return sub.parseSeq(""), true
			}
		}
		p.pos++
	}
	return nil, false
}

// readArg reads a single argument: either a `{...}` group or one atom.
func (p *mathParser) readArg() mathNode {
	p.skipWS()
	if p.eof() || p.depth >= maxMathDepth {
		return &mSeq{}
	}
	if p.src[p.pos] == '{' {
		p.pos++
		p.depth++
		n := p.parseSeq("}")
		p.depth--
		if p.pos < len(p.src) && p.src[p.pos] == '}' {
			p.pos++
		}
		return n
	}
	return p.parseAtom()
}

func (p *mathParser) readDelimToken() string {
	p.skipWS()
	if p.eof() {
		return "."
	}
	c := p.src[p.pos]
	if c == '\\' {
		p.pos++
		cmd := p.readCmd()
		if sym, ok := mathSymbols[cmd]; ok {
			return sym.text
		}
		return cmd
	}
	r, sz := utf8.DecodeRuneInString(p.src[p.pos:])
	p.pos += sz
	return string(r)
}

// parseSeq parses items until stopToken ("}", "\\right", or "\\end") or EOF.
func (p *mathParser) parseSeq(stop string) mathNode {
	if p.depth >= maxMathDepth {
		return &mSeq{}
	}
	var items []mathNode
	for {
		p.skipWS()
		if p.eof() {
			break
		}
		if stop == "}" && p.src[p.pos] == '}' {
			break
		}
		if stop == "\\right" && strings.HasPrefix(p.src[p.pos:], "\\right") {
			after := p.pos + len("\\right")
			if after >= len(p.src) || !unicode.IsLetter(rune(p.src[after])) {
				break
			}
		}
		if stop == "\\end" && strings.HasPrefix(p.src[p.pos:], "\\end") {
			after := p.pos + len("\\end")
			if after >= len(p.src) || !unicode.IsLetter(rune(p.src[after])) {
				break
			}
		}
		if stop == "cell" && (p.src[p.pos] == '&' || strings.HasPrefix(p.src[p.pos:], `\\`)) {
			break
		}
		if stop == "cell" && strings.HasPrefix(p.src[p.pos:], "\\end") {
			after := p.pos + len("\\end")
			if after >= len(p.src) || !unicode.IsLetter(rune(p.src[after])) {
				break
			}
		}
		if p.src[p.pos] == '}' && stop != "}" {
			p.pos++
			continue
		}

		// Handle trailing scripts (^, _, ') attaching to previous item.
		c := p.src[p.pos]
		if c == '^' || c == '_' || c == '\'' {
			var base mathNode
			if len(items) > 0 {
				base = items[len(items)-1]
				items = items[:len(items)-1]
			} else {
				base = &mText{}
			}
			items = append(items, p.parseScripts(base))
			continue
		}

		before := p.pos
		atom := p.parseAtom()
		if p.pos == before {
			// Guarantee forward progress on unexpected input.
			p.pos++
		}
		if atom != nil {
			// Attach any immediate scripts to this atom.
			p.skipWS()
			if !p.eof() && (p.src[p.pos] == '^' || p.src[p.pos] == '_' || p.src[p.pos] == '\'') {
				atom = p.parseScripts(atom)
			}
			items = append(items, atom)
		}
	}
	if len(items) == 1 {
		return items[0]
	}
	return &mSeq{items: items}
}

func (p *mathParser) parseScripts(base mathNode) mathNode {
	var sub, sup mathNode
	if sc, ok := base.(*mScript); ok {
		base, sub, sup = sc.base, sc.sub, sc.sup
	}
	for {
		p.skipWS()
		if p.eof() {
			break
		}
		switch p.src[p.pos] {
		case '^':
			p.pos++
			s := p.readArg()
			if sup != nil {
				sup = &mSeq{items: []mathNode{sup, s}}
			} else {
				sup = s
			}
		case '_':
			p.pos++
			s := p.readArg()
			if sub != nil {
				sub = &mSeq{items: []mathNode{sub, s}}
			} else {
				sub = s
			}
		case '\'':
			var primes strings.Builder
			for p.pos < len(p.src) && p.src[p.pos] == '\'' {
				primes.WriteRune('′')
				p.pos++
			}
			pr := &mText{text: primes.String(), kind: atomOrd}
			if sup != nil {
				sup = &mSeq{items: []mathNode{sup, pr}}
			} else {
				sup = pr
			}
		default:
			return &mScript{base: base, sub: sub, sup: sup}
		}
	}
	return &mScript{base: base, sub: sub, sup: sup}
}

func (p *mathParser) parseAtom() mathNode {
	p.skipWS()
	if p.eof() {
		return nil
	}
	c := p.src[p.pos]
	if c == '{' {
		p.pos++
		p.depth++
		n := p.parseSeq("}")
		p.depth--
		if p.pos < len(p.src) && p.src[p.pos] == '}' {
			p.pos++
		}
		return n
	}
	if c == '\\' {
		p.pos++
		return p.parseCommand()
	}
	if c == '~' {
		p.pos++
		return &mText{text: " ", kind: atomSpace}
	}
	r, sz := utf8.DecodeRuneInString(p.src[p.pos:])
	p.pos += sz
	switch r {
	case '+':
		return &mText{text: "+", kind: atomBin}
	case '-':
		return &mText{text: "−", kind: atomBin}
	case '*':
		return &mText{text: "∗", kind: atomBin}
	case '=', '<', '>':
		return &mText{text: string(r), kind: atomRel}
	case ',', ';':
		return &mText{text: string(r), kind: atomPunct}
	case '(', '[':
		return &mText{text: string(r), kind: atomOpen}
	case ')', ']':
		return &mText{text: string(r), kind: atomClose}
	default:
		return &mText{text: string(r), kind: atomOrd}
	}
}

func (p *mathParser) parseCommand() mathNode {
	cmd := p.readCmd()
	if cmd == "" {
		return nil
	}
	if mathNoopCommands[cmd] {
		return nil
	}
	if mathSkipOneArgCommands[cmd] {
		_ = p.readRawGroup()
		return nil
	}

	switch cmd {
	case "\\":
		// Line break outside environment: skip optional [spacing].
		_, _ = p.readBracketArg()
		return &mText{text: " ", kind: atomSpace}

	case "frac", "dfrac", "tfrac", "cfrac":
		num := p.readArg()
		den := p.readArg()
		return &mFrac{num: num, den: den}

	case "binom", "dbinom", "tbinom":
		num := p.readArg()
		den := p.readArg()
		return &mFrac{num: num, den: den, binom: true}

	case "sqrt":
		idx, _ := p.readBracketArg()
		body := p.readArg()
		return &mSqrt{index: idx, body: body}

	case "left":
		left := p.readDelimToken()
		p.depth++
		body := p.parseSeq("\\right")
		p.depth--
		right := "."
		if strings.HasPrefix(p.src[p.pos:], "\\right") {
			p.pos += len("\\right")
			right = p.readDelimToken()
		}
		return &mDelim{left: left, right: right, body: body}

	case "right":
		// Stray \right: consume delimiter token.
		_ = p.readDelimToken()
		return nil

	case "begin":
		env := strings.TrimSpace(p.readRawGroup())
		return p.parseEnv(env)

	case "end":
		_ = p.readRawGroup()
		return nil

	case "text", "textrm", "textbf", "textit", "texttt", "textup", "textsf", "mbox", "hbox":
		raw := p.readRawGroup()
		return &mStyle{cmd: cmd, raw: raw}

	case "mathbf", "boldsymbol", "bm", "mathbb", "mathcal", "mathfrak", "mathrm", "mathit", "mathsf", "mathtt", "mathnormal", "operatorname", "operatorname*":
		body := p.readArg()
		return &mStyle{cmd: cmd, body: body}

	case "textcolor":
		_ = p.readRawGroup()
		return p.readArg()

	case "tag":
		arg := p.readRawGroup()
		return &mSeq{items: []mathNode{
			&mText{text: "  ", kind: atomSpace},
			&mText{text: "(" + arg + ")", kind: atomOrd},
		}}

	case "pmod":
		arg := p.readArg()
		return &mSeq{items: []mathNode{
			&mText{text: " ", kind: atomSpace},
			&mText{text: "(", kind: atomOpen},
			&mText{text: "mod", kind: atomFunc},
			arg,
			&mText{text: ")", kind: atomClose},
		}}

	case "overset", "stackrel":
		top := p.readArg()
		base := p.readArg()
		return &mStack{top: top, base: base}

	case "underset":
		bot := p.readArg()
		base := p.readArg()
		return &mStack{bot: bot, base: base}

	case "overbrace", "underbrace":
		body := p.readArg()
		return &mAccent{cmd: cmd, body: body}

	case "underline":
		body := p.readArg()
		return &mAccent{cmd: cmd, body: body}

	case "not":
		p.skipWS()
		if p.eof() {
			return &mText{text: "¬", kind: atomOrd}
		}
		if p.src[p.pos] == '\\' {
			p.pos++
			next := p.readCmd()
			if sym, ok := mathNotRel[next]; ok {
				return &mText{text: sym, kind: atomRel}
			}
			if sym, ok := mathSymbols[next]; ok {
				return &mText{text: "¬" + sym.text, kind: sym.kind}
			}
			return &mText{text: "¬\\" + next, kind: atomOrd}
		}
		c := string(p.src[p.pos])
		p.pos++
		if sym, ok := mathNotRel[c]; ok {
			return &mText{text: sym, kind: atomRel}
		}
		return &mText{text: "¬" + c, kind: atomOrd}
	}

	if _, ok := mathAccents[cmd]; ok {
		return &mAccent{cmd: cmd, body: p.readArg()}
	}
	if limits, ok := mathFunctions[cmd]; ok {
		return &mText{text: cmd, kind: atomFunc, limitsOp: limits}
	}
	if sym, ok := mathSymbols[cmd]; ok {
		n := &mText{text: sym.text, kind: sym.kind}
		if sym.kind == atomBigOp {
			if cmd == "int" || cmd == "oint" || cmd == "iint" || cmd == "iiint" {
				n.integralOp = true
			} else {
				n.limitsOp = true
			}
		}
		return n
	}

	// Unknown command: keep visible so nothing is silently dropped.
	return &mText{text: "\\" + cmd, kind: atomOrd}
}

func (p *mathParser) parseEnv(name string) mathNode {
	if name == "array" {
		// Consume column alignment spec like {lcc}.
		_ = p.readRawGroup()
	}
	p.depth++
	defer func() { p.depth-- }()

	var rows [][]mathNode
	var row []mathNode
	for !p.eof() {
		cell := p.parseSeq("cell")
		row = append(row, cell)
		p.skipWS()
		if p.eof() {
			break
		}
		if p.src[p.pos] == '&' {
			p.pos++
			continue
		}
		if strings.HasPrefix(p.src[p.pos:], `\\`) {
			p.pos += 2
			_, _ = p.readBracketArg() // optional \\[4pt]
			rows = append(rows, row)
			row = nil
			continue
		}
		if strings.HasPrefix(p.src[p.pos:], "\\end") {
			p.pos += len("\\end")
			_ = p.readRawGroup()
			break
		}
		// Unexpected token; advance to avoid spinning.
		p.pos++
	}
	if len(row) > 0 && !(len(row) == 1 && isEmptyNode(row[0])) {
		rows = append(rows, row)
	}
	return &mEnv{name: name, rows: rows}
}

func isEmptyNode(n mathNode) bool {
	switch v := n.(type) {
	case nil:
		return true
	case *mSeq:
		for _, item := range v.items {
			if !isEmptyNode(item) {
				return false
			}
		}
		return true
	case *mText:
		return v.text == ""
	}
	return false
}

// --- Inline Renderer -----------------------------------------------------

// MathInline renders inline LaTeX math into styled spans.
func MathInline(tex string, base tcell.Style) []Span {
	node := parseMath(tex)
	st := base.Foreground(CCyan)
	if base == tcell.StyleDefault {
		st = stMath
	}
	var b inlineMathBuilder
	b.render(node, st, atomOpen)
	return b.spans
}

type inlineMathBuilder struct {
	spans []Span
	has   bool
}

func (b *inlineMathBuilder) push(text string, st tcell.Style) {
	if text == "" {
		return
	}
	if n := len(b.spans); n > 0 && b.spans[n-1].St == st {
		b.spans[n-1].Text += text
	} else {
		b.spans = append(b.spans, Span{Text: text, St: st})
	}
	b.has = true
}

func (b *inlineMathBuilder) endsWithSpace() bool {
	if len(b.spans) == 0 {
		return false
	}
	t := b.spans[len(b.spans)-1].Text
	return len(t) > 0 && t[len(t)-1] == ' '
}

func (b *inlineMathBuilder) space(st tcell.Style) {
	if b.has && !b.endsWithSpace() {
		b.push(" ", st)
	}
}

func (b *inlineMathBuilder) render(n mathNode, st tcell.Style, prev mathAtomKind) mathAtomKind {
	if n == nil {
		return prev
	}
	switch v := n.(type) {
	case *mSeq:
		cur := prev
		for i, item := range v.items {
			var next mathNode
			if i+1 < len(v.items) {
				next = v.items[i+1]
			}
			cur = b.renderItem(item, next, st, cur)
		}
		return cur
	default:
		return b.renderItem(n, nil, st, prev)
	}
}

func nodeKind(n mathNode) mathAtomKind {
	switch v := n.(type) {
	case *mText:
		return v.kind
	case *mSeq:
		if len(v.items) > 0 {
			return nodeKind(v.items[0])
		}
	case *mScript:
		return nodeKind(v.base)
	case *mDelim:
		return atomOpen
	}
	return atomOrd
}

func isUnaryBin(prev mathAtomKind, text string) bool {
	if text != "+" && text != "−" && text != "±" && text != "∓" {
		return false
	}
	return prev == atomOpen || prev == atomBin || prev == atomRel || prev == atomPunct || prev == atomSpace
}

func (b *inlineMathBuilder) renderItem(n, next mathNode, st tcell.Style, prev mathAtomKind) mathAtomKind {
	switch v := n.(type) {
	case *mSeq:
		return b.render(v, st, prev)

	case *mText:
		if v.text == "" {
			return prev
		}
		switch v.kind {
		case atomSpace:
			b.push(v.text, st)
			return atomSpace
		case atomBin:
			if isUnaryBin(prev, v.text) {
				b.push(v.text, st)
				return atomBin
			}
			b.space(st)
			b.push(v.text, st)
			if next != nil && nodeKind(next) != atomSpace {
				b.push(" ", st)
			}
			return atomBin
		case atomRel:
			if prev != atomOpen && prev != atomSpace {
				b.space(st)
			}
			b.push(v.text, st)
			if next != nil && nodeKind(next) != atomSpace {
				b.push(" ", st)
			}
			return atomRel
		case atomPunct:
			b.push(v.text, st)
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				b.push(" ", st)
			}
			return atomPunct
		case atomFunc:
			if prev == atomOrd || prev == atomClose {
				b.space(st)
			}
			b.push(v.text, st)
			if next != nil {
				nk := nodeKind(next)
				if nk == atomOrd || nk == atomFunc || nk == atomBigOp {
					b.push(" ", st)
				}
			}
			return atomFunc
		case atomBigOp:
			if prev == atomOrd || prev == atomClose {
				b.space(st)
			}
			b.push(v.text, st)
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				b.push(" ", st)
			}
			return atomBigOp
		default:
			b.push(v.text, st)
			return v.kind
		}

	case *mScript:
		k := b.renderItem(v.base, nil, st, prev)
		if v.sub != nil {
			subText := inlinePlain(v.sub)
			if mapped, ok := toScript(subText, subMap); ok {
				b.push(mapped, st)
			} else if isSimpleAtom(v.sub) {
				b.push("_", st)
				b.render(v.sub, st, atomOpen)
			} else {
				b.push("_(", st)
				b.render(v.sub, st, atomOpen)
				b.push(")", st)
			}
		}
		if v.sup != nil {
			supText := inlinePlain(v.sup)
			if mapped, ok := toScript(supText, superMap); ok {
				b.push(mapped, st)
			} else if isSimpleAtom(v.sup) {
				b.push("^", st)
				b.render(v.sup, st, atomOpen)
			} else {
				b.push("^(", st)
				b.render(v.sup, st, atomOpen)
				b.push(")", st)
			}
		}
		if next != nil && (k == atomFunc || k == atomBigOp) {
			nk := nodeKind(next)
			if nk == atomOrd || nk == atomFunc || nk == atomBigOp {
				b.push(" ", st)
			}
		}
		return atomOrd

	case *mFrac:
		if v.binom {
			b.push("C(", st)
			b.render(v.num, st, atomOpen)
			b.push(", ", st)
			b.render(v.den, st, atomOpen)
			b.push(")", st)
			return atomClose
		}
		numP := needsFracParens(v.num, false)
		denP := needsFracParens(v.den, true)
		if numP {
			b.push("(", st)
			b.render(v.num, st, atomOpen)
			b.push(")", st)
		} else {
			b.render(v.num, st, atomOpen)
		}
		if numP || denP {
			b.push(" / ", st)
		} else {
			b.push("/", st)
		}
		if denP {
			b.push("(", st)
			b.render(v.den, st, atomOpen)
			b.push(")", st)
		} else {
			b.render(v.den, st, atomOpen)
		}
		return atomOrd

	case *mSqrt:
		if v.index != nil {
			idxText := inlinePlain(v.index)
			if mapped, ok := toScript(idxText, superMap); ok {
				b.push(mapped, st)
			} else {
				b.push("^("+idxText+")", st)
			}
		}
		b.push("√", st)
		if isSimpleAtom(v.body) {
			b.render(v.body, st, atomOpen)
		} else {
			b.push("(", st)
			b.render(v.body, st, atomOpen)
			b.push(")", st)
		}
		return atomOrd

	case *mDelim:
		if v.left != "." {
			b.push(v.left, st)
		}
		b.render(v.body, st, atomOpen)
		if v.right != "." {
			b.push(v.right, st)
		}
		return atomClose

	case *mAccent:
		if comb, ok := mathAccents[v.cmd]; ok {
			plain := inlinePlain(v.body)
			if utf8.RuneCountInString(plain) == 1 {
				b.push(plain+string(comb), st)
				return atomOrd
			}
		}
		switch v.cmd {
		case "underline":
			b.render(v.body, st.Underline(true), prev)
		case "overline", "bar":
			b.push("‾(", st)
			b.render(v.body, st, atomOpen)
			b.push(")", st)
		default:
			b.render(v.body, st, prev)
		}
		return atomOrd

	case *mStyle:
		return b.renderStyle(v, st, prev, next)

	case *mStack:
		b.render(v.base, st, prev)
		if v.top != nil {
			b.push("^(", st)
			b.render(v.top, st, atomOpen)
			b.push(")", st)
		}
		if v.bot != nil {
			b.push("_(", st)
			b.render(v.bot, st, atomOpen)
			b.push(")", st)
		}
		return atomOrd

	case *mEnv:
		left, right := envDelims(v.name)
		if left != "." {
			b.push(left, st)
		}
		for ri, row := range v.rows {
			if ri > 0 {
				b.push("; ", st)
			}
			for ci, cell := range row {
				if ci > 0 {
					if isAlignedEnv(v.name) {
						b.push(" ", st)
					} else {
						b.push(", ", st)
					}
				}
				b.render(cell, st, atomOpen)
			}
		}
		if right != "." {
			b.push(right, st)
		}
		return atomClose
	}
	return prev
}

func (b *inlineMathBuilder) renderStyle(v *mStyle, st tcell.Style, prev mathAtomKind, next mathNode) mathAtomKind {
	switch v.cmd {
	case "text", "textrm", "textup", "textsf", "texttt", "mbox", "hbox":
		b.push(v.raw, st)
		return atomOrd
	case "textbf":
		b.push(v.raw, st.Bold(true))
		return atomOrd
	case "textit":
		b.push(v.raw, st.Italic(true))
		return atomOrd
	case "mathbf", "boldsymbol", "bm":
		return b.render(v.body, st.Bold(true), prev)
	case "mathit":
		return b.render(v.body, st.Italic(true), prev)
	case "mathbb":
		b.push(mapRunes(inlinePlain(v.body), mathBlackboard), st)
		return atomOrd
	case "mathcal":
		b.push(mapRunes(inlinePlain(v.body), mathCalligraphic), st)
		return atomOrd
	case "operatorname", "operatorname*":
		if prev == atomOrd || prev == atomClose {
			b.space(st)
		}
		b.render(v.body, st, atomOpen)
		if next != nil && nodeKind(next) == atomOrd {
			b.push(" ", st)
		}
		return atomFunc
	default:
		return b.render(v.body, st, prev)
	}
}

func inlinePlain(n mathNode) string {
	var b inlineMathBuilder
	b.render(n, tcell.StyleDefault, atomOpen)
	var out strings.Builder
	for _, s := range b.spans {
		out.WriteString(s.Text)
	}
	return out.String()
}

// isSimpleAtom reports whether n can follow √, ^, or _ without parentheses.
func isSimpleAtom(n mathNode) bool {
	switch v := n.(type) {
	case *mText:
		return v.kind == atomOrd && !strings.ContainsRune(v.text, ' ')
	case *mStyle:
		if v.raw != "" {
			return !strings.ContainsRune(strings.TrimSpace(v.raw), ' ')
		}
		return isSimpleAtom(v.body)
	case *mAccent:
		return isSimpleAtom(v.body)
	case *mSeq:
		return len(v.items) == 1 && isSimpleAtom(v.items[0])
	}
	return false
}

// needsFracParens reports whether a fraction's numerator or denominator needs
// parentheses in inline `a/b` form.
func needsFracParens(n mathNode, isDen bool) bool {
	switch v := n.(type) {
	case *mText:
		return v.kind == atomBin || v.kind == atomRel
	case *mScript:
		return needsFracParens(v.base, isDen)
	case *mDelim, *mSqrt, *mAccent:
		return false
	case *mStyle:
		if v.raw != "" {
			return strings.ContainsRune(strings.TrimSpace(v.raw), ' ')
		}
		return needsFracParens(v.body, isDen)
	case *mFrac:
		return true
	case *mSeq:
		if len(v.items) <= 1 {
			if len(v.items) == 1 {
				return needsFracParens(v.items[0], isDen)
			}
			return false
		}
		// Multi-term denominator like `2a` needs parens so `1/(2a)` is clear.
		if isDen {
			// Pure multi-digit number like `10` or `24` does not need parens.
			allDigits := true
			for _, it := range v.items {
				t, ok := it.(*mText)
				if !ok || len(t.text) != 1 || t.text[0] < '0' || t.text[0] > '9' {
					allDigits = false
					break
				}
			}
			return !allDigits
		}
		// Numerator needs parens if it contains binary ops, relations, or spaces.
		for _, it := range v.items {
			if t, ok := it.(*mText); ok && (t.kind == atomBin || t.kind == atomRel || t.kind == atomSpace) {
				return true
			}
		}
		return false
	}
	return true
}

// --- 2D Display Renderer -------------------------------------------------

// mathBox is a 2D block of styled cells with a horizontal math axis (baseline).
// Every row in rows has visual cell width w.
type mathBox struct {
	rows     []Line
	w        int
	baseline int
}

func emptyBox() mathBox {
	return mathBox{rows: []Line{nil}, w: 0, baseline: 0}
}

func textBox(s string, st tcell.Style) mathBox {
	w := uniseg.StringWidth(s)
	if w == 0 {
		return emptyBox()
	}
	return mathBox{rows: []Line{{{Text: s, St: st}}}, w: w, baseline: 0}
}

func blankLine(w int) Line {
	if w <= 0 {
		return nil
	}
	return Line{{Text: strings.Repeat(" ", w), St: StBase}}
}

func concatLine(a, b Line) Line {
	if len(a) == 0 {
		return append(Line{}, b...)
	}
	out := append(Line{}, a...)
	for _, sp := range b {
		if sp.Text == "" {
			continue
		}
		if n := len(out); n > 0 && out[n-1].St == sp.St {
			out[n-1].Text += sp.Text
		} else {
			out = append(out, sp)
		}
	}
	return out
}

func padBoxWidth(b mathBox, targetW int, align byte) mathBox {
	if b.w >= targetW {
		return b
	}
	diff := targetW - b.w
	left := 0
	switch align {
	case 'c':
		left = diff / 2
	case 'r':
		left = diff
	}
	right := diff - left
	rows := make([]Line, len(b.rows))
	for i, r := range b.rows {
		l := blankLine(left)
		l = concatLine(l, r)
		l = concatLine(l, blankLine(right))
		rows[i] = l
	}
	return mathBox{rows: rows, w: targetW, baseline: b.baseline}
}

// hbox joins boxes left-to-right aligned on their baselines.
func hbox(boxes ...mathBox) mathBox {
	var nonEmpty []mathBox
	for _, b := range boxes {
		if b.w > 0 || len(b.rows) > 1 {
			nonEmpty = append(nonEmpty, b)
		}
	}
	if len(nonEmpty) == 0 {
		return emptyBox()
	}
	if len(nonEmpty) == 1 {
		return nonEmpty[0]
	}
	above, below, totalW := 0, 0, 0
	for _, b := range nonEmpty {
		above = max(above, b.baseline)
		below = max(below, len(b.rows)-1-b.baseline)
		totalW += b.w
	}
	h := above + 1 + below
	rows := make([]Line, h)
	for _, b := range nonEmpty {
		topPad := above - b.baseline
		for y := range h {
			by := y - topPad
			if by >= 0 && by < len(b.rows) {
				rows[y] = concatLine(rows[y], b.rows[by])
			} else {
				rows[y] = concatLine(rows[y], blankLine(b.w))
			}
		}
	}
	return mathBox{rows: rows, w: totalW, baseline: above}
}

// vboxStack stacks boxes top-to-bottom, aligned by align ('l', 'c', 'r'),
// keeping the baseline of box at baseIdx.
func vboxStack(boxes []mathBox, baseIdx int, align byte) mathBox {
	w := 0
	for _, b := range boxes {
		w = max(w, b.w)
	}
	var rows []Line
	baseline := 0
	for i, b := range boxes {
		if i == baseIdx {
			baseline = len(rows) + b.baseline
		}
		pb := padBoxWidth(b, w, align)
		rows = append(rows, pb.rows...)
	}
	if len(rows) == 0 {
		return emptyBox()
	}
	return mathBox{rows: rows, w: w, baseline: baseline}
}

func (b mathBox) plain1Line() (string, bool) {
	if len(b.rows) != 1 {
		return "", false
	}
	var sb strings.Builder
	for _, sp := range b.rows[0] {
		sb.WriteString(sp.Text)
	}
	return sb.String(), true
}

// MathImage, when set, renders display math as an image in at most width
// cells, for example as terminal image placeholder cells. It returns nil
// to fall back to MathDisplay's text layout.
var MathImage func(tex string, width int) []Line

func displayMath(tex string, width int) []Line {
	if MathImage != nil {
		if lines := MathImage(tex, width); lines != nil {
			return lines
		}
	}
	return MathDisplay(tex, width)
}

// MathDisplay renders a display LaTeX expression into styled lines fitting
// within width cells.
func MathDisplay(tex string, width int) []Line {
	tex = strings.TrimSpace(tex)
	if tex == "" {
		return nil
	}
	node := parseMath(tex)
	box := renderBox(node, stMath, atomOpen)
	if len(box.rows) == 0 || (len(box.rows) == 1 && box.w == 0) {
		return nil
	}
	// Single-line wide expression: wrap nicely instead of truncating.
	if width > 0 && len(box.rows) == 1 && box.w > width {
		return Wrap(box.rows[0], width, nil, nil)
	}
	out := make([]Line, 0, len(box.rows))
	for _, r := range box.rows {
		l := trimRight(r)
		if width > 0 && l.Width() > width {
			l = cutLine(l, width)
		}
		out = append(out, l)
	}
	return out
}

func renderBox(n mathNode, st tcell.Style, prev mathAtomKind) mathBox {
	if n == nil {
		return emptyBox()
	}
	switch v := n.(type) {
	case *mSeq:
		return renderSeqBox(v.items, st, prev)
	default:
		b, _ := renderItemBox(n, nil, st, prev)
		return b
	}
}

func renderSeqBox(items []mathNode, st tcell.Style, prev mathAtomKind) mathBox {
	if len(items) == 0 {
		return emptyBox()
	}
	parts := make([]mathBox, 0, len(items)*2)
	cur := prev
	for i, item := range items {
		var next mathNode
		if i+1 < len(items) {
			next = items[i+1]
		}
		b, nk := renderItemBox(item, next, st, cur)
		if b.w > 0 || len(b.rows) > 1 {
			parts = append(parts, b)
		}
		cur = nk
	}
	return hbox(parts...)
}

func renderItemBox(n, next mathNode, st tcell.Style, prev mathAtomKind) (mathBox, mathAtomKind) {
	switch v := n.(type) {
	case *mSeq:
		return renderSeqBox(v.items, st, prev), atomOrd

	case *mText:
		if v.text == "" {
			return emptyBox(), prev
		}
		switch v.kind {
		case atomSpace:
			return textBox(v.text, st), atomSpace
		case atomBin:
			if isUnaryBin(prev, v.text) {
				return textBox(v.text, st), atomBin
			}
			var parts []mathBox
			if prev != atomSpace && prev != atomOpen {
				parts = append(parts, textBox(" ", st))
			}
			parts = append(parts, textBox(v.text, st))
			if next != nil && nodeKind(next) != atomSpace {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), atomBin
		case atomRel:
			var parts []mathBox
			if prev != atomSpace && prev != atomOpen {
				parts = append(parts, textBox(" ", st))
			}
			parts = append(parts, textBox(v.text, st))
			if next != nil && nodeKind(next) != atomSpace {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), atomRel
		case atomPunct:
			var parts []mathBox
			parts = append(parts, textBox(v.text, st))
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), atomPunct
		case atomFunc:
			var parts []mathBox
			if prev == atomOrd || prev == atomClose {
				parts = append(parts, textBox(" ", st))
			}
			parts = append(parts, textBox(v.text, st))
			if next != nil {
				nk := nodeKind(next)
				if nk == atomOrd || nk == atomFunc || nk == atomBigOp {
					parts = append(parts, textBox(" ", st))
				}
			}
			return hbox(parts...), atomFunc
		case atomBigOp:
			var parts []mathBox
			if prev == atomOrd || prev == atomClose {
				parts = append(parts, textBox(" ", st))
			}
			if v.integralOp && v.text == "∫" {
				parts = append(parts, tallIntegralBox(st))
			} else {
				parts = append(parts, textBox(v.text, st))
			}
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), atomBigOp
		default:
			return textBox(v.text, st), v.kind
		}

	case *mScript:
		return renderScriptBox(v, next, st, prev)

	case *mFrac:
		num := renderBox(v.num, st, atomOpen)
		den := renderBox(v.den, st, atomOpen)
		if v.binom {
			inner := vboxStack([]mathBox{num, emptyBox(), den}, 1, 'c')
			return wrapDelimBox(inner, "(", ")", stMathStruct), atomClose
		}
		barW := max(num.w, den.w, 1)
		bar := textBox(strings.Repeat("─", barW), stMathStruct)
		frac := vboxStack([]mathBox{num, bar, den}, 1, 'c')
		var parts []mathBox
		if prev == atomOrd || prev == atomClose {
			parts = append(parts, textBox(" ", st))
		}
		parts = append(parts, frac)
		if next != nil {
			nk := nodeKind(next)
			if nk == atomOrd || nk == atomFunc || nk == atomBigOp {
				parts = append(parts, textBox(" ", st))
			}
		}
		return hbox(parts...), atomOrd

	case *mSqrt:
		body := renderBox(v.body, st, atomOpen)
		return renderSqrtBox(body, v.index, st), atomOrd

	case *mDelim:
		body := renderBox(v.body, st, atomOpen)
		return wrapDelimBox(body, v.left, v.right, stMathStruct), atomClose

	case *mAccent:
		return renderAccentBox(v, st, prev), atomOrd

	case *mStyle:
		return renderStyleBox(v, next, st, prev)

	case *mStack:
		return renderStackBox(v, st), atomOrd

	case *mEnv:
		return renderEnvBox(v, st), atomClose
	}
	return emptyBox(), prev
}

func tallIntegralBox(st tcell.Style) mathBox {
	return mathBox{
		rows: []Line{
			{{Text: "⌠", St: st}},
			{{Text: "│", St: st}},
			{{Text: "⌡", St: st}},
		},
		w:        1,
		baseline: 1,
	}
}

func renderScriptBox(v *mScript, next mathNode, st tcell.Style, prev mathAtomKind) (mathBox, mathAtomKind) {
	// Big operators with vertical limits (\sum, \prod, \lim, \max, ...) and integrals.
	if t, ok := v.base.(*mText); ok {
		if t.integralOp && t.text == "∫" {
			var stack []mathBox
			baseIdx := 0
			if v.sup != nil {
				stack = append(stack, scriptBox(v.sup, st))
				baseIdx = 1
			}
			stack = append(stack, tallIntegralBox(st))
			if v.sub != nil {
				stack = append(stack, scriptBox(v.sub, st))
			}
			op := vboxStack(stack, baseIdx, 'c')
			var parts []mathBox
			if prev == atomOrd || prev == atomClose {
				parts = append(parts, textBox(" ", st))
			}
			parts = append(parts, op)
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), atomBigOp
		}
		if t.limitsOp {
			var stack []mathBox
			baseIdx := 0
			if v.sup != nil {
				stack = append(stack, scriptBox(v.sup, st))
				baseIdx = 1
			}
			stack = append(stack, textBox(t.text, st))
			if v.sub != nil {
				stack = append(stack, scriptBox(v.sub, st))
			}
			op := vboxStack(stack, baseIdx, 'c')
			var parts []mathBox
			if prev == atomOrd || prev == atomClose {
				parts = append(parts, textBox(" ", st))
			}
			parts = append(parts, op)
			if next != nil && nodeKind(next) != atomSpace && nodeKind(next) != atomClose {
				parts = append(parts, textBox(" ", st))
			}
			return hbox(parts...), t.kind
		}
	}

	// Overbrace / underbrace with script label.
	if ac, ok := v.base.(*mAccent); ok && (ac.cmd == "overbrace" || ac.cmd == "underbrace") {
		body := renderBox(ac.body, st, atomOpen)
		brace := horizontalBraceBox(body.w, ac.cmd == "overbrace", stMathStruct)
		if ac.cmd == "overbrace" {
			boxes := []mathBox{}
			baseIdx := 1
			if v.sup != nil {
				boxes = append(boxes, renderBox(v.sup, st, atomOpen))
				baseIdx = 2
			}
			boxes = append(boxes, brace, body)
			return vboxStack(boxes, baseIdx, 'c'), atomOrd
		}
		boxes := []mathBox{body, brace}
		if v.sub != nil {
			boxes = append(boxes, renderBox(v.sub, st, atomOpen))
		}
		return vboxStack(boxes, 0, 'c'), atomOrd
	}

	base, baseKind := renderItemBox(v.base, nil, st, prev)
	var subBox, supBox mathBox
	hasSub, hasSup := v.sub != nil, v.sup != nil
	if hasSub {
		subBox = scriptBox(v.sub, st)
	}
	if hasSup {
		supBox = scriptBox(v.sup, st)
	}

	// Compact 1-line Unicode super/subscript when the base is 1 row tall and
	// every rune maps cleanly.
	if len(base.rows) == 1 {
		if hasSup && !hasSub {
			if p, ok := supBox.plain1Line(); ok {
				if mapped, ok := toScript(p, superMap); ok {
					res := hbox(base, textBox(mapped, st))
					return maybeTrailingSpace(res, baseKind, next, st), atomOrd
				}
			}
		}
		if hasSub && !hasSup {
			if p, ok := subBox.plain1Line(); ok {
				if mapped, ok := toScript(p, subMap); ok {
					res := hbox(base, textBox(mapped, st))
					return maybeTrailingSpace(res, baseKind, next, st), atomOrd
				}
			}
		}
		if hasSub && hasSup {
			pSub, okSub := subBox.plain1Line()
			pSup, okSup := supBox.plain1Line()
			if okSub && okSup {
				mSub, subOK := toScript(pSub, subMap)
				mSup, supOK := toScript(pSup, superMap)
				if subOK && supOK && uniseg.StringWidth(mSub) <= 3 && uniseg.StringWidth(mSup) <= 3 {
					res := hbox(base, textBox(mSub+mSup, st))
					return maybeTrailingSpace(res, baseKind, next, st), atomOrd
				}
				// When only one script has Unicode forms, keep it inline and
				// place the other alone, so x_i^C takes two rows, not three.
				switch {
				case subOK && !supOK:
					base = hbox(base, textBox(mSub, st))
					hasSub = false
				case supOK && !subOK:
					base = hbox(base, textBox(mSup, st))
					hasSup = false
				}
			}
		}
	}

	// 2D placement: superscript aligned above/top-right, subscript below/bottom-right.
	if len(base.rows) == 1 {
		// 1-row base with 2D sup above and/or sub below to its right.
		scriptW := max(subBox.w, supBox.w)
		var rows []Line
		baseline := 0
		if hasSup {
			pb := padBoxWidth(supBox, scriptW, 'l')
			for _, r := range pb.rows {
				rows = append(rows, concatLine(blankLine(base.w), r))
			}
			baseline = len(rows)
		}
		rows = append(rows, concatLine(base.rows[0], blankLine(scriptW)))
		if hasSub {
			pb := padBoxWidth(subBox, scriptW, 'l')
			for _, r := range pb.rows {
				rows = append(rows, concatLine(blankLine(base.w), r))
			}
		}
		res := mathBox{rows: rows, w: base.w + scriptW, baseline: baseline}
		return maybeTrailingSpace(res, baseKind, next, st), atomOrd
	}

	// Multi-row base (e.g. tall delimiters): put sup at top-right, sub at bottom-right.
	if hasSup {
		if p, ok := supBox.plain1Line(); ok {
			if mapped, ok := toScript(p, superMap); ok {
				supBox = textBox(mapped, st)
			}
		}
	}
	if hasSub {
		if p, ok := subBox.plain1Line(); ok {
			if mapped, ok := toScript(p, subMap); ok {
				subBox = textBox(mapped, st)
			}
		}
	}
	scriptW := max(subBox.w, supBox.w)
	h := len(base.rows)
	rows := make([]Line, h)
	for y := range h {
		right := blankLine(scriptW)
		if hasSup && y < len(supBox.rows) {
			pb := padBoxWidth(supBox, scriptW, 'l')
			right = pb.rows[y]
		} else if hasSub && y >= h-len(subBox.rows) {
			pb := padBoxWidth(subBox, scriptW, 'l')
			right = pb.rows[y-(h-len(subBox.rows))]
		}
		rows[y] = concatLine(base.rows[y], right)
	}
	res := mathBox{rows: rows, w: base.w + scriptW, baseline: base.baseline}
	return maybeTrailingSpace(res, baseKind, next, st), atomOrd
}

// scriptBox renders a sub- or superscript. As in TeX's script style,
// relations and binary operators get no surrounding space, so a limit
// reads j∉C or i=1 rather than j ∉ C.
func scriptBox(n mathNode, st tcell.Style) mathBox {
	items := []mathNode{n}
	if seq, ok := n.(*mSeq); ok {
		items = seq.items
	}
	var parts []mathBox
	prev := atomOpen
	for i, item := range items {
		if t, ok := item.(*mText); ok && (t.kind == atomRel || t.kind == atomBin) {
			parts = append(parts, textBox(t.text, st))
			prev = t.kind
			continue
		}
		var next mathNode
		if i+1 < len(items) {
			next = items[i+1]
		}
		b, k := renderItemBox(item, next, st, prev)
		parts = append(parts, b)
		prev = k
	}
	return hbox(parts...)
}

func maybeTrailingSpace(b mathBox, kind mathAtomKind, next mathNode, st tcell.Style) mathBox {
	if next != nil && (kind == atomFunc || kind == atomBigOp) {
		nk := nodeKind(next)
		if nk == atomOrd || nk == atomFunc || nk == atomBigOp {
			return hbox(b, textBox(" ", st))
		}
	}
	return b
}

func renderSqrtBox(body mathBox, index mathNode, st tcell.Style) mathBox {
	if len(body.rows) == 1 {
		var parts []mathBox
		if index != nil {
			idx := inlinePlain(index)
			if mapped, ok := toScript(idx, superMap); ok {
				parts = append(parts, textBox(mapped, st))
			} else {
				parts = append(parts, textBox("^("+idx+")", st))
			}
		}
		parts = append(parts, textBox("√", stMathStruct))
		p, _ := body.plain1Line()
		simple := !strings.ContainsAny(p, " +−×·/") && uniseg.StringWidth(p) <= 3
		if simple {
			parts = append(parts, body)
		} else {
			parts = append(parts, textBox("(", stMathStruct), body, textBox(")", stMathStruct))
		}
		return hbox(parts...)
	}

	// Tall radical for multi-row radicands (e.g. fractions under a root).
	h := len(body.rows)
	rows := make([]Line, h+1)
	topLeft := " "
	if index != nil {
		idx := inlinePlain(index)
		if mapped, ok := toScript(idx, superMap); ok && uniseg.StringWidth(mapped) == 1 {
			topLeft = mapped
		}
	}
	rows[0] = Line{
		{Text: topLeft, St: st},
		{Text: "┌" + strings.Repeat("─", body.w+1), St: stMathStruct},
	}
	for y := range h {
		prefix := " │"
		if y == h-1 {
			prefix = "╲│"
		}
		l := Line{{Text: prefix, St: stMathStruct}, {Text: " ", St: st}}
		rows[y+1] = concatLine(l, body.rows[y])
	}
	return mathBox{rows: rows, w: body.w + 3, baseline: body.baseline + 1}
}

func wrapDelimBox(body mathBox, left, right string, st tcell.Style) mathBox {
	if len(body.rows) <= 1 {
		var parts []mathBox
		if left != "." && left != "" {
			parts = append(parts, textBox(left, st))
		}
		parts = append(parts, body)
		if right != "." && right != "" {
			parts = append(parts, textBox(right, st))
		}
		return hbox(parts...)
	}

	h := len(body.rows)
	lCol := tallDelimCol(left, h)
	rCol := tallDelimCol(right, h)
	lw := 0
	if len(lCol) > 0 {
		lw = uniseg.StringWidth(lCol[0]) + 1
	}
	rw := 0
	if len(rCol) > 0 {
		rw = uniseg.StringWidth(rCol[0]) + 1
	}
	rows := make([]Line, h)
	for y := range h {
		var l Line
		if len(lCol) > 0 {
			l = Line{{Text: lCol[y] + " ", St: st}}
		}
		l = concatLine(l, body.rows[y])
		if len(rCol) > 0 {
			l = concatLine(l, Line{{Text: " " + rCol[y], St: st}})
		}
		rows[y] = l
	}
	return mathBox{rows: rows, w: lw + body.w + rw, baseline: body.baseline}
}

func tallDelimCol(delim string, h int) []string {
	if delim == "" || delim == "." || h <= 0 {
		return nil
	}
	col := make([]string, h)
	switch delim {
	case "(":
		col[0], col[h-1] = "⎛", "⎝"
		for y := 1; y < h-1; y++ {
			col[y] = "⎜"
		}
	case ")":
		col[0], col[h-1] = "⎞", "⎠"
		for y := 1; y < h-1; y++ {
			col[y] = "⎟"
		}
	case "[":
		col[0], col[h-1] = "⎡", "⎣"
		for y := 1; y < h-1; y++ {
			col[y] = "⎢"
		}
	case "]":
		col[0], col[h-1] = "⎤", "⎦"
		for y := 1; y < h-1; y++ {
			col[y] = "⎥"
		}
	case "{":
		if h == 2 {
			col[0], col[1] = "⎧", "⎩"
		} else {
			col[0], col[h-1] = "⎧", "⎩"
			mid := h / 2
			for y := 1; y < h-1; y++ {
				if y == mid {
					col[y] = "⎨"
				} else {
					col[y] = "⎪"
				}
			}
		}
	case "}":
		if h == 2 {
			col[0], col[1] = "⎫", "⎭"
		} else {
			col[0], col[h-1] = "⎫", "⎭"
			mid := h / 2
			for y := 1; y < h-1; y++ {
				if y == mid {
					col[y] = "⎬"
				} else {
					col[y] = "⎪"
				}
			}
		}
	case "|":
		for y := range h {
			col[y] = "│"
		}
	case "‖":
		for y := range h {
			col[y] = "‖"
		}
	case "⌊":
		for y := range h - 1 {
			col[y] = "│"
		}
		col[h-1] = "⎣"
	case "⌋":
		for y := range h - 1 {
			col[y] = "│"
		}
		col[h-1] = "⎦"
	case "⌈":
		col[0] = "⎡"
		for y := 1; y < h; y++ {
			col[y] = "│"
		}
	case "⌉":
		col[0] = "⎤"
		for y := 1; y < h; y++ {
			col[y] = "│"
		}
	default:
		w := uniseg.StringWidth(delim)
		blank := strings.Repeat(" ", w)
		for y := range h {
			col[y] = blank
		}
		col[h/2] = delim
	}
	return col
}

func horizontalBraceBox(w int, over bool, st tcell.Style) mathBox {
	if w <= 1 {
		if over {
			return textBox("⏞", st)
		}
		return textBox("⏟", st)
	}
	if w == 2 {
		if over {
			return textBox("╭╮", st)
		}
		return textBox("╰╯", st)
	}
	mid := w / 2
	var b strings.Builder
	if over {
		b.WriteRune('╭')
		b.WriteString(strings.Repeat("─", mid-1))
		b.WriteRune('┴')
		b.WriteString(strings.Repeat("─", w-mid-2))
		b.WriteRune('╮')
	} else {
		b.WriteRune('╰')
		b.WriteString(strings.Repeat("─", mid-1))
		b.WriteRune('┬')
		b.WriteString(strings.Repeat("─", w-mid-2))
		b.WriteRune('╯')
	}
	return textBox(b.String(), st)
}

func renderAccentBox(v *mAccent, st tcell.Style, prev mathAtomKind) mathBox {
	body := renderBox(v.body, st, prev)
	if comb, ok := mathAccents[v.cmd]; ok {
		if p, ok := body.plain1Line(); ok && utf8.RuneCountInString(p) == 1 {
			return textBox(p+string(comb), st)
		}
	}
	switch v.cmd {
	case "overline", "bar":
		bar := textBox(strings.Repeat("─", max(body.w, 1)), stMathStruct)
		return vboxStack([]mathBox{bar, body}, 1, 'c')
	case "underline":
		bar := textBox(strings.Repeat("─", max(body.w, 1)), stMathStruct)
		return vboxStack([]mathBox{body, bar}, 0, 'c')
	case "overbrace":
		brace := horizontalBraceBox(body.w, true, stMathStruct)
		return vboxStack([]mathBox{brace, body}, 1, 'c')
	case "underbrace":
		brace := horizontalBraceBox(body.w, false, stMathStruct)
		return vboxStack([]mathBox{body, brace}, 0, 'c')
	}
	return body
}

func renderStyleBox(v *mStyle, next mathNode, st tcell.Style, prev mathAtomKind) (mathBox, mathAtomKind) {
	switch v.cmd {
	case "text", "textrm", "textup", "textsf", "texttt", "mbox", "hbox":
		return textBox(v.raw, st), atomOrd
	case "textbf":
		return textBox(v.raw, st.Bold(true)), atomOrd
	case "textit":
		return textBox(v.raw, st.Italic(true)), atomOrd
	case "mathbf", "boldsymbol", "bm":
		return renderBox(v.body, st.Bold(true), prev), atomOrd
	case "mathit":
		return renderBox(v.body, st.Italic(true), prev), atomOrd
	case "mathbb":
		return textBox(mapRunes(inlinePlain(v.body), mathBlackboard), st), atomOrd
	case "mathcal":
		return textBox(mapRunes(inlinePlain(v.body), mathCalligraphic), st), atomOrd
	case "operatorname", "operatorname*":
		var parts []mathBox
		if prev == atomOrd || prev == atomClose {
			parts = append(parts, textBox(" ", st))
		}
		parts = append(parts, renderBox(v.body, st, atomOpen))
		if next != nil && nodeKind(next) == atomOrd {
			parts = append(parts, textBox(" ", st))
		}
		return hbox(parts...), atomFunc
	default:
		return renderBox(v.body, st, prev), atomOrd
	}
}

func renderStackBox(v *mStack, st tcell.Style) mathBox {
	var boxes []mathBox
	baseIdx := 0
	if v.top != nil {
		boxes = append(boxes, renderBox(v.top, st, atomOpen))
		baseIdx = 1
	}
	boxes = append(boxes, renderBox(v.base, st, atomOpen))
	if v.bot != nil {
		boxes = append(boxes, renderBox(v.bot, st, atomOpen))
	}
	return vboxStack(boxes, baseIdx, 'c')
}

func envDelims(name string) (string, string) {
	switch name {
	case "pmatrix":
		return "(", ")"
	case "bmatrix":
		return "[", "]"
	case "Bmatrix":
		return "{", "}"
	case "vmatrix":
		return "|", "|"
	case "Vmatrix":
		return "‖", "‖"
	case "cases", "dcases":
		return "{", "."
	case "rcases":
		return ".", "}"
	}
	return ".", "."
}

func isAlignedEnv(name string) bool {
	switch name {
	case "aligned", "align", "align*", "eqnarray", "eqnarray*", "split", "flalign", "flalign*":
		return true
	}
	return false
}

func isMatrixEnv(name string) bool {
	switch name {
	case "matrix", "pmatrix", "bmatrix", "Bmatrix", "vmatrix", "Vmatrix", "smallmatrix", "array":
		return true
	}
	return false
}

func renderEnvBox(v *mEnv, st tcell.Style) mathBox {
	if len(v.rows) == 0 {
		return emptyBox()
	}
	cols := 0
	grid := make([][]mathBox, len(v.rows))
	for ri, row := range v.rows {
		cols = max(cols, len(row))
		grid[ri] = make([]mathBox, len(row))
		for ci, cell := range row {
			grid[ri][ci] = renderBox(cell, st, atomOpen)
		}
	}
	colW := make([]int, cols)
	for _, row := range grid {
		for ci, cell := range row {
			colW[ci] = max(colW[ci], cell.w)
		}
	}

	aligned := isAlignedEnv(v.name)
	cases := v.name == "cases" || v.name == "dcases" || v.name == "rcases"
	matrix := isMatrixEnv(v.name)
	colGap := "  "
	if aligned {
		colGap = " "
	}

	var rowBoxes []mathBox
	anyTall := false
	for _, row := range grid {
		parts := make([]mathBox, 0, cols*2)
		for ci := range cols {
			if ci > 0 {
				parts = append(parts, textBox(colGap, st))
			}
			cell := emptyBox()
			if ci < len(row) {
				cell = row[ci]
			}
			al := byte('c')
			switch {
			case aligned:
				if ci%2 == 0 {
					al = 'r'
				} else {
					al = 'l'
				}
			case cases:
				al = 'l'
			}
			parts = append(parts, padBoxWidth(cell, colW[ci], al))
		}
		rb := hbox(parts...)
		if len(rb.rows) > 1 {
			anyTall = true
		}
		rowBoxes = append(rowBoxes, rb)
	}

	// Add a blank spacer row between rows for 2-row matrices/cases (so tall
	// delimiters get a centered middle stem) and between tall aligned rows.
	spaced := rowBoxes
	if (matrix || cases) && len(rowBoxes) == 2 && !anyTall {
		spaced = []mathBox{rowBoxes[0], emptyBox(), rowBoxes[1]}
	} else if (aligned || cases || v.name == "gathered" || v.name == "gather" || v.name == "gather*") && anyTall && len(rowBoxes) > 1 {
		spaced = make([]mathBox, 0, len(rowBoxes)*2-1)
		for i, rb := range rowBoxes {
			if i > 0 {
				spaced = append(spaced, emptyBox())
			}
			spaced = append(spaced, rb)
		}
	}

	totalW := 0
	for _, rb := range spaced {
		totalW = max(totalW, rb.w)
	}
	var allRows []Line
	for _, rb := range spaced {
		al := byte('l')
		if v.name == "gathered" || v.name == "gather" || v.name == "gather*" {
			al = 'c'
		}
		pb := padBoxWidth(rb, totalW, al)
		allRows = append(allRows, pb.rows...)
	}
	body := mathBox{rows: allRows, w: totalW, baseline: len(allRows) / 2}
	left, right := envDelims(v.name)
	if left != "." || right != "." {
		return wrapDelimBox(body, left, right, stMathStruct)
	}
	return body
}
