package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
)

type promptCaptureAgent struct {
	acp.Agent
	prompts chan string
	sets    chan string
}

func (a *promptCaptureAgent) Prompt(_ context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	var text string
	if len(p.Prompt) > 0 && p.Prompt[0].Text != nil {
		text = p.Prompt[0].Text.Text
	}
	a.prompts <- text
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (a *promptCaptureAgent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	a.sets <- string(p.ValueId.ConfigId) + "=" + string(p.ValueId.Value)
	return acp.SetSessionConfigOptionResponse{ConfigOptions: modeConfigOptions(p.ValueId.Value)}, nil
}

func waitPrompt(t *testing.T, ctx context.Context, u *UI, a *promptCaptureAgent) string {
	t.Helper()
	if !u.busy && len(a.prompts) == 0 {
		t.Fatalf("prompt was not dispatched; last block = %+v", u.last())
	}
	var got string
	received := false
	for !received || u.busy {
		select {
		case p := <-a.prompts:
			got = p
			received = true
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for prompt (received=%v busy=%v)", received, u.busy)
		}
	}
	return got
}

func TestSubmitSlashFilepathsAndCommands(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &promptCaptureAgent{
		prompts: make(chan string, 4),
		sets:    make(chan string, 4),
	}
	u := newTestAgentUI(t, ctx, a)
	u.connected = true
	u.session = "s1"
	u.options = modeConfigOptions("default")
	u.commands = []acp.AvailableCommand{
		{Name: "review", Description: "review diff"},
		{Name: "git/commit", Description: "commit changes"},
	}

	// Filepaths, slash comments, bare slash, and agent commands must reach the agent verbatim.
	for _, input := range []string{
		"/home/abs3nt/Projects/repos/github.com/gfx-labs/flux-latitude-oku-dev/master",
		"/home/abs3nt/foo\nmake the same changes here too",
		"/path/to/nonexistent.go please create this",
		"/tmp",
		"/tmp\ncheck files here",
		"/tmp: inspect logs",
		"// comment about code",
		"/",
		"/ is root",
		"/compact",
		"/compact\nfocus on auth",
		"/review src/",
		"/git/commit",
	} {
		t.Run("forward:"+input, func(t *testing.T) {
			u.blocks = nil
			u.submit(input)
			got := waitPrompt(t, ctx, u, a)
			if got != input {
				t.Fatalf("prompt = %q, want %q", got, input)
			}
			if len(u.blocks) == 0 || u.blocks[0].kind != kindUser || u.blocks[0].text != input {
				t.Fatalf("expected user block %q, got %+v", input, u.blocks)
			}
		})
	}

	// Genuine unknown single-segment slash commands must still report an error locally.
	for _, tc := range []struct {
		input   string
		wantErr string
	}{
		{"/hlp", "unknown command /hlp (try /help)"},
		{"/notacommand foo", "unknown command /notacommand (try /help)"},
		{"/hlp\nmore text", "unknown command /hlp (try /help)"},
	} {
		t.Run("unknown:"+tc.input, func(t *testing.T) {
			u.blocks = nil
			u.submit(tc.input)
			if u.busy || len(a.prompts) != 0 {
				t.Fatalf("unknown command %q was sent to agent", tc.input)
			}
			if b := u.last(); b == nil || b.kind != kindError || b.text != tc.wantErr {
				t.Fatalf("last block = %+v, want error %q", b, tc.wantErr)
			}
		})
	}

	// Local commands (including tab/newline whitespace) and render commands keep working.
	t.Run("local:/help", func(t *testing.T) {
		u.blocks = nil
		u.submit("/help")
		if u.busy || len(a.prompts) != 0 {
			t.Fatal("/help was sent to agent")
		}
		if b := u.last(); b == nil || b.kind != kindAgent || !strings.Contains(b.text, "## commands") {
			t.Fatalf("/help did not render help block: %+v", b)
		}
	})

	t.Run("local:/mode_tab", func(t *testing.T) {
		u.blocks = nil
		u.submit("/mode\tauto")
		if u.busy || len(a.prompts) != 0 {
			t.Fatal("/mode\\tauto was sent to agent")
		}
		select {
		case got := <-a.sets:
			if got != "mode=auto" {
				t.Fatalf("set = %q, want mode=auto", got)
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for SetSessionConfigOption")
		}
		for u.modeOption().CurrentValue != "auto" {
			select {
			case f := <-u.funcs:
				f(u)
			case <-ctx.Done():
				t.Fatalf("mode stayed %q", u.modeOption().CurrentValue)
			}
		}
	})

	t.Run("render:/panel", func(t *testing.T) {
		u.blocks = nil
		before := u.rs.panel.open
		u.submit("/panel")
		if u.busy || len(a.prompts) != 0 {
			t.Fatal("/panel was sent to agent")
		}
		if u.rs.panel.open == before {
			t.Fatal("/panel did not toggle side panel")
		}
	})
}

func TestSlashCompletionWithFilepaths(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &promptCaptureAgent{
		prompts: make(chan string, 4),
		sets:    make(chan string, 4),
	}
	u := newTestAgentUI(t, ctx, a)
	u.connected = true
	u.session = "s1"

	typeKeys := func(s string) {
		for _, r := range s {
			u.handleKey(tcell.NewEventKey(tcell.KeyRune, r, 0))
		}
	}

	// Typing a filepath closes completion and Enter sends the path verbatim.
	for _, path := range []string{
		"/home/abs3nt/foo",
		"/tmp",
		"// comment",
	} {
		t.Run("type:"+path, func(t *testing.T) {
			u.ed.Clear()
			u.comp = nil
			typeKeys(path)
			if u.comp != nil {
				t.Fatalf("unexpected completion open for %q: %+v", path, u.comp.items)
			}
			u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
			if got := waitPrompt(t, ctx, u, a); got != path {
				t.Fatalf("prompt = %q, want %q", got, path)
			}
		})
	}

	// Pasting a filepath and moving cursor inside its leading segment must not open /help completion.
	t.Run("paste_cursor_inside_path", func(t *testing.T) {
		u.ed.Clear()
		u.comp = nil
		path := "/home/abs3nt/foo"
		u.handleEvent(tcell.NewEventPaste(true))
		typeKeys(path)
		u.handleEvent(tcell.NewEventPaste(false))
		if u.comp != nil {
			t.Fatalf("completion opened after paste: %+v", u.comp.items)
		}
		// Move cursor to right after "/h" (index 2).
		u.ed.Cur = 2
		u.updateCompletion()
		if u.comp != nil {
			t.Fatalf("completion opened when cursor moved inside filepath: %+v", u.comp.items)
		}
		u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		if got := waitPrompt(t, ctx, u, a); got != path {
			t.Fatalf("prompt = %q, want %q", got, path)
		}
	})

	// A long paste shows as a label, and sending expands it.
	t.Run("large_paste_label", func(t *testing.T) {
		u.ed.Clear()
		u.comp = nil
		paste := func() {
			u.handleEvent(tcell.NewEventPaste(true))
			for i := range 6 {
				typeKeys("line " + string(rune('0'+i)))
				u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
			}
			u.handleEvent(tcell.NewEventPaste(false))
		}
		pasted := "line 0\nline 1\nline 2\nline 3\nline 4\nline 5\n"
		paste()
		paste()
		if got := u.ed.Text(); got != "[pasted 6 lines][pasted 6 lines #2]" {
			t.Fatalf("input = %q", got)
		}
		u.handleKey(tcell.NewEventKey(tcell.KeyBackspace2, 0, 0))
		typeKeys(" see above")
		if got := u.ed.Text(); got != "[pasted 6 lines] see above" {
			t.Fatalf("after backspace and typing, input = %q", got)
		}
		u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		if got := waitPrompt(t, ctx, u, a); got != pasted+" see above" {
			t.Fatalf("prompt = %q", got)
		}
	})

	// A paste with CR LF line ends counts and sends each pair as one newline.
	t.Run("crlf_paste", func(t *testing.T) {
		u.ed.Clear()
		u.comp = nil
		u.handleEvent(tcell.NewEventPaste(true))
		for i := range 5 {
			typeKeys("row " + string(rune('0'+i)))
			u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
			u.handleKey(tcell.NewEventKey(tcell.KeyCtrlJ, 0, tcell.ModCtrl))
		}
		u.handleEvent(tcell.NewEventPaste(false))
		if got := u.ed.Text(); got != "[pasted 5 lines]" {
			t.Fatalf("input = %q", got)
		}
		u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		if got := waitPrompt(t, ctx, u, a); got != "row 0\nrow 1\nrow 2\nrow 3\nrow 4\n" {
			t.Fatalf("prompt = %q", got)
		}
	})

	// Typing a genuine command prefix still opens completion and Enter runs it.
	t.Run("command_completion_still_works", func(t *testing.T) {
		u.ed.Clear()
		u.comp = nil
		u.blocks = nil
		typeKeys("/he")
		if u.comp == nil || len(u.comp.items) == 0 || u.comp.items[0].label != "/help" {
			t.Fatalf("expected /help completion for /he, got %+v", u.comp)
		}
		u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
		if u.busy || len(a.prompts) != 0 {
			t.Fatal("/he completion sent a prompt instead of running /help")
		}
		if b := u.last(); b == nil || b.kind != kindAgent || !strings.Contains(b.text, "## commands") {
			t.Fatalf("expected help block after completing /he, got %+v", b)
		}
	})
}
