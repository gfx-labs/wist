package render

import "strings"

// mathAtomKind classifies a rendered symbol for spacing rules.
type mathAtomKind uint8

const (
	atomOrd   mathAtomKind = iota // ordinary variable, digit, letter
	atomBin                       // binary operator (+, -, *, cdot, times)
	atomRel                       // relation (=, <, >, <=, ->, in)
	atomPunct                     // punctuation (, ;)
	atomOpen                      // opening delimiter ( [ {
	atomClose                     // closing delimiter ) ] }
	atomFunc                      // named upright function (sin, cos, det, lim)
	atomBigOp                     // large operator (sum, prod, int)
	atomSpace                     // explicit spacing (\, \quad)
)

type mathSym struct {
	text string
	kind mathAtomKind
}

// mathSymbols maps LaTeX control sequences (without leading backslash) to
// their Unicode symbol and spacing class.
var mathSymbols = map[string]mathSym{
	// Lowercase Greek
	"alpha":      {"α", atomOrd},
	"beta":       {"β", atomOrd},
	"gamma":      {"γ", atomOrd},
	"delta":      {"δ", atomOrd},
	"epsilon":    {"ϵ", atomOrd},
	"varepsilon": {"ε", atomOrd},
	"zeta":       {"ζ", atomOrd},
	"eta":        {"η", atomOrd},
	"theta":      {"θ", atomOrd},
	"vartheta":   {"ϑ", atomOrd},
	"iota":       {"ι", atomOrd},
	"kappa":      {"κ", atomOrd},
	"varkappa":   {"ϰ", atomOrd},
	"lambda":     {"λ", atomOrd},
	"mu":         {"μ", atomOrd},
	"nu":         {"ν", atomOrd},
	"xi":         {"ξ", atomOrd},
	"omicron":    {"ο", atomOrd},
	"pi":         {"π", atomOrd},
	"varpi":      {"ϖ", atomOrd},
	"rho":        {"ρ", atomOrd},
	"varrho":     {"ϱ", atomOrd},
	"sigma":      {"σ", atomOrd},
	"varsigma":   {"ς", atomOrd},
	"tau":        {"τ", atomOrd},
	"upsilon":    {"υ", atomOrd},
	"phi":        {"ϕ", atomOrd},
	"varphi":     {"φ", atomOrd},
	"chi":        {"χ", atomOrd},
	"psi":        {"ψ", atomOrd},
	"omega":      {"ω", atomOrd},

	// Uppercase Greek
	"Gamma":   {"Γ", atomOrd},
	"Delta":   {"Δ", atomOrd},
	"Theta":   {"Θ", atomOrd},
	"Lambda":  {"Λ", atomOrd},
	"Xi":      {"Ξ", atomOrd},
	"Pi":      {"Π", atomOrd},
	"Sigma":   {"Σ", atomOrd},
	"Upsilon": {"Υ", atomOrd},
	"Phi":     {"Φ", atomOrd},
	"Psi":     {"Ψ", atomOrd},
	"Omega":   {"Ω", atomOrd},

	// Binary operators
	"pm":            {"±", atomBin},
	"mp":            {"∓", atomBin},
	"times":         {"×", atomBin},
	"div":           {"÷", atomBin},
	"cdot":          {"·", atomBin},
	"cdotp":         {"·", atomBin},
	"ast":           {"∗", atomBin},
	"star":          {"⋆", atomBin},
	"circ":          {"∘", atomBin},
	"bullet":        {"•", atomBin},
	"oplus":         {"⊕", atomBin},
	"ominus":        {"⊖", atomBin},
	"otimes":        {"⊗", atomBin},
	"oslash":        {"⊘", atomBin},
	"odot":          {"⊙", atomBin},
	"dagger":        {"†", atomBin},
	"ddagger":       {"‡", atomBin},
	"amalg":         {"⨿", atomBin},
	"wedge":         {"∧", atomBin},
	"land":          {"∧", atomBin},
	"vee":           {"∨", atomBin},
	"lor":           {"∨", atomBin},
	"cap":           {"∩", atomBin},
	"cup":           {"∪", atomBin},
	"setminus":      {"∖", atomBin},
	"smallsetminus": {"∖", atomBin},
	"wr":            {"≀", atomBin},
	"uplus":         {"⊎", atomBin},
	"sqcap":         {"⊓", atomBin},
	"sqcup":         {"⊔", atomBin},
	"triangleleft":  {"◁", atomBin},
	"triangleright": {"▷", atomBin},

	// Relations
	"le":         {"≤", atomRel},
	"leq":        {"≤", atomRel},
	"leqslant":   {"≤", atomRel},
	"ge":         {"≥", atomRel},
	"geq":        {"≥", atomRel},
	"geqslant":   {"≥", atomRel},
	"ne":         {"≠", atomRel},
	"neq":        {"≠", atomRel},
	"equiv":      {"≡", atomRel},
	"approx":     {"≈", atomRel},
	"sim":        {"∼", atomRel},
	"simeq":      {"≃", atomRel},
	"cong":       {"≅", atomRel},
	"propto":     {"∝", atomRel},
	"ll":         {"≪", atomRel},
	"gg":         {"≫", atomRel},
	"prec":       {"≺", atomRel},
	"succ":       {"≻", atomRel},
	"preceq":     {"⪯", atomRel},
	"succeq":     {"⪰", atomRel},
	"subset":     {"⊂", atomRel},
	"supset":     {"⊃", atomRel},
	"subseteq":   {"⊆", atomRel},
	"supseteq":   {"⊇", atomRel},
	"subsetneq":  {"⊊", atomRel},
	"supsetneq":  {"⊋", atomRel},
	"sqsubset":   {"⊏", atomRel},
	"sqsupset":   {"⊐", atomRel},
	"sqsubseteq": {"⊑", atomRel},
	"sqsupseteq": {"⊒", atomRel},
	"in":         {"∈", atomRel},
	"notin":      {"∉", atomRel},
	"ni":         {"∋", atomRel},
	"owns":       {"∋", atomRel},
	"mid":        {"∣", atomRel},
	"nmid":       {"∤", atomRel},
	"parallel":   {"∥", atomRel},
	"perp":       {"⊥", atomRel},
	"models":     {"⊨", atomRel},
	"vdash":      {"⊢", atomRel},
	"dashv":      {"⊣", atomRel},
	"asymp":      {"≍", atomRel},
	"doteq":      {"≐", atomRel},
	"triangleq":  {"≜", atomRel},
	"coloneqq":   {"≔", atomRel},
	"eqqcolon":   {"≕", atomRel},
	"bowtie":     {"⋈", atomRel},
	"smile":      {"⌣", atomRel},
	"frown":      {"⌢", atomRel},
	"nless":      {"≮", atomRel},
	"ngtr":       {"≯", atomRel},
	"nleq":       {"≰", atomRel},
	"ngeq":       {"≱", atomRel},
	"nsubseteq":  {"⊈", atomRel},
	"nsupseteq":  {"⊉", atomRel},

	// Arrows
	"to":                 {"→", atomRel},
	"rightarrow":         {"→", atomRel},
	"leftarrow":          {"←", atomRel},
	"gets":               {"←", atomRel},
	"leftrightarrow":     {"↔", atomRel},
	"Rightarrow":         {"⇒", atomRel},
	"Leftarrow":          {"⇐", atomRel},
	"Leftrightarrow":     {"⇔", atomRel},
	"iff":                {"⟺", atomRel},
	"implies":            {"⟹", atomRel},
	"impliedby":          {"⟸", atomRel},
	"mapsto":             {"↦", atomRel},
	"longmapsto":         {"⟼", atomRel},
	"longrightarrow":     {"⟶", atomRel},
	"longleftarrow":      {"⟵", atomRel},
	"longleftrightarrow": {"⟷", atomRel},
	"Longrightarrow":     {"⟹", atomRel},
	"Longleftarrow":      {"⟸", atomRel},
	"Longleftrightarrow": {"⟺", atomRel},
	"uparrow":            {"↑", atomRel},
	"downarrow":          {"↓", atomRel},
	"updownarrow":        {"↕", atomRel},
	"Uparrow":            {"⇑", atomRel},
	"Downarrow":          {"⇓", atomRel},
	"Updownarrow":        {"⇕", atomRel},
	"nearrow":            {"↗", atomRel},
	"searrow":            {"↘", atomRel},
	"swarrow":            {"↙", atomRel},
	"nwarrow":            {"↖", atomRel},
	"hookrightarrow":     {"↪", atomRel},
	"hookleftarrow":      {"↩", atomRel},
	"rightharpoonup":     {"⇀", atomRel},
	"rightharpoondown":   {"⇁", atomRel},
	"leftharpoonup":      {"↼", atomRel},
	"leftharpoondown":    {"↽", atomRel},
	"rightleftharpoons":  {"⇌", atomRel},
	"twoheadrightarrow":  {"↠", atomRel},
	"twoheadleftarrow":   {"↞", atomRel},
	"leadsto":            {"⇝", atomRel},

	// Dots and punctuation
	"dots":  {"…", atomOrd},
	"ldots": {"…", atomOrd},
	"cdots": {"⋯", atomOrd},
	"vdots": {"⋮", atomOrd},
	"ddots": {"⋱", atomOrd},
	"colon": {":", atomPunct},

	// Calculus, logic, sets, misc
	"infty":         {"∞", atomOrd},
	"partial":       {"∂", atomOrd},
	"nabla":         {"∇", atomOrd},
	"forall":        {"∀", atomOrd},
	"exists":        {"∃", atomOrd},
	"nexists":       {"∄", atomOrd},
	"neg":           {"¬", atomOrd},
	"lnot":          {"¬", atomOrd},
	"emptyset":      {"∅", atomOrd},
	"varnothing":    {"∅", atomOrd},
	"aleph":         {"ℵ", atomOrd},
	"beth":          {"ℶ", atomOrd},
	"hbar":          {"ℏ", atomOrd},
	"hslash":        {"ℏ", atomOrd},
	"ell":           {"ℓ", atomOrd},
	"wp":            {"℘", atomOrd},
	"Re":            {"ℜ", atomOrd},
	"Im":            {"ℑ", atomOrd},
	"imath":         {"ı", atomOrd},
	"jmath":         {"ȷ", atomOrd},
	"angle":         {"∠", atomOrd},
	"measuredangle": {"∡", atomOrd},
	"triangle":      {"△", atomOrd},
	"Box":           {"□", atomOrd},
	"square":        {"□", atomOrd},
	"blacksquare":   {"■", atomOrd},
	"diamond":       {"◇", atomOrd},
	"lozenge":       {"◊", atomOrd},
	"prime":         {"′", atomOrd},
	"degree":        {"°", atomOrd},
	"top":           {"⊤", atomOrd},
	"bot":           {"⊥", atomOrd},
	"therefore":     {"∴", atomRel},
	"because":       {"∵", atomRel},
	"checkmark":     {"✓", atomOrd},
	"clubsuit":      {"♣", atomOrd},
	"diamondsuit":   {"♢", atomOrd},
	"heartsuit":     {"♡", atomOrd},
	"spadesuit":     {"♠", atomOrd},
	"flat":          {"♭", atomOrd},
	"natural":       {"♮", atomOrd},
	"sharp":         {"♯", atomOrd},
	"surd":          {"√", atomOrd},
	"S":             {"§", atomOrd},
	"P":             {"¶", atomOrd},
	"dag":           {"†", atomOrd},
	"ddag":          {"‡", atomOrd},
	"copyright":     {"©", atomOrd},
	"pounds":        {"£", atomOrd},

	// Big operators
	"sum":       {"∑", atomBigOp},
	"prod":      {"∏", atomBigOp},
	"coprod":    {"∐", atomBigOp},
	"int":       {"∫", atomBigOp},
	"iint":      {"∬", atomBigOp},
	"iiint":     {"∭", atomBigOp},
	"oint":      {"∮", atomBigOp},
	"bigcup":    {"⋃", atomBigOp},
	"bigcap":    {"⋂", atomBigOp},
	"bigoplus":  {"⨁", atomBigOp},
	"bigotimes": {"⨂", atomBigOp},
	"bigvee":    {"⋁", atomBigOp},
	"bigwedge":  {"⋀", atomBigOp},
	"bigsqcup":  {"⨆", atomBigOp},
	"bigodot":   {"⨀", atomBigOp},
	"biguplus":  {"⨄", atomBigOp},

	// Delimiters
	"{":         {"{", atomOpen},
	"}":         {"}", atomClose},
	"lbrace":    {"{", atomOpen},
	"rbrace":    {"}", atomClose},
	"langle":    {"⟨", atomOpen},
	"rangle":    {"⟩", atomClose},
	"lfloor":    {"⌊", atomOpen},
	"rfloor":    {"⌋", atomClose},
	"lceil":     {"⌈", atomOpen},
	"rceil":     {"⌉", atomClose},
	"vert":      {"|", atomOrd},
	"lvert":     {"|", atomOpen},
	"rvert":     {"|", atomClose},
	"Vert":      {"‖", atomOrd},
	"lVert":     {"‖", atomOpen},
	"rVert":     {"‖", atomClose},
	"|":         {"‖", atomOrd},
	"backslash": {"\\", atomOrd},

	// Escaped literals
	"%": {"%", atomOrd},
	"$": {"$", atomOrd},
	"&": {"&", atomOrd},
	"#": {"#", atomOrd},
	"_": {"_", atomOrd},

	// Explicit spaces
	",":          {" ", atomSpace},
	":":          {" ", atomSpace},
	";":          {" ", atomSpace},
	" ":          {" ", atomSpace},
	"!":          {"", atomSpace},
	"enspace":    {" ", atomSpace},
	"thinspace":  {" ", atomSpace},
	"medspace":   {" ", atomSpace},
	"thickspace": {" ", atomSpace},
	"quad":       {"  ", atomSpace},
	"qquad":      {"    ", atomSpace},
}

// mathFunctions are upright operator names. Those marked true take limits
// below/above in display mode (like \lim, \max, \min, \sup, \inf).
var mathFunctions = map[string]bool{
	"lim":    true,
	"limsup": true,
	"liminf": true,
	"sup":    true,
	"inf":    true,
	"max":    true,
	"min":    true,
	"argmax": true,
	"argmin": true,
	"det":    true,
	"gcd":    true,
	"Pr":     true,

	"sin":    false,
	"cos":    false,
	"tan":    false,
	"cot":    false,
	"sec":    false,
	"csc":    false,
	"arcsin": false,
	"arccos": false,
	"arctan": false,
	"sinh":   false,
	"cosh":   false,
	"tanh":   false,
	"coth":   false,
	"exp":    false,
	"log":    false,
	"ln":     false,
	"lg":     false,
	"arg":    false,
	"deg":    false,
	"dim":    false,
	"hom":    false,
	"ker":    false,
	"bmod":   false,
	"mod":    false,
	"sgn":    false,
	"tr":     false,
	"rank":   false,
	"span":   false,
	"Var":    false,
	"Cov":    false,
	"diag":   false,
	"erf":    false,
	"erfc":   false,
}

// mathNotRel maps negated relations produced by \not <cmd>.
var mathNotRel = map[string]string{
	"=":        "≠",
	"in":       "∉",
	"subset":   "⊄",
	"supset":   "⊅",
	"subseteq": "⊈",
	"supseteq": "⊉",
	"equiv":    "≢",
	"approx":   "≉",
	"sim":      "≁",
	"simeq":    "≄",
	"cong":     "≇",
	"<":        "≮",
	">":        "≯",
	"le":       "≰",
	"leq":      "≰",
	"ge":       "≱",
	"geq":      "≱",
	"mid":      "∤",
	"parallel": "∦",
}

// mathAccents maps accent commands to combining diacritical marks for
// single-character bases.
var mathAccents = map[string]rune{
	"hat":       '\u0302',
	"widehat":   '\u0302',
	"bar":       '\u0304',
	"overline":  '\u0304',
	"vec":       '\u20d7',
	"tilde":     '\u0303',
	"widetilde": '\u0303',
	"dot":       '\u0307',
	"ddot":      '\u0308',
	"check":     '\u030c',
	"acute":     '\u0301',
	"grave":     '\u0300',
	"breve":     '\u0306',
}

// mathBlackboard maps ASCII letters/digits to Unicode blackboard bold.
// Common sets (C, H, N, P, Q, R, Z) use BMP codepoints for broad font support.
var mathBlackboard = map[rune]rune{
	'A': '𝔸', 'B': '𝔹', 'C': 'ℂ', 'D': '𝔻', 'E': '𝔼', 'F': '𝔽', 'G': '𝔾',
	'H': 'ℍ', 'I': '𝕀', 'J': '𝕁', 'K': '𝕂', 'L': '𝕃', 'M': '𝕄', 'N': 'ℕ',
	'O': '𝕆', 'P': 'ℙ', 'Q': 'ℚ', 'R': 'ℝ', 'S': '𝕊', 'T': '𝕋', 'U': '𝕌',
	'V': '𝕍', 'W': '𝕎', 'X': '𝕏', 'Y': '𝕐', 'Z': 'ℤ',
	'0': '𝟘', '1': '𝟙', '2': '𝟚', '3': '𝟛', '4': '𝟜',
	'5': '𝟝', '6': '𝟞', '7': '𝟟', '8': '𝟠', '9': '𝟡',
}

// mathCalligraphic maps uppercase ASCII letters to Unicode script/calligraphic.
var mathCalligraphic = map[rune]rune{
	'A': '𝒜', 'B': 'ℬ', 'C': '𝒞', 'D': '𝒟', 'E': 'ℰ', 'F': 'ℱ', 'G': '𝒢',
	'H': 'ℋ', 'I': 'ℐ', 'J': '𝒥', 'K': '𝒦', 'L': 'ℒ', 'M': 'ℳ', 'N': '𝒩',
	'O': '𝒪', 'P': '𝒫', 'Q': '𝒬', 'R': 'ℛ', 'S': '𝒮', 'T': '𝒯', 'U': '𝒰',
	'V': '𝒱', 'W': '𝒲', 'X': '𝒳', 'Y': '𝒴', 'Z': '𝒵',
}

var superMap = map[rune]rune{
	'0': '⁰', '1': '¹', '2': '²', '3': '³', '4': '⁴',
	'5': '⁵', '6': '⁶', '7': '⁷', '8': '⁸', '9': '⁹',
	'+': '⁺', '-': '⁻', '−': '⁻', '=': '⁼', '(': '⁽', ')': '⁾',
	'a': 'ᵃ', 'b': 'ᵇ', 'c': 'ᶜ', 'd': 'ᵈ', 'e': 'ᵉ', 'f': 'ᶠ', 'g': 'ᵍ',
	'h': 'ʰ', 'i': 'ⁱ', 'j': 'ʲ', 'k': 'ᵏ', 'l': 'ˡ', 'm': 'ᵐ', 'n': 'ⁿ',
	'o': 'ᵒ', 'p': 'ᵖ', 'r': 'ʳ', 's': 'ˢ', 't': 'ᵗ', 'u': 'ᵘ', 'v': 'ᵛ',
	'w': 'ʷ', 'x': 'ˣ', 'y': 'ʸ', 'z': 'ᶻ',
	'T': 'ᵀ', '′': '′', '*': '⁎',
}

var subMap = map[rune]rune{
	'0': '₀', '1': '₁', '2': '₂', '3': '₃', '4': '₄',
	'5': '₅', '6': '₆', '7': '₇', '8': '₈', '9': '₉',
	'+': '₊', '-': '₋', '−': '₋', '=': '₌', '(': '₍', ')': '₎',
	'a': 'ₐ', 'e': 'ₑ', 'h': 'ₕ', 'i': 'ᵢ', 'j': 'ⱼ', 'k': 'ₖ', 'l': 'ₗ',
	'm': 'ₘ', 'n': 'ₙ', 'o': 'ₒ', 'p': 'ₚ', 'r': 'ᵣ', 's': 'ₛ', 't': 'ₜ',
	'u': 'ᵤ', 'v': 'ᵥ', 'x': 'ₓ',
	'β': 'ᵦ', 'γ': 'ᵧ', 'ρ': 'ᵨ', 'φ': 'ᵩ', 'χ': 'ᵪ',
}

// toScript maps every rune of s through tbl, returning ok=false if any
// non-space rune lacks a mapping or s is empty.
func toScript(s string, tbl map[rune]rune) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	var b strings.Builder
	for _, r := range s {
		if r == ' ' {
			continue
		}
		m, ok := tbl[r]
		if !ok {
			return "", false
		}
		b.WriteRune(m)
	}
	if b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}

func mapRunes(s string, tbl map[rune]rune) string {
	var b strings.Builder
	for _, r := range s {
		if m, ok := tbl[r]; ok {
			b.WriteRune(m)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// mathNoopCommands are layout/sizing directives ignored during parsing.
var mathNoopCommands = map[string]bool{
	"displaystyle":      true,
	"textstyle":         true,
	"scriptstyle":       true,
	"scriptscriptstyle": true,
	"limits":            true,
	"nolimits":          true,
	"nonumber":          true,
	"notag":             true,
	"allowbreak":        true,
	"mathopen":          true,
	"mathclose":         true,
	"mathrel":           true,
	"mathbin":           true,
	"mathord":           true,
	"mathop":            true,
	"big":               true,
	"Big":               true,
	"bigg":              true,
	"Bigg":              true,
	"bigl":              true,
	"bigr":              true,
	"Bigl":              true,
	"Bigr":              true,
	"biggl":             true,
	"biggr":             true,
	"Biggl":             true,
	"Biggr":             true,
	"bigm":              true,
	"Bigm":              true,
	"biggm":             true,
	"Biggm":             true,
	"middle":            true,
}

// mathSkipOneArgCommands are commands whose single group argument has no
// visible output (labels, spacing commands, color declarations).
var mathSkipOneArgCommands = map[string]bool{
	"label":    true,
	"color":    true,
	"hspace":   true,
	"vspace":   true,
	"phantom":  true,
	"hphantom": true,
	"vphantom": true,
}
