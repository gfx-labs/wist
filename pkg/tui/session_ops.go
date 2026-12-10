package tui

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/gfx-labs/wist/pkg/sessions"
)

// --- soft interrupt -----------------------------------------------------

// interruptNote prefixes an urgent message so the model knows its previous
// turn was cut short on purpose.
const interruptNote = "[The user interrupted your previous turn to send this message. Take it into account and continue from where you were if it still makes sense.]\n\n"

// queuedPrompt merges the messages typed during a turn into one prompt.
// ACP has no steering field (towa's design notes say so too), so the
// best a client can do is send them together as soon as the turn ends.
func queuedPrompt(queue []string, urgent bool) string {
	var parts []string
	for _, q := range queue {
		if q = strings.TrimSpace(q); q != "" {
			parts = append(parts, q)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	text := strings.Join(parts, "\n\n")
	if urgent {
		text = interruptNote + text
	}
	return text
}

// submitEditor sends the editor's text. urgent, during a turn, cancels
// the turn and sends right after it stops.
func (u *UI) submitEditor(urgent bool) {
	// A trailing backslash continues the line, as in a shell.
	if n := len(u.ed.Buf); !urgent && n > 0 && u.ed.Cur == n && u.ed.Buf[n-1] == '\\' {
		u.ed.Buf = u.ed.Buf[:n-1]
		u.ed.Cur--
		u.ed.Insert("\n")
		return
	}
	text := u.ed.Text()
	u.ed.Clear()
	if urgent && strings.TrimSpace(text) == "" && len(u.queue) > 0 {
		// Promote what is already queued.
		u.urgent = true
		u.cancelTurn()
		return
	}
	u.submit(text)
	if urgent && u.busy && len(u.queue) > 0 {
		u.urgent = true
		u.cancelTurn()
		u.notify("interrupting to send now…")
	}
}

// sendQueued runs after a turn ends: everything queued goes out as one
// prompt.
func (u *UI) sendQueued() {
	if len(u.queue) == 0 {
		return
	}
	text := queuedPrompt(u.queue, u.urgent)
	u.queue, u.urgent = nil, false
	var moved []*block
	kept := u.blocks[:0]
	for _, b := range u.blocks {
		if b.queued {
			b.queued = false
			b.dirty()
			moved = append(moved, b)
			continue
		}
		kept = append(kept, b)
	}
	// Move them to the end so the transcript reads in order.
	u.blocks = append(kept, moved...)
	if text != "" {
		u.startTurn(text)
	}
}

// --- session operations -------------------------------------------------

func (u *UI) needIdle() bool {
	if u.session == "" {
		u.notify("no session yet")
		return false
	}
	if u.busy {
		u.notify("wait for the turn to end first")
		return false
	}
	return true
}

// fork copies the current session and calls done with the new id on the
// UI goroutine.
func (u *UI) fork(done func(id acp.SessionId)) {
	u.forkFrom(u.session, nil, done)
}

// forkFrom copies source, with meta on the request, and calls done with
// the new id on the UI goroutine.
func (u *UI) forkFrom(source acp.SessionId, meta map[string]any, done func(id acp.SessionId)) {
	if caps := u.init.AgentCapabilities; caps.SessionCapabilities.Fork == nil || !caps.LoadSession {
		u.info("this agent does not support forking and loading sessions")
		return
	}
	cwd := u.opts.Cwd
	go func() {
		resp, err := u.conn.UnstableForkSession(u.ctx, acp.UnstableForkSessionRequest{
			SessionId: acp.UnstableSessionId(source), Cwd: cwd, McpServers: []acp.UnstableMcpServer{}, Meta: meta,
		})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("fork: %v", err)
				return
			}
			done(acp.SessionId(resp.SessionId))
		})
	}()
}

// forkSession forks and switches this window to the fork.
func (u *UI) forkSession() {
	if !u.needIdle() {
		return
	}
	from := u.session
	u.fork(func(id acp.SessionId) {
		u.prevSession = from
		go func() {
			if u.loadSession(id) {
				u.post(func(u *UI) { u.info(fmt.Sprintf("forked from %s (/back returns)", from)) })
			}
		}()
	})
}

// resumeRef loads the session ref names: its id, its title or part of its
// title, in any working directory. Several matches open a picker of them.
// It runs off the UI goroutine.
func (u *UI) resumeRef(ref string, init acp.InitializeResponse) bool {
	if profile, target := u.foreignOwner(u.ctx, ref, u.opts.Profile.Name); profile != "" {
		u.post(func(u *UI) { u.resumeInProfile(profile, target) })
		return false
	}
	if init.AgentCapabilities.SessionCapabilities.List == nil {
		return u.loadSession(acp.SessionId(ref))
	}
	all, err := sessions.ListAll(u.ctx, u.conn.ListSessions, acp.ListSessionsRequest{})
	if err != nil {
		// A direct id can still work if the listing fails.
		u.post(func(u *UI) { u.errorf("list sessions: %v", agent.AuthError(err, init)) })
	}
	found := sessions.Find(all, ref)
	switch {
	case err != nil || len(found) == 0:
		// Not listed (or no listing): it may still be an id the agent
		// loads, such as an archived session's. The load reports a miss.
		return u.loadSession(acp.SessionId(ref))
	case len(found) == 1:
		return u.attachSession(found[0])
	default:
		u.post(func(u *UI) {
			u.openSessionPicker(ref, scopeAll, true, all)
		})
		return false
	}
}

// foreignOwner looks ref up in the daemon's stored sessions of every
// profile, as resumeRef matches it. When the matches all belong to one
// profile other than current, it returns that profile and the session to
// resume there: the match itself when there is one, else ref.
func (u *UI) foreignOwner(ctx context.Context, ref, current string) (string, acp.SessionInfo) {
	raw, err := u.conn.SendExtensionRequest(ctx, daemon.MethodSessions, map[string]any{})
	if err != nil {
		return "", acp.SessionInfo{}
	}
	var resp struct {
		Sessions []daemon.StoredSession `json:"sessions"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return "", acp.SessionInfo{}
	}
	owner := make(map[acp.SessionId]string, len(resp.Sessions))
	infos := make([]acp.SessionInfo, 0, len(resp.Sessions))
	for _, s := range resp.Sessions {
		title := s.Title
		infos = append(infos, acp.SessionInfo{SessionId: acp.SessionId(s.ID), Cwd: s.Cwd, Title: &title})
		owner[acp.SessionId(s.ID)] = s.Profile
	}
	found := sessions.Find(infos, ref)
	if len(found) == 0 {
		return "", acp.SessionInfo{}
	}
	profile := owner[found[0].SessionId]
	for _, s := range found[1:] {
		if owner[s.SessionId] != profile {
			return "", acp.SessionInfo{}
		}
	}
	if profile == "" || profile == current {
		return "", acp.SessionInfo{}
	}
	if len(found) == 1 {
		return profile, found[0]
	}
	return profile, acp.SessionInfo{SessionId: acp.SessionId(ref)}
}

// resumeInProfile opens s in a new pane on profile, the profile whose
// agent owns it; this window's agent cannot load it.
func (u *UI) resumeInProfile(profile string, s acp.SessionInfo) {
	if _, ok := u.cfg.Profiles[profile]; !ok {
		u.errorf("session %s belongs to profile %q, which is not configured", s.SessionId, profile)
		return
	}
	cwd := s.Cwd
	if cwd == "" {
		cwd = u.opts.Cwd
	}
	args := u.profileArgs(profile, cwd, "--resume", string(s.SessionId))
	if !u.canSpawn() {
		u.info(fmt.Sprintf("session %s belongs to profile %s; open it with: %s", s.SessionId, profile, shellJoin(append([]string{"wist"}, args...))))
		return
	}
	if err := u.spawnPane(args); err != nil {
		u.errorf("resume: %v", err)
		return
	}
	u.notify(fmt.Sprintf("opened %s in a new pane on profile %s", s.SessionId, profile))
}

// attachSession loads s, moving the window to the session's working
// directory unless --cwd chose one. It runs off the UI goroutine.
func (u *UI) attachSession(s acp.SessionInfo) bool {
	done := make(chan struct{})
	u.post(func(u *UI) {
		if s.Cwd != "" && s.Cwd != u.opts.Cwd && !u.opts.CwdSet {
			u.opts.Cwd, u.files = s.Cwd, nil
		}
		close(done)
	})
	select {
	case <-done:
		return u.loadSession(s.SessionId)
	case <-u.ctx.Done():
		return false
	}
}

// applyPendingTitle gives the session just created or loaded the title
// asked for before it existed.
func (u *UI) applyPendingTitle() {
	if t := u.pendingTitle; t != "" && u.session != "" {
		u.pendingTitle = ""
		u.renameSession(u.session, t)
	}
}

func (u *UI) renameSession(id acp.SessionId, title string) {
	if u.init.AgentCapabilities.SessionCapabilities.Title == nil {
		u.info("this agent does not support setting session titles")
		return
	}
	if title == "" {
		u.notify("usage: /rename <title>")
		return
	}
	if id == "" {
		// The first prompt creates the session; it gets the title then.
		u.pendingTitle, u.title = title, title
		u.notify("the session will be titled " + title)
		return
	}
	go func() {
		_, err := u.conn.UnstableSetSessionTitle(u.ctx, acp.UnstableSetSessionTitleRequest{SessionId: acp.UnstableSessionId(id), Title: title})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("rename: %v", err)
				return
			}
			if id == u.session {
				u.title = title
				u.sc.SetTitle("wist · " + title)
			}
			u.notify("renamed → " + title)
		})
	}()
}

func (u *UI) archiveSession(id acp.SessionId) {
	if u.init.AgentCapabilities.SessionCapabilities.Archive == nil {
		u.info("this agent does not support archiving sessions")
		return
	}
	go func() {
		_, err := u.conn.UnstableArchiveSession(u.ctx, acp.UnstableArchiveSessionRequest{SessionId: acp.UnstableSessionId(id)})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("archive: %v", err)
				return
			}
			u.notify("archived " + string(id))
			if id == u.session {
				u.info(fmt.Sprintf("session %s archived; /new to start another", id))
			}
		})
	}()
}

// confirmDelete asks yes/no in a picker before deleting.
func (u *UI) confirmDelete(id acp.SessionId, label string) {
	if u.init.AgentCapabilities.SessionCapabilities.Delete == nil {
		u.info("this agent does not support deleting sessions")
		return
	}
	items := []pickItem{{label: "no, keep it", value: "no"}, {label: "yes, delete " + label, value: "yes"}}
	u.openPicker("delete session "+label+"?", items, 0, func(it pickItem) {
		if it.value != "yes" {
			return
		}
		go func() {
			_, err := u.conn.DeleteSession(u.ctx, acp.DeleteSessionRequest{SessionId: id})
			u.post(func(u *UI) {
				if err != nil {
					u.errorf("delete: %v", err)
					return
				}
				u.notify("deleted " + label)
				if id == u.session {
					u.lastSession = ""
					go u.newSession()
				}
			})
		}()
	})
}

// --- /btw and /split ----------------------------------------------------

// childArgs are the wist arguments that recreate this window's agent setup
// in another process.
func (u *UI) childArgs(extra ...string) []string {
	return u.profileArgs(u.opts.Profile.Name, u.opts.Cwd, extra...)
}

// profileArgs are the wist arguments for a window on profile in cwd.
func (u *UI) profileArgs(profile, cwd string, extra ...string) []string {
	args := []string{"--cwd", cwd, "--socket", u.opts.Socket, "--profile", profile}
	if u.opts.NoMouse {
		args = append(args, "--no-mouse")
	}
	return append(args, extra...)
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@,+%", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

// spawnCommand builds the shell command that opens cmd in a new pane:
// the configured spawn_hook, or a tmux split next to this pane.
func spawnCommand(hook, cmd, tmux, pane string) (string, error) {
	if hook != "" {
		if strings.Contains(hook, "{cmd}") {
			return strings.ReplaceAll(hook, "{cmd}", shellQuote(cmd)), nil
		}
		return hook + " " + shellQuote(cmd), nil
	}
	if tmux == "" {
		return "", fmt.Errorf("not inside tmux and no spawn_hook configured")
	}
	target := ""
	if pane != "" {
		target = " -t " + shellQuote(pane)
	}
	return "tmux split-window -h" + target + " " + shellQuote(cmd), nil
}

// selfExecutable resolves the wist binary on PATH before falling back to
// os.Executable, because after a fresh install replaces the binary on Linux,
// os.Executable still points at the old deleted inode.
func selfExecutable() (string, error) {
	if len(os.Args) > 0 && os.Args[0] != "" {
		if p, err := exec.LookPath(os.Args[0]); err == nil {
			return p, nil
		}
	}
	return os.Executable()
}

// spawnPane starts another wist with args in a new pane.
func (u *UI) spawnPane(args []string) error {
	self, err := selfExecutable()
	if err != nil {
		self = "wist"
	}
	cmd := shellJoin(append([]string{self}, args...))
	sh, err := spawnCommand(u.cfg.SpawnHook, cmd, os.Getenv("TMUX"), os.Getenv("TMUX_PANE"))
	if err != nil {
		return err
	}
	out, err := exec.Command("sh", "-c", sh).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v %s", sh, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (u *UI) canSpawn() bool { return u.cfg.SpawnHook != "" || os.Getenv("TMUX") != "" }

// --- /reload ------------------------------------------------------------

// reloadWindow quits the loop so Run can restart this window with reexec.
// A running turn keeps going in the daemon and is attached again.
func (u *UI) reloadWindow() {
	if len(u.queue) > 0 {
		u.notify("queued prompts would be lost; wait for the turn to end first")
		return
	}
	u.restart, u.quit = true, true
}

// reexec replaces this process with a fresh wist that resumes the
// session, so a newly installed binary and the current config take
// effect. It returns only on failure.
func (u *UI) reexec() error {
	var extra []string
	if u.session != "" {
		extra = append(extra, "--resume", string(u.session))
	}
	if u.opts.Theme != "" {
		extra = append(extra, "--theme", u.opts.Theme)
	}
	self, err := selfExecutable()
	if err != nil {
		return err
	}
	if err := syscall.Exec(self, append([]string{os.Args[0]}, u.childArgs(extra...)...), os.Environ()); err != nil {
		return fmt.Errorf("reload %s: %w", self, err)
	}
	return nil
}

// btw asks a side question in a fork of the session, so the main session
// is left alone. With tmux (or a spawn_hook) the fork opens in a new pane;
// otherwise this window switches to the fork and /back returns.
func (u *UI) btw(question string) {
	if question == "" {
		u.notify("usage: /btw <question>")
		return
	}
	if u.session == "" {
		u.notify("no session yet")
		return
	}
	from := u.session
	u.fork(func(id acp.SessionId) {
		if u.canSpawn() {
			if err := u.spawnPane(u.childArgs("--resume", string(id), "--btw", "-p", question)); err != nil {
				u.errorf("btw: %v", err)
				return
			}
			u.notify("side question opened in a new pane")
			return
		}
		if u.busy {
			u.errorf("btw: not in tmux; wait for the turn to end to ask in this window")
			return
		}
		u.prevSession = from
		go func() {
			if !u.loadSession(id) {
				return
			}
			u.post(func(u *UI) {
				u.info(fmt.Sprintf("side session forked from %s · /back returns", from))
				u.askAside(question)
			})
		}()
	})
}

// split opens a fork of this session, or a fresh one, in a new pane.
func (u *UI) split(fresh bool) {
	if !u.canSpawn() {
		u.errorf("split: not inside tmux and no spawn_hook configured")
		return
	}
	if fresh {
		if err := u.spawnPane(u.childArgs()); err != nil {
			u.errorf("split: %v", err)
		}
		return
	}
	if u.session == "" {
		u.notify("no session yet")
		return
	}
	u.fork(func(id acp.SessionId) {
		if err := u.spawnPane(u.childArgs("--resume", string(id))); err != nil {
			u.errorf("split: %v", err)
			return
		}
		u.notify("fork " + string(id) + " opened in a new pane")
	})
}

func (u *UI) back() {
	if u.prevSession == "" {
		u.notify("nothing to go back to")
		return
	}
	if !u.needIdle() {
		return
	}
	id := u.prevSession
	u.prevSession = ""
	go u.loadSession(id)
}

// --- edit stats ---------------------------------------------------------

type fileDelta struct{ adds, dels int }

// editStats counts lines changed per file over the session. Each tool
// call's diffs are kept separately so repeated updates replace, not add.
type editStats struct {
	perTool map[acp.ToolCallId]map[string]fileDelta
	files   map[string]fileDelta
	adds    int
	dels    int
}

func (s *editStats) record(id acp.ToolCallId, content []acp.ToolCallContent) {
	cur := map[string]fileDelta{}
	for _, c := range content {
		d := c.Diff
		if d == nil {
			continue
		}
		old := ""
		if d.OldText != nil {
			old = *d.OldText
		}
		fd := cur[d.Path]
		a, r := diffCounts(old, d.NewText)
		fd.adds += a
		fd.dels += r
		cur[d.Path] = fd
	}
	if len(cur) == 0 {
		return
	}
	if s.perTool == nil {
		s.perTool = map[acp.ToolCallId]map[string]fileDelta{}
	}
	s.perTool[id] = cur
	s.files = map[string]fileDelta{}
	s.adds, s.dels = 0, 0
	for _, m := range s.perTool {
		for p, fd := range m {
			t := s.files[p]
			t.adds += fd.adds
			t.dels += fd.dels
			s.files[p] = t
			s.adds += fd.adds
			s.dels += fd.dels
		}
	}
}

func diffCounts(a, b string) (adds, dels int) {
	for _, op := range lineDiff(splitLines(a), splitLines(b)) {
		switch op.kind {
		case '+':
			adds++
		case '-':
			dels++
		}
	}
	return
}

// summary is a short form for the status bar, e.g. "3 files +42 -7".
func (s *editStats) summary() string {
	if len(s.files) == 0 {
		return ""
	}
	noun := "files"
	if len(s.files) == 1 {
		noun = "file"
	}
	return fmt.Sprintf("%d %s +%d -%d", len(s.files), noun, s.adds, s.dels)
}

func (s *editStats) report(cwd string) string {
	if len(s.files) == 0 {
		return "no edits in this session yet"
	}
	paths := make([]string, 0, len(s.files))
	for p := range s.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var b strings.Builder
	fmt.Fprintf(&b, "edits: %s\n", s.summary())
	for _, p := range paths {
		fd := s.files[p]
		rel := strings.TrimPrefix(strings.TrimPrefix(p, cwd), "/")
		fmt.Fprintf(&b, "  +%-5d -%-5d %s\n", fd.adds, fd.dels, rel)
	}
	return strings.TrimRight(b.String(), "\n")
}
