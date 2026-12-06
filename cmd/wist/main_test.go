package main

import (
	"context"
	"io"
	"testing"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/urfave/cli/v3"
)

// TestProfileFlag checks every command takes --profile, falls back to
// the configured default, and rejects an unknown profile or stray agent
// arguments with a usage error.
func TestProfileFlag(t *testing.T) {
	cfg := config.Config{Profile: "agy", Profiles: map[string]agent.Profile{
		"towa": {Name: "towa", Command: []string{"towa"}},
		"agy":  {Name: "agy", Command: []string{"agy", "acp"}},
	}}
	for _, tc := range []struct {
		argv []string
		want string
	}{{nil, "agy"}, {[]string{"--profile=towa"}, "towa"}, {[]string{"-P", "towa"}, "towa"}} {
		cmd := rootCommand(cfg)
		var got agent.Profile
		cmd.Action = func(_ context.Context, cmd *cli.Command) (err error) {
			got, err = selectProfile(cmd, cfg)
			return err
		}
		if err := cmd.Run(t.Context(), append([]string{"wist"}, tc.argv...)); err != nil || got.Name != tc.want {
			t.Errorf("%q: got %q, %v", tc.argv, got.Name, err)
		}
	}
	for _, argv := range [][]string{
		{"wist", "--profile=gemini"},
		{"wist", "ask", "--profile=gemini", "hi"},
		{"wist", "sessions", "--profile=gemini"},
		{"wist", "daemon", "--profile=gemini"},
		{"wist", "--", "--models=x"},
		{"wist", "--agent=gemini"},
	} {
		cmd := rootCommand(cfg)
		cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
		err := cmd.Run(t.Context(), argv)
		if ec, ok := err.(cli.ExitCoder); !ok || ec.ExitCode() != 2 {
			t.Errorf("%q: want usage error, got %v", argv, err)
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
