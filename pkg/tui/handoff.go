package tui

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/daemon"
)

// handoffPrefix marks a model picker value that belongs to another
// profile: handoffPrefix + profile + "\x00" + model.
const handoffPrefix = "\x00handoff\x00"

// pickModel lists this agent's models, which switch in place, and then
// the other profiles' models, which hand the session off to that profile.
// The other profiles' lists are the ones their sessions last offered.
func (u *UI) pickModel() {
	own := u.modelOption()
	current := u.opts.Profile.Name
	var names []string
	for _, name := range slices.Sorted(maps.Keys(u.cfg.Profiles)) {
		if name != current {
			names = append(names, name)
		}
	}
	// Cross-profile handoff requires a shared transcript file.
	noHandoff := u.opts.SSH != "" && u.session != ""
	if u.conn == nil || len(names) == 0 || noHandoff {
		if own == nil {
			u.noOption("model")
			return
		}
		u.pickOption(own)
		return
	}
	go func() {
		others := map[string]*acp.SessionConfigOptionSelect{}
		var failed error
		for _, name := range names {
			opts, err := u.profileOptions(name)
			if err != nil {
				failed = err
				continue
			}
			// A profile no session has used yet has no list.
			if m := modelIn(opts); m != nil {
				others[name] = m
			}
		}
		u.post(func(u *UI) {
			if failed != nil {
				u.notify("other profiles' models: " + failed.Error())
			}
			u.openModelPicker(u.modelOption(), names, others)
		})
	}()
}

func (u *UI) openModelPicker(own *acp.SessionConfigOptionSelect, names []string, others map[string]*acp.SessionConfigOptionSelect) {
	var items []pickItem
	sel := 0
	if own != nil {
		for _, c := range selectChoices(own) {
			if c.Value == own.CurrentValue {
				sel = len(items)
			}
			detail := ""
			if c.Description != nil {
				detail = *c.Description
			}
			items = append(items, pickItem{label: c.Name, detail: detail, value: string(c.Value), current: c.Value == own.CurrentValue})
		}
	}
	for _, name := range names {
		m := others[name]
		if m == nil {
			continue
		}
		for _, c := range selectChoices(m) {
			items = append(items, pickItem{
				label:  name + " · " + c.Name,
				detail: "hand off to " + name + " (new pane)",
				value:  handoffPrefix + name + "\x00" + string(c.Value),
			})
		}
	}
	if len(items) == 0 {
		u.noOption("model")
		return
	}
	title := "model"
	if own != nil {
		title = own.Name
	}
	u.openPicker(title, items, sel, func(it pickItem) {
		if rest, ok := strings.CutPrefix(it.value, handoffPrefix); ok {
			profile, model, _ := strings.Cut(rest, "\x00")
			u.handoffTo(profile, model)
			return
		}
		if own != nil {
			u.setOption(own.Id, acp.SessionConfigValueId(it.value))
		}
	})
}

// holdModel picks the model for the session the first prompt starts,
// by value or by name.
func (u *UI) holdModel(model string) {
	m := u.modelOption()
	if m == nil {
		u.errorf("--model %s: this profile has offered no model list yet; pick one with /model after the first prompt", model)
		return
	}
	u.setOption(m.Id, matchOptionValue(m, model))
}

// handoff continues this session on another profile's agent, for when the
// current one cannot go on (out of usage, for one). A session cannot move
// between agents, so the new window starts a session whose first prompt
// points the agent at a transcript of this one.
func (u *UI) handoff(profile string) {
	if u.opts.SSH != "" {
		u.info("handoff needs a shared transcript file and is unavailable over SSH")
		return
	}
	if u.session == "" || len(u.blocks) == 0 {
		u.notify("nothing to hand off yet")
		return
	}
	if profile != "" {
		u.handoffTo(profile, "")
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
	u.openPicker("hand off to", items, 0, func(it pickItem) { u.handoffTo(it.value, "") })
}

// handoffTo opens a window on profile, with model when it is set. A window
// with a conversation hands it off; one without just opens there.
func (u *UI) handoffTo(profile, model string) {
	if _, ok := u.cfg.Profiles[profile]; !ok {
		u.errorf("handoff: no profile %q", profile)
		return
	}
	var extra []string
	if model != "" {
		extra = append(extra, "--model", model)
	}
	if u.session == "" || len(u.blocks) == 0 {
		args := u.profileArgs(profile, u.opts.Cwd, extra...)
		if err := u.spawnPane(args); err != nil {
			u.info(fmt.Sprintf("%v\nrun it with: wist %s", err, shellJoin(args)))
		}
		return
	}
	if u.opts.SSH != "" {
		u.info("handoff needs a shared transcript file and is unavailable over SSH")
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
	if err := u.spawnPane(u.profileArgs(profile, u.opts.Cwd, append(extra, "-p", prompt)...)); err != nil {
		u.info(fmt.Sprintf("%v\nthe transcript is in %s; run: wist --profile %s %s", err, path, profile, shellJoin(extra)))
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
