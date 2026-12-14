package tui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/editor"
)

// --- picker -------------------------------------------------------------

type pickItem struct {
	label, detail, value string
	current              bool
}

// picker is a filterable list overlay, like jcode's model and session
// pickers.
type picker struct {
	title  string
	items  []pickItem
	filter []rune
	shown  []int
	sel    int
	choose func(pickItem)
	// keys, when set, gets keys first with the selected item and reports
	// whether it handled them.
	keys func(*tcell.EventKey, pickItem) bool
}

func (u *UI) openPicker(title string, items []pickItem, sel int, choose func(pickItem)) {
	p := &picker{title: title, items: items, choose: choose}
	p.refilter()
	p.sel = min(sel, max(len(p.shown)-1, 0))
	u.picker = p
}

func (p *picker) refilter() {
	p.shown = p.shown[:0]
	q := strings.ToLower(string(p.filter))
	type scored struct{ i, s int }
	var hits []scored
	for i, it := range p.items {
		if s, ok := fuzzy(strings.ToLower(it.label+" "+it.detail), q); ok {
			hits = append(hits, scored{i, s})
		}
	}
	if q != "" {
		sort.SliceStable(hits, func(a, b int) bool { return hits[a].s < hits[b].s })
	}
	for _, h := range hits {
		p.shown = append(p.shown, h.i)
	}
	p.sel = 0
}

// fuzzy matches q as a subsequence of s. Lower scores are better: a
// contiguous or early match beats a scattered one.
func fuzzy(s, q string) (int, bool) {
	if q == "" {
		return 0, true
	}
	if i := strings.Index(s, q); i >= 0 {
		return i, true
	}
	score, si, last := 0, 0, -1
	for _, qc := range q {
		found := false
		for si < len(s) {
			c, size := utf8.DecodeRuneInString(s[si:])
			si += size
			if c == qc {
				if last >= 0 {
					score += si - size - last
				}
				last = si
				found = true
				break
			}
		}
		if !found {
			return 0, false
		}
	}
	return 1000 + score, true
}

func (u *UI) pickerKey(ev *tcell.EventKey) {
	p := u.picker
	if p.keys != nil && p.sel < len(p.shown) && p.keys(ev, p.items[p.shown[p.sel]]) {
		return
	}
	switch ev.Key() {
	case tcell.KeyEscape, tcell.KeyCtrlC:
		u.picker = nil
	case tcell.KeyEnter:
		u.picker = nil
		if p.sel < len(p.shown) {
			p.choose(p.items[p.shown[p.sel]])
		}
	case tcell.KeyUp, tcell.KeyCtrlP:
		if p.sel > 0 {
			p.sel--
		}
	case tcell.KeyDown, tcell.KeyCtrlN, tcell.KeyTab:
		if p.sel < len(p.shown)-1 {
			p.sel++
		}
	case tcell.KeyPgUp:
		p.sel = max(0, p.sel-10)
	case tcell.KeyPgDn:
		p.sel = min(len(p.shown)-1, p.sel+10)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if len(p.filter) > 0 {
			p.filter = p.filter[:len(p.filter)-1]
			p.refilter()
		}
	case tcell.KeyRune:
		p.filter = append(p.filter, ev.Rune())
		p.refilter()
	}
}

// --- completion ---------------------------------------------------------

// completion is the popup under the input for /commands and @files.
type completion struct {
	start int // rune index of the token being completed
	items []pickItem
	sel   int
}

type localCmd struct {
	name, desc string
}

var localCommands = []localCmd{
	{"help", "show keys and commands"},
	{"new", "start a new session"},
	{"resume", "[id or title] load a session, or pick one"},
	{"sessions", "pick a stored session to load"},
	{"model", "pick the model"},
	{"mode", "pick the permission mode"},
	{"config", "show and change session options"},
	{"auth", "show sign-in instructions or choose an authentication method"},
	{"clear", "clear the screen (the session keeps its history)"},
	{"compact", "ask the agent to compact the context"},
	{"cancel", "interrupt the running turn"},
	{"expand", "toggle expanding all tool output"},
	{"output", "[hidden|preview|full] how much tool output to show (no argument cycles)"},
	{"thinking", "toggle showing reasoning"},
	{"plan", "toggle the plan panel"},
	{"copy", "copy the last answer to the clipboard"},
	{"fork", "fork the session and switch to the fork"},
	{"back", "return to the session before /fork or /btw"},
	{"rewind", "[turns] continue from before the last turns (default 1), in a fork"},
	{"forward", "[turns] undo /rewind by that many turns (default 1)"},
	{"rename", "<title> rename the session"},
	{"archive", "archive the session"},
	{"delete", "delete the session (asks first)"},
	{"btw", "<question> ask a side question in a fork (new tmux pane)"},
	{"split", "open a fork in a new tmux pane (/split new: fresh session)"},
	{"stats", "files edited and lines changed this session"},
	{"theme", "pick a color theme"},
	{"edit", "compose the input in $VISUAL/$EDITOR"},
	{"paste", "paste text from the terminal clipboard (OSC 52)"},
	{"suspend", "suspend wist to the shell (fg resumes)"},
	{"keys", "list key bindings"},
	{"vim", "toggle vim keys in the input"},
	{"profiles", "open another agent profile in a new pane"},
	{"handoff", "[profile] continue this session on another profile's agent (new pane)"},
	{"cwd", "show the working directory"},
	{"info", "show session details"},
	{"log", "show where the agent's log is"},
	{"reload", "restart this window, picking up a new wist binary and config"},
	{"reload-agent", "restart the agent and reload its config"},
	{"quit", "exit"},
}

func (u *UI) updateCompletion() {
	u.comp = nil
	// This runs after every edit, so it also keeps the vim normal mode
	// cursor on a character. Normal mode has no completion.
	if u.ed.Mode() >= editor.ModeNormal {
		u.ed.VimClamp()
		return
	}
	buf := u.ed.Buf[:u.ed.Cur]
	start := len(buf)
	for start > 0 && !unicode.IsSpace(buf[start-1]) {
		start--
	}
	tok := string(buf[start:])
	switch {
	case strings.HasPrefix(tok, "/") && start == 0:
		end := u.ed.Cur
		for end < len(u.ed.Buf) && !unicode.IsSpace(u.ed.Buf[end]) {
			end++
		}
		full := string(u.ed.Buf[start:end])
		if len(full) > 1 && isSlashPath(full[1:]) {
			fullQ := strings.ToLower(full[1:])
			hasAgentMatch := false
			for _, c := range u.commands {
				if strings.HasPrefix(strings.ToLower(c.Name), fullQ) {
					hasAgentMatch = true
					break
				}
			}
			if !hasAgentMatch {
				break
			}
		}
		q := strings.ToLower(tok[1:])
		var items []pickItem
		seen := map[string]bool{}
		for _, c := range append(localCommands[:len(localCommands):len(localCommands)], renderCommands...) {
			if strings.HasPrefix(c.name, q) {
				items = append(items, pickItem{label: "/" + c.name, detail: c.desc, value: "/" + c.name + " "})
				seen[c.name] = true
			}
		}
		for _, c := range u.commands {
			if strings.HasPrefix(strings.ToLower(c.Name), q) && !seen[c.Name] {
				hint := c.Description
				if c.Input != nil && c.Input.Unstructured != nil {
					hint = "<" + c.Input.Unstructured.Hint + "> " + hint
				}
				items = append(items, pickItem{label: "/" + c.Name, detail: hint, value: "/" + c.Name + " "})
			}
		}
		if len(items) > 0 && !(len(items) == 1 && items[0].label == tok) {
			u.comp = &completion{start: start, items: items}
		}
	case strings.HasPrefix(tok, "@"):
		q := strings.ToLower(tok[1:])
		files := u.fileList()
		type hit struct {
			f string
			s int
		}
		var hits []hit
		for _, f := range files {
			if s, ok := fuzzy(strings.ToLower(f), q); ok {
				hits = append(hits, hit{f, s})
			}
		}
		sort.SliceStable(hits, func(a, b int) bool { return hits[a].s < hits[b].s })
		var items []pickItem
		for i, h := range hits {
			if i == 50 {
				break
			}
			items = append(items, pickItem{label: h.f, value: "@" + h.f + " "})
		}
		if len(items) > 0 {
			u.comp = &completion{start: start, items: items}
		}
	}
}

// fileList returns cached files under cwd, loading them off the UI
// goroutine with a bounded timeout so @ completion never stalls input.
func (u *UI) fileList() []string {
	if u.opts.SSH != "" {
		return nil
	}
	if u.files != nil {
		return u.files
	}
	if u.filesLoading {
		return nil
	}
	u.filesLoading = true
	cwd := u.opts.Cwd
	go func() {
		files := listProjectFiles(cwd)
		u.post(func(u *UI) {
			u.filesLoading = false
			if u.opts.Cwd == cwd {
				u.files = files
				u.updateCompletion()
			}
		})
	}()
	return nil
}

func listProjectFiles(cwd string) []string {
	files := []string{}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	out, err := exec.CommandContext(ctx, "git", "-C", cwd, "ls-files", "--cached", "--others", "--exclude-standard").Output()
	cancel()
	if err == nil {
		for _, f := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if f != "" {
				files = append(files, f)
			}
		}
		return files
	}
	_ = filepath.WalkDir(cwd, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(files) > 20000 {
			return filepath.SkipDir
		}
		name := d.Name()
		if d.IsDir() && p != cwd && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "target") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(cwd, p)
			files = append(files, rel)
		}
		return nil
	})
	return files
}

func (u *UI) acceptCompletion() {
	c := u.comp
	if c == nil || c.sel >= len(c.items) {
		return
	}
	ins := c.items[c.sel].value
	u.ed.Buf = append(u.ed.Buf[:c.start], append([]rune(ins), u.ed.Buf[u.ed.Cur:]...)...)
	u.ed.Cur = c.start + len([]rune(ins))
	u.comp = nil
}

// --- keys ---------------------------------------------------------------

func (u *UI) handleEvent(ev tcell.Event) {
	switch ev := ev.(type) {
	case *tcell.EventResize:
		u.sc.Sync()
		u.gfx.invalidate()
	case *tcell.EventFocus:
		u.handleFocus(ev)
	case *tcell.EventClipboard:
		u.handleClipboard(ev)
	case *tcell.EventPaste:
		u.pasting = ev.Start()
		if u.pasting {
			u.pasteBuf.Reset()
		} else {
			u.finishPaste()
		}
	case *tcell.EventMouse:
		if u.sp != nil {
			u.sessionPickerMouse(ev)
			return
		}
		if u.renderMouse(ev) {
			return
		}
		switch ev.Buttons() {
		case tcell.WheelUp:
			u.scroll += 3
		case tcell.WheelDown:
			u.scroll = max(0, u.scroll-3)
		}
	case *tcell.EventKey:
		u.handleKey(ev)
	}
}

func (u *UI) handleKey(ev *tcell.EventKey) {
	if u.pasting {
		switch ev.Key() {
		case tcell.KeyRune:
			u.pasteBuf.WriteRune(ev.Rune())
		// tcell reports CR as enter and LF as ctrl+j; finishPaste turns a
		// CR LF pair into one newline.
		case tcell.KeyEnter:
			u.pasteBuf.WriteByte('\r')
		case tcell.KeyCtrlJ:
			u.pasteBuf.WriteByte('\n')
		case tcell.KeyTab:
			u.pasteBuf.WriteString("    ")
		}
		return
	}
	if u.sp != nil {
		u.sessionPickerKey(ev)
		return
	}
	if ev.Key() == tcell.KeyBackspace || ev.Key() == tcell.KeyBackspace2 {
		if len(u.ed.Buf) == 0 && len(u.images) > 0 && u.picker == nil {
			u.images = u.images[:len(u.images)-1]
			u.notify("removed image")
			return
		}
		if u.picker == nil && u.deletePasteLabel() {
			u.updateCompletion()
			return
		}
	}
	if u.picker != nil {
		u.pickerKey(ev)
		return
	}
	if u.renderKey(ev) {
		return
	}
	if len(u.perms) > 0 && len(u.ed.Buf) == 0 && u.permKey(ev) {
		return
	}

	if u.ed.Mode() != editor.ModeOff && u.vimKey(ev) {
		u.updateCompletion()
		return
	}

	mod := ev.Modifiers()
	if u.comp != nil && u.comp.sel >= len(u.comp.items) {
		u.comp = nil
	}
	if u.comp != nil {
		switch ev.Key() {
		case tcell.KeyUp, tcell.KeyCtrlP:
			u.comp.sel = (u.comp.sel + len(u.comp.items) - 1) % len(u.comp.items)
			return
		case tcell.KeyDown, tcell.KeyCtrlN:
			u.comp.sel = (u.comp.sel + 1) % len(u.comp.items)
			return
		case tcell.KeyTab:
			u.acceptCompletion()
			u.updateCompletion()
			return
		case tcell.KeyEnter:
			if mod == 0 {
				// Enter on a /command runs it straight away.
				u.acceptCompletion()
				if t := strings.TrimSpace(u.ed.Text()); strings.HasPrefix(t, "/") && !strings.ContainsFunc(t, unicode.IsSpace) {
					u.ed.Clear()
					u.submit(t)
					return
				}
				u.updateCompletion()
				return
			}
		case tcell.KeyEscape:
			u.comp = nil
			return
		}
	}

	// Bound actions first, then the fixed editor keys.
	if name, ok := u.keymap.keys[eventKey(ev)]; ok {
		if a := actionByName(name); a != nil {
			a.run(u)
			if name == "cancel" {
				u.comp = nil
				return
			}
			u.updateCompletion()
			return
		}
	}

	switch ev.Key() {
	case tcell.KeyTab:
		if len(u.ed.Buf) == 0 {
			u.cycleMode()
		}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if mod&(tcell.ModAlt|tcell.ModCtrl) != 0 {
			u.ed.Cut(u.ed.WordLeft(), u.ed.Cur)
		} else {
			u.ed.Backspace()
		}
	case tcell.KeyDelete:
		u.ed.Delete()
	case tcell.KeyLeft:
		if mod&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			u.ed.Cur = u.ed.WordLeft()
		} else {
			u.ed.Left()
		}
	case tcell.KeyRight:
		if mod&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			u.ed.Cur = u.ed.WordRight()
		} else {
			u.ed.Right()
		}
	case tcell.KeyUp:
		u.ed.Up()
	case tcell.KeyDown:
		u.ed.Down()
	case tcell.KeyHome, tcell.KeyCtrlA:
		u.ed.Cur = u.ed.LineStart()
	case tcell.KeyEnd, tcell.KeyCtrlE:
		u.ed.Cur = u.ed.LineEnd()
	case tcell.KeyCtrlB:
		u.ed.Left()
	case tcell.KeyCtrlF:
		u.ed.Right()
	case tcell.KeyCtrlW:
		u.ed.Cut(u.ed.WordLeft(), u.ed.Cur)
	case tcell.KeyCtrlU:
		u.ed.Cut(u.ed.LineStart(), u.ed.Cur)
	case tcell.KeyCtrlK:
		u.ed.Cut(u.ed.Cur, u.ed.LineEnd())
	case tcell.KeyCtrlY:
		u.ed.Yank()
	case tcell.KeyCtrlP:
		u.ed.HistPrev()
	case tcell.KeyCtrlN:
		u.ed.HistNext()
	case tcell.KeyRune:
		if mod&tcell.ModAlt != 0 {
			switch ev.Rune() {
			case 'b':
				u.ed.Cur = u.ed.WordLeft()
			case 'f':
				u.ed.Cur = u.ed.WordRight()
			case 'd':
				u.ed.Cut(u.ed.Cur, u.ed.WordRight())
			}
			break
		}
		u.ed.Insert(string(ev.Rune()))
	}
	u.updateCompletion()
}

// vimKey handles the keys vim mode takes over and reports whether it did.
// Keys it leaves, such as enter, arrows and ctrl keys, work as in emacs
// mode.
func (u *UI) vimKey(ev *tcell.EventKey) bool {
	ed := &u.ed
	if ed.Mode() == editor.ModeInsert {
		return ev.Key() == tcell.KeyEscape && ed.VimEscape()
	}
	if eventKey(ev) == "ctrl+r" {
		ed.VimRedo()
		return true
	}
	switch ev.Key() {
	case tcell.KeyEscape:
		// With nothing to cancel, esc falls through to interrupt.
		return ed.VimEscape()
	case tcell.KeyRune:
		if ev.Modifiers()&(tcell.ModCtrl|tcell.ModAlt) == 0 {
			ed.VimKey(ev.Rune())
			return true
		}
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if ev.Modifiers() == 0 {
			ed.VimKey('h')
			return true
		}
	}
	return false
}

func (u *UI) ctrlCAction() {
	switch {
	case u.busy:
		u.cancelTurn()
	case len(u.ed.Buf) > 0:
		u.ed.Clear()
	case time.Since(u.ctrlC) < 2*time.Second:
		u.quit = true
	default:
		u.ctrlC = time.Now()
		u.notify("press ctrl+c again to quit")
	}
}

func (u *UI) pageSize() int {
	_, h := u.sc.Size()
	return max(1, h/2)
}

func (u *UI) toggleLastTool() {
	for i := len(u.blocks) - 1; i >= 0; i-- {
		if b := u.blocks[i]; b.kind == kindTool || b.kind == kindThought {
			b.expanded = !b.expanded
			b.dirty()
			return
		}
	}
}

// setToolOutput changes how much tool output the transcript shows. The
// render cache keys on the mode, so no block needs marking dirty.
func (u *UI) setToolOutput(m toolOutputMode) {
	u.toolOutput = m
	u.notify("tool output: " + m.String())
}

func (u *UI) pickHistory() {
	var items []pickItem
	for i := len(u.ed.Hist) - 1; i >= 0; i-- {
		h := u.ed.Hist[i]
		items = append(items, pickItem{label: strings.ReplaceAll(h, "\n", " ⏎ "), value: h})
	}
	if len(items) == 0 {
		u.notify("no history yet")
		return
	}
	u.openPicker("prompt history", items, 0, func(it pickItem) { u.ed.Set(it.value) })
}

func (u *UI) permKey(ev *tcell.EventKey) bool {
	p := u.perms[0]
	n := len(p.req.Options)
	if n == 0 {
		if ev.Key() == tcell.KeyEscape {
			u.answerPermission(-1)
			return true
		}
		return false
	}
	switch ev.Key() {
	case tcell.KeyUp, tcell.KeyLeft:
		p.sel = (p.sel + n - 1) % n
	case tcell.KeyDown, tcell.KeyRight, tcell.KeyTab:
		p.sel = (p.sel + 1) % n
	case tcell.KeyEnter:
		u.answerPermission(p.sel)
	case tcell.KeyEscape:
		u.answerPermission(-1)
	case tcell.KeyRune:
		r := ev.Rune()
		if r >= '1' && r <= '9' && int(r-'1') < n {
			u.answerPermission(int(r - '1'))
			return true
		}
		want := map[rune][]acp.PermissionOptionKind{
			'y': {acp.PermissionOptionKindAllowOnce},
			'a': {acp.PermissionOptionKindAllowAlways},
			'n': {acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways},
		}[r]
		for _, k := range want {
			for i, o := range p.req.Options {
				if o.Kind == k {
					u.answerPermission(i)
					return true
				}
			}
		}
		return false
	default:
		return false
	}
	return true
}

// --- slash commands -----------------------------------------------------

// splitSlash splits a leading-slash input into its first whitespace-delimited
// token (without the leading "/") and the trimmed remainder.
func splitSlash(text string) (name, arg string, ok bool) {
	rest, ok := strings.CutPrefix(text, "/")
	if !ok {
		return "", "", false
	}
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		return rest[:i], strings.TrimSpace(rest[i:]), true
	}
	return rest, "", true
}

// isSlashPath reports whether a leading-slash token (without the leading "/")
// looks like a filesystem path or non-command slash prefix rather than a slash
// command name.
func isSlashPath(name string) bool {
	if name == "" || strings.Contains(name, "/") {
		return true
	}
	if p := strings.TrimRight(name, ".,:;!?)]}\"'"); p != "" {
		if _, err := os.Lstat("/" + p); err == nil || errors.Is(err, fs.ErrPermission) {
			return true
		}
	}
	return false
}

// localCommand runs a client side command. It reports false for commands
// or normal messages (such as filepaths) the agent should receive.
func (u *UI) localCommand(text string) bool {
	name, arg, ok := splitSlash(text)
	if !ok {
		return false
	}
	switch name {
	case "help", "?":
		u.addBlock(&block{kind: kindAgent, text: helpText(u)})
	case "auth":
		u.pickAuth()
	case "new":
		if !u.connected || u.authenticating {
			u.info("wait for the agent to connect or finish authenticating")
			return true
		}
		if u.busy {
			u.notify("wait for the turn to end first")
			return true
		}
		go u.newSession()
	case "resume", "load":
		if !u.init.AgentCapabilities.LoadSession {
			u.info("the agent cannot load sessions")
			return true
		}
		if arg != "" {
			if u.busy {
				u.notify("wait for the turn to end first")
				return true
			}
			go u.resumeRef(arg, u.init)
		} else {
			u.pickSession()
		}
	case "sessions":
		if !u.init.AgentCapabilities.LoadSession {
			u.info("the agent cannot load sessions")
			return true
		}
		if arg != "" {
			u.openSessionPicker(arg, scopeAll, true, nil)
		} else {
			u.pickSession()
		}
	case "model":
		m := u.modelOption()
		switch {
		case arg == "":
			u.pickModel()
		case m == nil:
			u.noOption("model")
		default:
			u.setOption(m.Id, acp.SessionConfigValueId(arg))
		}
	case "mode":
		m := u.modeOption()
		switch {
		case m == nil:
			u.noOption("mode")
		case arg != "":
			u.setOption(m.Id, matchOptionValue(m, arg))
		default:
			u.pickOption(m)
		}
	case "config", "settings":
		u.pickConfig()
	case "edit":
		u.editInEditor()
	case "paste":
		u.requestClipboard(false)
	case "suspend":
		u.suspend()
	case "clear":
		u.blocks = nil
		u.tools = map[acp.ToolCallId]*block{}
		u.scroll = 0
		u.rs.sel = selection{}
		u.rs.search = searchState{}
	case "cancel", "stop":
		u.cancelTurn()
	case "expand":
		u.expandAll = !u.expandAll
	case "output":
		if arg == "" {
			u.setToolOutput(u.toolOutput.next())
		} else if m, ok := parseToolOutput(arg); ok {
			u.setToolOutput(m)
		} else {
			u.notify("usage: /output hidden|preview|full")
		}
	case "thinking":
		u.showThinking = !u.showThinking
	case "plan":
		u.planHidden = !u.planHidden
	case "copy":
		for i := len(u.blocks) - 1; i >= 0; i-- {
			if u.blocks[i].kind == kindAgent {
				u.setClipboard(u.blocks[i].text)
				u.notify("copied last answer")
				return true
			}
		}
		u.notify("nothing to copy")
	case "fork":
		u.forkSession()
	case "back":
		u.back()
	case "rewind", "forward":
		u.rewindCommand(arg, name == "forward")
	case "rename", "title":
		id := u.session
		if rest, ok := strings.CutPrefix(arg, "--id "); ok {
			sid, title, _ := strings.Cut(strings.TrimSpace(rest), " ")
			id, arg = acp.SessionId(sid), strings.TrimSpace(title)
		}
		u.renameSession(id, arg)
	case "archive":
		if u.needIdle() {
			u.archiveSession(u.session)
		}
	case "delete":
		if u.needIdle() {
			label := string(u.session)
			if u.title != "" {
				label = u.title
			}
			u.confirmDelete(u.session, label)
		}
	case "btw":
		u.btw(arg)
	case "split":
		u.split(arg == "new")
	case "stats":
		u.info(u.editStats.report(u.opts.Cwd))
	case "theme":
		if arg != "" {
			u.setTheme(arg)
		} else {
			u.pickTheme()
		}
	case "keys", "keybindings":
		u.addBlock(&block{kind: kindAgent, text: u.keysText()})
	case "vim":
		on := u.ed.Mode() == editor.ModeOff
		u.ed.SetVim(on)
		u.notify(fmt.Sprintf("vim keys: %v", on))
	case "profiles", "profile":
		u.pickProfile()
	case "handoff":
		u.handoff(arg)
	case "cwd":
		u.info(u.opts.Cwd)
	case "info":
		u.info(u.sessionInfo())
	case "log":
		u.info("agent stderr goes to " + u.agentLog())
	case "reload":
		u.reloadWindow()
	case "reload-agent":
		u.reloadAgent()
	case "quit", "exit", "q":
		u.quit = true
	default:
		if u.renderCommand(name, arg) {
			return true
		}
		for _, c := range u.commands {
			if c.Name == name {
				return false
			}
		}
		if name == "compact" || isSlashPath(name) {
			return false
		}
		u.errorf("unknown command /%s (try /help)", name)
	}
	return true
}

func matchOptionValue(s *acp.SessionConfigOptionSelect, arg string) acp.SessionConfigValueId {
	choices := selectChoices(s)
	for _, c := range choices {
		if string(c.Value) == arg {
			return c.Value
		}
	}
	for _, c := range choices {
		if strings.EqualFold(string(c.Value), arg) {
			return c.Value
		}
	}
	for _, c := range choices {
		if strings.EqualFold(c.Name, arg) {
			return c.Value
		}
	}
	return acp.SessionConfigValueId(arg)
}

func (u *UI) agentLog() string {
	if u.opts.SSH != "" {
		return "${XDG_STATE_HOME:-$HOME/.local/state}/wist/" + u.opts.Profile.Name + ".log on " + u.opts.SSH
	}
	return agent.DefaultLog(u.opts.Profile.Name)
}

func (u *UI) sessionInfo() string {
	var b strings.Builder
	if u.opts.SSH != "" {
		fmt.Fprintf(&b, "ssh: %s\n", u.opts.SSH)
	}
	fmt.Fprintf(&b, "agent: %s\nsession: %s\ncwd: %s\n", u.agentName, u.session, u.opts.Cwd)
	if u.title != "" {
		fmt.Fprintf(&b, "title: %s\n", u.title)
	}
	for _, o := range u.options {
		if o.Select != nil {
			fmt.Fprintf(&b, "%s: %s\n", o.Select.Name, currentName(o.Select))
		}
		if o.Boolean != nil {
			fmt.Fprintf(&b, "%s: %v\n", o.Boolean.Name, o.Boolean.CurrentValue)
		}
	}
	if u.ctxSize > 0 {
		fmt.Fprintf(&b, "context: %s / %s\n", fmtTokens(u.ctxUsed), fmtTokens(u.ctxSize))
	}
	if u.cost != nil {
		fmt.Fprintf(&b, "cost: %.4f %s\n", u.cost.Amount, u.cost.Currency)
	}
	return strings.TrimRight(b.String(), "\n")
}

func helpText(u *UI) string {
	var b strings.Builder
	b.WriteString("## keys\n\n")
	b.WriteString("| key | action |\n|---|---|\n")
	for _, a := range actions {
		if keys := u.keymap.bindings(a.name); len(keys) > 0 {
			fmt.Fprintf(&b, "| %s | %s |\n", strings.Join(keys, ", "), a.desc)
		}
	}
	for _, k := range [][2]string{
		{"`\\`+enter", "newline"},
		{"tab", "complete, or cycle mode on an empty line"},
		{"up/down, ctrl+p/n", "history"},
		{"wheel", "scroll"},
		{"ctrl+w/u/k/y", "kill word/line, yank"},
		{"/vim", "vim keys: esc for normal mode, i/a/o to insert, u and ctrl+r undo and redo"},
		{"session picker", "edit actions are shown when the agent supports them"},
	} {
		fmt.Fprintf(&b, "| %s | %s |\n", k[0], k[1])
	}
	if u.opts.SSH == "" {
		b.WriteString("| @path | attach a file |\n")
	}
	b.WriteString("\n## commands\n\n")
	for _, c := range append(localCommands[:len(localCommands):len(localCommands)], renderCommands...) {
		fmt.Fprintf(&b, "- `/%s` %s\n", c.name, c.desc)
	}
	if len(u.commands) > 0 {
		b.WriteString("\n## agent commands\n\n")
		for _, c := range u.commands {
			fmt.Fprintf(&b, "- `/%s` %s\n", c.Name, c.Description)
		}
	}
	return b.String()
}

func homeRel(p string) string {
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

// finishPaste inserts a bracketed paste. A paste that is just the path of
// an image file, as dragging a file into the terminal gives, attaches the
// image instead.
func (u *UI) finishPaste() {
	text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(u.pasteBuf.String())
	u.pasteBuf.Reset()
	if u.sp != nil {
		u.sessionPickerPaste(text)
		return
	}
	if u.imagesOK && u.opts.SSH == "" {
		if p := pastedImagePath(text, u.opts.Cwd); p != "" {
			if a, err := imageFile(p); err == nil {
				u.attach(a)
				return
			}
		}
	}
	u.insertPaste(text)
	u.updateCompletion()
}
