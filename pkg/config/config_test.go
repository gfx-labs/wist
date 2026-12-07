package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseConfig(t *testing.T) {
	src := `# wist config
profile: work   # default
profiles:
  work:
    command: [/opt/towa, "--models=a:b", '--x']
    towa_socket: /tmp/towa.sock
    options: {mode: auto}
    auto_approve: true
spawn_hook: "tmux split-window -v {cmd}"
theme:
  preset: gruvbox
  accent: "#ff0000"
keys:
  model_picker: ctrl+g
  theme_picker: [f2, alt+t]
`
	c, err := parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if c.Theme != "gruvbox" || c.SpawnHook != "tmux split-window -v {cmd}" {
		t.Fatalf("%+v", c)
	}
	p, err := c.Lookup("")
	if err != nil || p.Name != "work" || len(p.Command) != 3 || p.Command[2] != "--x" || p.TowaSocket != "/tmp/towa.sock" || p.SessionOptions["mode"] != "auto" || !p.AutoApprove {
		t.Fatalf("default profile %+v %v", p, err)
	}
	if p, err := c.Lookup("agy"); err != nil || len(p.Command) != 2 || p.Command[1] != "acp" {
		t.Fatalf("built-in agy %+v %v", p, err)
	}
	if c.Colors["accent"] != "#ff0000" || len(c.Keys["theme_picker"]) != 2 || c.Keys["model_picker"][0] != "ctrl+g" {
		t.Fatalf("%v %v", c.Colors, c.Keys)
	}
	if len(c.Warnings) != 0 {
		t.Fatal(c.Warnings)
	}
	if c, _ := parse([]byte("theme: terminal\nbogus: 1\n")); c.Theme != "terminal" || len(c.Warnings) != 1 {
		t.Fatalf("%+v", c)
	}
	// A malformed entry in keys or an unknown mapping warns and keeps parsing.
	c2, err := parse([]byte("keys:\n  bad: {nested: 1}\n  model_picker: ctrl+g\nunknown_map:\n  a: 1\ntheme: gruvbox\n"))
	if err != nil {
		t.Fatalf("malformed entry should warn, not abort: %v", err)
	}
	if c2.Theme != "gruvbox" || len(c2.Keys["model_picker"]) != 1 || len(c2.Warnings) != 2 {
		t.Fatalf("partial parse failed: theme=%q keys=%v warnings=%v", c2.Theme, c2.Keys, c2.Warnings)
	}
	if _, err := parse([]byte("x: \"open")); err == nil {
		t.Fatal("unterminated string should fail")
	}
	if _, err := parse([]byte("- a\n- b\n")); err == nil {
		t.Fatal("non-mapping should fail")
	}
}

func TestNotifyConfig(t *testing.T) {
	c, err := parse([]byte(`notify: desktop`))
	if err != nil || c.Notify != "desktop" || len(c.Warnings) != 0 {
		t.Fatalf("%+v %v", c, err)
	}
	c, _ = parse([]byte(`notify: bell`))
	if c.Notify != "" || len(c.Warnings) != 1 {
		t.Fatalf("bad mode accepted: %+v", c)
	}
}

func TestLoadPaths(t *testing.T) {
	d := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", d)
	w := filepath.Join(d, "wist")
	os.MkdirAll(w, 0o755)
	os.WriteFile(filepath.Join(w, "config.toml"), []byte(`agent = "x"`), 0o644)
	if c := Load(); len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "no longer read") {
		t.Fatalf("toml warning: %v", c.Warnings)
	}
	os.WriteFile(filepath.Join(w, "config.yml"), []byte("theme: yml\n"), 0o644)
	if c := Load(); c.Theme != "yml" {
		t.Fatalf("yml: %+v", c)
	}
	os.WriteFile(filepath.Join(w, "config.yaml"), []byte("theme: yaml\n"), 0o644)
	if c := Load(); c.Theme != "yaml" || !strings.HasSuffix(Path(), "config.yaml") {
		t.Fatalf("yaml: %+v", c)
	}
}

// TestProfileConfigErrors checks that old agent keys and bad profiles
// warn instead of starting the wrong agent.
func TestProfileConfigErrors(t *testing.T) {
	c, err := parse([]byte(`agent_command: [agy, acp]
towa_args: [--x]
profile: nope
profiles:
  empty: {command: []}
  bad: {command: [agy, 1]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 5 {
		t.Fatalf("warnings: %q", c.Warnings)
	}
	if _, err := c.Lookup(""); err == nil || !strings.Contains(err.Error(), "agy, towa") {
		t.Fatalf("lookup of undefined default: %v", err)
	}
}
