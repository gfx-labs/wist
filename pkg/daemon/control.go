package daemon

import (
	"context"
	"encoding/json/jsontext"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

// MethodShutdown stops the daemon and its agent.
const MethodShutdown = "_wist/shutdown"

// Request sends one extension request to the daemon at socket without
// starting a daemon, and returns its raw result.
func Request(ctx context.Context, socket, method string, params any) (jsontext.Value, error) {
	c, _, err := Dial(ctx, socket, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn := acp.NewClientSideConnection(nopClient{}, c, c, nil)
	go func() { _ = conn.Serve(ctx) }()
	return conn.SendExtensionRequest(ctx, method, params)
}

// nopClient is an ACP client that advertises nothing and answers nothing.
type nopClient struct {
	agent.NopClient
}
