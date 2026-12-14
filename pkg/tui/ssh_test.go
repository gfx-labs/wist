package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/gfx-labs/go-acp"
)

func TestSSHCwdAndResume(t *testing.T) {
	bin := t.TempDir()
	const ssh = `#!/bin/sh
echo 'wist-proxy/1 "/remote/home"'
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(ssh), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, tc := range []struct {
		cwd, initial, resumed string
	}{
		{initial: "/remote/home", resumed: "/saved/project"},
		{cwd: "~", initial: "/remote/home", resumed: "/remote/home"},
		{cwd: "~/repo", initial: "/remote/home/repo", resumed: "/remote/home/repo"},
		{cwd: "src/../repo", initial: "/remote/home/repo", resumed: "/remote/home/repo"},
		{cwd: "/srv/repo", initial: "/srv/repo", resumed: "/srv/repo"},
	} {
		t.Run("cwd="+tc.cwd, func(t *testing.T) {
			o := Options{SSH: "home", Cwd: tc.cwd, CwdSet: tc.cwd != ""}
			stream, err := o.dial(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if o.Cwd != tc.initial {
				t.Fatalf("initial cwd = %q, want %q", o.Cwd, tc.initial)
			}

			a := &pickerTestAgent{upstreamSessions: []acp.SessionInfo{{SessionId: "saved", Cwd: "/saved/project"}}}
			u, _ := newPickerTestUI(t, o.Cwd, a)
			u.opts = o
			go u.resumeRef("saved", u.init)
			waitUntil(
				t,
				u,
				func() bool { return u.session == "saved" && u.last() != nil },
				"resume saved",
			)
			if u.opts.Cwd != tc.resumed {
				t.Errorf("resumed cwd = %q, want %q", u.opts.Cwd, tc.resumed)
			}
		})
	}
}

func TestSSHResumeRemoteProfile(t *testing.T) {
	t.Setenv("TMUX", "")
	u := &UI{opts: Options{SSH: "user@home", Socket: "/local.sock"}}
	u.resumeInProfile("remote-only", acp.SessionInfo{SessionId: "s1", Cwd: "/repo dir"})
	hint := u.last().text
	for _, want := range []string{"--ssh user@home", "--cwd '/repo dir'", "--profile remote-only", "--resume s1"} {
		if !strings.Contains(hint, want) {
			t.Errorf("resume hint %q missing %q", hint, want)
		}
	}
	if strings.Contains(hint, "--socket") {
		t.Errorf("resume hint included local socket: %q", hint)
	}
}

func TestSSHPathsStayText(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "photo.png"), tinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes"), []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := &UI{opts: Options{SSH: "home", Cwd: dir}, imagesOK: true}
	u.pasteBuf.WriteString("photo.png")
	u.finishPaste()
	if u.ed.Text() != "photo.png" || len(u.images) != 0 {
		t.Fatal("pasted remote path should remain text")
	}
	const prompt = "inspect @photo.png and @notes"
	blocks := u.promptBlocks(prompt)
	onlyText := len(blocks) == 1 && blocks[0].Text != nil
	if !onlyText || blocks[0].Text.Text != prompt {
		t.Fatalf("expected only prompt text, got %+v", blocks)
	}
}
