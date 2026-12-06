package main

import (
	"fmt"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/ask"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/urfave/cli/v3"
)

func profileFlag() *cli.StringFlag {
	return &cli.StringFlag{
		Name: "profile", Aliases: []string{"P"}, Local: true, Sources: cli.EnvVars("WIST_PROFILE"),
		Usage: "agent profile from the config (built in: towa, agy; default: the config's profile, else towa)",
	}
}

// selectProfile looks up the --profile flag, or the configured default.
func selectProfile(cmd *cli.Command, cfg config.Config) (agent.Profile, error) {
	p, err := cfg.Lookup(cmd.String("profile"))
	if err != nil {
		return p, cli.Exit(fmt.Sprintf("%s: %v", cmd.FullName(), err), ask.ExitUsage)
	}
	return p, nil
}
