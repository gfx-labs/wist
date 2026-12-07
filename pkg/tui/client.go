package tui

import (
	"context"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

// client is the ACP client towa talks to. Every callback runs on a
// connection goroutine and hands its work to the UI goroutine.
type client struct {
	agent.NopClient
	ui *UI
}

var _ acp.Client = (*client)(nil)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.ui.post(func(u *UI) { u.applyUpdate(n) })
	return nil
}

func (c *client) RequestPermission(ctx context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	answer := make(chan acp.RequestPermissionOutcome, 1)
	c.ui.post(func(u *UI) { u.askPermission(p, answer) })
	select {
	case out := <-answer:
		return acp.RequestPermissionResponse{Outcome: out}, nil
	case <-ctx.Done():
		c.ui.post(func(u *UI) { u.dropPermission(answer) })
		return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
	}
}
