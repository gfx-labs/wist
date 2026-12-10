package tui

import (
	"fmt"
	"strconv"

	acp "github.com/gfx-labs/go-acp"
)

// rewindState is where /rewind left the window: on a fork of tip without
// tip's last dropped turns. Each /rewind or /forward forks tip again and
// deletes the fork it leaves, so tip itself never changes. A prompt sent
// in the fork makes it a session of its own and forgets tip.
type rewindState struct {
	tip     acp.SessionId
	dropped int
	at      acp.SessionId // the fork this window is on
}

// rewindCommand runs /rewind (forward false) or /forward with arg, a
// number of turns that defaults to one.
func (u *UI) rewindCommand(arg string, forward bool) {
	n := 1
	if arg != "" {
		var err error
		if n, err = strconv.Atoi(arg); err != nil || n < 1 {
			u.notify("usage: /rewind [turns] or /forward [turns]")
			return
		}
	}
	if forward {
		n = -n
	}
	u.moveTurns(n)
}

// moveTurns drops delta more of tip's last turns, or brings back -delta of
// them when delta is negative.
func (u *UI) moveTurns(delta int) {
	if !u.needIdle() {
		return
	}
	if !forkSetting(u.init.AgentCapabilities.SessionCapabilities.Fork, "dropTurns") || !u.init.AgentCapabilities.LoadSession {
		u.info("this agent cannot rewind sessions")
		return
	}
	r, leaving := rewindState{tip: u.session}, acp.SessionId("")
	if u.rewind != nil && u.rewind.at == u.session {
		r, leaving = *u.rewind, u.session
	}
	drop := r.dropped + delta
	switch {
	case delta < 0 && r.dropped == 0:
		u.notify("nothing to go forward to: /rewind first")
		return
	case drop < 0:
		u.notify(fmt.Sprintf("only %s to go forward", turns(r.dropped)))
		return
	}
	if drop == 0 {
		go func() {
			if !u.loadSession(r.tip) {
				return
			}
			u.post(func(u *UI) {
				u.rewind = nil
				u.deleteRewindFork(leaving)
				u.info("back at the latest turn")
			})
		}()
		return
	}
	// The fork continues the conversation: no side-question prompt, and
	// tools stay writable.
	meta := map[string]any{"towa": map[string]any{"fork": map[string]any{"dropTurns": drop, "prompt": "", "readOnly": false}}}
	u.forkFrom(r.tip, meta, func(id acp.SessionId) {
		go func() {
			if !u.loadSession(id) {
				return
			}
			u.post(func(u *UI) {
				u.rewind = &rewindState{tip: r.tip, dropped: drop, at: id}
				u.deleteRewindFork(leaving)
				u.info(fmt.Sprintf("rewound %s from the latest · /forward [turns] moves back · a prompt continues from here", turns(drop)))
			})
		}()
	})
}

// deleteRewindFork deletes a fork /rewind made that the window left without
// sending it a prompt: it holds nothing tip does not.
func (u *UI) deleteRewindFork(id acp.SessionId) {
	if id == "" || u.init.AgentCapabilities.SessionCapabilities.Delete == nil {
		return
	}
	go func() {
		if _, err := u.conn.DeleteSession(u.ctx, acp.DeleteSessionRequest{SessionId: id}); err != nil {
			u.post(func(u *UI) { u.errorf("delete rewound fork %s: %v", id, err) })
		}
	}()
}

func turns(n int) string {
	if n == 1 {
		return "1 turn"
	}
	return fmt.Sprintf("%d turns", n)
}
