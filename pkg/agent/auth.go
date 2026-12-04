package agent

import (
	"errors"
	"fmt"
	"strings"

	acp "github.com/gfx-labs/go-acp"
)

// CLILogin is the documented login flow for the local Antigravity CLI.
// The separate registry binary advertises RPC authentication instead.
func CLILogin(init acp.InitializeResponse) string {
	if init.AgentInfo != nil && init.AgentInfo.Name == "Antigravity ACP Server" {
		return "agy acp --login"
	}
	return ""
}

// AuthError adds recovery instructions to an ACP auth_required error.
func AuthError(err error, init acp.InitializeResponse) error {
	var rpc *acp.RequestError
	if !errors.As(err, &rpc) || rpc.Code != acp.NewAuthRequired(nil).Code {
		return err
	}
	if cmd := CLILogin(init); cmd != "" {
		return fmt.Errorf("authentication required: run `%s` in a terminal, then restart wist's agent and retry", cmd)
	}
	var methods []string
	for _, m := range init.AuthMethods {
		switch {
		case m.Agent != nil:
			methods = append(methods, fmt.Sprintf("%s (%s)", m.Agent.Name, m.Agent.Id))
		case m.Terminal != nil:
			methods = append(methods, m.Terminal.Name+" (terminal)")
		}
	}
	if len(methods) == 0 {
		return fmt.Errorf("authentication required: the agent did not advertise a login method. See the agent's sign-in instructions")
	}
	return fmt.Errorf("authentication required: open /auth in the wist window to choose a method: %s", strings.Join(methods, ", "))
}
