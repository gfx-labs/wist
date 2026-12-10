package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
)

func TestNormKey(t *testing.T) {
	for in, want := range map[string]string{
		"ctrl+g": "ctrl+g", "Ctrl+G": "ctrl+g", "C-g": "ctrl+g", "alt+Enter": "alt+enter",
		"M-x": "alt+x", "shift+tab": "shift+tab", "backtab": "shift+tab", "Escape": "esc",
		"alt+ctrl+k": "ctrl+alt+k", "F2": "f2", "pagedown": "pgdn", "ctrl++": "ctrl++",
	} {
		got, err := normKey(in)
		if err != nil || got != want {
			t.Errorf("normKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "hyper+x", "ctrl+banana", "f99"} {
		if _, err := normKey(bad); err == nil {
			t.Errorf("normKey(%q) should fail", bad)
		}
	}
}

func TestKeymapDefaultsHaveNoConflicts(t *testing.T) {
	km := buildKeymap(nil)
	if len(km.warnings) > 0 {
		t.Fatalf("default keymap warnings: %v", km.warnings)
	}
	if km.keys["ctrl+g"] != "model_picker" || km.keys["enter"] != "submit" || km.keys["shift+enter"] != "urgent_submit" {
		t.Fatalf("unexpected defaults: %v", km.keys)
	}
}

func TestKeymapOverridesAndConflicts(t *testing.T) {
	// A user binding shadows a default quietly and replaces the action's defaults.
	km := buildKeymap(map[string][]string{"theme_picker": {"ctrl+g"}})
	if km.keys["ctrl+g"] != "theme_picker" || len(km.warnings) != 0 {
		t.Fatalf("override: %v %v", km.keys["ctrl+g"], km.warnings)
	}
	if km.keys["alt+m"] != "model_picker" {
		t.Fatal("model_picker should keep alt+m")
	}
	// Two user bindings on one key conflict.
	km = buildKeymap(map[string][]string{"theme_picker": {"f2"}, "fork": {"F2"}})
	if len(km.warnings) != 1 || !strings.Contains(km.warnings[0], "f2") {
		t.Fatalf("want one f2 conflict, got %v", km.warnings)
	}
	// Unbinding and unknown actions.
	km = buildKeymap(map[string][]string{"model_picker": {"none"}, "nope": {"x"}})
	if _, ok := km.keys["ctrl+g"]; ok {
		t.Fatal("ctrl+g should be unbound")
	}
	if len(km.warnings) != 1 || !strings.Contains(km.warnings[0], "nope") {
		t.Fatalf("warnings: %v", km.warnings)
	}
}

func TestQueuedPrompt(t *testing.T) {
	if got := queuedPrompt([]string{"one", "  ", "two\n"}); got != "one\n\ntwo" {
		t.Fatalf("%q", got)
	}
	if got := queuedPrompt(nil); got != "" {
		t.Fatalf("%q", got)
	}
}

func TestAgoLabel(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{59 * time.Second, "just now"},
		{61 * time.Minute, "1h ago"},
		{23*time.Hour + 59*time.Minute, "23h ago"},
		{25 * time.Hour, "Dec 9 08:30"},
		{400 * 24 * time.Hour, "Nov 5 2025 09:30"},
	} {
		if got := agoLabel(now, now.Add(-c.ago)); got != c.want {
			t.Errorf("%v ago: %q, want %q", c.ago, got, c.want)
		}
	}
}

func TestSpawnCommand(t *testing.T) {
	if _, err := spawnCommand("", "wist", "", ""); err == nil {
		t.Fatal("no tmux and no hook should fail")
	}
	got, _ := spawnCommand("", "wist -p 'hi'", "/tmp/tmux", "%3")
	if got != `tmux split-window -h -t %3 'wist -p '\''hi'\'''` {
		t.Fatalf("%s", got)
	}
	got, _ = spawnCommand("kitty @ launch {cmd}", "wist x", "", "")
	if got != "kitty @ launch 'wist x'" {
		t.Fatalf("%s", got)
	}
	if shellJoin([]string{"a", "b c", "it's"}) != `a 'b c' 'it'\''s'` {
		t.Fatal(shellJoin([]string{"a", "b c", "it's"}))
	}
}

func TestEditStats(t *testing.T) {
	var s editStats
	old := "a\nb\nc\n"
	diff := func(p, o, n string) acp.ToolCallContent {
		return acp.ToolCallContent{Diff: &acp.ToolCallContentDiff{Path: p, OldText: &o, NewText: n}}
	}
	s.record("t1", []acp.ToolCallContent{diff("/r/x.go", old, "a\nB\nc\nd\n")})
	// The same tool call reported again must not double count.
	s.record("t1", []acp.ToolCallContent{diff("/r/x.go", old, "a\nB\nc\nd\n")})
	s.record("t2", []acp.ToolCallContent{{Diff: &acp.ToolCallContentDiff{Path: "/r/new.go", NewText: "1\n2\n"}}})
	if s.adds != 4 || s.dels != 1 || len(s.files) != 2 {
		t.Fatalf("%+v", s)
	}
	if s.summary() != "2 files +4 -1" {
		t.Fatal(s.summary())
	}
	if r := s.report("/r"); !strings.Contains(r, "x.go") || strings.Contains(r, "/r/") {
		t.Fatal(r)
	}
}

func TestFuzzyUTF8(t *testing.T) {
	if _, ok := fuzzy("café résumé", "féé"); !ok {
		t.Fatal("fuzzy failed on multibyte UTF-8")
	}
	if _, ok := fuzzy("日本語テスト", "日スト"); !ok {
		t.Fatal("fuzzy failed on CJK")
	}
}

func TestReadGitBranchWorktree(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, "bare", "worktrees", "wt")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/feat/worktree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(dir, "wt", "sub")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wt", ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readGitBranch(wt); got != "⎇ feat/worktree" {
		t.Fatalf("readGitBranch(worktree) = %q, want %q", got, "⎇ feat/worktree")
	}
}

func TestPermKeyEmptyOptionsAndResetSession(t *testing.T) {
	ans := make(chan acp.RequestPermissionOutcome, 1)
	u := &UI{
		perms: []*permission{{req: acp.RequestPermissionRequest{}, answer: ans}},
	}
	// Must not panic with zero options.
	u.permKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	u.permKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	if !u.permKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0)) || len(u.perms) != 0 {
		t.Fatal("escape should cancel empty-option permission")
	}
	if out := <-ans; out.Cancelled == nil {
		t.Fatalf("expected cancelled outcome, got %+v", out)
	}

	// resetSession must clear render state and image store.
	u.rs.sel.active = true
	u.rs.search.open = true
	u.rs.panel.pinned = "graph TD\nA-->B"
	u.imgs.add("x", "image/png", tinyPNG)
	u.resetSession("s2")
	if u.rs.sel.active || u.rs.search.open || u.rs.panel.pinned != "" || len(u.imgs.list) != 0 {
		t.Fatalf("resetSession leaked state: sel=%+v search=%+v pinned=%q imgs=%d", u.rs.sel, u.rs.search, u.rs.panel.pinned, len(u.imgs.list))
	}
}

func TestFileURLPercentEncodes(t *testing.T) {
	u := fileURL("/tmp/my file#1.go")
	if !strings.HasSuffix(u, "/tmp/my%20file%231.go") {
		t.Fatalf("fileURL = %q", u)
	}
}
