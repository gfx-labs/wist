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
	u.newSessionTurn("hi", "hi")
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
