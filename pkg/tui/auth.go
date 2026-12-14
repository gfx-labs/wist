package tui

import (
	"context"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

func (u *UI) pickAuth() {
	switch {
	case !u.connected:
		u.info("wait for the agent to connect")
	case u.busy || u.authenticating:
		u.info("wait for the current operation to finish")
	default:
		if cmd := agent.CLILogin(u.init); cmd != "" {
			where := "in a terminal"
			if u.opts.SSH != "" {
				where = "on " + u.opts.SSH
			}
			u.info("Run `" + cmd + "` " + where + ", then restart wist's agent and retry.")
			return
		}
		var items []pickItem
		for _, m := range u.init.AuthMethods {
			if m.Agent != nil {
				items = append(items, pickItem{label: m.Agent.Name, detail: deref(m.Agent.Description), value: string(m.Agent.Id)})
			}
		}
		if len(items) == 0 {
			u.info("the agent offers no in-window login. See the agent's sign-in instructions")
			return
		}
		u.openPicker("Authenticate", items, 0, func(it pickItem) {
			u.authenticating = true
			u.info("authenticating with " + it.label + "…")
			go func() {
				ctx, cancel := context.WithTimeout(u.ctx, 5*time.Minute)
				defer cancel()
				_, err := u.conn.Authenticate(ctx, acp.AuthenticateRequest{MethodId: acp.AuthMethodId(it.value)})
				u.post(func(u *UI) {
					u.authenticating = false
					if err != nil {
						u.errorf("authenticate: %v", err)
						return
					}
					u.info("authentication complete. Retry the session or prompt")
				})
			}()
		})
	}
}
