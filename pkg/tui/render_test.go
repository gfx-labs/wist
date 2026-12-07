package tui

import (
	"strings"
	"testing"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/render"
)

func TestSelectedText(t *testing.T) {
	ls := []render.Line{
		{{Text: "hello ", St: render.StBase}, {Text: "world", St: render.StDim}},
		{{Text: "界x", St: render.StBase}},
		{{Text: "third line", St: render.StBase}},
	}
	if got := selectedText(ls, pos{0, 6}, pos{0, 10}); got != "world" {
		t.Errorf("single line: %q", got)
	}
	// Reversed drag, wide rune at line 1 takes two cells.
	if got := selectedText(ls, pos{2, 4}, pos{0, 6}); got != "world\n界x\nthird" {
		t.Errorf("multi line: %q", got)
	}
	if got := selectedText(ls, pos{1, 2}, pos{1, 2}); got != "x" {
		t.Errorf("after wide rune: %q", got)
	}
}

func TestImageSize(t *testing.T) {
	// 1x1 PNG.
	png := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	if s := imagePlaceholder(&imageStore{}, "image/png", png); !strings.Contains(s, "🖼 #") || !strings.Contains(s, "image/png 1x1") {
		t.Errorf("placeholder %q", s)
	}
}

func TestSelectedTextCopiesDisplayMathAsLaTeXAndStripsNestedQuotes(t *testing.T) {
	md := "Before\n\n$$\n\\frac{a}{b}\n$$\n\n> > nested line"
	lines, refs := render.MarkdownDoc(md, 60, render.StBase)
	var codes []codeEntry
	for _, r := range refs {
		codes = append(codes, codeEntry{line: r.Line, endLine: r.EndLine, ref: r})
	}
	got := selectedTextWithCodes(lines, codes, pos{0, 0}, pos{len(lines) - 1, 60})
	want := "Before\n\n$$\n\\frac{a}{b}\n$$\n\nnested line"
	if got != want {
		t.Errorf("selectedTextWithCodes:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestDiffLinesSyntaxHighlightAndLineNumbers(t *testing.T) {
	oldText := "package main\n\n/* block comment\n   still comment */\nfunc add(a int) int {\n\treturn a + 1\n}\n"
	newText := "package main\n\n/* block comment\n   still comment */\nfunc add(a int) int {\n\treturn a + 2\n}\n"
	ls := diffLines(&acp.ToolCallContentDiff{
		Path:    "main.go",
		OldText: &oldText,
		NewText: newText,
	}, 60)

	var plain strings.Builder
	hasKeywordInAdd := false
	for _, l := range ls {
		var row strings.Builder
		for _, sp := range l {
			row.WriteString(sp.Text)
			fg, bg, _ := sp.St.Decompose()
			if bg == render.CAddBg && strings.TrimSpace(sp.Text) == "return" && fg == render.CAccent {
				hasKeywordInAdd = true
			}
		}
		plain.WriteString(row.String())
		plain.WriteByte('\n')
		if l.Width() > 60 {
			t.Errorf("diff line exceeds width 60 (got %d): %q", l.Width(), row.String())
		}
	}
	out := plain.String()
	if !strings.Contains(out, " 6 - ") || !strings.Contains(out, " 6 + ") {
		t.Errorf("expected line numbers in diff:\n%s", out)
	}
	if !hasKeywordInAdd {
		t.Errorf("expected syntax-highlighted keyword on added diff line:\n%s", out)
	}
}
