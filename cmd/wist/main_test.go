package main

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/urfave/cli/v3"
)

// TestRootArgs checks the root command keeps the old flag semantics:
// flags before --, everything after -- goes to the agent.
func TestRootArgs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cfg       config.Config
		cli, args []string
		bin, id   string
	}{
		{"towa defaults", config.Config{TowaArgs: []string{"--default"}}, nil, []string{"--default"}, "towa", ""},
		{"towa positional", config.Config{TowaArgs: []string{"--default"}}, []string{"--", "--models=x", "-v"}, []string{"--models=x", "-v"}, "towa", ""},
		{"local config", config.Config{AgentCommand: []string{"/opt/local/agy", "acp"}}, nil, []string{"acp"}, "/opt/local/agy", ""},
		{"local flags", config.Config{TowaSocket: "/tmp/not-used"}, []string{"--agent-command=agy", "--agent-arg=acp", "--agent-arg=--value=a,b c"}, []string{"acp", "--value=a,b c"}, "agy", ""},
		{"registry", config.Config{}, []string{"--agent=gemini", "--", "--example"}, []string{"--example"}, "towa", "gemini"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parse := func(argv []string) agent.Selection {
				t.Helper()
				cmd := rootCommand(tc.cfg)
				var sel agent.Selection
				cmd.Action = func(_ context.Context, cmd *cli.Command) (err error) {
					sel, err = selectAgent(cmd, tc.cfg, cmd.Args().Slice())
					return err
				}
				if err := cmd.Run(t.Context(), append([]string{"wist"}, argv...)); err != nil {
					t.Fatal(err)
				}
				return sel
			}
			sel := parse(tc.cli)
			flags, rest := sel.Flags()
			for _, s := range []agent.Selection{sel, parse(append(append(flags, "--"), rest...))} {
				o := s.ProcessOptions("", "")
				if o.Bin != tc.bin || o.Agent != tc.id || !slices.Equal(o.Args, tc.args) || o.Socket != "" || filepath.Base(o.Log) != s.Name()+".log" {
					t.Fatalf("wrong process options: %+v", o)
				}
			}
		})
	}
}

func TestAgentConflicts(t *testing.T) {
	for _, prefix := range [][]string{nil, {"daemon"}, {"ask"}, {"sessions"}} {
		for _, flags := range [][]string{
			{"--agent-command=agy", "--agent=gemini"},
			{"--agent-command=agy", "--towa-socket="},
			{"--agent=gemini", "--towa-args="},
			{"--agent-command="},
			{"--agent-arg=acp"},
		} {
			argv := append(append([]string{"wist"}, prefix...), flags...)
			err := rootCommand(config.Config{}).Run(t.Context(), argv)
			if ec, ok := err.(cli.ExitCoder); !ok || ec.ExitCode() != 2 {
				t.Errorf("%q: want usage error, got %v", argv, err)
			}
		}
	}
}

func TestUsageErrorExit2(t *testing.T) {
	cmd := rootCommand(config.Config{})
	cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
	err := cmd.Run(context.Background(), []string{"wist", "ask", "--bogus", "x"})
	ec, ok := err.(cli.ExitCoder)
	if !ok || ec.ExitCode() != 2 {
		t.Fatalf("err = %v", err)
	}
}
