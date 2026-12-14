# wist

wist is a terminal UI for ACP agents, built with [tcell](https://github.com/gdamore/tcell). It uses [towa](https://github.com/gfx-labs/towa) by default. The design takes a lot from [jcode](https://github.com/1jehuang/jcode).

wist windows talk the Agent Client Protocol, using [go-acp](https://github.com/gfx-labs/go-acp), to the wist daemon, which runs one agent per [profile](#profiles) for all of them (see below). Agent stderr goes to `$XDG_STATE_HOME/wist/<profile>.log` (for example, `towa.log` or `agy.log`).

```sh
go install github.com/gfx-labs/wist/cmd/wist@latest
wist                                  # a new session, created by the first prompt
wist --resume <session-id>            # load a stored session
wist --resume 'fix the parser'        # ... or find it by title (see sessions below)
wist --title 'fix the parser'         # title the session this window starts
wist -p "fix the failing test"        # send a first prompt right away
wist --profile agy                    # use another agent profile (also -P, $WIST_PROFILE)
wist --ssh home                       # local UI, daemon and agent on the SSH host
wist ask "explain this repository"    # one prompt, no UI (see below)
wist sessions -w 'gfx-labs'           # stored sessions, filtered by workdir (see below)
wist profiles                         # list agent profiles
wist daemon stop [--force]            # stop the daemon and its agents; refuses while a turn is running or waiting
wist --help                           # all flags; wist ask --help for ask
```

## profiles

A profile names an ACP agent command. Two are built in:

| Profile | Command |
| --- | --- |
| `towa` (default) | `towa` |
| `agy` | `agy acp` |

Choose one with `--profile` (`-P`, or `$WIST_PROFILE`) on `wist`, `wist ask` and `wist sessions`. One daemon serves every profile at once: it starts a profile's agent the first time a window uses it, so a towa window and an agy window share the daemon, its session store and search. A session belongs to the profile that created it, and only that profile's agent can load it. `wist sessions` lists the current profile's sessions. The session picker lists every profile's sessions, marks those of other profiles with the profile's name, and shows the profile in the preview header. Opening one of them from the picker or with `/resume` opens it in a new pane on its profile (without tmux or a `spawn_hook`, wist prints the command to run instead). `wist --resume` starts the window on the owning profile. The picker's rename, archive and delete keys work only on the window's own profile's sessions. `/profiles` opens another profile in a new pane.

Changing the model (`ctrl+g`, `/model`) keeps the session and its context; towa and agy both send the new model the whole conversation. A session cannot move to another profile's agent, so `/handoff [profile]` continues it there instead: it writes the conversation (messages, and tool calls by title without their output) to `$XDG_STATE_HOME/wist/handoff/`, and opens a new pane on that profile whose first prompt points the agent at the file. The model picker lists the other profiles' models after the agent's own, from the list each profile's sessions last offered; picking one hands off to that profile with that model (`--model` on the new window). A profile no session has used yet is not listed.

Profiles live in `~/.config/wist/config.yaml`. An entry replaces the built-in profile of the same name or adds a new one. `command` is the executable and its arguments, run without a shell. `towa_socket` connects to a towa daemon on that socket, starting `<command> serve` there when nothing listens.

```yaml
profile: towa          # default profile
profiles:
  towa:
    command: [towa, "--models=claude:max/claude-opus-5-5"]
  opus-shared:
    command: [towa]
    towa_socket: /run/user/1000/towa.sock
  agy:
    command: [agy, acp]
    options: {mode: auto}   # set on each new session
    auto_approve: true      # allow every permission request
```

`options` sets config option values, keyed by option id (`model`, `mode`, or any id the agent offers in `/config`), on every new session of the profile. A value the agent rejects is logged in the daemon log and skipped. Values picked in a window before its first prompt still win. `wist ask` uses the `model` and `mode` entries for new sessions unless `--model` or `--mode` is given.

`auto_approve: true` answers every permission request with the agent's allow-once option (or allow-always when that is the only allow option), so no window is asked. It covers what an agent's own modes still ask about, such as agy `auto` asking before irreversible actions, and so it approves those too. It applies to `wist ask` as well.

The older `agent`, `agent_command`, `towa`, `towa_args` and `towa_socket` keys and the `--agent`, `--agent-command`, `--towa*` flags were removed. wist warns about the old keys at startup. The daemon reads profiles from the config each time an agent starts, so `/reload-agent` applies an edited profile without restarting the daemon.

### Google Antigravity

Install the [Antigravity CLI](https://antigravity.google/docs/cli/acp/), make sure `agy` is on `PATH`, and sign in outside wist with `agy acp --login` (or an interactive `agy` session). Then run `wist --profile agy`. The profile runs the local CLI as `agy acp`, which uses your existing Antigravity sign-in and settings. wist does not handle or store the credentials. For agents offering ACP authentication, `/auth` lists the methods and calls `authenticate` for the one you choose.

Session listing and loading, fork, rename, archive, and delete depend on what the agent advertises. The config and model pickers need options supplied by the session.

## wist daemon

The first wist window starts the daemon in the background, and later windows connect to it. The daemon runs one agent process per profile in use and serves ACP on a unix socket: `--socket`, else `$WIST_SOCKET`, else `$XDG_RUNTIME_DIR/wist/daemon.sock`. Pass `--socket` or set `WIST_SOCKET` to run a separate daemon.

- A turn keeps running when the window that started it closes. `wist --resume <id or title>` attaches again.
- Several windows can open one session. Each one sees the others' prompts and output, a prompt sent during a turn goes to the agent right away, and a permission request goes to every window, where the first answer wins.
- Every session's updates are stored in SQLite (`$XDG_STATE_HOME/wist/daemon.db`), so attaching replays from the daemon instead of from the agent. Messages are indexed for full text search.
- A client names its profile in `initialize` with `{"_meta": {"wist/profile": "agy"}}`; without it the daemon uses the default profile (`wist daemon --profile`, else the config's). `_wist/reload` restarts that connection's profile's agent. `_wist/sessions` rows carry a `profile` field.
- Other ACP clients, such as a web UI, connect to the same socket. Besides ACP, the daemon answers `_wist/sessions` (stored sessions with busy state and viewer count), `_wist/search` (`{"query": "...", "limit": n, "sessionId": "..."}`, sessionId optional), `_wist/reload`, `_wist/shutdown` and `_wist/watch`, after which the connection gets a `_wist/session` notification whenever a session's title, busy state, viewers or pending permission requests change.
- `wist daemon` runs it in the foreground and logs to stderr. When a window starts it, the log is `$XDG_STATE_HOME/wist/daemon.log`.

## SSH

Install an updated `wist` on **both** machines. It must be on `PATH` locally and in the remote shell that SSH uses for non-interactive commands. Use a host name, `user@host` or an SSH config alias such as `home`:

```sh
wist --ssh home                         # new session in the remote home directory
wist --ssh home --cwd projects/wist     # relative to the remote home directory
wist sessions --ssh home                # list sessions on home
wist --ssh home --resume 'fix the parser'
```

The UI runs locally. SSH runs `wist daemon proxy` on the host, which connects to the remote daemon over its Unix socket and starts it if needed. No local daemon is started. The remote daemon chooses the agent for the requested profile, so `--profile` can name a profile defined only on the host. Without an override, wist sends your local default profile name.

For new sessions, `--cwd` defaults to the remote user's home. Relative paths start there, and absolute paths refer to the remote filesystem. wist does not mount that filesystem locally. It sends `@path` as text rather than attaching a local file. File completion, Git branch detection and cross-profile transcript handoff are unavailable over SSH.

If SSH disconnects, the remote daemon keeps running but wist does not reconnect automatically. Run `wist sessions --ssh home` to find the session, then `wist --ssh home --resume <id-or-title>` to reattach.

Only `wist` and `wist sessions` accept `--ssh`. Do not combine it with `--socket`. The `wist sessions --timeout` limit includes the SSH connection.

## wist sessions

`wist sessions` lists the stored sessions the daemon's agent reports across every working directory, newest first, and exits. It asks the daemon over [SSH](#ssh) or on `--socket` (else `$WIST_SOCKET`, else the default socket) instead of running an agent of its own, so it sees the same sessions every window does and never races a second `towa` over the session store. When nothing listens on the socket, it starts the daemon the way a window would; that daemon stays running.

```sh
wist sessions                              # table: updated, id, title, workdir
wist sessions -w '/gfx-labs/(wist|towa)$'  # only matching working directories
wist sessions -t parser                    # only titles matching, ignoring case
wist sessions --json | jq -r '.[].session_id'
wist sessions --archived only              # archived sessions only
```

`--workdir`/`-w` takes a Go regular expression matched against the session's working directory, unanchored, so `-w wist` matches any path containing `wist`. `--title`/`-t` does the same for the title, ignoring case. `--archived` is `exclude` (default), `include` or `only`. `include` and `only` need an agent that advertises the archive capability. `--json` prints `session_id`, `cwd`, `updated_at`, `title` and `archived` fields. `--profile` picks the profile whose sessions are listed. `--timeout` (default 30s) bounds the whole listing.

Exit status: `0` listing succeeded (also when nothing matched), `1` the daemon or its agent failed, `2` a bad flag, regular expression or `--archived` value.

## session titles

A session's title is stored by the agent (towa's `session/set_title`) and mirrored in the daemon's database, so every window, `wist sessions` and `_wist/sessions` see it.

- Set it with `wist --title <title>` or `/rename <title>`. Before the first prompt, both name the session that prompt creates. The session picker's `ctrl+r` renames any listed session.
- `wist --resume <ref>`, `/resume <ref>` and `wist ask --resume <ref>` take a session id, a whole title or part of a title, in any working directory. Titles match ignoring case: an id wins, then a whole title, then titles that contain the text. When several sessions match, the window opens a picker of them, showing their directories, and `wist ask` fails and lists them. A window that resumes a session from another directory moves to that directory unless `--cwd` was given.
- `wist sessions -t <regexp>` filters the listing by title, and the session picker (`ctrl+s`) filters on titles as you type.
- Nothing titles a session automatically: towa does not generate titles, and wist leaves untitled sessions untitled.

## wist ask

`wist ask` runs one prompt against the agent without the terminal UI and exits. It never draws a screen, so it works in scripts, CI and pipes.

```sh
wist ask "explain what this repository does"
printf "summarize pkg/tui\n" | wist ask           # prompt from stdin
git diff | wist ask "review this change"          # args, a blank line, then stdin
wist ask -- "-v means what in towa?"              # everything after -- is prompt text
wist ask --image ./ui.png "describe this interface"   # repeat --image for more
wist ask --resume last "now add tests"            # continue the latest session in cwd
wist ask --resume "fix the parser" "add a test"   # continue a session found by title
wist ask --model codex:pro/gpt-6.2-sol --auto "fix the failing test"
wist ask --json "what is 2+2" | jq -r .final_output
```

stdout receives the assistant's raw markdown as it streams. stderr receives progress: one line per tool call (`· Read file`, `✓ Edit a.go +3 -1`, `✗ Run command: failed`), plan updates, notices and a usage line at the end. On a terminal stderr gets colors and a spinner; `--no-color`, `NO_COLOR` or `TERM=dumb` make it plain. `--quiet` prints no assistant text; `--json` wins over `--quiet` and prints exactly one object at the end:

```json
{
  "output": "4",
  "final_output": "4",
  "exit_code": 0,
  "model": "claude:max/claude-opus-5-5#medium",
  "session_id": "01a1ec3b-3dac-741f-89b3-ac623ee382ef",
  "stop_reason": "end_turn",
  "steps": 1,
  "usage": {"input_tokens": 4, "output_tokens": 3, "cache_read_tokens": 16645, "cache_write_tokens": 82},
  "tool_calls": []
}
```

`output` is all assistant text of the turn, `final_output` the text after the last tool call (empty unless the turn ended with `end_turn`). `steps` counts model responses: a step starts with the first text or tool call, and again with each text that follows a tool call. `tool_calls` lists `name` (the tool title), `kind` and `status`. On failure `error` holds the message. Cache counts appear only when the agent reports them.

Exit status: `0` when the turn ends with `end_turn`; `1` for any failure (agent error, agent exit, `--timeout`, or any other stop reason such as `refusal`, `max_tokens` or `cancelled`); `2` for usage mistakes (unknown flag, empty prompt, `--no-save` with `--resume`, a bad `--model`/`--mode` value, an unreadable `--image`). Ctrl+C sends `session/cancel`, waits briefly and exits `130` (`143` on SIGTERM); an interrupted `--json` run writes no result.

Flags: `--resume <id|title|last>` (a title resolves as in [session titles](#session-titles); several matches are an error that lists them), `--no-save` (deletes the session after the run via `session/delete`; if the agent cannot delete sessions it is kept and a note goes to stderr), `--model <value>` (a value, name, or unique suffix of the agent's model option; a wrong value lists the choices), `--mode`/`--permission-mode ask|auto` with `--ask`/`--auto` shorthands, `--image <path>`, `--system <text>` (replaces the system prompt; needs the agent's `systemPrompt.mode.override` capability), `--timeout <dur>` (overall wall clock), `--cwd`, `--profile`, `--log`. `wist ask` starts the profile's agent itself rather than going through the daemon.

Permissions: when the agent asks (for example in `--ask` mode) and both stdin and stderr are a terminal without `--json`/`--quiet`, wist prompts on stderr and reads the answer from `/dev/tty` (`y`, `a`, `n` or an option number). `--prompt-permissions` allows that prompt with `--json`/`--quiet`. Otherwise the request is rejected (the agent's reject-once option) and stderr says so. Agent stderr goes to the same log as the UI.

## features

- streaming markdown: headings, lists, task lists, nested quotes, footnotes, image links, aligned wrapped tables, inline styles, LaTeX/MathJax equations (inline `$...$`/`\(...\)` and copyable 2D display `$$...$$`/`\[...\]`/` ```math `), and fenced code with syntax highlighting
- tool cards that show a status spinner, kind icon, duration and a collapsible output preview. `ctrl+o` expands the last card, `alt+e` expands all of them. `alt+o` or `/output hidden|preview|full` sets how much output cards show: `hidden` keeps only the head line (status, title, path, duration), for a compact transcript. `tool_output:` in the config sets the default, and `alt+i` still shows the last tool's full output in the side panel
- edits shown as syntax-highlighted line diffs with line numbers, context and +/- counts
- collapsed reasoning (`ctrl+t` shows it in full)
- a plan panel: a sidebar on wide terminals, inline on narrow ones (`alt+p`)
- a permission card with the diff or input, answered with `y` / `a` / `n`, the arrow keys or enter
- soft interrupt: enter during a turn queues the message and sends everything queued as one prompt when the turn ends. `shift+enter` sends it and anything queued right away, and the agent decides what happens to the running turn: towa cancels it, while agy ends it and keeps its background commands running. `esc` or `ctrl+c` interrupts
- code blocks get a `⧉ copy` button as soon as they finish. Click it, press `alt+1..9`, or run `/copy-code [n]`
- click and drag in the transcript to select text, which is copied on release
- `alt+/` or `/search` searches the transcript
- mermaid flowcharts and sequence diagrams drawn as boxes and arrows, with a side panel on `alt+i`
- images: `ctrl+v` attaches an image from the clipboard (wl-paste or xclip), dragging an image file into the terminal or pasting its path attaches it, and `@shot.png` sends it as an image. Backspace on an empty input removes the last one
- images in the side panel: an image placeholder (`🖼 #N …`) opens it on click or `alt+i`, and `[` / `]` cycle. Kitty graphics in kitty, ghostty and WezTerm (unicode placeholders inside tmux, so panes can split), sixel in foot, xterm and tmux clients that advertise it, colored half blocks elsewhere. `WIST_IMAGES=kitty|sixel|blocks|off` overrides
- clickable links (OSC 8) for markdown links, URLs and tool file paths, curly underlines on errors
- away notifications: when the terminal is unfocused, a finished turn or permission request sends a desktop and terminal notification (`notify = auto|off|desktop|terminal`)
- `ctrl+z` suspends wist (towa keeps running), `alt+x` or `/edit` writes the prompt in `$EDITOR`, `/paste` reads the terminal clipboard over OSC 52
- ASCII fallbacks for glyphs the terminal cannot show, and a 256-color palette without truecolor
- per-language syntax highlighting, nested lists, reference links
- sessions: a window creates its session with the first prompt, so opening and quitting wist stores none. `/fork`, `/rename`, `/archive`, `/delete`, `/back`, and delete/archive/rename keys in the session picker. The picker marks the sessions the daemon already has attached to a window ("connected", with the viewer count), so resuming one joins it instead of starting it fresh. Each row shows the session's last message (`❯` marks one you sent) and the time of its last message or turn: minutes within the hour, the clock time today, the weekday within a week, then the date. Opening, renaming or reloading a session does not change that time
- `/rewind [n]` continues the session from before its last `n` turns (default 1), and `/forward [n]` brings `n` of them back. A turn starts at a prompt you sent. The original session is not changed: wist switches to a fork of it without those turns, and each step replaces that fork, so going forward to the end returns to the original. Sending a prompt from a rewound fork keeps it as a session of its own, and `/forward` no longer applies. Files the dropped turns changed are not restored. It needs an agent whose fork can drop turns (towa's `dropTurns` fork setting)
- `/btw <question>` forks the session and asks the question in a new tmux pane. `/split` and `/split new` open a fork or a fresh session in a new pane
- `/stats` and the status bar show files and lines changed this session
- `/reload` restarts the wist window in place and resumes its session, so a newly installed wist binary and changes to `config.yaml` take effect. A running turn keeps going in the daemon and is attached again. The daemon keeps running its old binary; run `wist daemon stop` to restart it
- `/reload-agent` restarts the daemon's agent process for this window's profile and loads the current session again, so a change to the agent's config (its model list, for example) takes effect without leaving wist
- `~/.config/wist/config.yaml` (or `config.yml`; `config.toml` is no longer read): theme presets (dark, light, catppuccin-mocha, gruvbox, tokyonight, terminal, xresources; also `wist --theme NAME`), colors, remappable keys with conflict warnings, `spawn_hook`. `/theme`, `/keys`

  ```yaml
  profile: towa
  profiles:
    towa:
      command: [towa, "--models=claude:max/claude-opus-5-5"]
  spawn_hook: "tmux split-window -h {cmd}"
  notify: auto
  input_mode: vim   # or emacs (default)
  tool_output: hidden   # or preview (default) or full
  theme:
    preset: xresources
    accent: "#7aa2f7"
  keys:
    model_picker: ctrl+g
    theme_picker: [f2, alt+t]
  ```

  - `images: kitty|sixel|blocks|off` picks the image protocol when detection gets it wrong (`WIST_IMAGES` overrides). For example, st with the kitty graphics patch reports sixel, so set `images: kitty`.
  - With kitty graphics, images in the session (pasted or from the agent) show below their `🖼 #n` card, up to 12 rows tall, through the same placeholder cells. Clicking the card still opens the side panel.
  - Display math (`$$…$$`, `\[…\]`, ```` ```math ````) shows as a LaTeX-typeset image when the protocol is kitty and `latex` and `dvipng` are installed. The image goes through kitty unicode placeholder cells, so it scrolls with the transcript and works inside tmux (with `allow-passthrough on`). The text layout shows while LaTeX runs and whenever it fails. Set `math: text` to keep the text layout. Images are cached in `$XDG_CACHE_HOME/wist/math`.
  - `terminal`: only ANSI colors 0-15 and the terminal's default fg/bg, so it follows your terminal palette.
  - `xresources`: reads `xrdb -query` (500ms timeout), else parses `~/.Xresources` then `~/.Xdefaults` directly (works on Wayland; handles `!` comments, `#define`, `#include "file"`; `URxvt*color4` beats `*color4`). `WIST_XRESOURCES=path` overrides. Mapping: accent=color4, green=color2, red=color1, yellow=color3, user=color5, cyan=color6, dim=color8, text=foreground, code/panel/selection/diff backgrounds blended from background; missing keys fall back to `dark`.
- several agents in one daemon through [profiles](#profiles): `wist --profile agy`, `/profiles`
- a status bar with the model, a context meter, cost and the last turn's tokens
- fuzzy pickers for the model (`ctrl+g`), sessions (`ctrl+s`), history (`ctrl+r`) and `/config`
- `shift+tab` cycles the permission mode (auto/ask)
- `/` completion for local commands and the commands towa advertises
- `@` file completion from git. A mentioned file gets attached as a resource link
- a multi-line editor with emacs keys, a kill ring, history and bracketed paste. A paste of 5 or more lines, or 1000 or more characters, shows in the input as `[pasted N lines]` and is sent in full; backspace right after the label removes it, and `/edit` opens the full text
- vim keys in the input with `input_mode: vim` or `/vim`. Each prompt starts in insert mode, and esc switches to normal mode, which has a block cursor and a mode tag on the input border. Normal mode supports counts; motions `h l j k w b e W B E ge 0 ^ $ f t F T ; , gg G`; operators `d c y` with motions, `dd cc yy` and text objects (`iw aw i" a' i( a{ i[ i<` and similar); `x X D C s S Y p P r ~ J`; `i a I A o O`; `u`, `ctrl+r` and `.`; and visual mode with `v` and `V`. `j`/`k` on the first or last line browse history. Enter sends from either mode. In normal mode, esc interrupts a running turn. Other keys (arrows, ctrl keys) work as in emacs mode, but in normal mode `ctrl+r` redoes instead of searching history
- mouse wheel and page scrolling, with a terminal title that follows the session title, and `/copy` to copy over OSC 52

`/help` inside the app lists every key and command.

## development

```sh
go install ./cmd/wist   # or: go build ./cmd/wist
go vet ./... && go test ./...
```

`cmd/wist` only parses flags; the client lives under `pkg/`.
