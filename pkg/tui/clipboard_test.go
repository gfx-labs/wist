package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/gfx-labs/wist/pkg/render"
)

func TestOSC52Seq(t *testing.T) {
	const (
		input   = "hello world"
		wantRaw = "\x1b]52;c;aGVsbG8gd29ybGQ=\x1b\\"
		wantDCS = "\x1bPtmux;\x1b\x1b]52;c;aGVsbG8gd29ybGQ=\x1b\x1b\\\x1b\\"
	)

	if got := osc52Seq(input, false); got != wantRaw {
		t.Fatalf("plain osc52Seq = %q, want %q", got, wantRaw)
	}
	if got := osc52Seq(input, true); got != wantRaw+wantDCS {
		t.Fatalf("tmux osc52Seq = %q, want %q", got, wantRaw+wantDCS)
	}

	atLimit := strings.Repeat("a", maxOSC52Bytes)
	if got := osc52Seq(atLimit, false); got == "" {
		t.Fatal("payload at maxOSC52Bytes should emit OSC 52")
	}

	overLimit := strings.Repeat("a", maxOSC52Bytes+1)
	if got := osc52Seq(overLimit, false); got != "" {
		t.Fatalf("oversized plain payload emitted %d bytes, want empty", len(got))
	}
	if got := osc52Seq(overLimit, true); got != "" {
		t.Fatalf("oversized tmux payload emitted %d bytes, want empty", len(got))
	}
}

func TestNativeClipboardCmds(t *testing.T) {
	fakeLook := func(avail ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(avail, name) {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}

	tests := []struct {
		name  string
		env   clipEnv
		avail []string
		want  [][]string
	}{
		{
			name:  "darwin pbcopy",
			env:   clipEnv{goos: "darwin"},
			avail: []string{"pbcopy"},
			want:  [][]string{{"pbcopy"}},
		},
		{
			name:  "darwin without pbcopy",
			env:   clipEnv{goos: "darwin"},
			avail: nil,
			want:  nil,
		},
		{
			name:  "wayland wl-copy",
			env:   clipEnv{goos: "linux", waylandDisplay: "wayland-0"},
			avail: []string{"wl-copy"},
			want:  [][]string{{"wl-copy"}},
		},
		{
			name:  "x11 xclip",
			env:   clipEnv{goos: "linux", display: ":0"},
			avail: []string{"xclip"},
			want:  [][]string{{"xclip", "-selection", "clipboard"}},
		},
		{
			name:  "x11 xsel fallback",
			env:   clipEnv{goos: "linux", display: ":0"},
			avail: []string{"xsel"},
			want:  [][]string{{"xsel", "--clipboard", "--input"}},
		},
		{
			name:  "x11 prefers xclip then xsel",
			env:   clipEnv{goos: "linux", display: ":0"},
			avail: []string{"xclip", "xsel"},
			want: [][]string{
				{"xclip", "-selection", "clipboard"},
				{"xsel", "--clipboard", "--input"},
			},
		},
		{
			name:  "wayland before x11",
			env:   clipEnv{goos: "linux", waylandDisplay: "wayland-0", display: ":0"},
			avail: []string{"wl-copy", "xclip", "xsel"},
			want: [][]string{
				{"wl-copy"},
				{"xclip", "-selection", "clipboard"},
				{"xsel", "--clipboard", "--input"},
			},
		},
		{
			name: "ssh_tty suppresses native clipboard",
			env: clipEnv{
				goos:           "linux",
				waylandDisplay: "wayland-0",
				display:        ":0",
				sshTTY:         "/dev/pts/1",
			},
			avail: []string{"wl-copy", "xclip"},
			want:  nil,
		},
		{
			name: "ssh_connection suppresses native clipboard on darwin",
			env: clipEnv{
				goos:          "darwin",
				sshConnection: "10.0.0.1 12345 10.0.0.2 22",
			},
			avail: []string{"pbcopy"},
			want:  nil,
		},
		{
			name:  "linux without display",
			env:   clipEnv{goos: "linux"},
			avail: []string{"wl-copy", "xclip", "xsel"},
			want:  nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := nativeClipboardCmds(tc.env, fakeLook(tc.avail...))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if !slices.Equal(got[i], tc.want[i]) {
					t.Fatalf("cmd[%d] = %v, want %v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestSetClipboardSimulationScreen(t *testing.T) {
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatalf("init screen: %v", err)
	}
	defer sc.Fini()

	u := &UI{sc: sc}
	u.setClipboard("copied from wist")
	if got := string(sc.GetClipboardData()); got != "copied from wist" {
		t.Fatalf("SimulationScreen clipboard = %q, want %q", got, "copied from wist")
	}

	// Nil screen must be a safe no-op.
	(&UI{}).setClipboard("ignored")
}

func TestSelectionHighlightTerminalTheme(t *testing.T) {
	t.Cleanup(func() { render.ApplyTheme("dark", nil) })

	tests := []struct {
		name        string
		preset      string
		overrides   map[string]string
		wantReverse bool
	}{
		{
			name:        "terminal preset uses reverse video",
			preset:      "terminal",
			wantReverse: true,
		},
		{
			name:        "default sel_bg override uses reverse video",
			preset:      "dark",
			overrides:   map[string]string{"sel_bg": "default"},
			wantReverse: true,
		},
		{
			name:        "dark preset uses selection background",
			preset:      "dark",
			wantReverse: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			render.ApplyTheme(tc.preset, tc.overrides)

			sc := tcell.NewSimulationScreen("")
			if err := sc.Init(); err != nil {
				t.Fatalf("init screen: %v", err)
			}
			defer sc.Fini()
			sc.SetSize(20, 5)
			render.DrawStr(sc, 0, 0, 20, "hello world", render.StBase)

			u := &UI{
				sc: sc,
				rs: renderState{
					view: viewGeom{x: 0, w: 20, top: 0, bottom: 4, start: 0, end: 1},
					sel: selection{
						active: true,
						a:      pos{line: 0, col: 0},
						b:      pos{line: 0, col: 4},
					},
				},
			}
			u.decorateTranscript()

			_, _, st, _ := sc.GetContent(0, 0)
			_, bg, attrs := st.Decompose()
			gotReverse := attrs&tcell.AttrReverse != 0
			if gotReverse != tc.wantReverse {
				t.Fatalf("AttrReverse = %v, want %v", gotReverse, tc.wantReverse)
			}
			if !tc.wantReverse && bg != render.CSelBg {
				t.Fatalf("bg = %v, want CSelBg (%v)", bg, render.CSelBg)
			}
		})
	}
}
