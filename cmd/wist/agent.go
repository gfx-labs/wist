package main

import (
	"fmt"
	"strings"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/ask"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/urfave/cli/v3"
)

func agentFlags(other ...cli.Flag) []cli.Flag {
	return append(other,
		&cli.StringFlag{Name: "agent", Local: true, Usage: "run an ACP registry agent (see: wist agents), or towa"},
		&cli.StringFlag{Name: "agent-command", Local: true, Usage: "run a local ACP executable over stdio (e.g. agy)"},
		&cli.StringSliceFlag{Name: "agent-arg", Local: true, Usage: "argument for the local ACP command (repeatable, e.g. --agent-arg=acp)"},
		&cli.StringFlag{Name: "towa", Local: true, Usage: "path of the towa binary"},
		&cli.StringFlag{Name: "towa-args", Local: true, Usage: "extra arguments for towa, split on spaces"},
		&cli.StringFlag{Name: "towa-socket", Local: true, Usage: "connect to a towa daemon on this unix socket, starting it if absent"},
	)
}

func selectAgent(cmd *cli.Command, cfg config.Config, rest []string) (agent.Selection, error) {
	flags := agent.Choice{
		Registry: cmd.String("agent"), RegistrySet: cmd.IsSet("agent"),
		Towa: cmd.String("towa"), TowaSet: cmd.IsSet("towa"),
		TowaSocket: cmd.String("towa-socket"), SocketSet: cmd.IsSet("towa-socket"),
		LocalArgs: cmd.StringSlice("agent-arg"), Extra: rest,
	}
	if cmd.IsSet("agent-command") {
		flags.Command = []string{cmd.String("agent-command")}
	}
	if cmd.IsSet("towa-args") {
		flags.TowaArgs = append([]string{}, strings.Fields(cmd.String("towa-args"))...)
	}
	sel, err := agent.Select(agent.Choice{Registry: cfg.Agent, Towa: cfg.Towa, TowaSocket: cfg.TowaSocket, TowaArgs: cfg.TowaArgs, Command: cfg.AgentCommand}, flags)
	if err != nil {
		return sel, cli.Exit(fmt.Sprintf("%s: %v", cmd.FullName(), err), ask.ExitUsage)
	}
	return sel, nil
}
