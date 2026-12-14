package tui

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/gfx-labs/wist/pkg/render"
)

type pickerTestAgent struct {
	acp.Agent

	mu sync.Mutex

	storedSessions []daemon.StoredSession
	storedErr      *acp.RequestError
	storedRelease  chan struct{}

	upstreamSessions []acp.SessionInfo
	upstreamErr      error
	upstreamRelease  chan struct{}

	searchHits    []daemon.Hit
	searchQueries []string

	previews     map[acp.SessionId]daemon.PreviewResponse
	previewCalls []acp.SessionId

	loaded      []acp.SessionId
	initProfile string // profile named in initialize
	deleted     []acp.SessionId
	archived    []acp.SessionId
	renamed     map[acp.SessionId]string
}

func (a *pickerTestAgent) ListSessions(ctx context.Context, _ acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	if a.upstreamRelease != nil {
		select {
		case <-a.upstreamRelease:
		case <-ctx.Done():
			return acp.ListSessionsResponse{}, ctx.Err()
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.upstreamErr != nil {
		return acp.ListSessionsResponse{}, a.upstreamErr
	}
	out := make([]acp.SessionInfo, len(a.upstreamSessions))
	copy(out, a.upstreamSessions)
	return acp.ListSessionsResponse{Sessions: out}, nil
}

func (a *pickerTestAgent) Initialize(_ context.Context, p acp.InitializeRequest) (acp.InitializeResponse, error) {
	a.mu.Lock()
	a.initProfile, _ = p.Meta[daemon.ProfileMeta].(string)
	a.mu.Unlock()
	return acp.InitializeResponse{AgentCapabilities: acp.AgentCapabilities{LoadSession: true}}, nil
}

func (a *pickerTestAgent) LoadSession(_ context.Context, req acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	a.mu.Lock()
	a.loaded = append(a.loaded, req.SessionId)
	a.mu.Unlock()
	return acp.LoadSessionResponse{}, nil
}

func (a *pickerTestAgent) NewSession(_ context.Context, _ acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	return acp.NewSessionResponse{SessionId: "fresh-session"}, nil
}

func (a *pickerTestAgent) DeleteSession(_ context.Context, req acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	a.mu.Lock()
	a.deleted = append(a.deleted, req.SessionId)
	a.mu.Unlock()
	return acp.DeleteSessionResponse{}, nil
}

func (a *pickerTestAgent) UnstableArchiveSession(_ context.Context, req acp.UnstableArchiveSessionRequest) (acp.UnstableArchiveSessionResponse, error) {
	a.mu.Lock()
	a.archived = append(a.archived, acp.SessionId(req.SessionId))
	a.mu.Unlock()
	return acp.UnstableArchiveSessionResponse{}, nil
}

func (a *pickerTestAgent) UnstableSetSessionTitle(_ context.Context, req acp.UnstableSetSessionTitleRequest) (acp.UnstableSetSessionTitleResponse, error) {
	a.mu.Lock()
	if a.renamed == nil {
		a.renamed = make(map[acp.SessionId]string)
	}
	a.renamed[acp.SessionId(req.SessionId)] = req.Title
	a.mu.Unlock()
	return acp.UnstableSetSessionTitleResponse{}, nil
}

func newPickerTestUI(t *testing.T, cwd string, a *pickerTestAgent) (*UI, tcell.SimulationScreen) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	clientPipe, agentPipe := net.Pipe()
	t.Cleanup(func() {
		_ = clientPipe.Close()
		_ = agentPipe.Close()
	})

	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	sc.SetSize(140, 40)
	t.Cleanup(sc.Fini)

	u := &UI{
		opts:    Options{Cwd: cwd},
		funcs:   make(chan func(*UI), 256),
		tools:   map[acp.ToolCallId]*block{},
		keymap:  buildKeymap(nil),
		focused: true,
		ctx:     ctx,
		sc:      sc,
		init: acp.InitializeResponse{
			AgentCapabilities: acp.AgentCapabilities{
				LoadSession: true,
				SessionCapabilities: acp.SessionCapabilities{
					List:    &acp.SessionListCapabilities{},
					Delete:  &acp.SessionDeleteCapabilities{},
					Archive: &acp.SessionArchiveCapabilities{},
					Title:   &acp.SessionTitleCapabilities{},
				},
			},
		},
	}

	u.conn = acp.NewClientSideConnection(&client{ui: u}, clientPipe, clientPipe, nil)
	agentConn := acp.NewAgentSideConnection(a, agentPipe, agentPipe, nil)

	_ = agentConn.RegisterExtensionRequest(daemon.MethodSessions, func(ctx context.Context, _ string, _ jsontext.Value) (any, *acp.RequestError) {
		if a.storedRelease != nil {
			select {
			case <-a.storedRelease:
			case <-ctx.Done():
				return nil, acp.NewInternalError(map[string]any{"error": ctx.Err().Error()})
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.storedErr != nil {
			return nil, a.storedErr
		}
		out := make([]daemon.StoredSession, len(a.storedSessions))
		copy(out, a.storedSessions)
		return map[string]any{"sessions": out}, nil
	})
	_ = agentConn.RegisterExtensionRequest(daemon.MethodSearch, func(_ context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
		var req daemon.SearchRequest
		_ = json.Unmarshal(params, &req)
		a.mu.Lock()
		a.searchQueries = append(a.searchQueries, req.Query)
		out := make([]daemon.Hit, len(a.searchHits))
		copy(out, a.searchHits)
		a.mu.Unlock()
		return map[string]any{"hits": out}, nil
	})
	_ = agentConn.RegisterExtensionRequest(daemon.MethodPreview, func(_ context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
		var req daemon.PreviewRequest
		_ = json.Unmarshal(params, &req)
		a.mu.Lock()
		a.previewCalls = append(a.previewCalls, req.SessionID)
		resp := a.previews[req.SessionID]
		a.mu.Unlock()
		if resp.Events == nil {
			resp.Events = []acp.SessionUpdate{}
		}
		return resp, nil
	})

	go func() { _ = agentConn.Serve(ctx) }()
	go func() { _ = u.conn.Serve(ctx) }()
	return u, sc
}

func waitUntil(t *testing.T, u *UI, cond func() bool, desc string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !cond() {
		select {
		case f := <-u.funcs:
			f(u)
		case <-deadline:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func drainPending(u *UI) {
	for {
		select {
		case f := <-u.funcs:
			f(u)
		default:
			return
		}
	}
}

func screenText(sc tcell.SimulationScreen) string {
	w, h := sc.Size()
	var b strings.Builder
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			ch, _, _, _ := sc.GetContent(x, y)
			if ch == 0 {
				ch = ' '
			}
			b.WriteRune(ch)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func strPtr(s string) *string { return &s }
func boolPtr(b bool) *bool    { return &b }

func TestSessionPickerStagedMergePreservesSelection(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	cwd := "/work/repo"

	upstreamRel := make(chan struct{})
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s1", Cwd: cwd, Title: "First task", UpdatedAt: now.Add(-1 * time.Minute).UnixMilli(), FirstPrompt: "fix parser", MessageCount: 4}},
			{SessionRow: daemon.SessionRow{ID: "s2", Cwd: cwd, Title: "Second task", UpdatedAt: now.Add(-2 * time.Minute).UnixMilli(), FirstPrompt: "add cache", MessageCount: 2}},
			{SessionRow: daemon.SessionRow{ID: "s-arch", Cwd: cwd, Title: "Archived task", UpdatedAt: now.Add(-3 * time.Minute).UnixMilli()}},
		},
		upstreamRelease: upstreamRel,
		upstreamSessions: []acp.SessionInfo{
			{SessionId: "s1", Cwd: cwd, Title: strPtr("First task"), UpdatedAt: strPtr(now.Add(-1 * time.Minute).Format(time.RFC3339Nano))},
			{SessionId: "s2", Cwd: cwd, Title: strPtr("Second task updated"), UpdatedAt: strPtr(now.Add(-30 * time.Second).Format(time.RFC3339Nano))},
			{SessionId: "s-arch", Cwd: cwd, Title: strPtr("Archived task"), Archived: boolPtr(true)},
			{SessionId: "s3", Cwd: cwd, Title: strPtr("Upstream only"), UpdatedAt: strPtr(now.Add(-4 * time.Minute).Format(time.RFC3339Nano))},
		},
	}

	u, _ := newPickerTestUI(t, cwd, a)
	// Pre-seed cache so frame 0 already has an entry.
	cached := sessionEntry{ID: "s1", Cwd: cwd, Title: "Cached title", UpdatedAt: now.Add(-5 * time.Minute)}
	cached.prepare()
	u.sessionCache = []sessionEntry{cached}

	u.pickSession()
	if u.sp == nil {
		t.Fatal("pickSession must open u.sp synchronously on frame 0")
	}
	if len(u.sp.matches) != 1 || u.sp.selectedID() != "s1" {
		t.Fatalf("frame 0 pre-seed failed: matches=%d sel=%q", len(u.sp.matches), u.sp.selectedID())
	}

	// Wait for Stage 1 (_wist/sessions).
	waitUntil(t, u, func() bool { return u.sp.localDone }, "Stage 1 local load")
	if len(u.sp.matches) != 3 {
		t.Fatalf("after Stage 1 want 3 matches, got %d", len(u.sp.matches))
	}

	// User moves selection to s2 before Stage 2 finishes.
	u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	if u.sp.selectedID() != "s2" {
		t.Fatalf("after Down want selected s2, got %q", u.sp.selectedID())
	}

	// Release Stage 2 (upstream session/list).
	close(upstreamRel)
	waitUntil(t, u, func() bool { return u.sp.upstreamDone }, "Stage 2 upstream merge")

	// Selection must stay on s2 even though s2 moved to top due to newer timestamp!
	if u.sp.selectedID() != "s2" {
		t.Fatalf("Stage 2 merge lost selection: got %q, want s2", u.sp.selectedID())
	}
	if got := u.sp.entryByID("s2").Title; got != "Second task updated" {
		t.Fatalf("Stage 2 title update = %q, want %q", got, "Second task updated")
	}
	if u.sp.entryByID("s3") == nil {
		t.Fatal("Stage 2 did not add upstream-only session s3")
	}
	// s-arch was marked archived by upstream, so matches should be s1, s2, s3 (3 total).
	if len(u.sp.matches) != 3 {
		t.Fatalf("after archiving s-arch want 3 visible matches, got %d", len(u.sp.matches))
	}
	for _, m := range u.sp.matches {
		if u.sp.entries[m.Index].ID == "s-arch" {
			t.Fatal("archived session s-arch should be filtered out")
		}
	}

	// Live _wist/session notification updates busy/title/viewers live.
	u.sessionChanged(daemon.StoredSession{
		SessionRow: daemon.SessionRow{ID: "s3", Cwd: cwd, Title: "Live title"},
		Busy:       true,
		Viewers:    2,
		Waiting:    1,
	})
	e3 := u.sp.entryByID("s3")
	if e3 == nil || !e3.Busy || e3.Viewers != 2 || e3.Waiting != 1 || e3.Title != "Live title" {
		t.Fatalf("live sessionChanged did not update picker entry: %+v", e3)
	}
}

func TestSessionPickerScopeDefaultWorktreeAndCycle(t *testing.T) {
	// Set up a git repo + linked worktree so sameProject groups them.
	root := t.TempDir()
	mainRepo := filepath.Join(root, "repo-main")
	wtRepo := filepath.Join(root, "repo-wt")
	otherRepo := filepath.Join(root, "other")
	commonGit := filepath.Join(mainRepo, ".git")
	wtGitDir := filepath.Join(commonGit, "worktrees", "repo-wt")
	for _, d := range []string{mainRepo, wtRepo, otherRepo, wtGitDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(commonGit, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "HEAD"), []byte("ref: refs/heads/feat/picker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRepo, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "wt-s", Cwd: wtRepo, Title: "Worktree session", UpdatedAt: now.UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "other-s", Cwd: otherRepo, Title: "Other session", UpdatedAt: now.Add(-time.Minute).UnixMilli()}, Busy: true},
		},
	}

	// Open in mainRepo: wtRepo shares git common dir -> default scope is scopeHere with 1 match.
	u, _ := newPickerTestUI(t, mainRepo, a)
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "loads done")

	if u.sp.scope != scopeHere {
		t.Fatalf("scope = %v, want scopeHere (sibling worktree matches)", u.sp.scope)
	}
	if len(u.sp.matches) != 1 || u.sp.selectedID() != "wt-s" {
		t.Fatalf("want wt-s in scopeHere, got matches=%d sel=%q", len(u.sp.matches), u.sp.selectedID())
	}

	// Tab cycles here -> all -> active -> here; Shift+Tab cycles backward.
	u.handleKey(tcell.NewEventKey(tcell.KeyTab, 0, 0))
	if u.sp.scope != scopeAll || len(u.sp.matches) != 2 {
		t.Fatalf("after Tab: scope=%v matches=%d, want scopeAll/2", u.sp.scope, len(u.sp.matches))
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyTab, 0, 0))
	if u.sp.scope != scopeActive || len(u.sp.matches) != 1 || u.sp.selectedID() != "other-s" {
		t.Fatalf("after 2nd Tab: scope=%v matches=%d sel=%q, want scopeActive/1/other-s", u.sp.scope, len(u.sp.matches), u.sp.selectedID())
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyBacktab, 0, 0))
	if u.sp.scope != scopeAll {
		t.Fatalf("after Shift+Tab: scope=%v, want scopeAll", u.sp.scope)
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyRune, 's', tcell.ModAlt))
	if u.sp.scope != scopeActive {
		t.Fatalf("after Alt+S: scope=%v, want scopeActive", u.sp.scope)
	}

	// Fallback to scopeAll when no session matches current cwd.
	u2, _ := newPickerTestUI(t, filepath.Join(root, "empty-dir"), a)
	u2.pickSession()
	waitUntil(t, u2, func() bool { return u2.sp.localDone && u2.sp.upstreamDone }, "fallback loads")
	if u2.sp.scope != scopeAll {
		t.Fatalf("fallback scope = %v, want scopeAll when 0 here sessions", u2.sp.scope)
	}
	if len(u2.sp.matches) != 2 {
		t.Fatalf("fallback matches = %d, want 2", len(u2.sp.matches))
	}

	// The same path on another host must not inherit this checkout's worktrees or branch.
	remote, sc := newPickerTestUI(t, mainRepo, a)
	remote.opts.SSH = "user@home"
	remote.drawHeader(140)
	header := screenText(sc)
	if !strings.Contains(header, "user@home") || strings.Contains(header, "⎇ main") {
		t.Fatalf("unexpected remote header: %s", header)
	}
	remote.pickSession()
	waitUntil(t, remote, func() bool { return remote.sp.localDone && remote.sp.upstreamDone }, "remote loads")
	if remote.sp.hereCount != 0 {
		t.Fatal("local worktree membership affected remote sessions")
	}
}

func TestSessionPickerLiveSearchFTS5AndTwoStageEsc(t *testing.T) {
	now := time.Now()
	cwd := "/work/app"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s-title", Cwd: cwd, Title: "OAuth login flow", UpdatedAt: now.UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s-body", Cwd: cwd, Title: "Database migration", UpdatedAt: now.Add(-time.Minute).UnixMilli()}},
		},
		searchHits: []daemon.Hit{
			{Session: "s-body", Title: "Database migration", Cwd: cwd, Kind: "user", Snippet: "check [pkce] verifier handling"},
		},
	}

	u, _ := newPickerTestUI(t, cwd, a)
	u.pickSession()
	u.sp.searchDebounce = 10 * time.Millisecond
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "initial load")

	// Type "pkce" — matches nothing in title/metadata synchronously, then FTS5 brings in s-body.
	for _, r := range "pkce" {
		u.handleKey(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	if string(u.sp.query) != "pkce" {
		t.Fatalf("query = %q, want pkce", string(u.sp.query))
	}
	waitUntil(t, u, func() bool { return len(u.sp.matches) == 1 && u.sp.selectedID() == "s-body" }, "FTS5 transcript hit merge")
	if !u.sp.matches[0].TranscriptOnly || !strings.Contains(u.sp.matches[0].Snippet, "pkce") {
		t.Fatalf("unexpected FTS5 match metadata: %+v", u.sp.matches[0])
	}

	// First Esc clears query but keeps picker open.
	u.handleKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if u.sp == nil {
		t.Fatal("first Esc with non-empty query should NOT close picker")
	}
	if len(u.sp.query) != 0 || len(u.sp.matches) != 2 {
		t.Fatalf("first Esc did not reset query/matches: q=%q matches=%d", string(u.sp.query), len(u.sp.matches))
	}

	// Second Esc closes picker.
	u.handleKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if u.sp != nil {
		t.Fatal("second Esc with empty query must close picker")
	}

	// /sessions <query> opens picker pre-filtered in scopeAll.
	if !u.localCommand("/sessions oauth") {
		t.Fatal("/sessions should be handled as local command")
	}
	if u.sp == nil || string(u.sp.query) != "oauth" || u.sp.scope != scopeAll {
		t.Fatalf("/sessions oauth state: sp=%v q=%q scope=%v", u.sp != nil, string(u.sp.query), u.sp.scope)
	}
}

func TestSessionPickerLivePreviewReplayShortcutScrollAndFallback(t *testing.T) {
	now := time.Now()
	cwd := "/work/app"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s-cur", Cwd: cwd, Title: "Current work", UpdatedAt: now.UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s-hist", Cwd: cwd, Title: "Past session", UpdatedAt: now.Add(-time.Minute).UnixMilli(), MessageCount: 3}},
			{SessionRow: daemon.SessionRow{ID: "s-empty", Cwd: cwd, Title: "Empty cache", FirstPrompt: "explain the ring buffer", UpdatedAt: now.Add(-2 * time.Minute).UnixMilli()}},
		},
		previews: map[acp.SessionId]daemon.PreviewResponse{
			"s-hist": {
				Total: 3,
				Events: []acp.SessionUpdate{
					{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "how does preview work?"}}}},
					{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: strings.Repeat("detailed answer line\n", 30)}}}},
					{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "t1", Title: "Read session_picker.go", Kind: acp.ToolKindRead, Status: acp.ToolCallStatusCompleted}},
				},
			},
			"s-empty": {Total: 0, Events: []acp.SessionUpdate{}},
		},
	}

	u, sc := newPickerTestUI(t, cwd, a)
	u.session = "s-cur"
	u.blocks = []*block{
		{kind: kindUser, text: "live current prompt", cacheW: -1},
		{kind: kindAgent, text: "live current reply", cacheW: -1},
	}

	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "load")

	// Current session selected first -> zero _wist/preview RPC!
	if u.sp.selectedID() != "s-cur" || len(u.sp.previewBlocks) != 2 {
		t.Fatalf("current session shortcut failed: sel=%q blocks=%d", u.sp.selectedID(), len(u.sp.previewBlocks))
	}
	a.mu.Lock()
	calls := len(a.previewCalls)
	a.mu.Unlock()
	if calls != 0 {
		t.Fatalf("current session shortcut must make 0 preview RPCs, got %d", calls)
	}

	// Move to s-hist -> fetches _wist/preview and replays blocks.
	u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	waitUntil(t, u, func() bool { return !u.sp.previewLoading && u.sp.previewID == "s-hist" }, "s-hist preview")
	if len(u.sp.previewBlocks) != 3 {
		t.Fatalf("replayed blocks = %d, want 3 (user, agent, tool)", len(u.sp.previewBlocks))
	}

	// Draw & scroll preview up with Shift+Up.
	u.draw()
	u.handleKey(tcell.NewEventKey(tcell.KeyUp, 0, tcell.ModShift))
	if u.sp.previewScroll != 3 || !u.sp.previewManual {
		t.Fatalf("Shift+Up scroll=%d manual=%v, want 3/true", u.sp.previewScroll, u.sp.previewManual)
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyRune, 'j', tcell.ModAlt))
	if u.sp.previewScroll != 0 {
		t.Fatalf("Alt+J scroll=%d, want 0", u.sp.previewScroll)
	}

	// Move to s-empty -> fallback shows FirstPrompt + hint.
	u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	waitUntil(t, u, func() bool { return !u.sp.previewLoading && u.sp.previewID == "s-empty" }, "s-empty preview")
	u.draw()
	scr := screenText(sc)
	if !strings.Contains(scr, "explain the ring buffer") || !strings.Contains(scr, "No local transcript cached yet") {
		t.Fatalf("empty preview fallback missing expected text:\n%s", scr)
	}

	// Move back to s-hist -> LRU cache hit (still only 1 RPC for s-hist!).
	u.handleKey(tcell.NewEventKey(tcell.KeyUp, 0, 0))
	if u.sp.previewLoading || u.sp.previewID != "s-hist" {
		t.Fatalf("expected instant LRU cache hit for s-hist: loading=%v id=%q", u.sp.previewLoading, u.sp.previewID)
	}
	a.mu.Lock()
	histCalls := 0
	for _, id := range a.previewCalls {
		if id == "s-hist" {
			histCalls++
		}
	}
	a.mu.Unlock()
	if histCalls != 1 {
		t.Fatalf("s-hist preview RPC count = %d, want 1 (cached)", histCalls)
	}
}

func TestSessionPickerInlineDeleteArchiveRenameAndCopy(t *testing.T) {
	now := time.Now()
	cwd := "/work/app"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s1", Cwd: cwd, Title: "Alpha session", UpdatedAt: now.UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s2", Cwd: cwd, Title: "Beta session", UpdatedAt: now.Add(-time.Minute).UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s3", Cwd: cwd, Title: "Gamma session", UpdatedAt: now.Add(-2 * time.Minute).UnixMilli()}},
		},
	}

	u, _ := newPickerTestUI(t, cwd, a)
	u.session = "s1"
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "load")

	// Inline Rename (Ctrl+R) on s1.
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlR, 0, 0))
	if u.sp.mode != spModeRename || string(u.sp.renameBuf) != "Alpha session" {
		t.Fatalf("Ctrl+R mode=%v buf=%q", u.sp.mode, string(u.sp.renameBuf))
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlU, 0, 0))
	for _, r := range "Renamed Alpha" {
		u.handleKey(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	waitUntil(t, u, func() bool { return u.sp.entryByID("s1").Title == "Renamed Alpha" }, "rename completion")
	if u.title != "Renamed Alpha" {
		t.Fatalf("renaming current session did not update u.title: got %q", u.title)
	}

	// Copy ID (Ctrl+Y).
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlY, 0, 0))
	if !strings.Contains(u.sp.notice, "copied") {
		t.Fatalf("Ctrl+Y notice = %q, want copied ...", u.sp.notice)
	}

	// Archive (Ctrl+A) on s2 — removes s2 and keeps picker open!
	u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	if u.sp.selectedID() != "s2" {
		t.Fatalf("want s2 selected, got %q", u.sp.selectedID())
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlA, 0, 0))
	waitUntil(t, u, func() bool { return u.sp.entryByID("s2") == nil }, "archive completion")
	if u.sp == nil {
		t.Fatal("archiving should keep picker open")
	}

	// Delete (Ctrl+D) on s3: Esc cancels, then Ctrl+D + 'y' deletes and keeps picker open.
	if u.sp.selectedID() != "s3" {
		t.Fatalf("after removing s2 want s3 selected, got %q", u.sp.selectedID())
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlD, 0, 0))
	if u.sp.mode != spModeDeleteConfirm {
		t.Fatalf("expected delete confirm mode, got %v", u.sp.mode)
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	if u.sp.mode != spModeSearch || u.sp.entryByID("s3") == nil {
		t.Fatal("Esc should cancel delete confirmation without deleting")
	}
	u.handleKey(tcell.NewEventKey(tcell.KeyCtrlD, 0, 0))
	u.handleKey(tcell.NewEventKey(tcell.KeyRune, 'y', 0))
	waitUntil(t, u, func() bool { return u.sp.entryByID("s3") == nil }, "delete completion")
	if u.sp == nil {
		t.Fatal("deleting should keep picker open")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.deleted) != 1 || a.deleted[0] != "s3" {
		t.Fatalf("deleted = %v, want [s3]", a.deleted)
	}
	if len(a.archived) != 1 || a.archived[0] != "s2" {
		t.Fatalf("archived = %v, want [s2]", a.archived)
	}
	if a.renamed["s1"] != "Renamed Alpha" {
		t.Fatalf("renamed = %v, want s1->Renamed Alpha", a.renamed)
	}
}

func TestSessionPickerMouseRoutingAndClick(t *testing.T) {
	now := time.Now()
	cwd := "/work/app"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s1", Cwd: cwd, Title: "One", UpdatedAt: now.UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s2", Cwd: cwd, Title: "Two", UpdatedAt: now.Add(-time.Minute).UnixMilli()}},
			{SessionRow: daemon.SessionRow{ID: "s3", Cwd: "/other", Title: "Three", UpdatedAt: now.Add(-2 * time.Minute).UnixMilli()}},
		},
		previews: map[acp.SessionId]daemon.PreviewResponse{
			"s1": {
				Total: 1,
				Events: []acp.SessionUpdate{
					{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: strings.Repeat("line\n", 50)}}}},
				},
			},
		},
	}

	u, _ := newPickerTestUI(t, cwd, a)
	u.scroll = 5 // background transcript scroll must never change while picker is open
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone && !u.sp.previewLoading }, "load and preview")
	u.draw()

	// Wheel down over listRect moves selection down without touching u.scroll.
	lx, ly := u.sp.listRect.x0+2, u.sp.listRect.y0+2
	u.handleEvent(tcell.NewEventMouse(lx, ly, tcell.WheelDown, 0))
	if u.sp.selectedID() != "s2" {
		t.Fatalf("wheel down over listRect selected %q, want s2", u.sp.selectedID())
	}
	if u.scroll != 5 {
		t.Fatalf("background transcript scroll changed to %d, want 5", u.scroll)
	}

	// Move back to s1 and wheel up over previewRect scrolls preview, not u.scroll.
	u.handleEvent(tcell.NewEventMouse(lx, ly, tcell.WheelUp, 0))
	waitUntil(t, u, func() bool { return !u.sp.previewLoading && u.sp.previewID == "s1" }, "s1 preview")
	u.draw()
	px, py := u.sp.previewRect.x0+2, u.sp.previewRect.y0+5
	u.handleEvent(tcell.NewEventMouse(px, py, tcell.WheelUp, 0))
	if u.sp.previewScroll != 3 || u.scroll != 5 {
		t.Fatalf("wheel up over previewRect: previewScroll=%d bgScroll=%d, want 3/5", u.sp.previewScroll, u.scroll)
	}

	// Click "all" scope tab.
	var allTab spTabHit
	for _, th := range u.sp.tabHits {
		if th.scope == scopeAll {
			allTab = th
		}
	}
	u.handleEvent(tcell.NewEventMouse(allTab.x0+1, allTab.y, tcell.Button1, 0))
	u.handleEvent(tcell.NewEventMouse(allTab.x0+1, allTab.y, tcell.ButtonNone, 0))
	if u.sp.scope != scopeAll || len(u.sp.matches) != 3 {
		t.Fatalf("clicking all tab: scope=%v matches=%d, want scopeAll/3", u.sp.scope, len(u.sp.matches))
	}
	u.draw()

	// Click unselected row (s2) -> selects s2; click again -> opens s2.
	var row2 spRowHit
	for _, rh := range u.sp.rowHits {
		if u.sp.entries[u.sp.matches[rh.matchIdx].Index].ID == "s2" {
			row2 = rh
		}
	}
	u.handleEvent(tcell.NewEventMouse(u.sp.listRect.x0+2, row2.y0, tcell.Button1, 0))
	u.handleEvent(tcell.NewEventMouse(u.sp.listRect.x0+2, row2.y0, tcell.ButtonNone, 0))
	if u.sp == nil || u.sp.selectedID() != "s2" {
		t.Fatalf("first click on s2: sp=%v sel=%q", u.sp != nil, u.sp.selectedID())
	}
	u.handleEvent(tcell.NewEventMouse(u.sp.listRect.x0+2, row2.y0, tcell.Button1, 0))
	if u.sp != nil {
		t.Fatal("clicking already-selected row must close picker and open session")
	}
	waitUntil(t, u, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.loaded) == 1 && a.loaded[0] == "s2"
	}, "LoadSession s2")
}

func TestSessionPickerRenderWideAndNarrow(t *testing.T) {
	now := time.Now()
	cwd := "/work/wist"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{
				ID:           "a1b2c3d4-e5f6-7890-1234-567890abcdef",
				Cwd:          cwd,
				Title:        "", // untitled! must render FirstPrompt instead of raw UUID
				FirstPrompt:  "refactor the websocket reconnect loop",
				UpdatedAt:    now.UnixMilli(),
				MessageCount: 5,
			}},
		},
		previews: map[acp.SessionId]daemon.PreviewResponse{
			"a1b2c3d4-e5f6-7890-1234-567890abcdef": {
				Total: 2,
				Events: []acp.SessionUpdate{
					{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "refactor the websocket reconnect loop"}}}},
					{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "I inspected the backoff state machine."}}}},
				},
			},
		},
	}

	u, sc := newPickerTestUI(t, cwd, a)
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone && !u.sp.previewLoading }, "load and preview")
	drainPending(u)

	// Wide layout (140x40) across both dark and terminal themes.
	for _, theme := range []string{"dark", "terminal"} {
		render.ApplyTheme(theme, nil)
		sc.SetSize(140, 40)
		u.draw()
		out := screenText(sc)
		if u.sp.previewRect.x1 <= 0 {
			t.Fatalf("[%s] wide layout must render preview pane", theme)
		}
		if !strings.Contains(out, "resume session") {
			t.Fatalf("[%s] wide render missing card title:\n%s", theme, out)
		}
		if !strings.Contains(out, "refactor the websocket reconnect loop") {
			t.Fatalf("[%s] wide render missing FirstPrompt fallback for untitled session:\n%s", theme, out)
		}
		if !strings.Contains(out, "I inspected the backoff state machine.") {
			t.Fatalf("[%s] wide render missing live preview conversation content:\n%s", theme, out)
		}
		if !strings.Contains(out, "Today") {
			t.Fatalf("[%s] wide render missing Today group header:\n%s", theme, out)
		}
	}

	// Narrow layout (68x22): no split preview pane, card still readable.
	render.ApplyTheme("dark", nil)
	sc.SetSize(68, 22)
	u.draw()
	out := screenText(sc)
	if u.sp.previewRect != (spRect{}) {
		t.Fatalf("narrow layout should not draw split preview, got %+v", u.sp.previewRect)
	}
	if !strings.Contains(out, "resume session") {
		t.Fatalf("narrow render missing card title:\n%s", out)
	}
	if !strings.Contains(out, "refactor the websocket reconnect loop") {
		t.Fatalf("narrow render missing FirstPrompt fallback:\n%s", out)
	}
}

func TestSessionPickerPruneSafetyOnStage2ErrorAndLiveEvent(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	cwd := "/work/repo"

	// 1. Stage 2 failure must not prune cached upstream-only sessions.
	aErr := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s-local", Cwd: cwd, Title: "Local", UpdatedAt: now.UnixMilli()}},
		},
		upstreamErr: errors.New("upstream unavailable"),
	}
	u1, _ := newPickerTestUI(t, cwd, aErr)
	cachedUpstream := sessionEntry{ID: "s-up-cached", Cwd: cwd, Title: "Cached upstream", UpdatedAt: now.Add(-time.Minute)}
	cachedUpstream.prepare()
	u1.sessionCache = []sessionEntry{cachedUpstream}

	u1.pickSession()
	waitUntil(t, u1, func() bool { return u1.sp.localDone && u1.sp.upstreamDone }, "stage 1 + failed stage 2")
	if u1.sp.entryByID("s-up-cached") == nil {
		t.Fatal("failed Stage 2 must not prune cached upstream session")
	}

	// 2. Live _wist/session arriving before Stage 2 completes must not be pruned.
	upRel := make(chan struct{})
	aLive := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s1", Cwd: cwd, Title: "Existing", UpdatedAt: now.Add(-time.Minute).UnixMilli()}},
		},
		upstreamRelease: upRel,
		upstreamSessions: []acp.SessionInfo{
			{SessionId: "s1", Cwd: cwd, Title: strPtr("Existing"), UpdatedAt: strPtr(now.Add(-time.Minute).Format(time.RFC3339Nano))},
		},
	}
	u2, _ := newPickerTestUI(t, cwd, aLive)
	u2.pickSession()
	waitUntil(t, u2, func() bool { return u2.sp.localDone }, "stage 1 done")

	u2.sessionChanged(daemon.StoredSession{
		SessionRow: daemon.SessionRow{ID: "s-live-new", Cwd: cwd, Title: "Live created", UpdatedAt: now.UnixMilli()},
		Busy:       true,
	})
	close(upRel)
	waitUntil(t, u2, func() bool { return u2.sp.upstreamDone }, "stage 2 done")
	if u2.sp.entryByID("s-live-new") == nil {
		t.Fatal("live session added before Stage 2 completed was pruned")
	}
}

func TestSessionPickerRemoveScrollAndSelectionBounds(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	cwd := "/work/repo"
	var stored []daemon.StoredSession
	for i := range 20 {
		stored = append(stored, daemon.StoredSession{
			SessionRow: daemon.SessionRow{
				ID:        fmt.Sprintf("s-%02d", i),
				Cwd:       cwd,
				Title:     fmt.Sprintf("Session %02d", i),
				UpdatedAt: now.Add(-time.Duration(i) * time.Minute).UnixMilli(),
			},
		})
	}
	a := &pickerTestAgent{storedSessions: stored}
	u, sc := newPickerTestUI(t, cwd, a)
	sc.SetSize(120, 20)
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "loads done")
	u.draw()

	// Move down to item 12 so the list is scrolled.
	for range 12 {
		u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	}
	u.draw()
	if u.sp.scrollTop == 0 {
		t.Fatalf("expected non-zero scrollTop at item 12")
	}
	scrollBefore := u.sp.scrollTop

	// Removing a different session (as if user moved away during async delete) keeps current selection.
	curID := u.sp.selectedID()
	u.spRemoveSession("s-00")
	if u.sp.selectedID() != curID {
		t.Fatalf("removing another session lost current selection: got %q, want %q", u.sp.selectedID(), curID)
	}

	// Removing the currently selected middle row keeps scroll nearby instead of jumping to 0.
	u.spRemoveSession(curID)
	if u.sp.scrollTop == 0 && scrollBefore > 4 {
		t.Fatalf("removing middle row jumped scrollTop from %d to 0", scrollBefore)
	}

	// Move to the very last row and delete it: selection and scrollTop stay in bounds.
	for u.sp.sel < len(u.sp.matches)-1 {
		u.handleKey(tcell.NewEventKey(tcell.KeyDown, 0, 0))
	}
	u.draw()
	lastID := u.sp.selectedID()
	u.spRemoveSession(lastID)
	u.draw()
	if u.sp.sel < 0 || u.sp.sel >= len(u.sp.matches) {
		t.Fatalf("after deleting last row sel=%d out of bounds [0,%d)", u.sp.sel, len(u.sp.matches))
	}
	maxScroll := max(0, u.sp.totalListLines-u.sp.lastListHeight)
	if u.sp.scrollTop < 0 || u.sp.scrollTop > maxScroll {
		t.Fatalf("scrollTop=%d out of bounds [0,%d]", u.sp.scrollTop, maxScroll)
	}
}

func TestSessionPickerPreviewAutoScrollAndReset(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	cwd := "/work/repo"
	// Place unique match near the top of a long transcript so auto-scroll moves previewScroll > 0.
	longBody := "needle-token appears right at the top\n" + strings.Repeat("filler conversation line\n", 80)
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{ID: "s1", Cwd: cwd, Title: "Needle session", UpdatedAt: now.UnixMilli()}},
		},
		previews: map[acp.SessionId]daemon.PreviewResponse{
			"s1": {
				Total: 1,
				Events: []acp.SessionUpdate{
					{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: longBody}}}},
				},
			},
		},
	}

	u, sc := newPickerTestUI(t, cwd, a)
	sc.SetSize(140, 24)
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone && !u.sp.previewLoading }, "load and preview")
	u.draw()
	if u.sp.previewScroll != 0 {
		t.Fatalf("initial previewScroll = %d, want 0 (tail)", u.sp.previewScroll)
	}

	// Typing "needle" matches s1 title & preview top -> auto-scrolls up from tail.
	for _, r := range "needle" {
		u.handleKey(tcell.NewEventKey(tcell.KeyRune, r, 0))
	}
	u.draw()
	if u.sp.previewScroll == 0 {
		t.Fatalf("expected preview auto-scroll > 0 for match near top of transcript")
	}

	// Clearing query with Esc resets previewScroll back to 0 (tail).
	u.handleKey(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	u.draw()
	if u.sp.previewScroll != 0 {
		t.Fatalf("clearing query left previewScroll = %d, want 0", u.sp.previewScroll)
	}
}

func TestSessionPickerTinyTerminalsUTF8AndTerminalTheme(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	cwd := "/work/日本語プロジェクト/超長いディレクトリ名"
	a := &pickerTestAgent{
		storedSessions: []daemon.StoredSession{
			{SessionRow: daemon.SessionRow{
				ID:           "s-utf8-1234567890",
				Cwd:          cwd,
				Title:        "日本語の長いセッションタイトル 🚀 emoji and multibyte text",
				FirstPrompt:  "これは非常に長いマルチバイトのプロンプトです 🔍✨",
				LastMessage:  "完了しました 🎉",
				UpdatedAt:    now.UnixMilli(),
				MessageCount: 12,
			}},
		},
		previews: map[acp.SessionId]daemon.PreviewResponse{
			"s-utf8-1234567890": {
				Total: 1,
				Events: []acp.SessionUpdate{
					{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "日本語プレビュー 🚀"}}}},
				},
			},
		},
	}

	u, sc := newPickerTestUI(t, cwd, a)
	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone && !u.sp.previewLoading }, "load")
	t.Cleanup(func() { render.ApplyTheme("dark", nil) })

	// Tiny and narrow sizes must not panic in search, delete-confirm, rename, or empty states.
	for _, sz := range [][2]int{{20, 8}, {40, 12}, {88, 14}, {140, 40}} {
		sc.SetSize(sz[0], sz[1])
		u.sp.mode = spModeSearch
		u.draw()
		u.sp.mode = spModeDeleteConfirm
		u.sp.actionID = "s-utf8-1234567890"
		u.sp.actionTitle = u.sp.entries[0].Title
		u.draw()
		if sz[0] == 20 {
			if out := screenText(sc); !strings.Contains(out, "[y/n]") {
				t.Fatalf("narrow 20x8 delete confirm should show compact [y/n]:\n%s", out)
			}
		}
		u.sp.mode = spModeRename
		u.sp.renameBuf = []rune("新しいタイトル 🚀")
		u.sp.renameCur = len(u.sp.renameBuf)
		u.draw()
	}

	// Verify "terminal" ANSI theme never paints selected row with ColorBlack background.
	render.ApplyTheme("terminal", nil)
	sc.SetSize(120, 30)
	u.sp.mode = spModeSearch
	u.draw()
	if len(u.sp.rowHits) == 0 {
		t.Fatal("expected rendered rowHits")
	}
	rh := u.sp.rowHits[0]
	_, _, st, _ := sc.GetContent(u.sp.listRect.x0+4, rh.y0)
	_, bg, _ := st.Decompose()
	if bg == tcell.ColorBlack {
		t.Fatalf("terminal theme selected row used ColorBlack background (unreadable on light terminals)")
	}
}

func TestSessionPickerTickCadence(t *testing.T) {
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	sp := newSessionPicker("", scopeHere, false)
	sp.now = func() time.Time { return base }
	sp.openedAt = base

	// Idle picker with loaded entries needs no tick redraws.
	sp.entries = []sessionEntry{{ID: "s1"}}
	if sp.tick(base.Add(100 * time.Millisecond)) {
		t.Fatal("idle picker with entries should not request tick redraw")
	}

	// Loading with 0 entries wakes tick for 150ms anti-flicker hold & spinner.
	sp.entries = nil
	sp.localLoading = true
	if !sp.tick(base.Add(80 * time.Millisecond)) {
		t.Fatal("loading picker with 0 entries must request tick redraw")
	}
	if sp.showLoadingChrome() {
		t.Fatal("loading chrome should be held during first 150ms")
	}
	sp.now = func() time.Time { return base.Add(spBusyChromeDelay) }
	if !sp.showLoadingChrome() {
		t.Fatal("loading chrome should appear after 150ms hold")
	}

	// Preview loading wakes tick even when entries are populated.
	sp.localLoading = false
	sp.entries = []sessionEntry{{ID: "s1"}}
	sp.previewLoading = true
	if !sp.tick(base.Add(200 * time.Millisecond)) {
		t.Fatal("preview loading must request tick redraw")
	}
	sp.previewLoading = false

	// Notice stays visible until spNoticeDuration, then tick clears it and triggers one redraw.
	sp.setNotice("copied s1")
	if sp.tick(base.Add(spBusyChromeDelay + time.Second)) {
		t.Fatal("notice before expiration should not trigger spurious tick redraw")
	}
	if !sp.tick(base.Add(spBusyChromeDelay + spNoticeDuration)) {
		t.Fatal("expired notice must trigger tick redraw")
	}
	if sp.notice != "" {
		t.Fatalf("expired notice not cleared: %q", sp.notice)
	}
}

// TestResumeOtherProfileOpensPane checks that another profile's session,
// opened from the picker or by /resume, goes to a pane on its profile
// instead of failing to load in this window's agent.
func TestResumeOtherProfileOpensPane(t *testing.T) {
	cwd := "/work/wist"
	a := &pickerTestAgent{storedSessions: []daemon.StoredSession{
		{SessionRow: daemon.SessionRow{ID: "agy-1", Cwd: "/work/other", Title: "Gemini research", Profile: "agy", UpdatedAt: time.Now().UnixMilli()}},
		{SessionRow: daemon.SessionRow{ID: "towa-1", Cwd: cwd, Title: "Towa work", Profile: "towa", UpdatedAt: time.Now().Add(-time.Hour).UnixMilli()}},
	}}
	u, sc := newPickerTestUI(t, cwd, a)
	spawned := filepath.Join(t.TempDir(), "spawned")
	u.opts.Profile = agent.Profile{Name: "towa", Command: []string{"towa"}}
	u.cfg.Profiles = map[string]agent.Profile{"towa": u.opts.Profile, "agy": {Name: "agy", Command: []string{"agy", "acp"}}}
	u.cfg.SpawnHook = "echo {cmd} >> " + spawned
	readSpawned := func() string {
		b, _ := os.ReadFile(spawned)
		return string(b)
	}

	u.pickSession()
	waitUntil(t, u, func() bool { return u.sp.localDone && u.sp.upstreamDone }, "load")
	u.sp.scope = scopeAll
	u.sp.rebuild(cwd, "agy-1")
	u.draw()
	if out := screenText(sc); !strings.Contains(out, "agy · ") {
		t.Fatalf("row of the agy session shows no profile badge:\n%s", out)
	}
	u.spStartRename()
	if u.sp.mode == spModeRename {
		t.Fatal("rename of another profile's session must be refused")
	}
	u.spConfirmOpen()
	if got := readSpawned(); !strings.Contains(got, "--cwd /work/other") || !strings.Contains(got, "--profile agy --resume agy-1") {
		t.Fatalf("picker open spawned %q", got)
	}

	if u.resumeRef("gemini", u.init) {
		t.Fatal("resumeRef loaded another profile's session in this window")
	}
	waitUntil(t, u, func() bool { return strings.Count(readSpawned(), "--resume agy-1") == 2 }, "/resume pane")
	go u.resumeRef("towa-1", u.init)
	waitUntil(t, u, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.loaded) > 0
	}, "LoadSession")
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.loaded) != 1 || a.loaded[0] != "towa-1" {
		t.Fatalf("loaded %v; want only towa-1", a.loaded)
	}
	a.loaded = nil
	a.mu.Unlock()

	// wist --resume <ref> on another profile's session starts the window on it.
	go u.connect(u.ctx, "Gemini research", "", false)
	waitUntil(t, u, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.loaded) > 0
	}, "LoadSession on startup")
	a.mu.Lock()
	if a.initProfile != "agy" || u.opts.Profile.Name != "agy" || a.loaded[0] != "agy-1" {
		t.Fatalf("startup resume: initialize profile %q, window profile %q, loaded %v", a.initProfile, u.opts.Profile.Name, a.loaded)
	}
}
