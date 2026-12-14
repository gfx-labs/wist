// Package sessions lists an agent's stored sessions by asking the wist
// daemon over its unix socket or SSH. It powers `wist sessions`.
package sessions

import (
	"context"
	"fmt"
	"io"
	"slices"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/daemon"
)

// Options describes how to reach the daemon for a listing.
type Options struct {
	SSH     string   // remote host; when set, Socket and Daemon are ignored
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

func (o Options) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	progress := o.Progress
	if progress == nil {
		progress = func(string) {}
	}
	if o.SSH != "" {
		progress("connecting to the daemon over SSH on " + o.SSH)
		conn, _, err := daemon.DialSSH(ctx, o.SSH)
		return conn, err
	}
	progress("connecting to the daemon on " + o.Socket)
	conn, spawned, err := daemon.Dial(ctx, o.Socket, o.Daemon)
	if spawned {
		progress("started the daemon")
	}
	return conn, err
}

// List lists the daemon's agent's stored sessions of every working
// directory, most recently updated first. All pages are fetched.
func List(ctx context.Context, o Options) ([]Session, error) {
	nc, err := o.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to the daemon: %w", err)
	}
	defer func() { _ = nc.Close() }()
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
		if o.SSH != "" {
			return nil, fmt.Errorf("initialize on %s: %w", o.SSH, err)
		}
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
	return CompareUpdatedAt(&a.UpdatedAt, &b.UpdatedAt)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// client answers the agent. Listing only reads, so nothing is advertised
// and a conforming agent asks for nothing else.
type client struct {
	agent.NopClient
}
