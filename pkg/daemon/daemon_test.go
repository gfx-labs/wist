package daemon

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

const fakeAgentEnv = "WIST_DAEMON_TEST_AGENT"

func TestMain(m *testing.M) {
	if os.Getenv(fakeAgentEnv) != "" {
		runFakeAgent()
		return
	}
	os.Exit(m.Run())
}

// fakeAgent echoes each prompt after asking for permission, and replays a
// session's prompts and answers on session/load.
type fakeAgent struct {
	conn        *acp.AgentSideConnection
	cancelled   chan acp.SessionId
	modeChanged chan struct{}
	configMu    sync.Mutex
	mu          sync.Mutex
	logs        map[acp.SessionId][]acp.SessionUpdate
	opts        map[acp.SessionId][]acp.SessionConfigOption
	n           int
}

func runFakeAgent() {
	a := &fakeAgent{
		logs:        map[acp.SessionId][]acp.SessionUpdate{},
		opts:        map[acp.SessionId][]acp.SessionConfigOption{},
		cancelled:   make(chan acp.SessionId, 1),
		modeChanged: make(chan struct{}, 1),
	}
	a.conn = acp.NewAgentSideConnection(a, os.Stdout, os.Stdin, nil)
	_ = a.conn.Serve(context.Background())
	if marker := os.Getenv("WIST_TEST_EXIT_MARKER"); marker != "" {
		time.Sleep(150 * time.Millisecond)
		_ = os.WriteFile(marker, []byte("done"), 0o600)
	}
}

func (a *fakeAgent) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: os.Getenv(fakeAgentEnv)},
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession: true,
			SessionCapabilities: acp.SessionCapabilities{Fork: &acp.SessionForkCapabilities{Meta: map[string]any{
				"towa": map[string]any{"fork": map[string]any{"prompt": true, "readOnly": true}},
			}}},
		},
	}, nil
}

func (a *fakeAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	id := acp.SessionId(fmt.Sprintf("s%d-%d", os.Getpid(), a.n))
	model := acp.SessionConfigOptionCategoryModel
	mode := acp.SessionConfigOptionCategoryMode
	opts := []acp.SessionConfigOption{
		{Select: &acp.SessionConfigOptionSelect{
			Id: "model", Name: os.Getenv(fakeAgentEnv), Category: &model, CurrentValue: "m",
			Options: acp.SessionConfigSelectOptions{Ungrouped: &acp.SessionConfigSelectOptionsUngrouped{
				{Value: "m", Name: "m"},
				{Value: "small", Name: "small"},
				{Value: "big", Name: "big"},
			}},
		}},
		{Select: &acp.SessionConfigOptionSelect{
			Id: "mode", Name: "Mode", Category: &mode, CurrentValue: "default",
			Options: acp.SessionConfigSelectOptions{Grouped: &acp.SessionConfigSelectOptionsGrouped{
				{Group: "standard", Name: "Standard", Options: []acp.SessionConfigSelectOption{
					{Value: "default", Name: "Default"},
					{Value: "ask", Name: "Ask"},
					{Value: "auto", Name: "Auto"},
					{Value: "plan", Name: "Plan"},
				}},
			}},
		}},
		{Boolean: &acp.SessionConfigOptionBoolean{
			Id: "thinking", Name: "Thinking", CurrentValue: false,
		}},
	}
	a.opts[id] = opts
	return acp.NewSessionResponse{
		SessionId:     id,
		ConfigOptions: opts,
		Modes: &acp.SessionModeState{
			CurrentModeId: "default",
			AvailableModes: []acp.SessionMode{
				{Id: "default", Name: "Default"},
				{Id: "ask", Name: "Ask"},
				{Id: "auto", Name: "Auto"},
				{Id: "plan", Name: "Plan"},
			},
		},
	}, nil
}

func (a *fakeAgent) LoadSession(ctx context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if os.Getenv("WIST_TEST_FAIL_LOAD") != "" {
		// Emit a partial update before failing to verify store preservation.
		_ = a.conn.SessionUpdate(ctx, acp.SessionNotification{
			SessionId: p.SessionId,
			Update:    acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "partial"}}}},
		})
		return acp.LoadSessionResponse{}, fmt.Errorf("agent load failed")
	}
	a.mu.Lock()
	log := a.logs[p.SessionId]
	a.mu.Unlock()
	for _, u := range log {
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	return acp.LoadSessionResponse{}, nil
}

func (a *fakeAgent) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	text := p.Prompt[0].Text.Text
	if text == "block config two perms" {
		a.configMu.Lock()
		defer a.configMu.Unlock()
	}
	title := "run " + text
	if text == "wait for cancel" {
		u := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "t", Title: title}}
		if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
			return acp.PromptResponse{}, err
		}
		select {
		case id := <-a.cancelled:
			if id != p.SessionId {
				return acp.PromptResponse{}, fmt.Errorf("cancelled wrong session %s", id)
			}
			return acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil
		case <-ctx.Done():
			return acp.PromptResponse{}, ctx.Err()
		}
	}
	perm, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: p.SessionId,
		ToolCall:  acp.ToolCallUpdate{ToolCallId: "t", Title: &title},
		Options:   []acp.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}},
	})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	approved := perm.Outcome.Selected != nil
	if text == "two perms" || text == "two perms gated" || text == "block config two perms" {
		if text == "block config two perms" {
			u := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "s1", Title: "step1"}}
			if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
				return acp.PromptResponse{}, err
			}
		}
		if text == "two perms gated" {
			u := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "s1", Title: "after perm1"}}
			if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
				return acp.PromptResponse{}, err
			}
			select {
			case <-a.modeChanged:
			case <-ctx.Done():
				return acp.PromptResponse{}, ctx.Err()
			}
		}
		title2 := "run2 " + text
		perm2, err := a.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
			SessionId: p.SessionId,
			ToolCall:  acp.ToolCallUpdate{ToolCallId: "t2", Title: &title2},
			Options:   []acp.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acp.PermissionOptionKindAllowOnce}},
		})
		if err != nil {
			return acp.PromptResponse{}, err
		}
		approved = approved && perm2.Outcome.Selected != nil
	}
	answer := "denied"
	if approved {
		answer = "echo " + text
	}
	u := acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: answer}}}}
	a.mu.Lock()
	a.logs[p.SessionId] = append(a.logs[p.SessionId],
		acp.SessionUpdate{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: p.Prompt[0]}}, u)
	a.mu.Unlock()
	if err := a.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
		return acp.PromptResponse{}, err
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (a *fakeAgent) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}
func (a *fakeAgent) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}
func (a *fakeAgent) AuthStatus(context.Context, acp.AuthStatusRequest) (acp.AuthStatusResponse, error) {
	return acp.AuthStatusResponse{}, acp.NewMethodNotFound(acp.AgentMethodAuthStatus)
}
func (a *fakeAgent) SessionOptions(context.Context, acp.SessionOptionsRequest) (acp.SessionOptionsResponse, error) {
	return acp.SessionOptionsResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionOptions)
}
func (a *fakeAgent) SetSessionTitle(context.Context, acp.SetSessionTitleRequest) (acp.SetSessionTitleResponse, error) {
	return acp.SetSessionTitleResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetTitle)
}
func (a *fakeAgent) Cancel(ctx context.Context, p acp.CancelNotification) error {
	select {
	case a.cancelled <- p.SessionId:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (a *fakeAgent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}
func (a *fakeAgent) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, nil
}
func (a *fakeAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{Sessions: []acp.SessionInfo{}}, nil
}
func (a *fakeAgent) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, nil
}
func (a *fakeAgent) SetSessionConfigOption(_ context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	var sid acp.SessionId
	switch {
	case p.ValueId != nil:
		sid = p.ValueId.SessionId
	case p.Boolean != nil:
		sid = p.Boolean.SessionId
	}
	cur := a.opts[sid]
	out := make([]acp.SessionConfigOption, len(cur))
	for i, o := range cur {
		switch {
		case o.Select != nil:
			s := *o.Select
			if p.ValueId != nil && s.Id == p.ValueId.ConfigId {
				s.CurrentValue = p.ValueId.Value
			}
			out[i] = acp.SessionConfigOption{Select: &s}
		case o.Boolean != nil:
			b := *o.Boolean
			if p.Boolean != nil && b.Id == p.Boolean.ConfigId {
				b.CurrentValue = p.Boolean.Value
			}
			out[i] = acp.SessionConfigOption{Boolean: &b}
		default:
			out[i] = o
		}
	}
	a.opts[sid] = out
	if p.ValueId != nil && p.ValueId.ConfigId == "mode" && p.ValueId.Value != "auto" {
		select {
		case a.modeChanged <- struct{}{}:
		default:
		}
	}
	return acp.SetSessionConfigOptionResponse{ConfigOptions: out}, nil
}
func (a *fakeAgent) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}

// testViewer is a viewer that records updates and answers permission
// requests with allow when answer is set, and never otherwise.
type testViewer struct {
	nopClient
	conn          *acp.ClientSideConnection
	answer        bool
	permAllow     chan bool
	permCancelled chan struct{}
	asked         chan acp.SessionId
	agent         string // AgentInfo.Name from initialize
	mu            sync.Mutex
	texts         []string
}

func (v *testViewer) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	var text string
	switch u := n.Update; {
	case u.UserMessageChunk != nil:
		text = "user: " + u.UserMessageChunk.Content.Text.Text
	case u.AgentMessageChunk != nil:
		text = "agent: " + u.AgentMessageChunk.Content.Text.Text
	case u.ToolCall != nil:
		text = "tool: " + u.ToolCall.Title
	default:
		return nil
	}
	v.mu.Lock()
	v.texts = append(v.texts, text)
	v.mu.Unlock()
	return nil
}

func (v *testViewer) RequestPermission(ctx context.Context, _ acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	v.asked <- ""
	if v.permAllow != nil {
		select {
		case allow := <-v.permAllow:
			if allow {
				return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected("allow")}, nil
			}
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
		case <-ctx.Done():
			select {
			case v.permCancelled <- struct{}{}:
			default:
			}
			return acp.RequestPermissionResponse{}, ctx.Err()
		}
	}
	if !v.answer {
		<-ctx.Done()
		select {
		case v.permCancelled <- struct{}{}:
		default:
		}
		return acp.RequestPermissionResponse{}, ctx.Err()
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected("allow")}, nil
}

func (v *testViewer) seen() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.texts...)
}

func (v *testViewer) waitFor(t *testing.T, want ...string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := v.seen()
		if strings.Join(got, "\n") == strings.Join(want, "\n") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("updates:\n got %q\nwant %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startDaemon(t *testing.T, dir string) (socket string, stop func()) {
	t.Helper()
	socket, _, stop = startDaemonProfiles(t, dir)
	return socket, stop
}

func startDaemonProfiles(t *testing.T, dir string) (socket string, update func(string, func(*agent.Profile)), stop func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket = filepath.Join(dir, "d.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var mu sync.Mutex
	profiles := map[string]agent.Profile{}
	for _, name := range []string{"one", "two"} {
		profiles[name] = agent.Profile{Name: name, Command: []string{"env", fakeAgentEnv + "=" + name, self}}
	}
	profiles["auto"] = agent.Profile{
		Name: "auto", Command: []string{"env", fakeAgentEnv + "=auto", self},
		SessionOptions: map[string]string{"model": "big"}, AutoApprove: true,
	}
	update = func(name string, fn func(*agent.Profile)) {
		mu.Lock()
		defer mu.Unlock()
		p := profiles[name]
		fn(&p)
		profiles[name] = p
	}
	t.Setenv("XDG_STATE_HOME", dir)
	go func() {
		done <- Run(ctx, Options{
			Profile: func(name string) (agent.Profile, error) {
				if name == "" {
					name = "one"
				}
				mu.Lock()
				p, ok := profiles[name]
				if ok {
					p.SessionOptions = maps.Clone(p.SessionOptions)
				}
				mu.Unlock()
				if !ok {
					return p, fmt.Errorf("unknown profile %q", name)
				}
				return p, nil
			},
			Socket: socket,
			DB:     filepath.Join(dir, "d.db"),
		})
	}()
	for range 500 {
		if c, err := net.Dial("unix", socket); err == nil {
			_ = c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return socket, update, func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

func connectViewer(t *testing.T, socket string, answer bool) *testViewer {
	t.Helper()
	return connectProfile(t, socket, "", answer)
}

func connectProfile(t *testing.T, socket, profile string, answer bool) *testViewer {
	t.Helper()
	c, _, err := Dial(t.Context(), socket, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	v := &testViewer{answer: answer, asked: make(chan acp.SessionId, 4), permCancelled: make(chan struct{}, 4)}
	v.conn = acp.NewClientSideConnection(v, c, c, nil)
	go func() { _ = v.conn.Serve(t.Context()) }()
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if profile != "" {
		req.Meta = map[string]any{ProfileMeta: profile}
	}
	init, err := v.conn.Initialize(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	v.agent = init.AgentInfo.Name
	fork := init.AgentCapabilities.SessionCapabilities.Fork
	want := map[string]any{"towa": map[string]any{"fork": map[string]any{"prompt": true, "readOnly": true}}}
	if fork == nil || !reflect.DeepEqual(fork.Meta, want) {
		t.Fatalf("viewer fork capability = %#v, want metadata %v", fork, want)
	}
	return v
}

func prompt(text string) []acp.ContentBlock {
	return []acp.ContentBlock{{Text: &acp.ContentBlockText{Text: text}}}
}

func TestCancelAfterToolUpdate(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	v := connectViewer(t, socket, false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("wait for cancel")})
		if err == nil && resp.StopReason != acp.StopReasonCancelled {
			err = fmt.Errorf("expected cancelled turn, got %s", resp.StopReason)
		}
		done <- err
	}()
	v.waitFor(t, "tool: run wait for cancel")
	if err := v.conn.Cancel(ctx, acp.CancelNotification{SessionId: ns.SessionId}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestPromptDuringTurn checks a prompt sent while a turn runs reaches the
// agent then, not when the turn ends.
func TestPromptDuringTurn(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	v := connectViewer(t, socket, true)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	first := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("wait for cancel")})
		if err == nil && resp.StopReason != acp.StopReasonCancelled {
			err = fmt.Errorf("first turn ended with %s", resp.StopReason)
		}
		first <- err
	}()
	v.waitFor(t, "tool: run wait for cancel")
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("x")}); err != nil {
		t.Fatalf("second prompt during the turn: %v", err)
	}
	if err := v.conn.Cancel(ctx, acp.CancelNotification{SessionId: ns.SessionId}); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestViewersShareSession(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	ctx := t.Context()

	a := connectViewer(t, socket, false)
	b := connectViewer(t, socket, true)
	ns, err := a.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	sid := ns.SessionId
	if _, err := b.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sid, Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}

	// a never answers the permission request; b's answer wins and a's
	// request is cancelled.
	resp, err := a.conn.Prompt(ctx, acp.PromptRequest{SessionId: sid, Prompt: prompt("hello")})
	if err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("prompt: %v %v", resp, err)
	}
	<-a.asked
	<-b.asked
	a.waitFor(t, "agent: echo hello")
	b.waitFor(t, "user: hello", "agent: echo hello")

	// A viewer that attaches later gets the session from the store.
	c := connectViewer(t, socket, true)
	if _, err := c.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sid, Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	c.waitFor(t, "user: hello", "agent: echo hello")

	raw, err := Request(ctx, socket, MethodSearch, SearchRequest{Query: "echo", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found struct {
		Hits []Hit `json:"hits"`
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Hits) != 1 || found.Hits[0].Session != string(sid) || found.Hits[0].Kind != "agent" {
		t.Fatalf("search: %+v", found.Hits)
	}

	raw, err = Request(ctx, socket, MethodSessions, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Sessions []StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].Viewers != 3 || listed.Sessions[0].Cwd != dir {
		t.Fatalf("sessions: %+v", listed.Sessions)
	}
	stop()
}

func TestReloadKeepsSessions(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	a := connectViewer(t, socket, true)
	ns, err := a.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("one")}); err != nil {
		t.Fatal(err)
	}
	<-a.asked
	if _, err := Request(ctx, socket, MethodReload, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	// The new agent has no record of the session, so the daemon's load
	// of it replays nothing, and a prompt still reaches the new agent.
	if _, err := a.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("two")}); err != nil {
		t.Fatal(err)
	}
	<-a.asked
	a.waitFor(t, "agent: echo one", "agent: echo two")
}

func TestWatchReportsSessionState(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	w := connectViewer(t, socket, true)
	changes := make(chan StoredSession, 16)
	if err := w.conn.RegisterExtensionNotification(MethodSessionChanged, func(_ context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
		var s StoredSession
		if err := json.Unmarshal(params, &s); err != nil {
			t.Error(err)
		}
		changes <- s
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.conn.SendExtensionRequest(ctx, MethodWatch, map[string]any{}); err != nil {
		t.Fatal(err)
	}

	a := connectViewer(t, socket, true)
	ns, err := a.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("x")}); err != nil {
		t.Fatal(err)
	}
	<-a.asked
	var sawBusy, sawWaiting bool
	for {
		select {
		case s := <-changes:
			if s.ID != string(ns.SessionId) {
				t.Fatalf("change for %s", s.ID)
			}
			sawBusy = sawBusy || s.Busy
			sawWaiting = sawWaiting || s.Waiting == 1
			if sawBusy && sawWaiting && !s.Busy && s.Waiting == 0 {
				if s.Viewers != 1 || s.Cwd != dir {
					t.Fatalf("final state %+v", s)
				}
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("busy %v waiting %v", sawBusy, sawWaiting)
		}
	}
}

// TestProfilesShareDaemon checks one daemon runs a separate agent per
// profile, and that a session stays with the profile that created it.
func TestProfilesShareDaemon(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	a := connectViewer(t, socket, true)
	b := connectProfile(t, socket, "two", true)
	if a.agent != "one" || b.agent != "two" {
		t.Fatalf("agents: default=%q two=%q", a.agent, b.agent)
	}
	ns, err := b.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("hi")}); err != nil {
		t.Fatal(err)
	}
	<-b.asked
	if _, err := a.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}}); err == nil || !strings.Contains(err.Error(), `profile "two"`) {
		t.Fatalf("load from another profile: %v", err)
	}
	c := connectProfile(t, socket, "two", true)
	if _, err := c.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	// The replay arrives before the load response.
	if got := strings.Join(c.seen(), "\n"); got != "user: hi\nagent: echo hi" {
		t.Fatalf("replay before load response: %q", got)
	}
	// Each profile offers the options of its own last new session.
	raw, err := b.conn.SendExtensionRequest(ctx, MethodOptions, map[string]any{})
	if err != nil || !strings.Contains(string(raw), `"name":"two"`) {
		t.Fatalf("options of two: %s %v", raw, err)
	}
	if raw, err := a.conn.SendExtensionRequest(ctx, MethodOptions, map[string]any{}); err != nil || string(raw) != `{"profile":"one","configOptions":[]}` {
		t.Fatalf("options of one before a session: %s %v", raw, err)
	}
	// A window can read another profile's options, for the model picker.
	if raw, err := a.conn.SendExtensionRequest(ctx, MethodOptions, map[string]any{"profile": "two"}); err != nil || !strings.Contains(string(raw), `"name":"two"`) {
		t.Fatalf("options of two from one: %s %v", raw, err)
	}
	raw, err = Request(ctx, socket, MethodProfiles, map[string]any{})
	if err != nil || !strings.Contains(string(raw), `"default":"one"`) {
		t.Fatalf("profiles: %s %v", raw, err)
	}

	raw, err = Request(ctx, socket, MethodSessions, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Sessions []StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].Profile != "two" {
		t.Fatalf("sessions: %+v", listed.Sessions)
	}

	c2, _, err := Dial(ctx, socket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	conn := acp.NewClientSideConnection(nopClient{}, c2, c2, nil)
	go func() { _ = conn.Serve(ctx) }()
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, Meta: map[string]any{ProfileMeta: "three"}}); err == nil {
		t.Fatal("unknown profile accepted")
	}
}

// TestProfileDefaults checks a profile's options are set on its new
// sessions and that auto_approve allows a permission request no viewer
// answers.
func TestProfileDefaults(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	v := connectProfile(t, socket, "auto", false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := selectOptionValue(ns.ConfigOptions, "model"); got != "big" {
		t.Fatalf("new session options model = %q, want big (%+v)", got, ns.ConfigOptions)
	}
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("x")}); err != nil {
		t.Fatal(err)
	}
	if len(v.asked) != 0 {
		t.Fatal("the viewer was asked despite auto_approve")
	}
	v.waitFor(t, "agent: echo x")
}

func selectOptionValue(opts []acp.SessionConfigOption, id string) acp.SessionConfigValueId {
	for _, o := range opts {
		if o.Select != nil && string(o.Select.Id) == id {
			return o.Select.CurrentValue
		}
	}
	return ""
}

func boolOptionValue(opts []acp.SessionConfigOption, id string) (bool, bool) {
	for _, o := range opts {
		if o.Boolean != nil && string(o.Boolean.Id) == id {
			return o.Boolean.CurrentValue, true
		}
	}
	return false, false
}

func sessionPID(id acp.SessionId) string {
	pid, _, _ := strings.Cut(string(id), "-")
	return pid
}

// TestProfileUpdatesWithoutRestart checks that changes to a profile's
// SessionOptions and AutoApprove take effect on subsequent sessions and
// permission requests without restarting the running upstream agent.
func TestProfileUpdatesWithoutRestart(t *testing.T) {
	dir := t.TempDir()
	socket, update, stop := startDaemonProfiles(t, dir)
	defer stop()
	ctx := t.Context()

	// Start the upstream for profile "one" with default settings.
	v := connectViewer(t, socket, true)
	s1, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := selectOptionValue(s1.ConfigOptions, "model"); got != "m" {
		t.Fatalf("initial model = %q, want m", got)
	}
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: s1.SessionId, Prompt: prompt("first")}); err != nil {
		t.Fatal(err)
	}
	<-v.asked

	// Update profile "one" while its upstream agent stays running.
	update("one", func(p *agent.Profile) {
		p.SessionOptions = map[string]string{"model": "big", "thinking": "true"}
		p.AutoApprove = true
	})

	// A second viewer that never answers permissions should still succeed
	// because AutoApprove now applies, and NewSession should get the new
	// SessionOptions from the same agent process.
	v2 := connectViewer(t, socket, false)
	s2, err := v2.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if sessionPID(s2.SessionId) != sessionPID(s1.SessionId) {
		t.Fatalf("upstream agent restarted: session1=%s session2=%s", s1.SessionId, s2.SessionId)
	}
	if got := selectOptionValue(s2.ConfigOptions, "model"); got != "big" {
		t.Fatalf("updated model = %q, want big", got)
	}
	if got, ok := boolOptionValue(s2.ConfigOptions, "thinking"); !ok || !got {
		t.Fatalf("updated thinking = (%v, %v), want (true, true)", got, ok)
	}
	if _, err := v2.conn.Prompt(ctx, acp.PromptRequest{SessionId: s2.SessionId, Prompt: prompt("second")}); err != nil {
		t.Fatal(err)
	}
	if len(v2.asked) != 0 {
		t.Fatal("viewer was asked despite updated auto_approve=true")
	}
	v2.waitFor(t, "agent: echo second")

	// Turning auto_approve back off should immediately resume asking viewers.
	update("one", func(p *agent.Profile) {
		p.AutoApprove = false
	})
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: s1.SessionId, Prompt: prompt("third")}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-v.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("viewer was not asked after auto_approve changed to false")
	}
}

// TestNewSessionSyncsMode checks that when applyDefaults changes mode,
// both NewSession's response and a subsequent LoadSession return the
// synced CurrentModeId.
func TestNewSessionSyncsMode(t *testing.T) {
	dir := t.TempDir()
	socket, update, stop := startDaemonProfiles(t, dir)
	defer stop()
	ctx := t.Context()

	update("one", func(p *agent.Profile) {
		p.SessionOptions = map[string]string{"mode": "auto"}
	})

	a := connectViewer(t, socket, true)
	ns, err := a.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if ns.Modes == nil || ns.Modes.CurrentModeId != "auto" {
		t.Fatalf("NewSession modes = %+v, want CurrentModeId=auto", ns.Modes)
	}

	b := connectViewer(t, socket, true)
	ls, err := b.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Modes == nil || ls.Modes.CurrentModeId != "auto" {
		t.Fatalf("LoadSession modes = %+v, want CurrentModeId=auto", ls.Modes)
	}
}

// TestOptionsOverlaysCurrentProfile checks that _wist/options overlays
// the profile's current SessionOptions onto the stored option template
// for flat selects, grouped selects and booleans while ignoring invalid values.
func TestOptionsOverlaysCurrentProfile(t *testing.T) {
	dir := t.TempDir()
	socket, update, stop := startDaemonProfiles(t, dir)
	defer stop()
	ctx := t.Context()

	v := connectViewer(t, socket, true)
	if _, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}

	update("one", func(p *agent.Profile) {
		p.SessionOptions = map[string]string{
			"model":    "small",
			"mode":     "plan",
			"thinking": "true",
		}
	})

	fetchOptions := func() []acp.SessionConfigOption {
		t.Helper()
		raw, err := v.conn.SendExtensionRequest(ctx, MethodOptions, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			ConfigOptions []acp.SessionConfigOption `json:"configOptions"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		return r.ConfigOptions
	}

	opts := fetchOptions()
	if got := selectOptionValue(opts, "model"); got != "small" {
		t.Fatalf("_wist/options model = %q, want small", got)
	}
	if got := selectOptionValue(opts, "mode"); got != "plan" {
		t.Fatalf("_wist/options mode = %q, want plan", got)
	}
	if got, ok := boolOptionValue(opts, "thinking"); !ok || !got {
		t.Fatalf("_wist/options thinking = (%v, %v), want (true, true)", got, ok)
	}

	// Invalid select and boolean values must not corrupt stored defaults.
	update("one", func(p *agent.Profile) {
		p.SessionOptions = map[string]string{
			"model":    "nonexistent",
			"mode":     "bogus",
			"thinking": "not-a-bool",
		}
	})
	opts = fetchOptions()
	if got := selectOptionValue(opts, "model"); got != "m" {
		t.Fatalf("_wist/options invalid model = %q, want stored m", got)
	}
	if got := selectOptionValue(opts, "mode"); got != "default" {
		t.Fatalf("_wist/options invalid mode = %q, want stored default", got)
	}
	if got, ok := boolOptionValue(opts, "thinking"); !ok || got {
		t.Fatalf("_wist/options invalid thinking = (%v, %v), want stored (false, true)", got, ok)
	}
}

// TestDeleteSessionRemovesStoredData verifies DeleteSession cleans up the
// daemon's SQLite sessions, events and FTS search index.
func TestDeleteSessionRemovesStoredData(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	v := connectViewer(t, socket, true)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("secretneedle")}); err != nil {
		t.Fatal(err)
	}
	<-v.asked
	if _, err := v.conn.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: ns.SessionId}); err != nil {
		t.Fatal(err)
	}
	raw, err := Request(ctx, socket, MethodSessions, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Sessions []StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 0 {
		t.Fatalf("deleted session still listed: %+v", listed.Sessions)
	}
	raw, err = Request(ctx, socket, MethodSearch, SearchRequest{Query: "secretneedle", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found struct {
		Hits []Hit `json:"hits"`
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Hits) != 0 {
		t.Fatalf("deleted session still searchable: %+v", found.Hits)
	}
}

// TestFailedLoadPreservesStore verifies a failed LoadSession from the agent
// does not wipe the daemon's stored transcript or search index.
func TestFailedLoadPreservesStore(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	ctx := t.Context()

	v := connectViewer(t, socket, true)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("keepme")}); err != nil {
		t.Fatal(err)
	}
	<-v.asked
	stop()

	// Restart daemon on the same DB with an agent whose LoadSession fails.
	t.Setenv("WIST_TEST_FAIL_LOAD", "1")
	socket, stop = startDaemon(t, dir)
	defer stop()
	v2 := connectViewer(t, socket, true)
	if _, err := v2.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}}); err == nil {
		t.Fatal("expected LoadSession to fail")
	}
	raw, err := Request(ctx, socket, MethodSearch, SearchRequest{Query: "keepme", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found struct {
		Hits []Hit `json:"hits"`
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Hits) == 0 {
		t.Fatal("stored search index was wiped by failed LoadSession")
	}
}

// TestPermissionsAndSpecialDBPath checks socket/DB 0600 modes and URI-escaping
// of special characters in database paths.
func TestPermissionsAndSpecialDBPath(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()

	if st, err := os.Stat(socket); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %o, err = %v; want 0600", st.Mode().Perm(), err)
	}
	if st, err := os.Stat(filepath.Join(dir, "d.db")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("db mode = %o, err = %v; want 0600", st.Mode().Perm(), err)
	}
	special := filepath.Join(dir, "a?b#c%20.db")
	st, err := OpenStore(special)
	if err != nil {
		t.Fatalf("OpenStore(%q): %v", special, err)
	}
	_ = st.Close()
	if info, err := os.Stat(special); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("special db not created with 0600: %v", err)
	}
}

// TestConcurrentProfileStart exercises concurrent Initialize across profiles
// under -race without serializing the whole daemon under d.mu.
func TestConcurrentProfileStart(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()

	var wg sync.WaitGroup
	for _, prof := range []string{"one", "two", "auto", "one", "two"} {
		wg.Go(func() {
			v := connectProfile(t, socket, prof, true)
			if v.agent != prof {
				t.Errorf("profile %q got agent %q", prof, v.agent)
			}
		})
	}
	wg.Wait()
}

// TestLongTranscriptReplayDoesNotDisconnect verifies resuming a session with
// more than maxViewerQueue (4096) events streams with backpressure instead of
// tripping the live slow-consumer drop cap.
func TestLongTranscriptReplayDoesNotDisconnect(t *testing.T) {
	dir := t.TempDir()
	const totalEvents = maxViewerQueue + 500
	updates := make([]acp.SessionUpdate, totalEvents)
	for i := range updates {
		// Each chunk is its own message, so the replay is not coalesced.
		id := acp.MessageId(fmt.Sprint(i))
		updates[i] = acp.SessionUpdate{
			AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{
				Content:   acp.ContentBlock{Text: &acp.ContentBlockText{Text: fmt.Sprintf("chunk-%d", i)}},
				MessageId: &id,
			},
		}
	}

	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	v1 := connectViewer(t, socket, true)
	ns, err := v1.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	// Populate the live session's events in SQLite directly so LoadSession
	// replays > maxViewerQueue stored events without going through fakeAgent.
	st, err := OpenStore(filepath.Join(dir, "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Replace(ctx, ns.SessionId, updates, nil); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	v2 := connectViewer(t, socket, true)
	if _, err := v2.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatalf("LoadSession(%d events): %v", totalEvents, err)
	}
	got := v2.seen()
	if len(got) != totalEvents {
		t.Fatalf("replayed %d events, want %d", len(got), totalEvents)
	}
	if got[0] != "agent: chunk-0" || got[len(got)-1] != fmt.Sprintf("agent: chunk-%d", totalEvents-1) {
		t.Fatalf("unexpected replay bounds: first=%q last=%q", got[0], got[len(got)-1])
	}
}

// TestPublishUpstreamRejectsDisconnected verifies an upstream that closed
// between Initialize and publication is never cached in d.ups.
func TestPublishUpstreamRejectsDisconnected(t *testing.T) {
	c1, c2 := net.Pipe()
	_ = c1.Close()
	_ = c2.Close()
	conn := acp.NewClientSideConnection(nopClient{}, c1, c1, nil)
	_ = conn.Serve(t.Context())

	d := &Daemon{
		ctx:    t.Context(),
		ups:    map[string]*upstream{},
		profMu: map[string]*sync.Mutex{},
	}
	up := &upstream{
		profile: agent.Profile{Name: "one"},
		proc:    &agent.Process{Stdin: c1, Stdout: c1},
		conn:    conn,
		cancel:  func() {},
		dead:    true,
	}
	if err := d.publishUpstream("one", up); err == nil {
		t.Fatal("expected publishUpstream to reject disconnected upstream")
	}
	if d.ups["one"] != nil {
		t.Fatal("disconnected upstream was cached in d.ups")
	}
}

// TestDeleteSessionSerializesWithTurn verifies DeleteSession waits for an
// active turn to finish and rejects any subsequent Prompt/LoadSession on the
// deleted session while leaving SQLite clean.
func TestDeleteSessionSerializesWithTurn(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Viewer never auto-answers permissions so the turn blocks until cancelled.
	v := connectViewer(t, socket, false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	turnDone := make(chan error, 1)
	go func() {
		_, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("wait for cancel")})
		turnDone <- err
	}()
	v.waitFor(t, "tool: run wait for cancel")

	delDone := make(chan error, 1)
	go func() {
		_, err := v.conn.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: ns.SessionId})
		delDone <- err
	}()
	// DeleteSession must wait until the active turn ends.
	select {
	case err := <-delDone:
		t.Fatalf("DeleteSession returned before active turn finished: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := v.conn.Cancel(ctx, acp.CancelNotification{SessionId: ns.SessionId}); err != nil {
		t.Fatal(err)
	}
	if err := <-turnDone; err != nil {
		t.Fatalf("cancelled turn err: %v", err)
	}
	if err := <-delDone; err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("after delete")}); err == nil {
		t.Fatal("expected Prompt after DeleteSession to fail")
	}
	raw, err := Request(ctx, socket, MethodSessions, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Sessions []StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 0 {
		t.Fatalf("session remained after concurrent delete: %+v", listed.Sessions)
	}
}

// TestShutdownWaitsForUpstreamTeardown verifies Run does not return until
// upstream agent processes finish stopping.
func TestShutdownWaitsForUpstreamTeardown(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "agent-exited")
	t.Setenv("WIST_TEST_EXIT_MARKER", marker)

	socket, stop := startDaemon(t, dir)
	v := connectViewer(t, socket, true)
	if _, err := v.conn.NewSession(t.Context(), acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Run returned before upstream agent finished exiting: %v", err)
	}
}

// TestShutdownRefusesActiveTurn checks shutdown is refused while a turn waits
// on a permission, and that force stops the daemon anyway.
func TestShutdownRefusesActiveTurn(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	v := connectViewer(t, socket, false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("wait for cancel")})
	}()
	v.waitFor(t, "tool: run wait for cancel")

	_, err = Request(ctx, socket, MethodShutdown, ShutdownRequest{})
	if err == nil || !strings.Contains(err.Error(), string(ns.SessionId)) {
		t.Fatalf("shutdown with a running turn: err = %v", err)
	}
	if _, err := Request(ctx, socket, MethodShutdown, ShutdownRequest{Force: true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := net.Dial("unix", socket)
		if err != nil {
			break
		}
		_ = c.Close()
		if time.Now().After(deadline) {
			t.Fatal("daemon still listening after forced shutdown")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func setSelectOption(ctx context.Context, conn *acp.ClientSideConnection, sid acp.SessionId, key, value string) (acp.SetSessionConfigOptionResponse, error) {
	return conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{
		ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: sid,
			ConfigId:  acp.SessionConfigId(key),
			Value:     acp.SessionConfigValueId(value),
		},
	})
}

// TestMidTurnModeAutoApprovesPendingAndRemainder checks that switching to
// mode=auto mid-turn resolves an already-pending permission (cancelling the
// viewer's prompt), auto-approves subsequent permissions in the same turn,
// and resets on the next turn so a turn starting in auto still prompts the
// viewer when AutoApprove is false.
func TestMidTurnModeAutoApprovesPendingAndRemainder(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	v := connectViewer(t, socket, false)
	v.permAllow = make(chan bool, 1)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}

	turnDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("two perms")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		turnDone <- err
	}()

	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial permission request")
	}

	if _, err := setSelectOption(ctx, v.conn, ns.SessionId, "mode", "auto"); err != nil {
		t.Fatalf("set mode=auto: %v", err)
	}
	select {
	case <-v.permCancelled:
	case <-ctx.Done():
		t.Fatal("pending viewer permission was not cancelled on mid-turn mode=auto")
	}
	if err := <-turnDone; err != nil {
		t.Fatalf("first turn: %v", err)
	}
	v.waitFor(t, "agent: echo two perms")
	if len(v.asked) != 0 {
		t.Fatalf("viewer was asked %d extra time(s) during auto-approved remainder of turn", len(v.asked))
	}

	// Next turn starts already in auto mode with AutoApprove=false: must still ask viewer.
	nextDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("next turn")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		nextDone <- err
	}()
	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("viewer was not asked on a new turn starting in auto with AutoApprove=false")
	}
	v.permAllow <- true
	if err := <-nextDone; err != nil {
		t.Fatalf("next turn: %v", err)
	}
	v.waitFor(t, "agent: echo two perms", "agent: echo next turn")
}

// TestMidTurnModeLeaveAutoResumesPrompting checks that switching away from
// auto mid-turn disables turnAutoApprove so later permissions in the same turn
// prompt the viewer again.
func TestMidTurnModeLeaveAutoResumesPrompting(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	v := connectViewer(t, socket, false)
	v.permAllow = make(chan bool, 1)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}

	turnDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("two perms gated")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		turnDone <- err
	}()

	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("timed out waiting for perm1")
	}
	if _, err := setSelectOption(ctx, v.conn, ns.SessionId, "mode", "auto"); err != nil {
		t.Fatalf("set mode=auto: %v", err)
	}
	select {
	case <-v.permCancelled:
	case <-ctx.Done():
		t.Fatal("perm1 was not cancelled after switching to auto")
	}
	v.waitFor(t, "tool: after perm1")

	if _, err := setSelectOption(ctx, v.conn, ns.SessionId, "mode", "ask"); err != nil {
		t.Fatalf("set mode=ask: %v", err)
	}
	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("viewer was not prompted for perm2 after switching back to ask mid-turn")
	}
	v.permAllow <- true
	if err := <-turnDone; err != nil {
		t.Fatalf("turn: %v", err)
	}
	v.waitFor(t, "tool: after perm1", "agent: echo two perms gated")
}

// TestUnrelatedConfigChangeInAutoDoesNotApprovePending checks that changing an
// unrelated option (model) mid-turn while already in auto does not auto-approve
// a pending permission request.
func TestUnrelatedConfigChangeInAutoDoesNotApprovePending(t *testing.T) {
	dir := t.TempDir()
	socket, update, stop := startDaemonProfiles(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	update("one", func(p *agent.Profile) {
		p.SessionOptions = map[string]string{"mode": "auto"}
	})

	v := connectViewer(t, socket, false)
	v.permAllow = make(chan bool, 1)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := selectOptionValue(ns.ConfigOptions, "mode"); got != "auto" {
		t.Fatalf("initial mode = %q, want auto", got)
	}

	turnDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("hold")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		turnDone <- err
	}()

	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("timed out waiting for permission request")
	}

	if _, err := setSelectOption(ctx, v.conn, ns.SessionId, "model", "big"); err != nil {
		t.Fatalf("set model=big: %v", err)
	}

	select {
	case <-v.permCancelled:
		t.Fatal("changing model while already in auto unexpectedly auto-approved pending permission")
	case err := <-turnDone:
		t.Fatalf("turn unexpectedly finished after unrelated model change: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	v.permAllow <- true
	if err := <-turnDone; err != nil {
		t.Fatalf("turn: %v", err)
	}
	v.waitFor(t, "agent: echo hold")
}

// TestMidTurnSetSessionModeAutoSyncsConfigAndModes checks that switching to
// auto via legacy SetSessionMode mid-turn resolves a pending permission and
// keeps both Modes and ConfigOptions in sync for subsequent viewers.
func TestMidTurnSetSessionModeAutoSyncsConfigAndModes(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	v := connectViewer(t, socket, false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}

	turnDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("via legacy mode")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		turnDone <- err
	}()

	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("timed out waiting for permission request")
	}

	if _, err := v.conn.SetSessionMode(ctx, acp.SetSessionModeRequest{SessionId: ns.SessionId, ModeId: "auto"}); err != nil {
		t.Fatalf("SetSessionMode(auto): %v", err)
	}
	select {
	case <-v.permCancelled:
	case <-ctx.Done():
		t.Fatal("pending permission was not cancelled on SetSessionMode(auto)")
	}
	if err := <-turnDone; err != nil {
		t.Fatalf("turn: %v", err)
	}
	v.waitFor(t, "agent: echo via legacy mode")

	v2 := connectViewer(t, socket, true)
	ls, err := v2.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Modes == nil || ls.Modes.CurrentModeId != "auto" {
		t.Fatalf("LoadSession modes = %+v, want CurrentModeId=auto", ls.Modes)
	}
	if got := selectOptionValue(ls.ConfigOptions, "mode"); got != "auto" {
		t.Fatalf("LoadSession config mode = %q, want auto", got)
	}
}

// TestMidTurnModeAutoUnblocksWhenAgentQueuesConfigOption checks that switching
// to mode=auto mid-turn immediately approves pending and subsequent permissions
// in the turn even when the upstream agent blocks SetSessionConfigOption behind
// the in-flight Prompt.
func TestMidTurnModeAutoUnblocksWhenAgentQueuesConfigOption(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	v := connectViewer(t, socket, false)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}

	turnDone := make(chan error, 1)
	go func() {
		resp, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: ns.SessionId, Prompt: prompt("block config two perms")})
		if err == nil && resp.StopReason != acp.StopReasonEndTurn {
			err = fmt.Errorf("stop reason = %s, want end_turn", resp.StopReason)
		}
		turnDone <- err
	}()

	select {
	case <-v.asked:
	case <-ctx.Done():
		t.Fatal("timed out waiting for perm1")
	}

	if _, err := setSelectOption(ctx, v.conn, ns.SessionId, "mode", "auto"); err != nil {
		t.Fatalf("set mode=auto: %v", err)
	}
	select {
	case <-v.permCancelled:
	case <-ctx.Done():
		t.Fatal("perm1 was not cancelled when upstream queued SetSessionConfigOption")
	}
	if err := <-turnDone; err != nil {
		t.Fatalf("turn: %v", err)
	}
	v.waitFor(t, "tool: step1", "agent: echo block config two perms")
	if len(v.asked) != 0 {
		t.Fatalf("viewer was asked %d extra time(s) during queued-config turn", len(v.asked))
	}

	v2 := connectViewer(t, socket, true)
	ls, err := v2.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: ns.SessionId, Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if ls.Modes == nil || ls.Modes.CurrentModeId != "auto" {
		t.Fatalf("LoadSession modes = %+v, want CurrentModeId=auto", ls.Modes)
	}
	if got := selectOptionValue(ls.ConfigOptions, "mode"); got != "auto" {
		t.Fatalf("LoadSession config mode = %q, want auto", got)
	}
}

func TestPreviewRPC(t *testing.T) {
	dir := t.TempDir()
	socket, stop := startDaemon(t, dir)
	defer stop()
	ctx := t.Context()

	v := connectViewer(t, socket, true)
	ns, err := v.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	sid := ns.SessionId
	for _, msg := range []string{"first question", "second question"} {
		if _, err := v.conn.Prompt(ctx, acp.PromptRequest{SessionId: sid, Prompt: prompt(msg)}); err != nil {
			t.Fatal(err)
		}
		<-v.asked
	}

	// Empty sessionId must be rejected with invalid params.
	if _, err := Request(ctx, socket, MethodPreview, PreviewRequest{}); err == nil {
		t.Fatal("expected error for empty sessionId")
	}

	// Trailing 2 events returned in chronological order with total = 4.
	raw, err := Request(ctx, socket, MethodPreview, PreviewRequest{SessionID: sid, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	var preview PreviewResponse
	if err := json.Unmarshal(raw, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Total != 4 || len(preview.Events) != 2 {
		t.Fatalf("preview = total:%d len:%d; want total:4 len:2", preview.Total, len(preview.Events))
	}
	if got := []string{updateText(preview.Events[0]), updateText(preview.Events[1])}; !reflect.DeepEqual(got, []string{"user:second question", "agent:echo second question"}) {
		t.Fatalf("preview events = %v", got)
	}

	// Unknown session returns empty slice and total 0.
	raw, err = Request(ctx, socket, MethodPreview, PreviewRequest{SessionID: "no-such-session"})
	if err != nil {
		t.Fatal(err)
	}
	var empty PreviewResponse
	if err := json.Unmarshal(raw, &empty); err != nil {
		t.Fatal(err)
	}
	if empty.Total != 0 || empty.Events == nil || len(empty.Events) != 0 {
		t.Fatalf("unknown session preview = %+v", empty)
	}

	// MethodSessions exposes FirstPrompt, LastMessage, and MessageCount.
	raw, err = Request(ctx, socket, MethodSessions, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Sessions []StoredSession `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 1 {
		t.Fatalf("sessions = %+v", listed.Sessions)
	}
	s := listed.Sessions[0]
	if s.FirstPrompt != "first question" || s.LastMessage != "echo second question" || s.MessageCount != 4 {
		t.Fatalf("session snippets = %+v", s)
	}
}
