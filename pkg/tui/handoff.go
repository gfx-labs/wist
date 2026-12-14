package tui

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gfx-labs/wist/pkg/daemon"
)

// handoff continues this session on another profile's agent, for when the
// current one cannot go on (out of usage, for one). A session cannot move
// between agents, so the new window starts a session whose first prompt
// points the agent at a transcript of this one.
func (u *UI) handoff(profile string) {
	if u.session == "" || len(u.blocks) == 0 {
		u.notify("nothing to hand off yet")
		return
	}
	if profile != "" {
		u.handoffTo(profile)
		return
	}
	var items []pickItem
	for _, name := range slices.Sorted(maps.Keys(u.cfg.Profiles)) {
		if name != u.opts.Profile.Name {
			items = append(items, pickItem{label: name, detail: strings.Join(u.cfg.Profiles[name].Command, " "), value: name})
		}
	}
	if len(items) == 0 {
		u.notify("no other profile to hand off to")
		return
	}
	u.openPicker("hand off to", items, 0, func(it pickItem) { u.handoffTo(it.value) })
}

func (u *UI) handoffTo(profile string) {
	if _, ok := u.cfg.Profiles[profile]; !ok {
		u.errorf("handoff: no profile %q", profile)
		return
	}
	path := filepath.Join(daemon.StateDir(), "handoff", fmt.Sprintf("%s-%s.md", u.session, time.Now().Format("20060102-150405")))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		u.errorf("handoff: %v", err)
		return
	}
	if err := os.WriteFile(path, []byte(handoffTranscript(u.blocks)), 0o600); err != nil {
		u.errorf("handoff: %v", err)
		return
	}
	prompt := fmt.Sprintf("This session continues a %s session (%s) that stopped. Its transcript, with tool calls but not their output, is in @%s. Read all of it first, then say in a few lines where it left off and what was next, and wait for my instruction.",
		u.opts.Profile.Name, u.session, path)
	if err := u.spawnPane(u.profileArgs(profile, u.opts.Cwd, "-p", prompt)); err != nil {
		u.info(fmt.Sprintf("%v\nthe transcript is in %s; run: wist --profile %s", err, path, profile))
		return
	}
	u.info(fmt.Sprintf("handed off to %s in a new pane; transcript: %s", profile, path))
}

// handoffTranscript renders the conversation: messages in full, and each
// tool call by its title and status.
func handoffTranscript(blocks []*block) string {
	var b strings.Builder
	last := blockKind(-1)
	for _, bl := range blocks {
		switch bl.kind {
		case kindUser:
			if bl.queued {
				continue
			}
			fmt.Fprintf(&b, "\n## User\n\n%s\n", strings.TrimSpace(bl.text))
		case kindAgent:
			fmt.Fprintf(&b, "\n## Assistant\n\n%s\n", strings.TrimSpace(bl.text))
		case kindTool:
			if last != kindTool {
				b.WriteString("\n")
			}
			fmt.Fprintf(&b, "- tool call: %s (%s)\n", strings.TrimSpace(bl.title), bl.status)
		default:
			continue
		}
		last = bl.kind
	}
	return strings.TrimLeft(b.String(), "\n")
}
