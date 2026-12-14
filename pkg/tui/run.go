// Package tui is the wist terminal user interface: it speaks ACP to the
// wist daemon, which runs the agent, and drives the transcript, input,
// panels and overlays.
package tui

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/gfx-labs/wist/pkg/daemon"
)

// Options holds the command line settings for one wist session.
type Options struct {
	Profile agent.Profile // agent profile this window uses
	Socket  string        // daemon socket
	SSH     string        // SSH destination instead of a local socket
	Cwd     string        // session working directory
	CwdSet  bool          // Cwd was given on the command line
	Resume  string        // session to load instead of starting one: id, title or part of a title
	Title   string        // title for the window's first session
	Prompt  string        // prompt sent as soon as the window is ready
	Btw     bool          // Prompt is a side question asked in a forked session (--resume)
	NoMouse bool          // leave the mouse to the terminal
	Theme   string        // theme preset overriding the config
	Model   string        // model for the window's first session
}

// DaemonArgs are the wist arguments that start a daemon on socket.
func DaemonArgs(socket string) []string {
	return []string{"daemon", "--socket", socket}
}

func remoteCwd(home, cwd string) string {
	switch {
	case cwd == "" || cwd == "~":
		return home
	case path.IsAbs(cwd):
		return cwd
	default:
		return path.Join(home, strings.TrimPrefix(cwd, "~/"))
	}
}

func (o *Options) dial(ctx context.Context) (io.ReadWriteCloser, error) {
	if o.SSH != "" {
		conn, home, err := daemon.DialSSH(ctx, o.SSH)
		if err != nil {
			return nil, fmt.Errorf("connect to daemon on %q: %w", o.SSH, err)
		}
		// Resolving the default must not pin --resume to the remote home.
		o.Cwd = remoteCwd(home, o.Cwd)
		return conn, nil
	}
	self, err := selfExecutable()
	if err != nil {
		return nil, err
	}
	conn, _, err := daemon.Dial(ctx, o.Socket, append([]string{self}, DaemonArgs(o.Socket)...))
	if err != nil {
		return nil, fmt.Errorf("connect to daemon %s: %w", o.Socket, err)
	}
	return conn, nil
}

// Run connects to the daemon locally or over SSH and runs the terminal UI
// until the user quits.
func Run(o Options, cfg config.Config) error {
	if cfg.Images != "" && os.Getenv("WIST_IMAGES") == "" {
		_ = os.Setenv("WIST_IMAGES", cfg.Images) // termimg.Detect reads it
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := o.dial(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	ui, err := newUI(o, cfg)
	if err != nil {
		return err
	}
	ui.ctx = ctx
	ui.conn = startConn(ctx, conn, ui)
	ui.reload = func(sid acp.SessionId) {
		go func() {
			_, err := ui.conn.SendExtensionRequest(ctx, daemon.MethodReload, map[string]any{})
			if err != nil {
				ui.post(func(u *UI) {
					u.reloading = false
					u.errorf("reload: %v", err)
				})
				return
			}
			ui.loadSession(sid)
			ui.post(func(u *UI) { u.reloading = false })
		}()
	}
	go ui.connect(ctx, acp.SessionId(o.Resume), o.Prompt, o.Btw)

	runErr := ui.loop()
	cancel()
	if ui.restart && runErr == nil {
		runErr = ui.reexec()
	}
	if ui.lastSession != "" {
		fmt.Printf("session %s\n", ui.lastSession)
		if ui.init.AgentCapabilities.LoadSession {
			fmt.Printf("resume with: %s\n", shellJoin(append([]string{"wist"}, ui.childArgs("--resume", ui.lastSession)...)))
		}
	}
	return runErr
}

// startConn serves ACP on the daemon connection until ctx ends.
func startConn(ctx context.Context, c io.ReadWriteCloser, ui *UI) *acp.ClientSideConnection {
	conn := acp.NewClientSideConnection(&client{ui: ui}, c, c, nil)
	_ = conn.RegisterExtensionNotification(daemon.MethodSessionChanged, func(_ context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
		var s daemon.StoredSession
		if json.Unmarshal(params, &s) == nil {
			ui.post(func(u *UI) { u.sessionChanged(s) })
		}
		return nil, nil
	})
	go func() {
		err := conn.Serve(ctx)
		ui.post(func(u *UI) {
			if ctx.Err() == nil {
				if host := u.opts.SSH; host != "" {
					u.errorf(
						"SSH connection to %s closed: %v (find sessions with wist sessions --ssh %s)",
						host,
						errOrEOF(err),
						shellQuote(host),
					)
				} else {
					u.errorf("connection to the wist daemon closed: %v (see %s)", errOrEOF(err), daemon.LogPath())
				}
				u.busy = false
			}
		})
	}()
	return conn
}

func errOrEOF(err error) error {
	if err == nil {
		return io.EOF
	}
	return err
}
