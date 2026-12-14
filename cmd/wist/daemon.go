package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/ask"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/gfx-labs/wist/pkg/tui"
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
	// SocketPath already reads WIST_SOCKET. Keep IsSet for explicit --socket.
	return &cli.StringFlag{
		Name: "socket", Value: daemon.SocketPath(), Destination: dest,
		Usage: "unix socket of the wist daemon ($WIST_SOCKET)",
	}
}

func sshFlag(dest *string) *cli.StringFlag {
	return &cli.StringFlag{
		Name: "ssh", Local: true, Destination: dest,
		Usage: "connect to the wist daemon on `host` over SSH instead of a local socket",
		Action: func(_ context.Context, cmd *cli.Command, host string) error {
			if strings.TrimSpace(host) == "" {
				return cli.Exit(cmd.FullName()+": --ssh requires a host", ask.ExitUsage)
			}
			if cmd.IsSet("socket") || cmd.Root().IsSet("socket") {
				return cli.Exit(cmd.FullName()+": --ssh and --socket cannot be used together", ask.ExitUsage)
			}
			// A root flag before a subcommand would otherwise be silently ignored.
			if cmd == cmd.Root() && cmd.Args().Present() {
				return cli.Exit("wist: use --ssh with wist or after wist sessions", ask.ExitUsage)
			}
			return nil
		},
	}
}

func daemonSpawn(socket string) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate executable: %w", err)
	}
	return append([]string{self}, tui.DaemonArgs(socket)...), nil
}

func proxyCommand() *cli.Command {
	return &cli.Command{
		Name:         "proxy",
		Usage:        "connect stdin and stdout to the daemon for wist --ssh, starting it if needed",
		OnUsageError: usageError,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Present() {
				return cli.Exit("wist daemon proxy: unexpected arguments", ask.ExitUsage)
			}
			socket := cmd.String("socket")
			spawn, err := daemonSpawn(socket)
			if err != nil {
				return cli.Exit("wist daemon proxy: "+err.Error(), ask.ExitFailure)
			}
			if err := daemon.Proxy(ctx, socket, spawn); err != nil {
				return cli.Exit("wist daemon proxy: "+err.Error(), ask.ExitFailure)
			}
			return nil
		},
	}
}

func daemonCommand(cfg config.Config) *cli.Command {
	var socket string
	return &cli.Command{
		Name:                      "daemon",
		Usage:                     "run the daemon that holds the agent and serves wist windows",
		UsageText:                 "wist daemon [flags]\nwist daemon stop\nwist daemon proxy [--socket path]",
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
		}, proxyCommand()},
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
