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
	calls chan string
}

func (a *optionsAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.calls <- "new"
	return acp.NewSessionResponse{SessionId: "s1"}, nil
}

func (a *optionsAgent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	a.calls <- "set " + string(p.ValueId.SessionId) + " " + string(p.ValueId.ConfigId) + "=" + string(p.ValueId.Value)
	return acp.SetSessionConfigOptionResponse{ConfigOptions: []acp.SessionConfigOption{}}, nil
}

func (a *optionsAgent) Prompt(_ context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	a.calls <- "prompt " + string(p.SessionId)
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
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
