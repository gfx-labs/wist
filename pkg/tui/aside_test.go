package tui

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	acp "github.com/gfx-labs/go-acp"
)

func TestAskAside(t *testing.T) {
	for _, tc := range []struct {
		name, forkCapability string
		wantRaw              bool
	}{
		{name: "supported", forkCapability: `{"_meta":{"towa":{"fork":{"prompt":true}}}}`, wantRaw: true},
		{name: "absent", forkCapability: `{}`},
		{name: "no fork capability", forkCapability: `null`},
		{name: "false", forkCapability: `{"_meta":{"towa":{"fork":{"prompt":false,"readOnly":true}}}}`},
		{name: "wrong flag type", forkCapability: `{"_meta":{"towa":{"fork":{"prompt":"true"}}}}`},
		{name: "wrong namespace type", forkCapability: `{"_meta":{"towa":true}}`},
		{name: "wrong fork type", forkCapability: `{"_meta":{"towa":{"fork":true}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &asideAgent{prompts: make(chan acp.PromptRequest, 1)}
			if err := json.Unmarshal([]byte(tc.forkCapability), &a.fork); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			clientPipe, agentPipe := net.Pipe()
			t.Cleanup(func() {
				if err := clientPipe.Close(); err != nil {
					t.Error(err)
				}
				if err := agentPipe.Close(); err != nil {
					t.Error(err)
				}
			})
			u := &UI{funcs: make(chan func(*UI), 4), session: "fork", focused: true}
			u.conn = acp.NewClientSideConnection(&client{ui: u}, clientPipe, clientPipe, nil)
			server := acp.NewAgentSideConnection(a, agentPipe, agentPipe, nil)
			served := make(chan error, 2)
			go func() { served <- server.Serve(ctx) }()
			go func() { served <- u.conn.Serve(ctx) }()
			t.Cleanup(func() {
				for range 2 {
					if err := <-served; err != nil && !errors.Is(err, context.Canceled) {
						t.Errorf("serve ACP: %v", err)
					}
				}
			})

			u.connect(ctx, "", "", false)
			(<-u.funcs)(u)
			if !u.connected {
				t.Fatalf("initialize failed: %s", u.last().text)
			}
			const question = "why is the sky blue?\n"
			u.askAside(question)
			select {
			case req := <-a.prompts:
				if req.SessionId != u.session || len(req.Prompt) != 1 || req.Prompt[0].Text == nil {
					t.Errorf("expected one text prompt to the fork, got %#v", req)
					break
				}
				got := req.Prompt[0].Text.Text
				if !strings.HasSuffix(got, question) || (got == question) != tc.wantRaw {
					t.Errorf("prompt = %q, want raw question: %t", got, tc.wantRaw)
				}
			case <-ctx.Done():
				t.Fatalf("waiting for side question: %v", ctx.Err())
			}
			select {
			case complete := <-u.funcs:
				complete(u)
				if u.lastStop != string(acp.StopReasonEndTurn) {
					t.Fatalf("side question did not complete: %s", u.last().text)
				}
			case <-ctx.Done():
				t.Fatalf("waiting for side question to complete: %v", ctx.Err())
			}
		})
	}
}

type asideAgent struct {
	acp.Agent
	fork    *acp.SessionForkCapabilities
	prompts chan acp.PromptRequest
}

func (a *asideAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion:   acp.ProtocolVersionNumber,
		AgentCapabilities: acp.AgentCapabilities{SessionCapabilities: acp.SessionCapabilities{Fork: a.fork}},
	}, nil
}

func (a *asideAgent) Cancel(context.Context, acp.CancelNotification) error { return nil }

func (a *asideAgent) Prompt(_ context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	a.prompts <- req
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}
