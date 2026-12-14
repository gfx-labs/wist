// Command wist is an interactive terminal client for ACP agents.
package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gfx-labs/wist/pkg/ask"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/gfx-labs/wist/pkg/tui"
	"github.com/urfave/cli/v3"
)

// usageError marks a command line mistake (exit status 2).
func usageError(_ context.Context, cmd *cli.Command, err error, _ bool) error {
	fmt.Fprintf(os.Stderr, "%s: %v\n\n", cmd.FullName(), err)
	_ = cli.ShowSubcommandHelp(cmd)
	return cli.Exit("", ask.ExitUsage)
}

func rootCommand(cfg config.Config) *cli.Command {
	var o tui.Options
	return &cli.Command{
		Name:  "wist",
		Usage: "interactive terminal client for ACP agents (towa by default)",
		UsageText: "wist [flags]\nwist ask [flags] [--] <prompt...>\nwist sessions [flags]\n" +
			"wist profiles\nwist daemon [flags]\nwist daemon stop\nwist daemon proxy",
		Description:     "config: " + config.Path(),
		HideHelpCommand: true,
		// main reports errors and picks the exit status.
		ExitErrHandler:            func(context.Context, *cli.Command, error) {},
		OnUsageError:              usageError,
		DisableSliceFlagSeparator: true,
		Flags: []cli.Flag{
			profileFlag(),
			&cli.StringFlag{
				Name: "cwd", Local: true, Destination: &o.Cwd,
				Usage: "session directory (default: current directory, or remote home with --ssh)",
			},
			&cli.StringFlag{Name: "resume", Local: true, Destination: &o.Resume, Usage: "load the session with this id, title or part of a title instead of starting a new one"},
			&cli.StringFlag{Name: "title", Local: true, Destination: &o.Title, Usage: "title the session this window starts or resumes"},
			&cli.StringFlag{Name: "p", Local: true, Destination: &o.Prompt, Usage: "send this prompt as soon as the window is ready, starting the session"},
			&cli.StringFlag{Name: "model", Local: true, Destination: &o.Model, Usage: "model for the session this window starts (value or name of the agent's model option)"},
			&cli.BoolFlag{Name: "btw", Local: true, Destination: &o.Btw, Usage: "with --resume and -p, ask a side question in a forked session"},
			&cli.StringFlag{Name: "theme", Local: true, Destination: &o.Theme, Usage: "color theme preset (e.g. dark, terminal, xresources)"},
			&cli.BoolFlag{Name: "no-mouse", Local: true, Destination: &o.NoMouse, Usage: "do not capture the mouse (keeps the terminal's own selection)"},
			sshFlag(&o.SSH),
			socketFlag(&o.Socket),
		},
		Commands: []*cli.Command{askCommand(cfg), sessionsCommand(cfg), profilesCommand(cfg), daemonCommand(cfg)},
		Action: func(_ context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() > 0 {
				return cli.Exit(fmt.Sprintf("wist: unexpected arguments %q (agent arguments go in a profile's command)", cmd.Args().Slice()), ask.ExitUsage)
			}
			p, err := selectProfile(cmd, cfg)
			if err != nil {
				return err
			}
			o.Profile = p
			o.CwdSet = cmd.IsSet("cwd")
			if o.SSH == "" {
				o.Cwd, err = filepath.Abs(o.Cwd)
				if err != nil {
					return cli.Exit("wist: working directory: "+err.Error(), 1)
				}
			}
			if err := tui.Run(o, cfg); err != nil {
				return cli.Exit("wist: "+err.Error(), 1)
			}
			return nil
		},
	}
}

func profilesCommand(cfg config.Config) *cli.Command {
	return &cli.Command{
		Name:  "profiles",
		Usage: "list the agent profiles",
		Action: func(context.Context, *cli.Command) error {
			def, _ := cfg.Lookup("")
			for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
				p := cfg.Profiles[name]
				mark := " "
				if name == def.Name {
					mark = "*"
				}
				line := fmt.Sprintf("%s %-8s %s", mark, name, strings.Join(p.Command, " "))
				if p.TowaSocket != "" {
					line += "  (towa daemon " + p.TowaSocket + ")"
				}
				fmt.Println(line)
			}
			return nil
		},
	}
}

func main() {
	cfg := config.Load()
	if err := rootCommand(cfg).Run(context.Background(), os.Args); err != nil {
		if ec, ok := err.(cli.ExitCoder); ok {
			if msg := err.Error(); msg != "" {
				fmt.Fprintln(os.Stderr, msg)
			}
			os.Exit(ec.ExitCode())
		}
		// Flag errors surfaced outside OnUsageError.
		fmt.Fprintln(os.Stderr, "wist:", err)
		os.Exit(ask.ExitUsage)
	}
}
