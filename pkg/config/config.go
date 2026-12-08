// Package config reads ~/.config/wist/config.yaml.
package config

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/notify"
	"go.yaml.in/yaml/v3"
)

// Config is ~/.config/wist/config.yaml (config.yml is also accepted).
//
//	profile: towa            # default profile (towa unless set)
//	profiles:                # towa and agy are built in; entries here replace or add
//	  towa:
//	    command: [towa, "--models=claude:max/claude-opus-5-5"]
//	    towa_socket: /run/user/1000/towa.sock  # connect to a towa daemon, starting it when absent
//	  agy:
//	    command: [agy, acp]
//	    options: {mode: auto}   # config options set on each new session
//	    auto_approve: true      # allow every permission request without asking
//	spawn_hook: "tmux split-window -h {cmd}"
//	input_mode: vim         # or emacs (default)
//	tool_output: hidden     # or preview (default) or full
//	images: kitty           # image protocol (default: detected); WIST_IMAGES overrides
//	math: text              # display math as text even with kitty graphics
//	theme:
//	  preset: tokyonight     # or theme: tokyonight
//	  accent: "#7aa2f7"
//	keys:
//	  model_picker: ctrl+g
//	  theme_picker: [f2, alt+t]
type Config struct {
	Profile    string                   // default profile name
	Profiles   map[string]agent.Profile // agent profiles by name, built-ins included
	SpawnHook  string                   // shell command that opens {cmd} in a new pane
	Theme      string                   // theme preset name
	Notify     string                   // auto, off, desktop or terminal
	InputMode  string                   // emacs or vim
	ToolOutput string                   // hidden, preview or full
	Images     string                   // image protocol: kitty, sixel, blocks or off (default: detected)
	Math       string                   // display math: image (default, with kitty graphics) or text
	Colors     map[string]string        // theme color overrides
	Keys       map[string][]string      // key bindings by action name
	Warnings   []string                 // problems found while loading
}

// DefaultProfile is the profile used when neither the config nor the
// command line names one.
const DefaultProfile = "towa"

// builtinProfiles run towa and the Antigravity CLI over ACP (agy acp).
func builtinProfiles() map[string]agent.Profile {
	return map[string]agent.Profile{
		"towa": {Name: "towa", Command: []string{"towa"}},
		"agy":  {Name: "agy", Command: []string{"agy", "acp"}},
	}
}

// Lookup returns the named profile, or the default profile when name is
// empty.
func (c Config) Lookup(name string) (agent.Profile, error) {
	if name == "" {
		name = c.Profile
	}
	if name == "" {
		name = DefaultProfile
	}
	p, ok := c.Profiles[name]
	if !ok {
		names := slices.Sorted(maps.Keys(c.Profiles))
		return p, fmt.Errorf("unknown profile %q (have: %s)", name, strings.Join(names, ", "))
	}
	return p, p.Validate()
}

func dir() string {
	d := os.Getenv("XDG_CONFIG_HOME")
	if d == "" {
		home, _ := os.UserHomeDir()
		d = filepath.Join(home, ".config")
	}
	return filepath.Join(d, "wist")
}

// Path is the path of the config file, under $XDG_CONFIG_HOME:
// config.yaml, or config.yml when only that exists.
func Path() string {
	p := filepath.Join(dir(), "config.yaml")
	if yml := filepath.Join(dir(), "config.yml"); !fileExists(p) && fileExists(yml) {
		return yml
	}
	return p
}

// Load reads the config file. Problems are reported in Warnings,
// never as an error, so a bad config still starts wist.
func Load() Config {
	p := Path()
	b, err := os.ReadFile(p)
	if err != nil {
		if toml := filepath.Join(dir(), "config.toml"); fileExists(toml) {
			return Config{Profiles: builtinProfiles(), Warnings: []string{"config: " + toml + " is no longer read, convert it to " + p}}
		}
		return Config{Profiles: builtinProfiles()}
	}
	c, err := parse(b)
	if err != nil {
		c.Warnings = append(c.Warnings, fmt.Sprintf("config %s: %v", p, err))
	}
	return c
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// strs accepts a scalar or a sequence of scalars.
func strs(n *yaml.Node) ([]string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		return []string{n.Value}, nil
	case yaml.SequenceNode:
		var out []string
		for _, e := range n.Content {
			if e.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("line %d: expected a string", e.Line)
			}
			out = append(out, e.Value)
		}
		return out, nil
	}
	return nil, fmt.Errorf("line %d: expected a string or list", n.Line)
}

func parse(b []byte) (Config, error) {
	c := Config{Profiles: builtinProfiles(), Colors: map[string]string{}, Keys: map[string][]string{}}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return c, err
	}
	if len(doc.Content) == 0 {
		return c, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return c, fmt.Errorf("top level must be a mapping")
	}
	warn := func(n *yaml.Node, f string, a ...any) {
		c.Warnings = append(c.Warnings, fmt.Sprintf("config line %d: ", n.Line)+fmt.Sprintf(f, a...))
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		kn, v := root.Content[i], root.Content[i+1]
		k := kn.Value
		if k == "profiles" {
			if v.Kind != yaml.MappingNode {
				warn(v, "profiles must be a mapping of profile names")
				continue
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				if p, ok := parseProfile(v.Content[j].Value, v.Content[j+1], warn); ok {
					c.Profiles[p.Name] = p
				}
			}
			continue
		}
		if k == "theme" && v.Kind == yaml.MappingNode {
			for j := 0; j+1 < len(v.Content); j += 2 {
				tk, tv := v.Content[j].Value, v.Content[j+1]
				if tv.Kind != yaml.ScalarNode {
					warn(tv, "theme.%s must be a string", tk)
					continue
				}
				if tk == "preset" || tk == "name" {
					c.Theme = tv.Value
				} else {
					c.Colors[tk] = tv.Value
				}
			}
			continue
		}
		if k == "keys" || k == "keybindings" {
			if v.Kind != yaml.MappingNode {
				warn(v, "keys must be a mapping")
				continue
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				vals, err := strs(v.Content[j+1])
				if err != nil {
					warn(v.Content[j+1], "keys.%s: %v", v.Content[j].Value, err)
					continue
				}
				c.Keys[v.Content[j].Value] = vals
			}
			continue
		}
		vals, err := strs(v)
		if err != nil {
			warn(v, "%s: %v", k, err)
			continue
		}
		one := strings.Join(vals, " ")
		switch k {
		case "profile":
			c.Profile = one
		case "towa", "towa_args", "towa_socket", "agent", "agent_command":
			warn(kn, "%q was replaced by profiles (see wist --help)", k)
		case "spawn_hook":
			c.SpawnHook = one
		case "theme":
			c.Theme = one
		case "notify":
			if notify.ValidMode(one) {
				c.Notify = one
			} else {
				warn(v, "notify must be auto, off, desktop or terminal")
			}
		case "input_mode":
			if one == "emacs" || one == "vim" {
				c.InputMode = one
			} else {
				warn(v, "input_mode must be emacs or vim")
			}
		case "images":
			if one == "kitty" || one == "sixel" || one == "blocks" || one == "off" {
				c.Images = one
			} else {
				warn(v, "images must be kitty, sixel, blocks or off")
			}
		case "math":
			if one == "image" || one == "text" {
				c.Math = one
			} else {
				warn(v, "math must be image or text")
			}
		case "tool_output":
			if one == "hidden" || one == "preview" || one == "full" {
				c.ToolOutput = one
			} else {
				warn(v, "tool_output must be hidden, preview or full")
			}
		default:
			warn(kn, "unknown key %q", k)
		}
	}
	if _, ok := c.Profiles[c.Profile]; c.Profile != "" && !ok {
		warn(root, "profile %q is not defined", c.Profile)
	}
	return c, nil
}

// parseProfile reads one entry of profiles: {command: [...], towa_socket: path}.
func parseProfile(name string, n *yaml.Node, warn func(*yaml.Node, string, ...any)) (agent.Profile, bool) {
	p := agent.Profile{Name: name}
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		warn(n, "invalid profile name %q", name)
		return p, false
	}
	if n.Kind != yaml.MappingNode {
		warn(n, "profile %q must be a mapping", name)
		return p, false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		switch k {
		case "command":
			if v.Kind != yaml.SequenceNode {
				warn(v, "profile %q: command must be a list of strings", name)
				return p, false
			}
			for _, arg := range v.Content {
				if arg.Kind != yaml.ScalarNode || arg.Tag != "!!str" {
					warn(arg, "profile %q: command must contain only strings", name)
					return p, false
				}
				p.Command = append(p.Command, arg.Value)
			}
		case "towa_socket":
			if v.Kind != yaml.ScalarNode {
				warn(v, "profile %q: towa_socket must be a string", name)
				return p, false
			}
			p.TowaSocket = v.Value
		case "options":
			if v.Kind != yaml.MappingNode {
				warn(v, "profile %q: options must be a mapping of option id to value", name)
				return p, false
			}
			p.SessionOptions = map[string]string{}
			for j := 0; j+1 < len(v.Content); j += 2 {
				if v.Content[j+1].Kind != yaml.ScalarNode {
					warn(v.Content[j+1], "profile %q: option %q must be a single value", name, v.Content[j].Value)
					return p, false
				}
				p.SessionOptions[v.Content[j].Value] = v.Content[j+1].Value
			}
		case "auto_approve":
			if err := v.Decode(&p.AutoApprove); err != nil {
				warn(v, "profile %q: auto_approve must be true or false", name)
				return p, false
			}
		default:
			warn(n.Content[i], "profile %q: unknown key %q", name, k)
		}
	}
	if err := p.Validate(); err != nil {
		warn(n, "%v", err)
		return p, false
	}
	return p, true
}
