package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

const askFakeAgentEnv = "WIST_ASK_TEST_AGENT"

func TestMain(m *testing.M) {
	if mode := os.Getenv(askFakeAgentEnv); mode != "" {
		runAskFakeAgent(mode)
		return
	}
	os.Exit(m.Run())
}

type askFakeAgent struct {
	acp.Agent
	mode       string
	promptFile string
}

func runAskFakeAgent(mode string) {
	a := &askFakeAgent{mode: mode, promptFile: os.Getenv("WIST_ASK_TEST_PROMPT_FILE")}
	conn := acp.NewAgentSideConnection(a, os.Stdout, os.Stdin, nil)
	_ = conn.Serve(context.Background())
}

func (a *askFakeAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{ProtocolVersion: acp.ProtocolVersionNumber}, nil
}

func (a *askFakeAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	model := acp.SessionConfigOptionCategoryModel
	return acp.NewSessionResponse{
		SessionId: "s1",
		ConfigOptions: []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{
			Id: "model", Name: "Model", Category: &model, CurrentValue: "m",
			Options: acp.SessionConfigSelectOptions{Ungrouped: &acp.SessionConfigSelectOptionsUngrouped{
				{Value: "m", Name: "m"},
				{Value: "big", Name: "big"},
			}},
		}}},
	}, nil
}

func (a *askFakeAgent) SetSessionConfigOption(ctx context.Context, _ acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	switch a.mode {
	case "hang-option":
		<-ctx.Done()
		return acp.SetSessionConfigOptionResponse{}, ctx.Err()
	case "reject-option":
		return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(map[string]any{"error": "rejected"})
	}
	return acp.SetSessionConfigOptionResponse{}, nil
}

func (a *askFakeAgent) Prompt(_ context.Context, _ acp.PromptRequest) (acp.PromptResponse, error) {
	if a.promptFile != "" {
		_ = os.WriteFile(a.promptFile, []byte("prompted"), 0o600)
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func TestBuildPrompt(t *testing.T) {
	cases := []struct {
		name  string
		args  []string
		stdin io.Reader
		want  string
	}{
		{"args only", []string{"hello", "world"}, nil, "hello world"},
		{"stdin only", nil, strings.NewReader("from stdin\n"), "from stdin"},
		{"both", []string{"summarize"}, strings.NewReader("a\nb\n"), "summarize\n\na\nb"},
		{"empty stdin", []string{"x"}, strings.NewReader("\n\n"), "x"},
		{"nothing", nil, strings.NewReader(""), ""},
	}
	for _, c := range cases {
		got, err := BuildPrompt(c.args, c.stdin)
		if err != nil || got != c.want {
			t.Errorf("%s: BuildPrompt = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func prep(t *testing.T, f Flags, stdin string, piped bool) (Options, error) {
	t.Helper()
	return Prepare(f, strings.NewReader(stdin), piped)
}

func TestPreparePrompt(t *testing.T) {
	o, err := prep(t, Flags{Args: []string{"review"}}, "diff here", true)
	if err != nil || o.Prompt != "review\n\ndiff here" {
		t.Fatalf("args+stdin: %q %v", o.Prompt, err)
	}
	// stdin is a terminal: with args it is not read.
	o, err = prep(t, Flags{Args: []string{"hi"}}, "ignored", false)
	if err != nil || o.Prompt != "hi" {
		t.Fatalf("tty stdin: %q %v", o.Prompt, err)
	}
	o, err = prep(t, Flags{}, "only stdin", false)
	if err != nil || o.Prompt != "only stdin" {
		t.Fatalf("no args reads stdin: %+v %v", o, err)
	}
}

func TestPrepareUsageErrors(t *testing.T) {
	x := []string{"x"}
	bad := []Flags{
		{Options: Options{NoSave: true, Resume: "last"}, Args: x},
		{Ask: true, Auto: true, Args: x},
		{Ask: true, Options: Options{Mode: "auto"}, Args: x},
		{},
		{Options: Options{Timeout: -1}, Args: x},
	}
	for _, f := range bad {
		_, err := prep(t, f, "", false)
		var ue *UsageError
		if !errors.As(err, &ue) || ExitCode("", err) != ExitUsage {
			t.Errorf("%+v: err = %v, want UsageError/exit 2", f, err)
		}
	}
	o, err := prep(t, Flags{Auto: true, Args: x}, "", false)
	if err != nil || o.Mode != "auto" {
		t.Fatalf("good flags: %+v %v", o, err)
	}
}

func TestExitCode(t *testing.T) {
	cases := []struct {
		stop string
		err  error
		want int
	}{
		{"end_turn", nil, 0},
		{"refusal", nil, 1},
		{"max_tokens", nil, 1},
		{"cancelled", nil, 1},
		{"", errors.New("boom"), 1},
		{"", &UsageError{"x"}, 2},
	}
	for _, c := range cases {
		if got := ExitCode(c.stop, c.err); got != c.want {
			t.Errorf("ExitCode(%q, %v) = %d, want %d", c.stop, c.err, got, c.want)
		}
	}
	if (Interrupted{Signal: syscall.SIGTERM}).Code() != 143 {
		t.Error("SIGTERM should exit 143")
	}
}

func TestResultJSONShape(t *testing.T) {
	n := 5
	res := Result{Output: "hi", FinalOutput: "hi", SessionID: "s1", StopReason: "end_turn", Steps: 1,
		Usage: Usage{InputTokens: 10, OutputTokens: 2, CacheReadTokens: &n}, ToolCalls: []ToolCall{{Name: "Read a.go", Kind: "read", Status: "completed"}}}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"output", "final_output", "exit_code", "model", "session_id", "stop_reason", "steps", "usage", "tool_calls"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %q in %s", k, b)
		}
	}
	if _, ok := m["error"]; ok {
		t.Errorf("error should be omitted when empty: %s", b)
	}
	u := m["usage"].(map[string]any)
	if u["cache_read_tokens"] != float64(5) {
		t.Errorf("cache_read_tokens: %v", u)
	}
	if _, ok := u["cache_write_tokens"]; ok {
		t.Errorf("cache_write_tokens should be omitted: %v", u)
	}
	empty, _ := json.Marshal(Result{ToolCalls: []ToolCall{}})
	if !bytes.Contains(empty, []byte(`"tool_calls":[]`)) {
		t.Errorf("tool_calls should be [] not null: %s", empty)
	}
}

func TestRejectOutcome(t *testing.T) {
	opts := []acp.PermissionOption{
		{OptionId: "allow", Kind: acp.PermissionOptionKindAllowOnce},
		{OptionId: "never", Kind: acp.PermissionOptionKindRejectAlways},
		{OptionId: "no", Kind: acp.PermissionOptionKindRejectOnce},
	}
	if o := RejectOutcome(opts); o.Selected == nil || o.Selected.OptionId != "no" {
		t.Errorf("want reject_once, got %+v", o)
	}
	if o := RejectOutcome(opts[:2]); o.Selected == nil || o.Selected.OptionId != "never" {
		t.Errorf("want reject_always fallback, got %+v", o)
	}
	if o := RejectOutcome(opts[:1]); o.Cancelled == nil {
		t.Errorf("want cancelled, got %+v", o)
	}
	for in, want := range map[string]acp.PermissionOptionId{"y": "allow", "n": "no", "2": "never", "": "no"} {
		if got, ok := PickOption(opts, in); !ok || got != want {
			t.Errorf("PickOption(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	if _, ok := PickOption(opts, "a"); ok {
		t.Error("no allow_always option, 'a' should not match")
	}
}

func TestLatestSession(t *testing.T) {
	s := func(id, at string) acp.SessionInfo {
		i := acp.SessionInfo{SessionId: acp.SessionId(id)}
		if at != "" {
			i.UpdatedAt = &at
		}
		return i
	}
	got := LatestSession([]acp.SessionInfo{s("old", "2026-01-01T00:00:00Z"), s("none", ""), s("new", "2026-03-01T00:00:00Z"), s("mid", "2026-02-01T00:00:00Z")})
	if got != "new" {
		t.Errorf("LatestSession = %q", got)
	}
	// Mixed timezone offsets: 2026-03-01T01:00:00-08:00 == 09:00Z > 05:00Z.
	tz := LatestSession([]acp.SessionInfo{s("utc", "2026-03-01T05:00:00Z"), s("pst", "2026-03-01T01:00:00-08:00")})
	if tz != "pst" {
		t.Errorf("LatestSession mixed tz = %q, want pst", tz)
	}
	if LatestSession(nil) != "" {
		t.Error("empty list")
	}
}

func TestMatchChoice(t *testing.T) {
	opts := []acp.SessionConfigSelectOption{{Value: "claude:max/claude-opus-5-5#medium", Name: "Opus"}, {Value: "codex:pro/gpt-6.2-sol", Name: "Sol"}}
	s := &acp.SessionConfigOptionSelect{Id: "model", Options: acp.SessionConfigSelectOptions{Ungrouped: (*acp.SessionConfigSelectOptionsUngrouped)(&opts)}}
	for in, want := range map[string]string{"codex:pro/gpt-6.2-sol": "codex:pro/gpt-6.2-sol", "opus": "claude:max/claude-opus-5-5#medium", "gpt-6.2-sol": "codex:pro/gpt-6.2-sol"} {
		if v, err := matchChoice(s, in); err != nil || string(v) != want {
			t.Errorf("matchChoice(%q) = %q %v", in, v, err)
		}
	}
	if _, err := matchChoice(s, "nope"); err == nil || !strings.Contains(err.Error(), "choices: claude:max") {
		t.Errorf("invalid choice error should list choices: %v", err)
	}
}

func TestDiffStat(t *testing.T) {
	if p, m := DiffStat("a\nb\nc\n", "a\nB\nc\nd\n"); p != 2 || m != 1 {
		t.Errorf("DiffStat = +%d -%d", p, m)
	}
}

func TestStreamingAndSteps(t *testing.T) {
	var out bytes.Buffer
	r := &runner{o: Options{Stdout: &out}, tools: map[acp.ToolCallId]*tool{}, inTurn: true, sid: "s"}
	r.out = newProgress(io.Discard, false, false, false)
	c := &client{r: r}
	send := func(u acp.SessionUpdate) {
		_ = c.SessionUpdate(t.Context(), acp.SessionNotification{SessionId: "s", Update: u})
	}
	text := func(s string) acp.SessionUpdate {
		return acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: s}}}}
	}
	send(text("Let me look."))
	send(acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "t1", Title: "Read a.go", Kind: acp.ToolKindRead, Status: acp.ToolCallStatusCompleted}})
	send(text("It is "))
	send(text("demo."))
	// One token_usage per model request; the result adds them up, and a
	// count only some requests reported adds what they did report.
	send(acp.SessionUpdate{TokenUsage: &acp.SessionUpdateTokenUsage{Usage: acp.Usage{
		TotalTokens: 5300, InputTokens: new(5210), OutputTokens: new(90), CachedReadTokens: new(5000),
	}}})
	send(acp.SessionUpdate{TokenUsage: &acp.SessionUpdateTokenUsage{Usage: acp.Usage{
		TotalTokens: 120, InputTokens: new(100), OutputTokens: new(20),
	}}})
	var res Result
	r.finish(&res)
	if res.Steps != 2 {
		t.Errorf("steps = %d, want 2", res.Steps)
	}
	if got := r.segmentText(); got != "It is demo." {
		t.Errorf("final segment = %q", got)
	}
	if out.String() != "Let me look.\n\nIt is demo.\n" || res.Output != "Let me look.\n\nIt is demo." {
		t.Errorf("stdout %q output %q", out.String(), res.Output)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Status != "completed" || res.ToolCalls[0].Kind != "read" {
		t.Errorf("tool calls %+v", res.ToolCalls)
	}
	u := res.Usage
	if u.InputTokens != 5310 || u.OutputTokens != 110 || u.CacheReadTokens == nil || *u.CacheReadTokens != 5000 || u.CacheWriteTokens != nil {
		t.Errorf("usage %+v", u)
	}
}

// TestDefaultOptionCancelSkipsPrompt verifies caller cancellation during
// optional profile default setup aborts without dispatching Prompt, while an
// ACP agent rejection still skips the default and runs Prompt.
func TestDefaultOptionCancelSkipsPrompt(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()

	// 1. Timeout/cancel during optional default setup must not dispatch Prompt.
	promptMarker := filepath.Join(dir, "prompt-sent")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel(Interrupted{Signal: os.Interrupt})
	}()
	_, err = Run(ctx, Options{
		Options: agent.Options{
			Bin: self,
			Env: []string{askFakeAgentEnv + "=hang-option", "WIST_ASK_TEST_PROMPT_FILE=" + promptMarker},
			Cwd: dir,
			Log: filepath.Join(dir, "agent.log"),
		},
		Prompt:       "do not run",
		DefaultModel: "big",
		Stdout:       io.Discard,
		Stderr:       io.Discard,
		TTY:          &TTYInfo{},
	})
	var intr Interrupted
	if !errors.As(err, &intr) {
		t.Fatalf("expected Interrupted error, got %v", err)
	}
	if _, statErr := os.Stat(promptMarker); statErr == nil {
		t.Fatal("Prompt was dispatched after caller cancellation during default-option setup")
	}

	// 2. Agent RPC rejection of optional default skips and still dispatches Prompt.
	promptMarker2 := filepath.Join(dir, "prompt-sent-2")
	res, err := Run(t.Context(), Options{
		Options: agent.Options{
			Bin: self,
			Env: []string{askFakeAgentEnv + "=reject-option", "WIST_ASK_TEST_PROMPT_FILE=" + promptMarker2},
			Cwd: dir,
			Log: filepath.Join(dir, "agent2.log"),
		},
		Prompt:       "run anyway",
		DefaultModel: "big",
		Stdout:       io.Discard,
		Stderr:       io.Discard,
		TTY:          &TTYInfo{},
	})
	if err != nil || res.StopReason != "end_turn" {
		t.Fatalf("expected rejected optional default to skip and succeed, got res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(promptMarker2); statErr != nil {
		t.Fatalf("Prompt was not dispatched after skipped default option: %v", statErr)
	}
}
