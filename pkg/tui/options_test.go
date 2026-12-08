package tui

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
)

// TestModelBeforeFirstPrompt checks a model picked while the window has no
// session is set on the session the first prompt creates, before the
// prompt is sent.
func TestModelBeforeFirstPrompt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &optionsAgent{calls: make(chan string, 8)}
	clientPipe, agentPipe := net.Pipe()
	t.Cleanup(func() { _ = clientPipe.Close(); _ = agentPipe.Close() })
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	u := &UI{funcs: make(chan func(*UI), 8), focused: true, ctx: ctx, sc: sc}
	u.conn = acp.NewClientSideConnection(&client{ui: u}, clientPipe, clientPipe, nil)
	go func() { _ = acp.NewAgentSideConnection(a, agentPipe, agentPipe, nil).Serve(ctx) }()
	go func() { _ = u.conn.Serve(ctx) }()

	model := acp.SessionConfigOptionCategoryModel
	u.options = []acp.SessionConfigOption{{Select: &acp.SessionConfigOptionSelect{Id: "model", Category: &model, CurrentValue: "small"}}}
	u.setOption("model", "large")
	if u.modelOption().CurrentValue != "large" || len(a.calls) != 0 {
		t.Fatalf("picking before a session: current %q, agent calls %d", u.modelOption().CurrentValue, len(a.calls))
	}
	u.newSessionTurn("hi", nil)
	for _, want := range []string{"new", "set s1 model=large", "prompt s1"} {
		select {
		case got := <-a.calls:
			if got != want {
				t.Fatalf("agent call %q, want %q", got, want)
			}
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatalf("waiting for %q", want)
		}
	}
}

type optionsAgent struct {
	acp.Agent
	calls      chan string
	newStarted chan struct{}
	newRelease chan struct{}
	newOptions []acp.SessionConfigOption
	setOptions []acp.SessionConfigOption
}

func (a *optionsAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.calls <- "new"
	if a.newStarted != nil {
		close(a.newStarted)
	}
	if a.newRelease != nil {
		<-a.newRelease
	}
	return acp.NewSessionResponse{SessionId: "s1", ConfigOptions: a.newOptions}, nil
}

func (a *optionsAgent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	a.calls <- "set " + string(p.ValueId.SessionId) + " " + string(p.ValueId.ConfigId) + "=" + string(p.ValueId.Value)
	opts := a.setOptions
	if opts == nil {
		opts = []acp.SessionConfigOption{}
	}
	return acp.SetSessionConfigOptionResponse{ConfigOptions: opts}, nil
}

func (a *optionsAgent) Prompt(_ context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	a.calls <- "prompt " + string(p.SessionId)
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func newTestAgentUI(t *testing.T, ctx context.Context, a acp.Agent) *UI {
	t.Helper()
	clientPipe, agentPipe := net.Pipe()
	t.Cleanup(func() { _ = clientPipe.Close(); _ = agentPipe.Close() })
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	u := &UI{
		funcs:   make(chan func(*UI), 16),
		keymap:  buildKeymap(nil),
		focused: true,
		ctx:     ctx,
		sc:      sc,
	}
	u.conn = acp.NewClientSideConnection(&client{ui: u}, clientPipe, clientPipe, nil)
	go func() { _ = acp.NewAgentSideConnection(a, agentPipe, agentPipe, nil).Serve(ctx) }()
	go func() { _ = u.conn.Serve(ctx) }()
	return u
}

func modeConfigOptions(cur acp.SessionConfigValueId) []acp.SessionConfigOption {
	mode := acp.SessionConfigOptionCategoryMode
	choices := acp.SessionConfigSelectOptionsUngrouped{
		{Value: "default", Name: "Default"},
		{Value: "auto", Name: "Auto Approve"},
	}
	return []acp.SessionConfigOption{{
		Select: &acp.SessionConfigOptionSelect{
			Id:           "mode",
			Name:         "Mode",
			Category:     &mode,
			CurrentValue: cur,
			Options:      acp.SessionConfigSelectOptions{Ungrouped: &choices},
		},
	}}
}

// TestPermPromptAllowsTypingModeCommand verifies that typing /mode auto while a
// permission card is open does not let 'a' or Enter answer the permission, and
// that pressing 'a' with an empty editor still chooses AllowAlways.
func TestPermPromptAllowsTypingModeCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &optionsAgent{calls: make(chan string, 8), setOptions: modeConfigOptions("auto")}
	u := newTestAgentUI(t, ctx, a)
	u.connected = true
	u.session = "s1"
	u.busy = true
	u.options = modeConfigOptions("default")

	ans := make(chan acp.RequestPermissionOutcome, 1)
	u.perms = []*permission{{
		req: acp.RequestPermissionRequest{
			Options: []acp.PermissionOption{
				{OptionId: "allow-once", Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
				{OptionId: "allow-always", Name: "Allow always", Kind: acp.PermissionOptionKindAllowAlways},
				{OptionId: "reject-once", Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
			},
		},
		answer: ans,
	}}

	for _, r := range "/mode auto" {
		u.handleKey(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))

	if len(u.perms) != 1 || len(ans) != 0 {
		t.Fatalf("typing /mode auto answered permission: perms=%d answered=%d", len(u.perms), len(ans))
	}
	select {
	case got := <-a.calls:
		if got != "set s1 mode=auto" {
			t.Fatalf("agent call %q, want %q", got, "set s1 mode=auto")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for SetSessionConfigOption")
	}
	for u.modeOption().CurrentValue != "auto" {
		select {
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatalf("mode option stayed %q, want %q", u.modeOption().CurrentValue, "auto")
		}
	}

	// Shift+Tab with an empty editor still cycles mode instead of answering the permission.
	u.handleKey(tcell.NewEventKey(tcell.KeyBacktab, 0, 0))
	if len(u.perms) != 1 || len(ans) != 0 {
		t.Fatalf("shift+tab answered permission: perms=%d answered=%d", len(u.perms), len(ans))
	}
	select {
	case got := <-a.calls:
		if got != "set s1 mode=default" {
			t.Fatalf("shift+tab call %q, want %q", got, "set s1 mode=default")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for shift+tab cycleMode")
	}

	// With an empty editor, pressing 'a' still answers AllowAlways.
	u.handleKey(tcell.NewEventKey(tcell.KeyRune, 'a', 0))
	if len(u.perms) != 0 {
		t.Fatalf("pressing 'a' with empty editor left %d perms", len(u.perms))
	}
	select {
	case out := <-ans:
		if out.Selected == nil || out.Selected.OptionId != "allow-always" {
			t.Fatalf("expected allow-always outcome, got %+v", out)
		}
	default:
		t.Fatal("pressing 'a' with empty editor did not answer permission")
	}
}

// TestPendingOptionDuringFirstSessionCreation verifies that changing mode while
// newSessionTurn is awaiting createSession is applied after adoptSession rather
// than dropped.
func TestPendingOptionDuringFirstSessionCreation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &optionsAgent{
		calls:      make(chan string, 8),
		newStarted: make(chan struct{}),
		newRelease: make(chan struct{}),
		newOptions: modeConfigOptions("default"),
		setOptions: modeConfigOptions("auto"),
	}
	u := newTestAgentUI(t, ctx, a)
	u.connected = true
	u.options = modeConfigOptions("default")

	u.newSessionTurn("hi", nil)
	select {
	case got := <-a.calls:
		if got != "new" {
			t.Fatalf("first agent call %q, want %q", got, "new")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for NewSession")
	}
	<-a.newStarted

	// Change mode after takePendingOptions ran, while NewSession is still in flight.
	u.submit("/mode auto")
	if len(u.pendingOptions) != 1 {
		t.Fatalf("expected 1 pending option while creating session, got %d", len(u.pendingOptions))
	}

	close(a.newRelease)

	seen := map[string]bool{}
	for !seen["set s1 mode=auto"] || !seen["prompt s1"] {
		select {
		case got := <-a.calls:
			seen[got] = true
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for set and prompt calls; saw %v", seen)
		}
	}
	// Drain posted callback from SetSessionConfigOption so u.options updates.
	for u.modeOption().CurrentValue != "auto" {
		select {
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatalf("mode option stayed %q, want %q", u.modeOption().CurrentValue, "auto")
		}
	}
}

// TestCurrentModeUpdateAndCaseInsensitiveModeCommand checks that
// CurrentModeUpdate syncs u.modeOption() without mutating the prior struct, and
// that /mode matches values case-insensitively and by display name.
func TestCurrentModeUpdateAndCaseInsensitiveModeCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &optionsAgent{calls: make(chan string, 8), setOptions: modeConfigOptions("auto")}
	u := newTestAgentUI(t, ctx, a)
	u.session = "s1"
	u.options = modeConfigOptions("default")
	orig := u.modeOption()

	u.applyUpdate(acp.SessionNotification{
		SessionId: "s1",
		Update: acp.SessionUpdate{
			CurrentModeUpdate: &acp.SessionCurrentModeUpdate{CurrentModeId: "auto"},
		},
	})
	if u.modeID != "auto" || u.modeOption().CurrentValue != "auto" {
		t.Fatalf("CurrentModeUpdate: modeID=%q current=%q", u.modeID, u.modeOption().CurrentValue)
	}
	if orig.CurrentValue != "default" {
		t.Fatalf("CurrentModeUpdate mutated original option struct in place: %q", orig.CurrentValue)
	}

	// Unknown mode ID updates u.modeID without corrupting u.modeOption().
	u.applyUpdate(acp.SessionNotification{
		SessionId: "s1",
		Update: acp.SessionUpdate{
			CurrentModeUpdate: &acp.SessionCurrentModeUpdate{CurrentModeId: "unknown"},
		},
	})
	if u.modeID != "unknown" || u.modeOption().CurrentValue != "auto" {
		t.Fatalf("unknown CurrentModeUpdate: modeID=%q current=%q", u.modeID, u.modeOption().CurrentValue)
	}

	for _, tc := range []struct {
		cmd  string
		want string
	}{
		{"/mode Auto", "set s1 mode=auto"},
		{"/mode Auto Approve", "set s1 mode=auto"},
		{"/mode Default", "set s1 mode=default"},
		{"/mode custom", "set s1 mode=custom"},
	} {
		u.localCommand(tc.cmd)
		select {
		case got := <-a.calls:
			if got != tc.want {
				t.Fatalf("%s -> %q, want %q", tc.cmd, got, tc.want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", tc.cmd)
		}
	}
}

// TestSupersededLoadIgnored verifies a slow LoadSession that finishes after
// the UI switched to a newer session does not overwrite options or mode.
func TestSupersededLoadIgnored(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &slowLoadAgent{started: make(chan struct{}), release: make(chan struct{})}
	cp, ap := net.Pipe()
	t.Cleanup(func() { _ = cp.Close(); _ = ap.Close() })
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	u := &UI{funcs: make(chan func(*UI), 8), focused: true, ctx: ctx, sc: sc}
	u.conn = acp.NewClientSideConnection(&client{ui: u}, cp, cp, nil)
	go func() { _ = acp.NewAgentSideConnection(a, ap, ap, nil).Serve(ctx) }()
	go func() { _ = u.conn.Serve(ctx) }()

	done := make(chan bool, 1)
	go func() { done <- u.loadSession("old") }()
	// Apply the initial resetSession("old") posted by loadSession.
	(<-u.funcs)(u)
	<-a.started

	// Switch to a newer session before "old" finishes loading.
	u.resetSession("new")
	u.modeID = "auto"
	close(a.release)
	<-done
	(<-u.funcs)(u)

	if u.session != "new" || u.modeID != "auto" || len(u.options) != 0 {
		t.Fatalf("superseded load clobbered newer session: session=%q mode=%q opts=%d", u.session, u.modeID, len(u.options))
	}
}

type slowLoadAgent struct {
	acp.Agent
	started chan struct{}
	release chan struct{}
}

func (a *slowLoadAgent) LoadSession(context.Context, acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	close(a.started)
	<-a.release
	return acp.LoadSessionResponse{
		Modes:         &acp.SessionModeState{CurrentModeId: "stale"},
		ConfigOptions: []acp.SessionConfigOption{{Boolean: &acp.SessionConfigOptionBoolean{Id: "stale"}}},
	}, nil
}
