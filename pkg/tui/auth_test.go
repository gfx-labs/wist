package tui

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	acp "github.com/gfx-labs/go-acp"
)

func TestSignedOutAgent(t *testing.T) {
	for _, tc := range []struct {
		name, agentName, guidance string
	}{
		{"rpc", "Fake agent", "/auth"},
		{"cli", "Antigravity ACP Server", "agy acp --login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			cp, ap := net.Pipe()
			served := make(chan error, 2)
			defer func() {
				cancel()
				if err := cp.Close(); err != nil {
					t.Error(err)
				}
				if err := ap.Close(); err != nil {
					t.Error(err)
				}
				for range 2 {
					if err := <-served; err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.ErrClosedPipe) {
						t.Error(err)
					}
				}
			}()
			a := &signedOutAgent{name: tc.agentName, methods: make(chan acp.AuthMethodId, 1)}
			u := &UI{funcs: make(chan func(*UI), 4), focused: true}
			u.conn = acp.NewClientSideConnection(&client{ui: u}, cp, cp, nil)
			server := acp.NewAgentSideConnection(a, ap, ap, nil)
			for _, serve := range []func(context.Context) error{server.Serve, u.conn.Serve} {
				go func() { served <- serve(ctx) }()
			}
			apply := func() {
				t.Helper()
				select {
				case f := <-u.funcs:
					f(u)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			u.connect(ctx, "", "", false)
			apply()
			u.newSessionTurn("hi", "hi")
			apply()
			if u.busy || u.session != "" || !strings.Contains(u.last().text, tc.guidance) {
				t.Fatalf("expected sign-in guidance and idle window, got %q (busy=%v)", u.last().text, u.busy)
			}
			for _, command := range []string{"/resume missing", "/rename name"} {
				u.localCommand(command)
				if !strings.Contains(u.last().text, "agent") || u.pendingTitle != "" {
					t.Fatalf("%s: expected unavailable notice, got %q", command, u.last().text)
				}
			}
			u.localCommand("/auth")
			if tc.name == "cli" {
				if u.picker != nil || !strings.Contains(u.last().text, tc.guidance) {
					t.Fatal("expected external login instructions without an RPC picker")
				}
				return
			}
			if u.picker == nil || len(u.picker.items) != 1 || u.picker.items[0].label != "Example login" {
				t.Fatal("expected the advertised RPC method in the picker")
			}
			u.picker.choose(u.picker.items[0])
			apply()
			select {
			case id := <-a.methods:
				if id != "example" || u.authenticating {
					t.Fatalf("authenticate used %q (still authenticating: %v)", id, u.authenticating)
				}
			default:
				t.Fatal("authenticate did not reach the agent")
			}
		})
	}
}

type signedOutAgent struct {
	acp.Agent
	name    string
	methods chan acp.AuthMethodId
}

func (a *signedOutAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: a.name, Version: "1"},
		AuthMethods:     []acp.AuthMethod{{Agent: &acp.AuthMethodAgent{Id: "example", Name: "Example login"}}},
	}, nil
}

func (a *signedOutAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	return acp.NewSessionResponse{}, acp.NewAuthRequired(nil)
}

func (a *signedOutAgent) Authenticate(_ context.Context, req acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	a.methods <- req.MethodId
	return acp.AuthenticateResponse{}, nil
}
