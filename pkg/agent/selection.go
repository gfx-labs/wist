package agent

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Choice holds agent settings at the CLI or config boundary. Set bits
// distinguish explicitly empty values from defaults.
type Choice struct {
	Registry, Towa, TowaSocket          string
	Command, TowaArgs, LocalArgs, Extra []string
	RegistrySet, TowaSet, SocketSet     bool
}

// Selection is a validated process choice, before any registry download.
type Selection struct {
	id, bin, socket string
	args            []string
	local           bool
}

type family uint8

const (
	unspecified family = iota
	towaFamily
	registryFamily
	localFamily
)

func (c Choice) family() (family, error) {
	registry := c.Registry != "" && c.Registry != "towa"
	towa := c.Registry == "towa" || c.TowaSet || c.Towa != "" || c.SocketSet || c.TowaSocket != "" || c.TowaArgs != nil
	local := c.Command != nil
	if registry && (towa || local) || local && towa {
		return unspecified, fmt.Errorf("choose only one of --agent, --agent-command, or towa settings (--towa, --towa-args, --towa-socket)")
	}
	switch {
	case c.RegistrySet && strings.TrimSpace(c.Registry) == "":
		return unspecified, fmt.Errorf("--agent requires a registry id (or towa)")
	case local:
		if len(c.Command) == 0 || strings.TrimSpace(c.Command[0]) == "" {
			return unspecified, fmt.Errorf("agent_command / --agent-command requires a nonempty list of strings starting with the executable")
		}
		return localFamily, nil
	case registry:
		if strings.TrimSpace(c.Registry) != c.Registry || strings.ContainsAny(c.Registry, `/\`) || c.Registry == "." || c.Registry == ".." {
			return unspecified, fmt.Errorf("invalid registry agent id %q", c.Registry)
		}
		return registryFamily, nil
	case towa:
		if c.TowaSet && strings.TrimSpace(c.Towa) == "" {
			return unspecified, fmt.Errorf("--towa requires an executable")
		}
		return towaFamily, nil
	default:
		return unspecified, nil
	}
}

// Select uses config unless a CLI selector chooses the agent. Towa-only
// modifiers may not silently switch away from a configured non-towa agent.
func Select(cfg, flags Choice) (Selection, error) {
	base, err := cfg.family()
	if err != nil {
		return Selection{}, err
	}
	family, err := flags.family()
	if err != nil {
		return Selection{}, err
	}
	if family == towaFamily && (base == registryFamily || base == localFamily) && !flags.TowaSet && flags.Registry != "towa" {
		return Selection{}, fmt.Errorf("towa-only flags conflict with the configured agent (select --agent towa to switch)")
	}
	if len(flags.LocalArgs) > 0 && family != localFamily && (family != unspecified || base != localFamily) {
		return Selection{}, fmt.Errorf("--agent-arg requires a local agent command")
	}
	switch {
	case flags.Command != nil:
		return localSelection(flags.Command, flags), nil
	case family == registryFamily:
		return Selection{id: flags.Registry, args: flags.Extra}, nil
	case family == unspecified && base == localFamily:
		return localSelection(cfg.Command, flags), nil
	case family == unspecified && base == registryFamily:
		return Selection{id: cfg.Registry, args: flags.Extra}, nil
	default:
		if base != towaFamily {
			cfg = Choice{}
		}
		bin, socket, args := cfg.Towa, cfg.TowaSocket, cfg.TowaArgs
		if flags.TowaSet {
			bin = flags.Towa
		}
		if flags.SocketSet {
			socket = flags.TowaSocket
		}
		if flags.TowaArgs != nil || len(flags.Extra) > 0 {
			args = append(flags.TowaArgs, flags.Extra...)
		}
		return Selection{bin: bin, socket: socket, args: args}, nil
	}
}

func localSelection(command []string, flags Choice) Selection {
	args := append(append([]string{}, command[1:]...), flags.LocalArgs...)
	return Selection{bin: command[0], args: append(args, flags.Extra...), local: true}
}

func (s Selection) binary() string {
	if s.bin == "" {
		return "towa"
	}
	return s.bin
}

// Name labels the agent and its stderr log.
func (s Selection) Name() string {
	if s.id != "" {
		return s.id
	}
	return filepath.Base(s.binary())
}

// ProcessOptions supplies the chosen command to the process launcher.
func (s Selection) ProcessOptions(cwd, log string) Options {
	if log == "" {
		log = DefaultLog(s.Name())
	}
	return Options{Bin: s.binary(), Agent: s.id, Args: s.args, Socket: s.socket, Cwd: cwd, Log: log}
}

// Flags serializes the selection for another wist command. Positional
// arguments follow separately so the caller can insert its own flags.
func (s Selection) Flags() (flags, rest []string) {
	switch {
	case s.local:
		flags = []string{"--agent-command=" + s.bin}
		for _, arg := range s.args {
			flags = append(flags, "--agent-arg="+arg)
		}
		return flags, nil
	case s.id != "":
		return []string{"--agent=" + s.id}, s.args
	default:
		return []string{"--towa=" + s.binary(), "--towa-socket=" + s.socket, "--towa-args="}, s.args
	}
}
