package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/config"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/gfx-labs/wist/pkg/editor"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/gfx-labs/wist/pkg/sessions"
)

// UI owns all state. Only the loop goroutine touches it; other goroutines
// hand it work with post.
type UI struct {
	opts  Options
	sc    tcell.Screen
	conn  *acp.ClientSideConnection
	ctx   context.Context
	funcs chan func(*UI)
	quit  bool

	// reload restarts the agent process and reconnects, so a config change
	// is picked up. run sets it; nil means reload is unavailable.
	reload    func(acp.SessionId)
	reloading bool
	// restart makes Run replace this process with a fresh wist that
	// resumes the session, for /reload.
	restart bool
	// pendingTitle titles the next session the window creates or loads:
	// --title, or /rename before the first prompt.
	pendingTitle string

	// connection and session
	agentName      string
	init           acp.InitializeResponse
	authenticating bool
	forkPromptOK   bool
	connected      bool // initialize finished
	session        acp.SessionId
	sessionGen     uint64 // incremented on every resetSession to ignore superseded loads
	lastSession    string
	title          string
	options        []acp.SessionConfigOption
	// adopted is the session whose running turn this window did not start
	// but shows as busy (see sessionChanged).
	adopted acp.SessionId
	// pendingOptions are option values picked before the window has a
	// session, set on the session the first prompt creates.
	pendingOptions []acp.SetSessionConfigOptionRequest
	modeID         string
	commands       []acp.AvailableCommand
	plan           []acp.PlanEntry
	ctxUsed        int
	ctxSize        int
	cost           *acp.Cost
	turnUsage      *acp.Usage

	// transcript
	blocks []*block
	tools  map[acp.ToolCallId]*block
	scroll int // lines scrolled up from the bottom; 0 follows output

	// turn
	busy      bool
	turnStart time.Time
	queue     []string // soft interrupts, sent as one prompt when the turn ends
	urgent    bool     // the queue is sent with an interruption note after a cancel
	lastStop  string

	// config, keys and theme
	cfg       config.Config
	keymap    keymap
	themeName string

	// session ops
	prevSession acp.SessionId // where /back returns after /fork or an in-window /btw

	// edit stats; statsSummary is a short form for the status bar
	editStats    editStats
	statsSummary string

	// input
	ed           editor.Editor
	pasting      bool
	pasteBuf     strings.Builder // a paste, inserted when it ends
	images       []attachment    // images sent with the next prompt
	imagesOK     bool            // the agent takes image prompts
	comp         *completion
	files        []string
	filesLoading bool

	// overlays
	picker  *picker
	perms   []*permission
	ctrlC   time.Time
	flash   string
	flashAt time.Time

	expandAll    bool
	showThinking bool
	planHidden   bool
	toolOutput   toolOutputMode

	// rendering and terminal state (owned by this UI instance)
	rs       renderState
	imgs     imageStore
	gfx      gfxState
	term     termCapState
	branch   branchCacheState
	focused  bool
	tick     *time.Ticker
	clipWant string // "text" or "image" while an OSC 52 read is pending
	clipAt   time.Time
}

func newUI(o Options, cfg config.Config) (*UI, error) {
	sc, err := tcell.NewScreen()
	if err != nil {
		return nil, err
	}
	if err := sc.Init(); err != nil {
		return nil, err
	}
	sc.EnablePaste()
	sc.EnableFocus()
	if !o.NoMouse {
		sc.EnableMouse(tcell.MouseButtonEvents)
	}
	sc.SetCursorStyle(tcell.CursorStyleSteadyBar)
	sc.SetTitle("wist")
	u := &UI{
		opts:   o,
		sc:     sc,
		funcs:  make(chan func(*UI), 4096),
		tools:  map[acp.ToolCallId]*block{},
		cfg:    cfg,
		keymap: buildKeymap(cfg.Keys),
		// Terminals without focus reporting never send events, so assume focus.
		focused:      true,
		pendingTitle: o.Title,
	}
	u.imgs.onEvict = func(im *storedImage) { u.gfx.forget(im) }
	u.imgs.onAdd = func() {
		if u.rs.panel.mode != "tool" {
			u.rs.panel.mode = "image"
		}
	}
	u.ed.SetVim(cfg.InputMode == "vim")
	u.gfx.init(sc)
	u.enableMathImages()
	u.enableInlineImages()
	if m, ok := parseToolOutput(cfg.ToolOutput); ok {
		u.toolOutput = m
	}
	if o.Theme != "" {
		cfg.Theme = o.Theme
	}
	u.themeName = cfg.Theme
	if u.themeName == "" {
		u.themeName = "dark"
	}
	warnings := append(append([]string{}, cfg.Warnings...), render.ApplyTheme(cfg.Theme, cfg.Colors)...)
	warnings = append(warnings, u.keymap.warnings...)
	for _, w := range warnings {
		u.addBlock(&block{kind: kindNotice, text: w})
	}
	return u, nil
}

func (u *UI) post(f func(*UI)) {
	if u.ctx == nil {
		u.funcs <- f
		return
	}
	select {
	case u.funcs <- f:
	case <-u.ctx.Done():
	}
}

func (u *UI) loop() error {
	defer u.sc.Fini()
	defer u.gfx.cleanup()
	events := make(chan tcell.Event, 256)
	stop := make(chan struct{})
	defer close(stop)
	go u.sc.ChannelEvents(events, stop)
	u.tick = time.NewTicker(u.tickInterval())
	defer u.tick.Stop()
	// Streaming updates draw at most once a frame. A pending frame timer
	// fires the deferred draw.
	var lastDraw time.Time
	frame := time.NewTimer(time.Hour)
	frame.Stop()
	framePending := false
	u.draw()
	for !u.quit {
		fromFuncs := false
		select {
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			u.handleEvent(ev)
			// Drain whatever else is pending before drawing once.
			// HasPendingEvent catches events tcell has parsed but not yet
			// handed to the channel; the wait for them is bounded.
			for waits := 0; ; {
				select {
				case ev := <-events:
					u.handleEvent(ev)
					continue
				default:
				}
				if waits >= 5 || u.quit || !u.sc.HasPendingEvent() {
					break
				}
				waits++
				time.Sleep(time.Millisecond)
			}
		case f := <-u.funcs:
			fromFuncs = true
			f(u)
			for drained := false; !drained; {
				select {
				case f := <-u.funcs:
					f(u)
				default:
					drained = true
				}
			}
		case <-frame.C:
			framePending = false
		case <-u.tick.C:
			if !u.busy && len(u.perms) == 0 && u.flash == "" {
				continue
			}
			if u.flash != "" && time.Since(u.flashAt) > 3*time.Second {
				u.flash = ""
			}
		}
		if u.quit {
			break
		}
		if fromFuncs {
			if framePending {
				continue
			}
			if wait := frameWait(lastDraw, time.Now()); wait > 0 {
				framePending = true
				frame.Reset(wait)
				continue
			}
		}
		u.draw()
		lastDraw = time.Now()
	}
	return nil
}

// frameInterval caps streaming redraws at about 60 per second.
const frameInterval = 16 * time.Millisecond

// frameWait is how long to defer a draw so draws stay frameInterval apart.
func frameWait(last, now time.Time) time.Duration {
	if d := now.Sub(last); d < frameInterval {
		return frameInterval - d
	}
	return 0
}

func (u *UI) notify(msg string) {
	u.flash, u.flashAt = msg, time.Now()
}

// --- connection ---------------------------------------------------------

// connect initializes the connection and opens resume, or a new session
// when resume is empty. prompt is sent once the session exists.
func (u *UI) connect(ctx context.Context, resume acp.SessionId, prompt string, aside bool) {
	if u.ctx == nil {
		u.ctx = ctx
	}
	title := "wist"
	init, err := u.conn.Initialize(ctx, acp.InitializeRequest{
		Meta:            map[string]any{daemon.ProfileMeta: u.opts.Profile.Name},
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "wist", Title: &title, Version: "0.1.0"},
		ClientCapabilities: acp.ClientCapabilities{
			Plan: &acp.PlanCapabilities{},
			Session: &acp.ClientSessionCapabilities{
				Compaction:    &acp.CompactionCapabilities{},
				ConfigOptions: &acp.SessionConfigOptionsCapabilities{Boolean: &acp.BooleanConfigOptionCapabilities{}},
				Notices:       &acp.NoticeCapabilities{},
			},
		},
	})
	if err != nil {
		u.post(func(u *UI) {
			u.errorf("initialize: %v (agent log: %s)", agent.AuthError(err, init), agent.DefaultLog(u.opts.Profile.Name))
		})
		return
	}
	u.post(func(u *UI) {
		u.connected = true
		u.init = init
		u.imagesOK = init.AgentCapabilities.PromptCapabilities.Image
		u.forkPromptOK = supportsForkPrompt(init.AgentCapabilities.SessionCapabilities.Fork)
		if init.AgentInfo != nil {
			u.agentName = init.AgentInfo.Name + " " + init.AgentInfo.Version
		}
	})
	// Follow busy state, so a turn already running in a loaded session shows.
	_, _ = u.conn.SendExtensionRequest(ctx, daemon.MethodWatch, map[string]any{})
	if resume != "" {
		if !init.AgentCapabilities.LoadSession {
			u.post(func(u *UI) { u.info("the agent cannot load sessions") })
			return
		}
		if !u.resumeRef(string(resume), init) {
			return
		}
	}
	// Without a resume the window starts no session until it needs one, so
	// opening and quitting wist stores nothing. The options a session of
	// this profile last offered let the pickers work before then.
	u.fetchOptionTemplate()
	if prompt != "" {
		if aside && resume != "" {
			u.post(func(u *UI) { u.askAside(prompt) })
		} else {
			u.post(func(u *UI) { u.submit(prompt) })
		}
	}
}

// reloadAgent restarts the agent process and reconnects to it, loading the
// current session again. The agent reads its config at start, so this is
// how a config change takes effect.
func (u *UI) reloadAgent() {
	switch {
	case u.reload == nil:
		u.notify("reload is not available")
	case u.busy:
		u.notify("wait for the turn to end first")
	case u.session == "":
		u.notify("no session yet")
	case !u.init.AgentCapabilities.LoadSession:
		u.info("the agent cannot load sessions after a restart")
	case u.reloading:
		u.notify("already reloading")
	default:
		u.reloading = true
		u.notify("reloading the agent")
		u.reload(u.session)
	}
}

// fetchOptionTemplate shows the profile's last offered config options
// while the window has no session. It runs off the UI goroutine.
func (u *UI) fetchOptionTemplate() {
	raw, err := u.conn.SendExtensionRequest(u.ctx, daemon.MethodOptions, map[string]any{})
	if err != nil {
		return // an older daemon; the pickers wait for the session
	}
	var r struct {
		ConfigOptions []acp.SessionConfigOption `json:"configOptions"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return
	}
	u.post(func(u *UI) {
		if u.session == "" && u.options == nil {
			u.options = r.ConfigOptions
		}
	})
}

// createSession creates a session and sets the options picked before it
// existed. It runs off the UI goroutine.
func (u *UI) createSession(cwd string, init acp.InitializeResponse, pending []acp.SetSessionConfigOptionRequest) (acp.NewSessionResponse, error) {
	resp, err := u.conn.NewSession(u.ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		return resp, fmt.Errorf("new session: %w", agent.AuthError(err, init))
	}
	for _, req := range pending {
		var id acp.SessionConfigId
		switch {
		case req.ValueId != nil:
			req.ValueId.SessionId, id = resp.SessionId, req.ValueId.ConfigId
		case req.Boolean != nil:
			req.Boolean.SessionId, id = resp.SessionId, req.Boolean.ConfigId
		}
		set, err := u.conn.SetSessionConfigOption(u.ctx, req)
		if err != nil {
			return resp, fmt.Errorf("set %s on the new session: %w", id, err)
		}
		resp.ConfigOptions = set.ConfigOptions
	}
	return resp, nil
}

// newSession and loadSession run off the UI goroutine.
func (u *UI) newSession() {
	type snap struct {
		cwd     string
		init    acp.InitializeResponse
		pending []acp.SetSessionConfigOptionRequest
	}
	done := make(chan snap, 1)
	u.post(func(u *UI) { done <- snap{u.opts.Cwd, u.init, u.takePendingOptions()} })
	var s snap
	select {
	case s = <-done:
	case <-u.ctx.Done():
		return
	}
	resp, err := u.createSession(s.cwd, s.init, s.pending)
	u.post(func(u *UI) {
		if resp.SessionId != "" {
			u.adoptSession(resp)
			u.info(fmt.Sprintf("new session %s in %s", resp.SessionId, u.opts.Cwd))
		}
		if err != nil {
			u.errorf("%v", err)
		}
	})
}

// takePendingOptions returns and clears the options picked before the
// session existed.
func (u *UI) takePendingOptions() []acp.SetSessionConfigOptionRequest {
	p := u.pendingOptions
	u.pendingOptions = nil
	return p
}

// applyPendingOptions sends options picked while a session was being
// created, after takePendingOptions already ran.
func (u *UI) applyPendingOptions() {
	if u.session == "" {
		return
	}
	for _, req := range u.takePendingOptions() {
		switch {
		case req.ValueId != nil:
			u.setOption(req.ValueId.ConfigId, req.ValueId.Value)
		case req.Boolean != nil:
			u.setBool(req.Boolean.ConfigId, req.Boolean.Value)
		}
	}
}

// adoptSession switches to a freshly created session and takes its
// config options.
func (u *UI) adoptSession(resp acp.NewSessionResponse) {
	u.resetSession(resp.SessionId)
	u.options = resp.ConfigOptions
	if resp.Modes != nil {
		u.modeID = string(resp.Modes.CurrentModeId)
	}
	u.applyPendingTitle()
	u.applyPendingOptions()
}

func (u *UI) loadSession(id acp.SessionId) bool {
	// Updates replayed during load arrive before the response, so the
	// transcript is reset first.
	type snap struct {
		cwd string
		gen uint64
	}
	done := make(chan snap, 1)
	u.post(func(u *UI) {
		u.resetSession(id)
		done <- snap{cwd: u.opts.Cwd, gen: u.sessionGen}
	})
	var s snap
	select {
	case s = <-done:
	case <-u.ctx.Done():
		return false
	}
	resp, err := u.conn.LoadSession(u.ctx, acp.LoadSessionRequest{SessionId: id, Cwd: s.cwd, McpServers: []acp.McpServer{}})
	u.post(func(u *UI) {
		if u.sessionGen != s.gen {
			return // superseded by a newer session switch
		}
		if err != nil {
			u.errorf("load session %s: %v", id, agent.AuthError(err, u.init))
			if u.session == id {
				// Leave no dead session behind; the next prompt starts one.
				u.session, u.lastSession = "", ""
			}
			return
		}
		u.options = resp.ConfigOptions
		if resp.Modes != nil {
			u.modeID = string(resp.Modes.CurrentModeId)
		}
		u.info(fmt.Sprintf("resumed session %s", id))
		u.applyPendingTitle()
	})
	return err == nil
}

func (u *UI) resetSession(id acp.SessionId) {
	u.sessionGen++
	u.session = id
	u.lastSession = string(id)
	u.blocks = nil
	u.tools = map[acp.ToolCallId]*block{}
	u.plan = nil
	u.title = ""
	u.ctxUsed, u.ctxSize, u.cost, u.turnUsage = 0, 0, nil, nil
	u.scroll = 0
	u.editStats, u.statsSummary = editStats{}, ""
	u.files = nil
	u.gfx.cleanup()
	u.imgs.reset()
	u.rs.resetSession()
	if u.sc != nil {
		u.sc.SetTitle("wist")
	}
}

// --- transcript ---------------------------------------------------------

func (u *UI) addBlock(b *block) *block {
	b.dirty()
	u.blocks = append(u.blocks, b)
	return b
}

func (u *UI) info(s string) { u.addBlock(&block{kind: kindInfo, text: s}) }
func (u *UI) errorf(f string, a ...any) {
	u.addBlock(&block{kind: kindError, text: fmt.Sprintf(f, a...)})
}
func (u *UI) last() *block { return u.lastOf(-1) }
func (u *UI) lastOf(kind blockKind) *block {
	if len(u.blocks) == 0 {
		return nil
	}
	b := u.blocks[len(u.blocks)-1]
	if kind >= 0 && b.kind != kind {
		return nil
	}
	return b
}

// appendText streams a chunk into the trailing block of kind, or starts one.
func (u *UI) appendText(kind blockKind, c acp.ContentBlock) {
	text := contentText(c, &u.imgs)
	if text == "" {
		return
	}
	b := u.lastOf(kind)
	if b == nil || b.queued {
		b = u.addBlock(&block{kind: kind})
	}
	b.text += text
	b.dirty()
}

func (u *UI) applyUpdate(n acp.SessionNotification) {
	if n.SessionId != u.session {
		return
	}
	up := n.Update
	switch {
	case up.AgentMessageChunk != nil:
		u.appendText(kindAgent, up.AgentMessageChunk.Content)
	case up.AgentThoughtChunk != nil:
		u.appendText(kindThought, up.AgentThoughtChunk.Content)
	case up.UserMessageChunk != nil:
		u.appendText(kindUser, up.UserMessageChunk.Content)
	case up.ToolCall != nil:
		t := up.ToolCall
		b := u.tools[t.ToolCallId]
		if b == nil {
			b = u.addBlock(&block{kind: kindTool, toolID: t.ToolCallId, started: time.Now()})
			u.tools[t.ToolCallId] = b
		}
		b.title, b.toolKind, b.status = t.Title, t.Kind, t.Status
		b.content, b.locations, b.rawInput = t.Content, t.Locations, t.RawInput
		if b.status == "" {
			b.status = acp.ToolCallStatusPending
		}
		u.finishTool(b)
		b.dirty()
	case up.ToolCallUpdate != nil:
		t := up.ToolCallUpdate
		b := u.tools[t.ToolCallId]
		if b == nil {
			b = u.addBlock(&block{kind: kindTool, toolID: t.ToolCallId, started: time.Now(), status: acp.ToolCallStatusPending})
			u.tools[t.ToolCallId] = b
		}
		if t.Title != nil {
			b.title = *t.Title
		}
		if t.Kind != nil {
			b.toolKind = *t.Kind
		}
		if t.Status != nil {
			b.status = *t.Status
		}
		if t.Content != nil {
			b.content = t.Content
		}
		if t.Locations != nil {
			b.locations = t.Locations
		}
		if t.RawInput != nil {
			b.rawInput = t.RawInput
		}
		u.finishTool(b)
		b.dirty()
	case up.Plan != nil:
		u.plan = up.Plan.Entries
	case up.PlanUpdate != nil:
		if items := up.PlanUpdate.Plan.Items; items != nil {
			u.plan = items.Entries
		}
	case up.PlanRemoved != nil:
		u.plan = nil
	case up.AvailableCommandsUpdate != nil:
		u.commands = up.AvailableCommandsUpdate.AvailableCommands
	case up.CurrentModeUpdate != nil:
		u.modeID = string(up.CurrentModeUpdate.CurrentModeId)
		u.syncModeOption(acp.SessionConfigValueId(up.CurrentModeUpdate.CurrentModeId))
	case up.ConfigOptionUpdate != nil:
		u.options = up.ConfigOptionUpdate.ConfigOptions
	case up.SessionInfoUpdate != nil:
		if t := up.SessionInfoUpdate.Title; t != nil {
			u.title = *t
			u.sc.SetTitle("wist · " + *t)
		}
	case up.UsageUpdate != nil:
		u.ctxUsed, u.ctxSize, u.cost = up.UsageUpdate.Used, up.UsageUpdate.Size, up.UsageUpdate.Cost
	case up.Notice != nil:
		text := up.Notice.Title
		if d := up.Notice.Description; d != nil && *d != "" {
			text += ": " + *d
		}
		kind := kindNotice
		if up.Notice.Severity == acp.NoticeSeverityError {
			kind = kindError
		}
		u.addBlock(&block{kind: kind, text: text})
	case up.CompactionUpdate != nil:
		c := up.CompactionUpdate
		text := "compacting context…"
		switch c.Status {
		case acp.CompactionStatusCompleted:
			text = "context compacted"
		case acp.CompactionStatusFailed:
			text = "compaction failed"
			if c.Error != nil {
				text += ": " + *c.Error
			}
		case acp.CompactionStatusCancelled:
			text = "compaction cancelled"
		}
		u.addBlock(&block{kind: kindCompaction, text: text})
	}
}

func (u *UI) finishTool(b *block) {
	if (b.status == acp.ToolCallStatusCompleted || b.status == acp.ToolCallStatusFailed) && b.finished.IsZero() {
		b.finished = time.Now()
	}
	// Count diffs once the edit has landed, so streaming updates do not
	// rerun the line diff.
	if b.status == acp.ToolCallStatusCompleted {
		u.editStats.record(b.toolID, b.content)
		u.statsSummary = u.editStats.summary()
		switch b.toolKind {
		case acp.ToolKindEdit, acp.ToolKindDelete, acp.ToolKindMove, acp.ToolKindExecute:
			u.files = nil // refresh @ file completion after filesystem changes
		}
	}
}

// --- prompting ----------------------------------------------------------

func (u *UI) submit(text string) {
	text = strings.TrimRight(text, " \n")
	if strings.TrimSpace(text) == "" {
		if len(u.images) == 0 {
			return
		}
		text = "(image)"
	}
	u.ed.Remember(text)
	if strings.HasPrefix(text, "/") && u.localCommand(text) {
		return
	}
	if !u.connected || u.authenticating {
		u.info("wait for the agent to connect or finish authenticating")
		return
	}
	if u.busy {
		u.queue = append(u.queue, text)
		u.addBlock(&block{kind: kindUser, text: text, queued: true})
		return
	}
	atts := slices.Clone(u.images)
	if u.session == "" {
		// Adopting the new session resets the transcript and image store, so
		// attachments are registered in u.imgs after adoptSession runs.
		u.newSessionTurn(text, atts)
		return
	}
	shown := u.shownWithAttachments(text, atts)
	u.addBlock(&block{kind: kindUser, text: shown})
	u.startTurn(text)
}

func (u *UI) shownWithAttachments(text string, atts []attachment) string {
	shown := text
	for _, a := range atts {
		shown += "\n" + u.storeAttachment(a)
	}
	return shown
}

func (u *UI) startTurn(text string) {
	if u.session == "" {
		u.errorf("no session yet")
		return
	}
	u.busy = true
	u.turnStart = time.Now()
	u.scroll = 0
	u.lastStop = ""
	u.sendPrompt(u.session, u.promptBlocks(text))
}

// newSessionTurn creates the session this window starts with and sends the
// prompt that started it.
func (u *UI) newSessionTurn(text string, atts []attachment) {
	u.busy = true
	u.turnStart = time.Now()
	u.scroll = 0
	u.lastStop = ""
	prompt := u.promptBlocks(text)
	pending := u.takePendingOptions()
	cwd, init := u.opts.Cwd, u.init
	go func() {
		resp, err := u.createSession(cwd, init, pending)
		u.post(func(u *UI) {
			if resp.SessionId != "" {
				u.adoptSession(resp)
				shown := u.shownWithAttachments(text, atts)
				u.addBlock(&block{kind: kindUser, text: shown})
			}
			if err != nil {
				// A prompt is not sent with options other than the ones picked.
				u.busy = false
				u.errorf("%v", err)
				return
			}
			u.sendPrompt(resp.SessionId, prompt)
		})
	}()
}

func (u *UI) sendPrompt(id acp.SessionId, prompt []acp.ContentBlock) {
	go func() {
		resp, err := u.conn.Prompt(u.ctx, acp.PromptRequest{SessionId: id, Prompt: prompt})
		u.post(func(u *UI) { u.endTurn(id, resp, err) })
	}()
}

// promptBlocks turns the text into a prompt, attaching @mentioned files
// as resource links.
func (u *UI) promptBlocks(text string) []acp.ContentBlock {
	blocks := []acp.ContentBlock{{Text: &acp.ContentBlockText{Text: text}}}
	blocks = append(blocks, u.imageBlocks(text)...)
	seen := map[string]bool{}
	for _, f := range strings.Fields(text) {
		if !strings.HasPrefix(f, "@") || len(f) < 2 {
			continue
		}
		p := strings.TrimRight(f[1:], ".,;:!?)\"'")
		abs := p
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(u.opts.Cwd, p)
		}
		if seen[abs] {
			continue
		}
		if imageExts[strings.ToLower(filepath.Ext(abs))] {
			continue // sent as an image block
		}
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			seen[abs] = true
			blocks = append(blocks, acp.ContentBlock{ResourceLink: &acp.ContentBlockResourceLink{Name: p, Uri: (&url.URL{Scheme: "file", Path: abs}).String()}})
		}
	}
	return blocks
}

// sessionChanged follows the daemon's session state. A window that loads a
// session while a turn runs there, such as after /reload, did not send that
// prompt: it shows the turn as running until the daemon reports it done.
func (u *UI) sessionChanged(s daemon.StoredSession) {
	if acp.SessionId(s.ID) != u.session {
		return
	}
	switch {
	case s.Busy && !u.busy:
		u.busy, u.adopted = true, u.session
		u.turnStart = time.Now()
	case !s.Busy && u.adopted == u.session:
		u.busy, u.adopted = false, ""
		u.info("turn finished")
		u.sendQueued()
	}
}

func (u *UI) endTurn(id acp.SessionId, resp acp.PromptResponse, err error) {
	if id != u.session {
		return
	}
	u.busy = false
	elapsed := time.Since(u.turnStart)
	for _, b := range u.tools {
		if b.status == acp.ToolCallStatusInProgress || b.status == acp.ToolCallStatusPending {
			b.status = acp.ToolCallStatusFailed
			b.finished = time.Now()
			b.dirty()
		}
	}
	if err != nil {
		u.errorf("%v", agent.AuthError(err, u.init))
	} else {
		u.lastStop = string(resp.StopReason)
		u.turnUsage = resp.Usage
		msg := fmt.Sprintf("%s in %s", resp.StopReason, fmtDuration(elapsed))
		if us := resp.Usage; us != nil {
			msg += fmt.Sprintf(" · ↑%s ↓%s", fmtTokens(us.InputTokens), fmtTokens(us.OutputTokens))
			if us.CachedReadTokens != nil && *us.CachedReadTokens > 0 {
				msg += " · cache " + fmtTokens(*us.CachedReadTokens)
			}
		}
		if resp.StopReason != acp.StopReasonEndTurn {
			u.addBlock(&block{kind: kindNotice, text: msg})
		} else {
			u.info(msg)
		}
		if len(u.queue) == 0 {
			u.alert("turn finished: " + msg)
		}
	}
	u.sendQueued()
}

func (u *UI) cancelTurn() {
	if !u.busy || u.session == "" {
		// With no session yet the first prompt is still creating it.
		return
	}
	id := u.session
	go func() { _ = u.conn.Cancel(u.ctx, acp.CancelNotification{SessionId: id}) }()
	// Answer pending permission prompts as cancelled.
	for _, p := range u.perms {
		p.answer <- acp.NewRequestPermissionOutcomeCancelled()
	}
	u.perms = nil
	u.notify("interrupting…")
}

// --- permissions --------------------------------------------------------

type permission struct {
	req    acp.RequestPermissionRequest
	answer chan acp.RequestPermissionOutcome
	sel    int
}

func (u *UI) askPermission(p acp.RequestPermissionRequest, answer chan acp.RequestPermissionOutcome) {
	u.perms = append(u.perms, &permission{req: p, answer: answer})
	title := "permission requested"
	if p.ToolCall.Title != nil {
		title += ": " + *p.ToolCall.Title
	}
	u.alert(title)
}

func (u *UI) dropPermission(answer chan acp.RequestPermissionOutcome) {
	u.perms = slices.DeleteFunc(u.perms, func(p *permission) bool { return p.answer == answer })
}

func (u *UI) answerPermission(i int) {
	p := u.perms[0]
	if i < 0 || i >= len(p.req.Options) {
		p.answer <- acp.NewRequestPermissionOutcomeCancelled()
	} else {
		p.answer <- acp.NewRequestPermissionOutcomeSelected(p.req.Options[i].OptionId)
	}
	u.perms = u.perms[1:]
}

// --- config options -----------------------------------------------------

func (u *UI) option(match func(id string, cat acp.SessionConfigOptionCategory) bool) *acp.SessionConfigOptionSelect {
	for _, o := range u.options {
		if s := o.Select; s != nil {
			var cat acp.SessionConfigOptionCategory
			if s.Category != nil {
				cat = *s.Category
			}
			if match(string(s.Id), cat) {
				return s
			}
		}
	}
	return nil
}

func (u *UI) modelOption() *acp.SessionConfigOptionSelect {
	return u.option(func(id string, c acp.SessionConfigOptionCategory) bool {
		return c == acp.SessionConfigOptionCategoryModel || id == "model"
	})
}

func (u *UI) modeOption() *acp.SessionConfigOptionSelect {
	return u.option(func(id string, c acp.SessionConfigOptionCategory) bool {
		return c == acp.SessionConfigOptionCategoryMode || id == "mode"
	})
}

func (u *UI) syncModeOption(val acp.SessionConfigValueId) {
	m := u.modeOption()
	if m == nil || m.CurrentValue == val {
		return
	}
	found := false
	for _, c := range selectChoices(m) {
		if c.Value == val {
			found = true
			break
		}
	}
	if !found {
		return
	}
	for i, o := range u.options {
		if o.Select == m {
			cp := *m
			cp.CurrentValue = val
			opts := slices.Clone(u.options)
			opts[i].Select = &cp
			u.options = opts
			return
		}
	}
}

func selectChoices(s *acp.SessionConfigOptionSelect) []acp.SessionConfigSelectOption {
	if s.Options.Ungrouped != nil {
		return *s.Options.Ungrouped
	}
	var out []acp.SessionConfigSelectOption
	if s.Options.Grouped != nil {
		for _, g := range *s.Options.Grouped {
			out = append(out, g.Options...)
		}
	}
	return out
}

func currentName(s *acp.SessionConfigOptionSelect) string {
	if s == nil {
		return ""
	}
	for _, c := range selectChoices(s) {
		if c.Value == s.CurrentValue {
			return c.Name
		}
	}
	return string(s.CurrentValue)
}

func (u *UI) setOption(id acp.SessionConfigId, value acp.SessionConfigValueId) {
	sid := u.session
	if sid == "" {
		u.holdOption(id, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{ConfigId: id, Value: value}}, string(value))
		return
	}
	go func() {
		resp, err := u.conn.SetSessionConfigOption(u.ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: sid, ConfigId: id, Value: value,
		}})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("set %s: %v", id, err)
				return
			}
			u.options = resp.ConfigOptions
			u.notify(fmt.Sprintf("%s → %s", id, value))
		})
	}()
}

func (u *UI) setBool(id acp.SessionConfigId, value bool) {
	sid := u.session
	if sid == "" {
		u.holdOption(id, acp.SetSessionConfigOptionRequest{Boolean: &acp.SetSessionConfigOptionBoolean{ConfigId: id, Value: value}}, fmt.Sprint(value))
		return
	}
	go func() {
		resp, err := u.conn.SetSessionConfigOption(u.ctx, acp.SetSessionConfigOptionRequest{Boolean: &acp.SetSessionConfigOptionBoolean{
			SessionId: sid, ConfigId: id, Value: value,
		}})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("set %s: %v", id, err)
				return
			}
			u.options = resp.ConfigOptions
			u.notify(fmt.Sprintf("%s → %v", id, value))
		})
	}()
}

// holdOption keeps an option picked before the window has a session, for
// the session the first prompt creates, and shows it as current.
func (u *UI) holdOption(id acp.SessionConfigId, req acp.SetSessionConfigOptionRequest, shown string) {
	u.pendingOptions = slices.DeleteFunc(u.pendingOptions, func(r acp.SetSessionConfigOptionRequest) bool {
		return r.ValueId != nil && r.ValueId.ConfigId == id || r.Boolean != nil && r.Boolean.ConfigId == id
	})
	u.pendingOptions = append(u.pendingOptions, req)
	for _, o := range u.options {
		switch {
		case o.Select != nil && o.Select.Id == id && req.ValueId != nil:
			o.Select.CurrentValue = req.ValueId.Value
		case o.Boolean != nil && o.Boolean.Id == id && req.Boolean != nil:
			o.Boolean.CurrentValue = req.Boolean.Value
		}
	}
	u.notify(fmt.Sprintf("%s → %s (for the session your first prompt starts)", id, shown))
}

// noOption reports that an option is unavailable. A window without a
// session has no options yet, because the agent sends them with the
// session the first prompt creates.
func (u *UI) noOption(what string) {
	if u.session == "" {
		u.notify("no " + what + " choices yet: this profile has not started a session in this daemon")
		return
	}
	u.notify("the agent offers no " + what + " option")
}

func (u *UI) cycleMode() {
	m := u.modeOption()
	if m == nil {
		u.noOption("mode")
		return
	}
	choices := selectChoices(m)
	for i, c := range choices {
		if c.Value == m.CurrentValue {
			u.setOption(m.Id, choices[(i+1)%len(choices)].Value)
			return
		}
	}
}

func (u *UI) pickOption(s *acp.SessionConfigOptionSelect) {
	var items []pickItem
	sel := 0
	for i, c := range selectChoices(s) {
		detail := ""
		if c.Description != nil {
			detail = *c.Description
		}
		if c.Value == s.CurrentValue {
			sel = i
		}
		items = append(items, pickItem{label: c.Name, detail: detail, value: string(c.Value), current: c.Value == s.CurrentValue})
	}
	id := s.Id
	u.openPicker(s.Name, items, sel, func(it pickItem) { u.setOption(id, acp.SessionConfigValueId(it.value)) })
}

func (u *UI) pickConfig() {
	var items []pickItem
	for _, o := range u.options {
		switch {
		case o.Select != nil:
			items = append(items, pickItem{label: o.Select.Name, detail: currentName(o.Select), value: "s:" + string(o.Select.Id)})
		case o.Boolean != nil:
			items = append(items, pickItem{label: o.Boolean.Name, detail: fmt.Sprint(o.Boolean.CurrentValue), value: "b:" + string(o.Boolean.Id)})
		}
	}
	items = append(items, pickItem{label: "theme", detail: u.themeName + " (xresources: from xrdb/~/.Xresources, terminal: terminal palette)", value: "t:"})
	u.openPicker("session options", items, 0, func(it pickItem) {
		kind, id, _ := strings.Cut(it.value, ":")
		if kind == "t" {
			u.pickTheme()
			return
		}
		for _, o := range u.options {
			if kind == "s" && o.Select != nil && string(o.Select.Id) == id {
				u.pickOption(o.Select)
			}
			if kind == "b" && o.Boolean != nil && string(o.Boolean.Id) == id {
				u.setBool(o.Boolean.Id, !o.Boolean.CurrentValue)
			}
		}
	})
}

func (u *UI) pickSession() {
	if !u.init.AgentCapabilities.LoadSession {
		u.info("the agent cannot load sessions")
		return
	}
	if u.init.AgentCapabilities.SessionCapabilities.List == nil {
		u.info("the agent cannot list sessions. Use /resume <session-id> instead")
		return
	}
	cwd := u.opts.Cwd
	go func() {
		all, err := sessions.ListAll(u.ctx, u.conn.ListSessions, acp.ListSessionsRequest{Cwd: &cwd})
		switch {
		case err != nil:
			u.post(func(u *UI) { u.errorf("list sessions: %v", agent.AuthError(err, u.init)) })
		case len(all) == 0:
			u.post(func(u *UI) { u.notify("no stored sessions for " + cwd) })
		default:
			u.showSessions("resume session", all, false)
		}
	}()
}

// showSessions opens the session picker on list, newest first, showing
// each session's directory when withCwd is set. It runs off the UI
// goroutine because it asks the daemon which sessions are attached.
func (u *UI) showSessions(title string, list []acp.SessionInfo, withCwd bool) {
	attached := u.daemonSessions(u.ctx)
	u.post(func(u *UI) {
		var items []pickItem
		byID := map[string]acp.SessionInfo{}
		slices.SortStableFunc(list, func(a, b acp.SessionInfo) int {
			return sessions.CompareUpdatedAt(a.UpdatedAt, b.UpdatedAt)
		})
		for _, s := range list {
			byID[string(s.SessionId)] = s
			label := string(s.SessionId)
			if s.Title != nil && *s.Title != "" {
				label = *s.Title
			}
			var parts []string
			if withCwd {
				parts = append(parts, homeRel(s.Cwd))
			}
			if s.UpdatedAt != nil {
				if t, err := time.Parse(time.RFC3339Nano, *s.UpdatedAt); err == nil {
					parts = append(parts, ago(t))
				}
			}
			if n := attached[s.SessionId]; n > 1 {
				parts = append(parts, fmt.Sprintf("connected · %d viewers", n))
			} else if n == 1 {
				parts = append(parts, "connected")
			}
			items = append(items, pickItem{label: label, detail: strings.Join(parts, " · "), value: string(s.SessionId), current: s.SessionId == u.session})
		}
		caps := u.init.AgentCapabilities.SessionCapabilities
		for _, hint := range []struct {
			ok    bool
			label string
		}{{caps.Delete != nil, "ctrl+d delete"}, {caps.Archive != nil, "ctrl+a archive"}, {caps.Title != nil, "ctrl+r rename"}} {
			if hint.ok {
				title += " · " + hint.label
			}
		}
		u.openPicker(title, items, 0, func(it pickItem) {
			if u.busy {
				u.notify("wait for the turn to end first")
				return
			}
			go u.attachSession(byID[it.value])
		})
		u.picker.keys = func(ev *tcell.EventKey, it pickItem) bool {
			id := acp.SessionId(it.value)
			switch ev.Key() {
			case tcell.KeyCtrlD:
				u.picker = nil
				u.confirmDelete(id, it.label)
			case tcell.KeyCtrlA:
				u.picker = nil
				u.archiveSession(id)
			case tcell.KeyCtrlR:
				u.picker = nil
				if caps.Title == nil {
					u.info("this agent does not support setting session titles")
				} else {
					u.ed.Set("/rename --id " + it.value + " ")
				}
			default:
				return false
			}
			return true
		}
	})
}

// daemonSessions returns the viewer count of every session the daemon
// holds, so the picker can mark the sessions another window is attached to.
// A daemon that does not answer yields an empty map.
func (u *UI) daemonSessions(ctx context.Context) map[acp.SessionId]int {
	raw, err := u.conn.SendExtensionRequest(ctx, daemon.MethodSessions, map[string]any{})
	if err != nil {
		return nil
	}
	var resp struct {
		Sessions []daemon.StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil
	}
	out := make(map[acp.SessionId]int, len(resp.Sessions))
	for _, s := range resp.Sessions {
		out[acp.SessionId(s.ID)] = s.Viewers
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Format("2006-01-02")
}
