package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/urfave/cli/v3"
)

// TestProfileFlag checks profile defaults and local validation. Only the
// remote daemon needs to know a profile named with --ssh.
func TestProfileFlag(t *testing.T) {
	t.Setenv("WIST_PROFILE", "")
	t.Setenv("WIST_SOCKET", "/local/daemon.sock")
	cfg := config.Config{Profile: "agy", Profiles: map[string]agent.Profile{
		"towa": {Name: "towa", Command: []string{"towa"}},
		"agy":  {Name: "agy", Command: []string{"agy", "acp"}},
	}}
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{want: "agy"},
		{argv: []string{"--profile=towa"}, want: "towa"},
		{argv: []string{"-P", "towa"}, want: "towa"},
		{argv: []string{"--ssh", "home"}, want: "agy"},
		{argv: []string{"--ssh", "home", "-P", "remote-only"}, want: "remote-only"},
	} {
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

func TestSSHUsage(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // Never run a real ssh client, even if validation regresses.
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{argv: []string{"wist", "--ssh="}, want: "--ssh"},
		{argv: []string{"wist", "sessions", "--ssh", ""}, want: "--ssh"},
		{argv: []string{"wist", "--ssh", "home", "--socket", "local"}, want: "--socket"},
		{argv: []string{"wist", "sessions", "--socket=local", "--ssh=home"}, want: "--socket"},
		{argv: []string{"wist", "--socket=local", "sessions", "--ssh=home"}, want: "--socket"},
		{argv: []string{"wist", "--ssh", "home", "ask", "hi"}, want: "--ssh"},
	} {
		cmd := rootCommand(config.Config{})
		cmd.Writer, cmd.ErrWriter = io.Discard, io.Discard
		err := cmd.Run(t.Context(), tc.argv)
		ec, ok := err.(cli.ExitCoder)
		if !ok || ec.ExitCode() != 2 {
			t.Errorf("%q: want usage error, got %v", tc.argv, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: unexpected error %q", tc.argv, err)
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
