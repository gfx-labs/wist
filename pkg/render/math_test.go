package render

import (
	"strings"
	"testing"
)

func spanText(sp []Span) string {
	var b strings.Builder
	for _, s := range sp {
		b.WriteString(s.Text)
	}
	return b.String()
}

func TestMathInlineFormatting(t *testing.T) {
	cases := []struct {
		name string
		tex  string
		want string
	}{
		{"euler", `e^{i\pi} + 1 = 0`, "e^(iπ) + 1 = 0"},
		{"quadratic", `x = \frac{-b \pm \sqrt{b^2 - 4ac}}{2a}`, "x = (−b ± √(b² − 4ac)) / (2a)"},
		{"circle_area", `A = \pi r^2`, "A = πr²"},
		{"simple_frac", `\frac{1}{n} + \frac{\pi^2}{6}`, "1/n + π²/6"},
		{"nth_root", `\sqrt[3]{x + 1}`, "³√(x + 1)"},
		{"blackboard_and_logic", `\forall x \in \mathbb{R}, x \ge 0 \implies x \notin \emptyset`, "∀x ∈ ℝ, x ≥ 0 ⟹ x ∉ ∅"},
		{"negated_rel", `a \not= b, x \not\in S`, "a ≠ b, x ∉ S"},
		{"accents_and_primes", `\hat{x} + \vec{v} + f'(t)`, "x̂ + v⃗ + f′(t)"},
		{"text_and_func", `\cos\theta = \text{adjacent} / \text{hyp}`, "cos θ = adjacent/hyp"},
		{"binom", `\binom{n}{k}`, "C(n, k)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := spanText(MathInline(tc.tex, StBase))
			if got != tc.want {
				t.Errorf("MathInline(%q) = %q, want %q", tc.tex, got, tc.want)
			}
		})
	}
}

func TestMathMarkdownInlineAndCurrencyGuards(t *testing.T) {
	md := strings.Join([]string{
		"Euler's identity is $e^{i\\pi} + 1 = 0$, area \\(A = \\pi r^2\\).",
		"It costs $5 or between $10 and $20 ($5-$10), escaped \\$x\\$.",
		"Code stays literal: `$x^2$`, `\\(a+b\\)`, `$$y$$`.",
		"Compare $a < b$ and $c > d$ with subscripts $a_1 + a_2$.",
	}, "\n")
	out := text(Markdown(md, 100, StBase))

	for _, want := range []string{
		"e^(iπ) + 1 = 0",
		"A = πr²",
		"It costs $5 or between $10 and $20 ($5-$10), escaped $x$.",
		"Code stays literal: $x^2$, \\(a+b\\), $$y$$.",
		"Compare a < b and c > d with subscripts a₁ + a₂.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestMathDisplayEquations(t *testing.T) {
	t.Run("integral_and_sum", func(t *testing.T) {
		lines := MathDisplay(`\int_{-\infty}^{\infty} e^{-x^2}\,dx = \sqrt{\pi}, \qquad \sum_{n=1}^{\infty} \frac{1}{n^2} = \frac{\pi^2}{6}`, 80)
		out := text(lines)
		for _, want := range []string{"⌠", "│", "⌡", "−∞", "∞", "√π", "∑", "n=1", "─", "n²", "π²"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
		if len(lines) < 5 {
			t.Errorf("expected 2D integral layout (>=5 rows), got %d:\n%s", len(lines), out)
		}
	})

	t.Run("pmatrix", func(t *testing.T) {
		lines := MathDisplay(`A = \begin{pmatrix} \cos\theta & -\sin\theta \\ \sin\theta & \cos\theta \end{pmatrix}, \quad \det(A) = 1`, 80)
		out := text(lines)
		for _, want := range []string{"⎛", "⎜", "⎝", "⎞", "⎟", "⎠", "cos θ", "−sin θ", "sin θ", "det(A) = 1"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("aligned_maxwell", func(t *testing.T) {
		tex := `\begin{aligned}
\nabla \cdot \mathbf{E} &= \frac{\rho}{\varepsilon_0} \\
\nabla \times \mathbf{B} &= \mu_0 \mathbf{J} + \mu_0 \varepsilon_0 \frac{\partial \mathbf{E}}{\partial t}
\end{aligned}`
		lines := MathDisplay(tex, 80)
		out := text(lines)
		for _, want := range []string{"∇ · E", "∇ × B", "ε₀", "μ₀", "∂E", "∂t"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
		// Both '=' signs must align in the same visual column.
		eqCols := []int{}
		for _, l := range lines {
			col := 0
			for _, sp := range l {
				if idx := strings.IndexRune(sp.Text, '='); idx >= 0 {
					eqCols = append(eqCols, col+len([]rune(sp.Text[:idx])))
					break
				}
				col += len([]rune(sp.Text))
			}
		}
		if len(eqCols) != 2 || eqCols[0] != eqCols[1] {
			t.Errorf("expected aligned '=' columns, got %v:\n%s", eqCols, out)
		}
	})

	t.Run("limit_with_tall_parens", func(t *testing.T) {
		lines := MathDisplay(`\lim_{n \to \infty} \left(1 + \frac{1}{n}\right)^n = e`, 80)
		out := text(lines)
		for _, want := range []string{"lim", "n→∞", "⎛", "⎜", "⎝", "⎞ⁿ", "= e"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("cases_and_tall_sqrt", func(t *testing.T) {
		casesOut := text(MathDisplay(`|x| = \begin{cases} x & \text{if } x \ge 0 \\ -x & \text{if } x < 0 \end{cases}`, 80))
		for _, want := range []string{"⎧", "⎨", "⎩", "if x ≥ 0", "if x < 0"} {
			if !strings.Contains(casesOut, want) {
				t.Errorf("cases missing %q in:\n%s", want, casesOut)
			}
		}
		sqrtOut := text(MathDisplay(`\sqrt{\frac{a}{b}}`, 80))
		for _, want := range []string{"┌", "│", "╲"} {
			if !strings.Contains(sqrtOut, want) {
				t.Errorf("tall sqrt missing %q in:\n%s", want, sqrtOut)
			}
		}
	})
}

func TestMathMarkdownDisplayBlocksAndStreaming(t *testing.T) {
	// Streaming partial block should not panic or drop text before closing delimiter arrives.
	partial := Markdown("Intro\n$$\n\\frac{a}{b}", 60, StBase)
	if !strings.Contains(text(partial), `\frac{a}{b}`) {
		t.Errorf("streaming partial block missing raw content:\n%s", text(partial))
	}

	// Closed $$ and \[ blocks and fenced ```math block.
	md := strings.Join([]string{
		"$$",
		`\frac{1}{2}`,
		"$$",
		"",
		`\[`,
		`\lim_{n \to \infty} \left(1 + \frac{1}{n}\right)^n = e`,
		`\]`,
		"",
		"```math",
		`\frac{\pi^2}{6}`,
		"```",
	}, "\n")
	lines, codes := MarkdownDoc(md, 60, StBase)
	out := text(lines)
	for _, want := range []string{"─", "lim", "n→∞", "π²", CopyLabel} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if len(codes) != 3 {
		t.Fatalf("expected 3 copyable display math CodeRefs, got %+v", codes)
	}
	wantTexts := []string{
		`\frac{1}{2}`,
		`\lim_{n \to \infty} \left(1 + \frac{1}{n}\right)^n = e`,
		`\frac{\pi^2}{6}`,
	}
	for i, want := range wantTexts {
		c := codes[i]
		if c.Lang != "math" || !c.Closed || c.Text != want || c.EndLine <= c.Line {
			t.Errorf("code[%d] = %+v, want closed math block with text %q", i, c, want)
		}
	}
	for i, l := range lines {
		if l.Width() > 60 {
			t.Errorf("line %d exceeds width 60 (got %d): %q", i, l.Width(), text([]Line{l}))
		}
	}
}

func TestMathMalformedResilience(t *testing.T) {
	inputs := []string{
		`\frac{1`,
		`\left(\frac{a}{b}`,
		`\begin{pmatrix} 1 & 2 \\ 3`,
		strings.Repeat("{", 100) + "x" + strings.Repeat("}", 100),
		`\unknowncmd{x} % trailing comment`,
	}
	for _, in := range inputs {
		_ = MathInline(in, StBase)
		_ = MathDisplay(in, 40)
	}
}

// TestMathDisplayScripts checks scripts stay compact: a subscript with a
// Unicode form stays inline when its superscript has none, and limits
// carry no spaces around relations.
func TestMathDisplayScripts(t *testing.T) {
	got := text(MathDisplay(`\|o_i^C - o_i\|_2 + \sum_{j \notin C} v_j`, 80))
	for _, want := range []string{"‖oᵢ", "j∉C"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if rows := strings.Split(strings.TrimRight(text(MathDisplay(`o_i^C`, 80)), "\n"), "\n"); len(rows) != 2 {
		t.Errorf("o_i^C: got %d rows, want 2: %q", len(rows), rows)
	}
}
