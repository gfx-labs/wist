// Package sessions lists an agent's stored sessions by asking the wist
// daemon over its unix socket. It is the connection behind `wist sessions`.
package sessions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/daemon"
)

// Options describes how to reach the daemon for a listing.
type Options struct {
	Socket  string   // daemon socket
	Daemon  []string // argv that starts the daemon when none listens
	Profile string   // profile whose sessions to list; "" is the daemon's default
	// Archived selects the archive state to report: "exclude" (also the
	// empty string), "include" or "only".
	Archived string
	// Progress receives setup lines, if set.
	Progress func(string)
}

// Session is one stored session.
type Session struct {
	ID        string `json:"session_id"`
	Title     string `json:"title,omitempty"`
	Cwd       string `json:"cwd"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Archived  bool   `json:"archived,omitempty"`
}

// List lists the daemon's agent's stored sessions of every working
// directory, most recently updated first. All pages are fetched. It
// connects to the daemon on o.Socket, starting it when nothing listens.
func List(ctx context.Context, o Options) ([]Session, error) {
	progress := o.Progress
	if progress == nil {
		progress = func(string) {}
	}
	progress("connecting to the daemon on " + o.Socket)
	nc, spawned, err := daemon.Dial(ctx, o.Socket, o.Daemon)
	if err != nil {
		return nil, fmt.Errorf("connect to the daemon: %w", err)
	}
	defer func() { _ = nc.Close() }()
	if spawned {
		progress("started the daemon")
	}
	connCtx, stop := context.WithCancel(context.Background())
	defer stop()
	conn := acp.NewClientSideConnection(client{}, nc, nc, nil)
	served := make(chan error, 1)
	go func() { served <- conn.Serve(connCtx) }()
	// call runs one request, giving up when ctx ends or the daemon goes.
	call := func(f func(context.Context) error) error {
		cctx, cancel := context.WithCancel(connCtx)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- f(cctx) }()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case err := <-served:
			return fmt.Errorf("connection to the daemon closed: %v", err)
		}
	}
	title := "wist"
	var init acp.InitializeResponse
	err = call(func(c context.Context) (err error) {
		init, err = conn.Initialize(c, acp.InitializeRequest{
			Meta:            map[string]any{daemon.ProfileMeta: o.Profile},
			ProtocolVersion: acp.ProtocolVersionNumber,
			ClientInfo:      &acp.Implementation{Name: "wist", Title: &title, Version: "0.1.0"},
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("initialize: %w (daemon log: %s)", err, daemon.LogPath())
	}
	caps := init.AgentCapabilities.SessionCapabilities
	if caps.List == nil {
		return nil, fmt.Errorf("this agent cannot list sessions")
	}
	req := acp.ListSessionsRequest{}
	switch o.Archived {
	case "", "exclude":
		if o.Archived != "" && caps.Archive != nil {
			req.Archived = new(acp.SessionArchiveFilterExclude)
		}
	case "include", "only":
		if caps.Archive == nil {
			return nil, fmt.Errorf("--archived: this agent cannot list archived sessions")
		}
		f := acp.SessionArchiveFilter(o.Archived)
		req.Archived = &f
	default:
		return nil, fmt.Errorf("--archived: %q is not exclude, include or only", o.Archived)
	}
	all, err := ListAll(ctx, func(_ context.Context, req acp.ListSessionsRequest) (resp acp.ListSessionsResponse, err error) {
		err = call(func(c context.Context) (err error) {
			resp, err = conn.ListSessions(c, req)
			return err
		})
		return resp, err
	}, req)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", agent.AuthError(err, init))
	}
	out := make([]Session, 0, len(all))
	for _, s := range all {
		out = append(out, Session{
			ID:        string(s.SessionId),
			Title:     deref(s.Title),
			Cwd:       s.Cwd,
			UpdatedAt: deref(s.UpdatedAt),
			Archived:  s.Archived != nil && *s.Archived,
		})
	}
	slices.SortStableFunc(out, newestFirst)
	return out, nil
}

// newestFirst orders sessions by update time and leaves the ones without a
// time last.
func newestFirst(a, b Session) int {
	at, aerr := time.Parse(time.RFC3339, a.UpdatedAt)
	bt, berr := time.Parse(time.RFC3339, b.UpdatedAt)
	switch {
	case aerr != nil && berr != nil:
		return strings.Compare(a.UpdatedAt, b.UpdatedAt)
	case aerr != nil:
		return 1
	case berr != nil:
		return -1
	}
	return bt.Compare(at)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// client answers the agent. Listing only reads, so nothing is advertised
// and a conforming agent asks for nothing else.
type client struct{}

var _ acp.Client = client{}

func (client) SessionUpdate(context.Context, acp.SessionNotification) error { return nil }

func (client) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound(acp.ClientMethodSessionRequestPermission)
}

// Elicitation, files and terminals are not advertised.

func (client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound(acp.ClientMethodElicitationCreate)
}

func (client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsReadTextFile)
}

func (client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound(acp.ClientMethodFsWriteTextFile)
}

func (client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalCreate)
}

func (client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalKill)
}

func (client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalOutput)
}

func (client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalRelease)
}

func (client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound(acp.ClientMethodTerminalWaitForExit)
}
