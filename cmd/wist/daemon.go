package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"syscall"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/ask"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/urfave/cli/v3"
)

// daemonHelp is the long description of `wist daemon`.
const daemonHelp = `Run the wist daemon in the foreground. wist windows start it on demand,
so running it by hand is only needed to watch its log.

The daemon runs one agent process per profile its clients use (see
wist profiles) and serves ACP on a unix socket. A client names its
profile in initialize; every session stays with the profile that
created it. Profiles are read from the config each time an agent starts,
so /reload-agent applies a changed profile. Every
wist window (and any other ACP client, such as a web UI) connects to it:
turns keep running after a window closes, several windows can drive one
session, and every session's updates are kept in SQLite for replay and
full text search. The socket is --socket, else $WIST_SOCKET, else
$XDG_RUNTIME_DIR/wist/daemon.sock.`

func socketFlag(dest *string) *cli.StringFlag {
	return &cli.StringFlag{
		Name: "socket", Value: daemon.SocketPath(), Destination: dest,
		Sources: cli.EnvVars(daemon.SocketEnv),
		Usage:   "unix socket of the wist daemon",
	}
}

func daemonCommand(cfg config.Config) *cli.Command {
	var socket string
	return &cli.Command{
		Name:                      "daemon",
		Usage:                     "run the daemon that holds the agent and serves wist windows",
		UsageText:                 "wist daemon [flags]\nwist daemon stop",
		Description:               daemonHelp,
		OnUsageError:              usageError,
		DisableSliceFlagSeparator: true,
		Flags: []cli.Flag{
			socketFlag(&socket),
			&cli.StringFlag{Name: "profile", Aliases: []string{"P"}, Local: true, Usage: "default profile for clients that name none"},
		},
		Commands: []*cli.Command{{
			Name:  "stop",
			Usage: "stop the running daemon and its agent, unless a turn is running or waiting",
			Flags: []cli.Flag{
				socketFlag(&socket),
				&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "stop even while turns are running or waiting"},
			},
			Action: func(ctx context.Context, cmd *cli.Command) error {
				if err := stopDaemon(ctx, socket, cmd.Bool("force")); err != nil {
					if re, ok := errors.AsType[*acp.RequestError](err); ok {
						return cli.Exit("wist daemon stop: "+re.Message+" (use --force to stop anyway)", 1)
					}
					return cli.Exit("wist daemon stop: "+err.Error(), 1)
				}
				return nil
			},
		}},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			def := cmd.String("profile")
			if _, err := cfg.Lookup(def); err != nil {
				return cli.Exit("wist daemon: "+err.Error(), ask.ExitUsage)
			}
			ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			err := daemon.Run(ctx, daemon.Options{
				// Reread the config so a profile edited since the daemon
				// started applies when its agent starts or reloads.
				Profile: func(name string) (agent.Profile, error) {
					if name == "" {
						name = def
					}
					return config.Load().Lookup(name)
				},
				Profiles: func() []string { return slices.Sorted(maps.Keys(config.Load().Profiles)) },
				Socket:   socket,
				DB:       daemon.DBPath(),
				Logger:   slog.New(slog.NewTextHandler(os.Stderr, nil)),
			})
			if err != nil {
				return cli.Exit("wist daemon: "+err.Error(), 1)
			}
			return nil
		},
	}
}

func stopDaemon(ctx context.Context, socket string, force bool) error {
	_, err := daemon.Request(ctx, socket, daemon.MethodShutdown, daemon.ShutdownRequest{Force: force})
	return err
}
