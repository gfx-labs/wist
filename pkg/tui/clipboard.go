package tui

import (
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/gfx-labs/wist/pkg/termimg"
)

const (
	// maxOSC52Bytes caps raw bytes sent over OSC 52 (~99 KB base64) so
	// terminals and tmux do not choke on huge copies; native clipboard
	// commands handle arbitrary sizes.
	maxOSC52Bytes = 74 * 1024

	nativeClipboardTimeout = 2 * time.Second
)

type clipEnv struct {
	goos           string
	waylandDisplay string
	display        string
	sshTTY         string
	sshConnection  string
}

func currentClipEnv() clipEnv {
	return clipEnv{
		goos:           runtime.GOOS,
		waylandDisplay: os.Getenv("WAYLAND_DISPLAY"),
		display:        os.Getenv("DISPLAY"),
		sshTTY:         os.Getenv("SSH_TTY"),
		sshConnection:  os.Getenv("SSH_CONNECTION"),
	}
}

// setClipboard copies text to the clipboard. On non-tty screens (such as
// SimulationScreen in tests) it delegates to tcell and avoids external
// commands. On a real tty it writes OSC 52 synchronously (bypassing tcell's
// XTermLike terminfo gate and handling tmux passthrough) and, for local
// sessions, also writes via a native clipboard command in the background.
func (u *UI) setClipboard(text string) {
	if u.sc == nil {
		return
	}
	tty, ok := u.sc.Tty()
	if !ok {
		u.sc.SetClipboard([]byte(text))
		return
	}
	if seq := osc52Seq(text, os.Getenv("TMUX") != ""); seq != "" {
		_, _ = io.WriteString(tty, seq)
	}
	env := currentClipEnv()
	if env.sshTTY != "" || env.sshConnection != "" {
		return
	}
	go func() {
		writeNativeClipboard(nativeClipboardCmds(env, exec.LookPath), text)
	}()
}

// osc52Seq builds the OSC 52 escape sequence for text, or "" when text
// exceeds maxOSC52Bytes. Inside tmux both the raw sequence (for
// set-clipboard on) and the DCS-wrapped passthrough sequence (for
// allow-passthrough on) are emitted.
func osc52Seq(text string, inTmux bool) string {
	if len(text) > maxOSC52Bytes {
		return ""
	}
	raw := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x1b\\"
	if !inTmux {
		return raw
	}
	return raw + termimg.TmuxWrap(raw)
}

// nativeClipboardCmds returns the ordered list of native clipboard commands
// to try for env, or nil when running over SSH or no tool is available.
// look stands in for exec.LookPath.
func nativeClipboardCmds(env clipEnv, look func(string) (string, error)) [][]string {
	if env.sshTTY != "" || env.sshConnection != "" {
		return nil
	}
	if env.goos == "darwin" {
		if _, err := look("pbcopy"); err == nil {
			return [][]string{{"pbcopy"}}
		}
		return nil
	}
	var cmds [][]string
	if env.waylandDisplay != "" {
		if _, err := look("wl-copy"); err == nil {
			cmds = append(cmds, []string{"wl-copy"})
		}
	}
	if env.display != "" {
		if _, err := look("xclip"); err == nil {
			cmds = append(cmds, []string{"xclip", "-selection", "clipboard"})
		}
		if _, err := look("xsel"); err == nil {
			cmds = append(cmds, []string{"xsel", "--clipboard", "--input"})
		}
	}
	return cmds
}

func writeNativeClipboard(cmds [][]string, text string) {
	for _, argv := range cmds {
		if runClipboardCmd(argv, text) == nil {
			return
		}
	}
}

func runClipboardCmd(argv []string, text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), nativeClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(text)
	// Leave Stdout and Stderr nil (os.DevNull) so wl-copy/xclip's forked
	// clipboard server does not hold pipes open and hang cmd.Run.
	cmd.Stdout = nil
	cmd.Stderr = nil
	return cmd.Run()
}
