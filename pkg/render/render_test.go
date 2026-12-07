package render

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

func text(ls []Line) string {
	var b strings.Builder
	for _, l := range ls {
		for _, s := range l {
			b.WriteString(s.Text)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func styleOf(sp []Span, word string) (tcell.Style, bool) {
	for _, s := range sp {
		if strings.TrimSpace(s.Text) == word {
			return s.St, true
		}
	}
	return tcell.Style{}, false
}

func TestCodeBlockCopyLabelOnlyWhenClosed(t *testing.T) {
	open, codes := MarkdownDoc("```go\nfmt.Println(1)", 60, StBase)
	if strings.Contains(text(open), CopyLabel) || len(codes) != 1 || codes[0].Closed {
		t.Fatalf("streaming block should have no copy label: %q %+v", text(open), codes)
	}
	done, codes := MarkdownDoc("hi\n\n```go\nfmt.Println(1)\nx := 2\n```\n", 60, StBase)
	if len(codes) != 1 || !codes[0].Closed || codes[0].Text != "fmt.Println(1)\nx := 2" {
		t.Fatalf("codes: %+v", codes)
	}
	hdr := text(done[codes[0].Line : codes[0].Line+1])
	if !strings.Contains(hdr, "╭─ go") || !strings.HasSuffix(strings.TrimSpace(hdr), CopyLabel) {
		t.Fatalf("header %q", hdr)
	}
	if w := done[codes[0].Line].Width(); w != 60 {
		t.Fatalf("header should span the width, got %d", w)
	}
}

func TestNestedAndNumberedLists(t *testing.T) {
	out := text(Markdown("1. one\n   - sub\n     - subsub\n1. two\n\n```\nx\n```\n1. three", 60, StBase))
	for _, want := range []string{"1. one", "  ◦ sub", "    ▪ subsub", "2. two", "3. three"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestSetextRefLinksAndHTML(t *testing.T) {
	out := text(Markdown("Title\n=====\nsee [docs][d] and <b>bold</b><br>x\n\n[d]: https://e.com", 80, StBase))
	if strings.Contains(out, "=====") || !strings.Contains(out, "Title") {
		t.Errorf("setext: %s", out)
	}
	if !strings.Contains(out, "docs (https://e.com)") {
		t.Errorf("ref link: %s", out)
	}
	if strings.Contains(out, "<b>") || strings.Contains(out, "[d]:") || !strings.Contains(out, "bold x") {
		t.Errorf("html/refdef: %s", out)
	}
	code := text(Markdown("use `<b>` here", 80, StBase))
	if !strings.Contains(code, "<b>") {
		t.Errorf("html inside code span stripped: %s", code)
	}
}

func TestHighlightLanguages(t *testing.T) {
	cases := []struct{ lang, src, word string }{
		{"go", "func main() { return nil }", "func"},
		{"rust", "let mut x = 5;", "let"},
		{"python", "def f(): pass", "def"},
		{"ts", "const x: string = 'a'", "const"},
		{"bash", "if [ -f x ]; then echo hi; fi", "then"},
		{"sql", "SELECT * FROM t", "SELECT"},
		{"c", "int main(void) { return 0; }", "return"},
	}
	for _, c := range cases {
		st, ok := styleOf(highlight(c.src, c.lang), c.word)
		if !ok || st != stKeyword {
			t.Errorf("%s: %q not a keyword", c.lang, c.word)
		}
	}
	if st, _ := styleOf(highlight(`  "name": "x",`, "json"), `"name"`); st != stKey {
		t.Errorf("json key style")
	}
	if st, _ := styleOf(highlight("# hi", "yaml"), "# hi"); st != stComment {
		t.Errorf("yaml comment")
	}
	if st, _ := styleOf(highlight("x = 1 # c", "python"), "# c"); st != stComment {
		t.Errorf("python comment")
	}
	// Go has no # comments.
	if _, ok := styleOf(highlight("a # b", "go"), "# b"); ok {
		t.Errorf("go treated # as comment")
	}
	if sp := highlight("+added", "diff"); sp[0].St != StGreen {
		t.Errorf("diff add")
	}
	sp, st := highlightLine("/* open", "go", 0)
	if st != 1 || sp[0].St != stComment {
		t.Errorf("block comment open")
	}
	sp, st = highlightLine("still */ x", "go", 1)
	if st != 0 || sp[0].Text != "still */" {
		t.Errorf("block comment close: %+v", sp)
	}
	if st, _ := styleOf(highlight(`<div class="a">`, "html"), "class"); st != stType {
		t.Errorf("html attr")
	}
}

func TestMermaidFlowchart(t *testing.T) {
	out := text(Mermaid("graph TD\n  A[Start] --> B{Ok?}\n  B -->|yes| C[Done]\n  B -->|no| A"))
	for _, want := range []string{"Start", "Ok?", "Done", "▼", "yes"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	// Layers: Start above Ok? above Done.
	if !(strings.Index(out, "Start") < strings.Index(out, "Ok?") && strings.Index(out, "Ok?") < strings.Index(out, "Done")) {
		t.Errorf("bad layering:\n%s", out)
	}
	lr := text(Mermaid("flowchart LR\n  a --> b & c"))
	first := strings.Split(lr, "\n")
	if !strings.Contains(lr, "▶") || len(first) > 12 {
		t.Errorf("LR:\n%s", lr)
	}
	if Mermaid("pie title x\n  \"a\": 1") != nil {
		t.Errorf("unknown diagram should return nil")
	}
}

func TestMermaidSequence(t *testing.T) {
	out := text(Mermaid("sequenceDiagram\n  participant A as Alice\n  A->>Bob: hello\n  Bob-->>A: hi back"))
	for _, want := range []string{"Alice", "Bob", "hello", "hi back", "▶", "◀"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}

func TestMermaidInMarkdown(t *testing.T) {
	out := text(Markdown("```mermaid\ngraph LR\n  x --> y\n```", 80, StBase))
	if strings.Contains(out, "-->") || !strings.Contains(out, "▶") {
		t.Errorf("mermaid not drawn:\n%s", out)
	}
}

func TestTableAlignmentAndCellWrapping(t *testing.T) {
	md := strings.Join([]string{
		"| Name | Count | Notes |",
		"| :--- | ---: | :---: |",
		"| alpha | 42 | A long description that should wrap inside its column |",
		`| b\|c | 7 | ok |`,
	}, "\n")
	lines := Markdown(md, 42, StBase)
	out := text(lines)

	// Must stay bordered (not flattened) and honor max width.
	if !strings.Contains(out, "├─") || !strings.Contains(out, "┼") {
		t.Fatalf("expected bordered table even when wrapping:\n%s", out)
	}
	if !strings.Contains(out, "b|c") {
		t.Errorf("escaped pipe not unescaped:\n%s", out)
	}
	for i, l := range lines {
		if l.Width() > 42 {
			t.Errorf("table row %d exceeds width 42 (got %d): %q", i, l.Width(), text([]Line{l}))
		}
	}
	// Right-aligned Count column: "42" should have leading padding before it.
	if !strings.Contains(out, "│    42 │") {
		t.Errorf("expected right-aligned Count column:\n%s", out)
	}
	// Wrapped description should produce more than 4 lines (header + sep + >=2 body rows).
	if len(lines) < 5 {
		t.Errorf("expected wrapped multi-line table row, got %d lines:\n%s", len(lines), out)
	}
}

func TestNestedQuotesFootnotesAndMarkdownImages(t *testing.T) {
	md := strings.Join([]string{
		"> outer",
		"> > inner quote",
		"",
		"See details[^1] and ![arch diagram](https://example.com/arch.png).",
		"",
		"[^1]: Footnote explanation here.",
	}, "\n")
	out := text(Markdown(md, 80, StBase))
	for _, want := range []string{
		"▎ outer",
		"▎ ▎ inner quote",
		"details[^1]",
		"[🖼 arch diagram] (https://example.com/arch.png)",
		"[^1]: Footnote explanation here.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "![arch") {
		t.Errorf("raw markdown image syntax leaked:\n%s", out)
	}
}

func TestLangForPath(t *testing.T) {
	cases := map[string]string{
		"pkg/render/markdown.go": "go",
		"src/lib.rs":             "rs",
		"web/App.tsx":            "tsx",
		"Makefile":               "sh",
		"notes.txt":              "",
	}
	for path, want := range cases {
		if got := LangForPath(path); got != want {
			t.Errorf("LangForPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestHighlightBlockStyleFollowsThemeAndHTMLUTF8(t *testing.T) {
	defer ApplyTheme("dark", nil)
	ApplyTheme("light", nil)
	sp, st := highlightLine("/* comment */", "go", 0)
	if st != 0 || len(sp) != 1 || sp[0].St != stComment {
		t.Fatalf("go block comment did not follow light theme: got %v, want %v", sp, stComment)
	}
	py, _ := highlightLine(`"""doc"""`, "python", 0)
	if len(py) != 1 || py[0].St != stString {
		t.Fatalf("python docstring did not follow light theme: got %v, want %v", py, stString)
	}
	html := highlight(`<div x=日本語>`, "html")
	var joined strings.Builder
	for _, s := range html {
		joined.WriteString(s.Text)
	}
	if joined.String() != `<div x=日本語>` {
		t.Fatalf("html UTF-8 corrupted: %q", joined.String())
	}
}

func TestMarkdownEdgeCases(t *testing.T) {
	// Zero/negative width must not panic on horizontal rules.
	if out := Markdown("---\nhello", -5, StBase); len(out) == 0 {
		t.Fatal("negative width rendered nothing")
	}
	// Shortcut ref link must not corrupt an inline link with the same text.
	out := text(Markdown("see [docs](https://inline.example) and [Docs]\n\n[docs]: https://ref.example", 120, StBase))
	if strings.Contains(out, "ref.example) (https://inline.example") || !strings.Contains(out, "inline.example") || !strings.Contains(out, "ref.example") {
		t.Fatalf("ref link corrupted inline link: %q", out)
	}
	// Mermaid wide CJK runes should keep box border widths consistent.
	dia := Mermaid("graph TD\n  A[日本語]")
	if len(dia) != 3 {
		t.Fatalf("expected 3 box lines, got %d", len(dia))
	}
	if dia[0].Width() != dia[1].Width() || dia[1].Width() != dia[2].Width() {
		t.Fatalf("mermaid wide box misaligned: widths %d, %d, %d", dia[0].Width(), dia[1].Width(), dia[2].Width())
	}
}
