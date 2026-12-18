package daemon

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/gfx-labs/go-acp"
)

// Extension methods a viewer can call besides ACP itself.
const (
	// MethodSessions lists the sessions the daemon has stored, with whether
	// each is running a turn and how many viewers it has.
	MethodSessions = "_wist/sessions"
	// MethodSearch searches the stored messages: {"query": "...", "limit": n}.
	MethodSearch = "_wist/search"
	// MethodPreview returns recent stored updates of a session for previewing:
	// {"sessionId": "...", "limit": n}.
	MethodPreview = "_wist/preview"
	// MethodReload restarts the connection's profile's agent so it reads
	// its config again.
	MethodReload = "_wist/reload"
	// MethodProfiles lists the profile names and the default profile:
	// {"profiles": ["agy", "towa"], "default": "towa"}.
	MethodProfiles = "_wist/profiles"
	// MethodOptions returns the config options the connection's profile,
	// or the one named by {"profile": "agy"}, last offered for a session,
	// {"profile": "agy", "configOptions": [...]}, so a client can pick
	// values before it creates a session. Apply them with
	// session/set_config_option once the session exists.
	MethodOptions = "_wist/options"
	// MethodWatch subscribes the connection to MethodSessionChanged.
	MethodWatch = "_wist/watch"
	// MethodSessionChanged is a notification carrying a StoredSession
	// whenever a session's title, busy state, viewers or pending
	// permission requests change.
	MethodSessionChanged = "_wist/session"
)

// StoredSession is one entry of MethodSessions.
type StoredSession struct {
	SessionRow
	Busy    bool `json:"busy"`
	Viewers int  `json:"viewers"`
	// Waiting counts permission requests no viewer has answered.
	Waiting int `json:"waiting"`
}

// SearchRequest is the parameter of MethodSearch.
type SearchRequest struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
	// SessionID limits the search to one session when set.
	SessionID acp.SessionId `json:"sessionId,omitempty"`
}

// PreviewRequest is the parameter of MethodPreview.
type PreviewRequest struct {
	SessionID acp.SessionId `json:"sessionId"`
	Limit     int           `json:"limit,omitempty"`
}

// PreviewResponse is the result of MethodPreview.
type PreviewResponse struct {
	Events []acp.SessionUpdate `json:"events"`
	Total  int                 `json:"total"`
}

const (
	// maxViewerQueue bounds queued live outbound notifications per viewer so a
	// suspended or stalled client cannot grow daemon memory without bound.
	maxViewerQueue     = 4096
	replayBatchSize    = 256
	viewerWriteTimeout = 30 * time.Second
)

// viewer is one connected client of the daemon.
type viewer struct {
	d    *Daemon
	raw  net.Conn
	conn *acp.AgentSideConnection
	// profile is the profile chosen in initialize; guarded by d.mu.
	profile string

	// sessions is guarded by d.mu.
	sessions map[acp.SessionId]*session

	// out queues messages so a slow viewer never blocks the agent: an
	// acp.SessionNotification, a StoredSession for MethodSessionChanged,
	// or a chan struct{} closed once everything before it is written.
	outMu  sync.Mutex
	out    []any
	closed bool
	wake   chan struct{}
	once   sync.Once
}

func (v *viewer) getProfile() string {
	v.d.mu.Lock()
	p := v.profile
	v.d.mu.Unlock()
	return p
}

func (v *viewer) setProfile(p string) {
	v.d.mu.Lock()
	v.profile = p
	v.d.mu.Unlock()
}

var (
	_ acp.Agent       = (*viewer)(nil)
	_ acp.AgentLoader = (*viewer)(nil)
)

// notify queues an update for the viewer.
func (v *viewer) notify(n acp.SessionNotification) { v.enqueue(n) }

func closeBarriers(ms []any) {
	for _, m := range ms {
		if ch, ok := m.(chan struct{}); ok {
			close(ch)
		}
	}
}

func (v *viewer) enqueue(m any) {
	v.enqueueMode(m, false)
}

func (v *viewer) enqueueReplay(m any) bool {
	return v.enqueueMode(m, true)
}

func (v *viewer) enqueueMode(m any, replay bool) bool {
	v.once.Do(func() {
		v.wake = make(chan struct{}, 1)
		go v.pump()
	})
	v.outMu.Lock()
	if v.closed {
		v.outMu.Unlock()
		if ch, ok := m.(chan struct{}); ok {
			close(ch)
		}
		return false
	}
	if _, isBarrier := m.(chan struct{}); !isBarrier && !replay && len(v.out) >= maxViewerQueue {
		v.closed = true
		dropped := v.out
		v.out = nil
		v.outMu.Unlock()
		closeBarriers(dropped)
		if v.raw != nil {
			_ = v.raw.Close()
		}
		return false
	}
	v.out = append(v.out, m)
	v.outMu.Unlock()
	select {
	case v.wake <- struct{}{}:
	default:
	}
	return true
}

func (v *viewer) isClosed() bool {
	v.outMu.Lock()
	c := v.closed
	v.outMu.Unlock()
	return c
}

// streamReplay writes historical updates to v in bounded backpressured batches
// so long transcripts never trigger the live slow-consumer queue cap.
func (v *viewer) streamReplay(ctx context.Context, sid acp.SessionId, events []acp.SessionUpdate) error {
	for i := 0; i < len(events); i += replayBatchSize {
		end := min(i+replayBatchSize, len(events))
		for _, u := range events[i:end] {
			if !v.enqueueReplay(acp.SessionNotification{SessionId: sid, Update: u}) {
				return net.ErrClosed
			}
		}
		written := make(chan struct{})
		if !v.enqueueReplay(written) {
			return net.ErrClosed
		}
		select {
		case <-written:
			if v.isClosed() {
				return net.ErrClosed
			}
		case <-v.conn.Done():
			return net.ErrClosed
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (v *viewer) pump() {
	abort := func(rem []any) {
		v.outMu.Lock()
		v.closed = true
		queued := v.out
		v.out = nil
		v.outMu.Unlock()
		closeBarriers(rem)
		closeBarriers(queued)
		if v.raw != nil {
			_ = v.raw.Close()
		}
	}
	for {
		select {
		case <-v.wake:
		case <-v.conn.Done():
			abort(nil)
			return
		}
		v.outMu.Lock()
		batch := v.out
		v.out = nil
		v.outMu.Unlock()
		for i, m := range batch {
			if ch, ok := m.(chan struct{}); ok {
				close(ch)
				continue
			}
			if v.raw != nil {
				_ = v.raw.SetWriteDeadline(time.Now().Add(viewerWriteTimeout))
			}
			var err error
			switch m := m.(type) {
			case acp.SessionNotification:
				err = v.conn.SessionUpdate(v.d.ctx, m)
			case StoredSession:
				err = v.conn.SendExtensionNotification(v.d.ctx, MethodSessionChanged, m)
			}
			if err != nil {
				abort(batch[i+1:])
				return
			}
		}
		if v.raw != nil {
			_ = v.raw.SetWriteDeadline(time.Time{})
		}
	}
}

// ProfileMeta is the _meta key of initialize that names the profile the
// connection uses: {"_meta": {"wist/profile": "agy"}}. Without it the
// connection uses the default profile.
const ProfileMeta = "wist/profile"

func (v *viewer) Initialize(_ context.Context, p acp.InitializeRequest) (acp.InitializeResponse, error) {
	name, _ := p.Meta[ProfileMeta].(string)
	prof, err := v.d.resolve(name)
	if err != nil {
		return acp.InitializeResponse{}, err
	}
	v.setProfile(prof.Name)
	up, err := v.d.agent(prof.Name)
	if err != nil {
		return acp.InitializeResponse{}, err
	}
	return up.init, nil
}

func (v *viewer) Authenticate(ctx context.Context, p acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.AuthenticateResponse{}, err
	}
	return up.conn.Authenticate(ctx, p)
}

func (v *viewer) Logout(ctx context.Context, p acp.LogoutRequest) (acp.LogoutResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.LogoutResponse{}, err
	}
	return up.conn.Logout(ctx, p)
}

func (v *viewer) AuthStatus(ctx context.Context, p acp.AuthStatusRequest) (acp.AuthStatusResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.AuthStatusResponse{}, err
	}
	return up.conn.AuthStatus(ctx, p)
}

// SessionOptions is not served: wist reports options per profile through
// its own options method.
func (v *viewer) SessionOptions(context.Context, acp.SessionOptionsRequest) (acp.SessionOptionsResponse, error) {
	return acp.SessionOptionsResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionOptions)
}

func (v *viewer) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	d := v.d
	prof := v.getProfile()
	up, err := d.agent(prof)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	prof = up.profile.Name
	resp, err := up.conn.NewSession(ctx, p)
	if err != nil {
		return resp, err
	}
	resp.ConfigOptions = d.applyDefaults(ctx, up, resp.SessionId, resp.ConfigOptions)
	syncMode(resp.Modes, resp.ConfigOptions)
	if err := d.store.Touch(d.ctx, resp.SessionId, p.Cwd, prof); err != nil {
		d.log.Warn("store session", "session", resp.SessionId, "err", err)
	}
	d.mu.Lock()
	s := d.sessionLocked(resp.SessionId, p.Cwd)
	s.profile, s.up, s.config, s.modes = prof, up, resp.ConfigOptions, cloneModes(resp.Modes)
	d.attachLocked(s, v)
	d.mu.Unlock()
	if err := d.store.SaveOptions(d.ctx, prof, resp.ConfigOptions, true); err != nil {
		d.log.Warn("store options", "profile", prof, "err", err)
	}
	return resp, nil
}

// LoadSession attaches the viewer to a session. A session the agent
// already has loaded is replayed from the daemon's store; otherwise the
// agent loads it (refreshing the store) first.
func (v *viewer) LoadSession(ctx context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	d := v.d
	prof := v.getProfile()
	d.mu.Lock()
	if s := d.sessions[p.SessionId]; s != nil && s.deleted {
		d.mu.Unlock()
		return acp.LoadSessionResponse{}, acp.NewResourceNotFound(map[string]any{"sessionId": p.SessionId, "error": "session was deleted"})
	}
	s := d.sessionLocked(p.SessionId, p.Cwd)
	d.mu.Unlock()

	s.load.Lock()
	if err := d.ensureLiveLocked(ctx, s, prof, p.McpServers); err != nil {
		s.load.Unlock()
		return acp.LoadSessionResponse{}, err
	}
	// Stream historical events outside d.mu with bounded backpressure, then
	// hand off atomically to live updates under d.mu once the tail is small.
	var lastSeq int64
	var resp acp.LoadSessionResponse
	var written chan struct{}
	for {
		events, nextSeq, err := d.store.Events(ctx, s.id, lastSeq)
		if err != nil {
			s.load.Unlock()
			return acp.LoadSessionResponse{}, err
		}
		if len(events) > 0 {
			if err := v.streamReplay(ctx, s.id, coalesce(events)); err != nil {
				s.load.Unlock()
				return acp.LoadSessionResponse{}, err
			}
			lastSeq = nextSeq
		}
		d.mu.Lock()
		if s.deleted {
			d.mu.Unlock()
			s.load.Unlock()
			return acp.LoadSessionResponse{}, acp.NewResourceNotFound(map[string]any{"sessionId": s.id, "error": "session was deleted"})
		}
		delta, deltaSeq, err := d.store.Events(ctx, s.id, lastSeq)
		if err != nil {
			d.mu.Unlock()
			s.load.Unlock()
			return acp.LoadSessionResponse{}, err
		}
		if len(delta) > replayBatchSize {
			d.mu.Unlock()
			if err := v.streamReplay(ctx, s.id, coalesce(delta)); err != nil {
				s.load.Unlock()
				return acp.LoadSessionResponse{}, err
			}
			lastSeq = deltaSeq
			continue
		}
		for _, u := range coalesce(delta) {
			if !v.enqueueReplay(acp.SessionNotification{SessionId: s.id, Update: u}) {
				d.mu.Unlock()
				s.load.Unlock()
				return acp.LoadSessionResponse{}, net.ErrClosed
			}
		}
		d.attachLocked(s, v)
		resp = acp.LoadSessionResponse{ConfigOptions: s.config, Modes: cloneModes(s.modes)}
		// ACP has the agent replay a session before answering session/load.
		// Wait until the queued replay is written, so the client can treat
		// the response as the end of the replay.
		written = make(chan struct{})
		v.enqueueReplay(written)
		d.mu.Unlock()
		break
	}
	s.load.Unlock()
	select {
	case <-written:
		if v.isClosed() {
			return acp.LoadSessionResponse{}, net.ErrClosed
		}
	case <-v.conn.Done():
		return acp.LoadSessionResponse{}, net.ErrClosed
	case <-ctx.Done():
		return acp.LoadSessionResponse{}, ctx.Err()
	}
	return resp, nil
}

// ensureLive loads s in the current agent when it is not loaded there,
// replacing its stored updates with the agent's replay once LoadSession
// succeeds. Viewers already attached see none of the replay: they have the
// transcript.
//
// A session belongs to the profile that created it; profile is the
// caller's, and a session of another profile is not found.
func (d *Daemon) ensureLive(ctx context.Context, s *session, profile string, mcp []acp.McpServer) error {
	s.load.Lock()
	defer s.load.Unlock()
	return d.ensureLiveLocked(ctx, s, profile, mcp)
}

func (d *Daemon) ensureLiveLocked(ctx context.Context, s *session, profile string, mcp []acp.McpServer) error {
	p, err := d.resolve(profile)
	if err != nil {
		return err
	}
	profile = p.Name
	d.mu.Lock()
	if s.deleted {
		d.mu.Unlock()
		return acp.NewResourceNotFound(map[string]any{"sessionId": s.id, "error": "session was deleted"})
	}
	owner := s.profile
	d.mu.Unlock()
	if owner == "" {
		row, err := d.store.Session(ctx, s.id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		owner = row.Profile
	}
	if owner != "" && owner != profile {
		return acp.NewResourceNotFound(map[string]any{"sessionId": s.id, "error": fmt.Sprintf("session belongs to profile %q, not %q", owner, profile)})
	}
	up, err := d.agent(profile)
	if err != nil {
		return err
	}
	d.mu.Lock()
	live, cwd := s.up == up, s.cwd
	d.mu.Unlock()
	if live {
		return nil
	}
	if !up.init.AgentCapabilities.LoadSession {
		return acp.NewMethodNotFound(acp.AgentMethodSessionLoad)
	}
	if cwd == "" {
		row, err := d.store.Session(ctx, s.id)
		if errors.Is(err, sql.ErrNoRows) {
			return acp.NewResourceNotFound(map[string]any{"sessionId": s.id, "error": "unknown working directory"})
		}
		if err != nil {
			return err
		}
		cwd = row.Cwd
	}
	if mcp == nil {
		mcp = []acp.McpServer{}
	}
	d.mu.Lock()
	s.quiet = true
	s.replay = nil
	d.mu.Unlock()
	resp, err := up.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: s.id, Cwd: cwd, McpServers: mcp})
	if err != nil {
		d.mu.Lock()
		s.quiet = false
		s.replay = nil
		d.mu.Unlock()
		return err
	}
	d.mu.Lock()
	replayed := s.replay
	s.replay = nil
	d.mu.Unlock()

	var ti textIndex
	var msgs []message
	for _, u := range replayed {
		if kind, text, ok := messageText(u); ok {
			if done, flush := ti.add(kind, text); flush {
				msgs = append(msgs, done)
			}
		} else if done, flush := ti.flush(); flush {
			msgs = append(msgs, done)
		}
	}
	if done, flush := ti.flush(); flush {
		msgs = append(msgs, done)
	}
	if err := d.store.Replace(d.ctx, s.id, replayed, msgs); err != nil {
		d.mu.Lock()
		s.quiet = false
		s.replay = nil
		d.mu.Unlock()
		return err
	}
	d.mu.Lock()
	s.text = textIndex{}
	s.quiet = false
	s.profile, s.up, s.cwd, s.config, s.modes = profile, up, cwd, resp.ConfigOptions, cloneModes(resp.Modes)
	for _, u := range s.replay {
		d.recordLocked(s, u)
		d.broadcastLocked(s, nil, u)
	}
	s.replay = nil
	d.mu.Unlock()
	if err := d.store.SaveOptions(d.ctx, profile, resp.ConfigOptions, false); err != nil {
		d.log.Warn("store options", "profile", profile, "err", err)
	}
	if err := d.store.Place(d.ctx, s.id, cwd, profile); err != nil {
		d.log.Warn("store session", "session", s.id, "err", err)
	}
	return nil
}

func (v *viewer) ResumeSession(ctx context.Context, p acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	d := v.d
	up, err := d.agent(v.getProfile())
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	resp, err := up.conn.ResumeSession(ctx, p)
	if err != nil {
		return resp, err
	}
	d.mu.Lock()
	s := d.sessionLocked(p.SessionId, p.Cwd)
	s.profile, s.up, s.config, s.modes = up.profile.Name, up, resp.ConfigOptions, cloneModes(resp.Modes)
	d.attachLocked(s, v)
	d.mu.Unlock()
	return resp, nil
}

// Prompt runs a turn, and a turn keeps running when the viewer that sent it
// disconnects. A prompt sent while another is pending goes to the agent
// right away: the agent decides what happens to the running turn. agy, for
// one, keeps a turn open while a background command runs and ends it when
// the next prompt arrives.
func (v *viewer) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	d := v.d
	s, err := v.session(p.SessionId)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	s.turn.RLock()
	defer s.turn.RUnlock()
	d.mu.Lock()
	if s.deleted {
		d.mu.Unlock()
		return acp.PromptResponse{}, acp.NewResourceNotFound(map[string]any{"sessionId": p.SessionId, "error": "session was deleted"})
	}
	d.mu.Unlock()
	if err := d.ensureLive(ctx, s, v.getProfile(), nil); err != nil {
		return acp.PromptResponse{}, err
	}
	d.mu.Lock()
	up := s.up
	if s.prompts == 0 {
		s.turnAutoApprove = false
	}
	s.prompts++
	d.changedLocked(s)
	// The agent does not echo the prompt, so the other viewers see it
	// here, and the store keeps it for replay.
	for _, b := range p.Prompt {
		u := acp.SessionUpdate{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: b}}
		d.recordLocked(s, u)
		d.broadcastLocked(s, v, u)
	}
	d.flushLocked(s)
	d.mu.Unlock()
	resp, err := up.conn.Prompt(context.WithoutCancel(ctx), p)
	d.mu.Lock()
	s.prompts--
	if s.prompts == 0 {
		s.turnAutoApprove = false
	}
	d.flushLocked(s)
	cwd, prof := s.cwd, s.profile
	d.mu.Unlock()
	if err := d.store.Touch(d.ctx, s.id, cwd, prof); err != nil {
		d.log.Warn("store session", "session", s.id, "err", err)
	}
	d.mu.Lock()
	d.changedLocked(s)
	d.mu.Unlock()
	return resp, err
}

func (v *viewer) Cancel(ctx context.Context, p acp.CancelNotification) error {
	d := v.d
	d.mu.Lock()
	var up *upstream
	if s := d.sessions[p.SessionId]; s != nil {
		up = s.up
	}
	d.mu.Unlock()
	if up == nil {
		return nil
	}
	return up.conn.Cancel(ctx, p)
}

func (v *viewer) SetSessionConfigOption(ctx context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	var id acp.SessionId
	switch {
	case p.ValueId != nil:
		id = p.ValueId.SessionId
	case p.Boolean != nil:
		id = p.Boolean.SessionId
	}
	s, err := v.session(id)
	if err != nil {
		return acp.SetSessionConfigOptionResponse{}, err
	}
	if err := v.d.ensureLive(ctx, s, v.getProfile(), nil); err != nil {
		return acp.SetSessionConfigOptionResponse{}, err
	}
	var gen uint64
	var isMode, optimistic bool
	v.d.mu.Lock()
	up := s.up
	if up == nil {
		v.d.mu.Unlock()
		return acp.SetSessionConfigOptionResponse{}, acp.NewInternalError(map[string]any{"error": "session has no active agent"})
	}
	var wantAuto, valid bool
	isMode, wantAuto, valid = requestedModeAuto(s.config, s.modes, p)
	if isMode && valid {
		wasAuto := isAutoMode(s.config, s.modes)
		if !wasAuto && wantAuto && (s.prompts > 0 || len(s.perms) > 0) {
			s.modeGen++
			gen = s.modeGen
			s.turnAutoApprove = true
			optimistic = true
			autoApprovePendingLocked(s)
		} else if !wantAuto && s.turnAutoApprove {
			s.modeGen++
			s.turnAutoApprove = false
		}
	}
	v.d.mu.Unlock()
	resp, err := up.conn.SetSessionConfigOption(ctx, p)
	if err != nil {
		if optimistic {
			v.d.mu.Lock()
			if s.modeGen == gen && !isAutoMode(s.config, s.modes) {
				s.turnAutoApprove = false
			}
			v.d.mu.Unlock()
		}
		return resp, err
	}
	u := acp.SessionUpdate{ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{ConfigOptions: resp.ConfigOptions}}
	v.d.mu.Lock()
	wasAuto := isAutoMode(s.config, s.modes)
	v.d.recordLocked(s, u)
	v.d.broadcastLocked(s, v, u)
	if isMode || wasAuto != isAutoMode(s.config, s.modes) {
		v.d.syncTurnAutoApproveLocked(s, wasAuto)
	}
	v.d.mu.Unlock()
	return resp, nil
}

func (v *viewer) SetSessionMode(ctx context.Context, p acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	s, err := v.session(p.SessionId)
	if err != nil {
		return acp.SetSessionModeResponse{}, err
	}
	if err := v.d.ensureLive(ctx, s, v.getProfile(), nil); err != nil {
		return acp.SetSessionModeResponse{}, err
	}
	var gen uint64
	var optimistic bool
	v.d.mu.Lock()
	up := s.up
	if up == nil {
		v.d.mu.Unlock()
		return acp.SetSessionModeResponse{}, acp.NewInternalError(map[string]any{"error": "session has no active agent"})
	}
	if wantAuto, valid := requestedLegacyModeAuto(s.config, s.modes, p.ModeId); valid {
		wasAuto := isAutoMode(s.config, s.modes)
		if !wasAuto && wantAuto && (s.prompts > 0 || len(s.perms) > 0) {
			s.modeGen++
			gen = s.modeGen
			s.turnAutoApprove = true
			optimistic = true
			autoApprovePendingLocked(s)
		} else if !wantAuto && s.turnAutoApprove {
			s.modeGen++
			s.turnAutoApprove = false
		}
	}
	v.d.mu.Unlock()
	resp, err := up.conn.SetSessionMode(ctx, p)
	if err != nil {
		if optimistic {
			v.d.mu.Lock()
			if s.modeGen == gen && !isAutoMode(s.config, s.modes) {
				s.turnAutoApprove = false
			}
			v.d.mu.Unlock()
		}
		return resp, err
	}
	u := acp.SessionUpdate{CurrentModeUpdate: &acp.SessionCurrentModeUpdate{CurrentModeId: p.ModeId}}
	v.d.mu.Lock()
	wasAuto := isAutoMode(s.config, s.modes)
	v.d.recordLocked(s, u)
	v.d.broadcastLocked(s, v, u)
	v.d.syncTurnAutoApproveLocked(s, wasAuto)
	v.d.mu.Unlock()
	return resp, nil
}

func (v *viewer) ListSessions(ctx context.Context, p acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.ListSessionsResponse{}, err
	}
	resp, err := up.conn.ListSessions(ctx, p)
	if err != nil {
		return resp, err
	}
	if err := v.d.store.RememberBatch(ctx, resp.Sessions, up.profile.Name); err != nil {
		v.d.log.Warn("store sessions", "count", len(resp.Sessions), "err", err)
	}
	return resp, nil
}

func (v *viewer) CloseSession(ctx context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	return up.conn.CloseSession(ctx, p)
}

func (v *viewer) DeleteSession(ctx context.Context, p acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	d := v.d
	up, err := d.agent(v.getProfile())
	if err != nil {
		return acp.DeleteSessionResponse{}, err
	}
	// Serialize with any overlapping turn or load on this session so queued
	// work cannot resurrect deleted rows after deletion completes.
	d.mu.Lock()
	s := d.sessionLocked(p.SessionId, "")
	d.mu.Unlock()
	s.turn.Lock()
	defer s.turn.Unlock()
	s.load.Lock()
	defer s.load.Unlock()

	d.mu.Lock()
	alreadyDeletedUpstream := s.upstreamDeleted
	d.mu.Unlock()

	var resp acp.DeleteSessionResponse
	if !alreadyDeletedUpstream {
		resp, err = up.conn.DeleteSession(ctx, p)
		if err != nil {
			return resp, err
		}
		d.mu.Lock()
		s.upstreamDeleted = true
		s.deleted = true
		for vw := range s.viewers {
			delete(vw.sessions, p.SessionId)
		}
		clear(s.viewers)
		d.mu.Unlock()
	}
	if err := d.store.Delete(d.ctx, p.SessionId); err != nil {
		d.log.Warn("delete stored session", "session", p.SessionId, "err", err)
		return resp, acp.NewInternalError(map[string]any{
			"sessionId": p.SessionId,
			"error":     fmt.Sprintf("deleted upstream session, but local store cleanup failed (retry delete): %v", err),
		})
	}
	d.mu.Lock()
	if d.sessions[p.SessionId] == s {
		delete(d.sessions, p.SessionId)
	}
	d.mu.Unlock()
	return resp, nil
}

func (v *viewer) UnstableForkSession(ctx context.Context, p acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	resp, err := up.conn.UnstableForkSession(ctx, p)
	if err != nil {
		return resp, err
	}
	if err := v.d.store.Touch(v.d.ctx, acp.SessionId(resp.SessionId), p.Cwd, up.profile.Name); err != nil {
		v.d.log.Warn("store session", "session", resp.SessionId, "err", err)
	}
	return resp, nil
}

func (v *viewer) SetSessionTitle(ctx context.Context, p acp.SetSessionTitleRequest) (acp.SetSessionTitleResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.SetSessionTitleResponse{}, err
	}
	resp, err := up.conn.SetSessionTitle(ctx, p)
	if err != nil {
		return resp, err
	}
	sid := acp.SessionId(p.SessionId)
	if err := v.d.store.SetTitle(v.d.ctx, sid, p.Title); err != nil {
		v.d.log.Warn("update session title", "session", sid, "err", err)
	}
	v.d.mu.Lock()
	if s := v.d.sessions[sid]; s != nil {
		v.d.changedLocked(s)
	}
	v.d.mu.Unlock()
	return resp, nil
}

func (v *viewer) UnstableArchiveSession(ctx context.Context, p acp.UnstableArchiveSessionRequest) (acp.UnstableArchiveSessionResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.UnstableArchiveSessionResponse{}, err
	}
	return up.conn.UnstableArchiveSession(ctx, p)
}

func (v *viewer) UnstableUnarchiveSession(ctx context.Context, p acp.UnstableUnarchiveSessionRequest) (acp.UnstableUnarchiveSessionResponse, error) {
	up, err := v.d.agent(v.getProfile())
	if err != nil {
		return acp.UnstableUnarchiveSessionResponse{}, err
	}
	return up.conn.UnstableUnarchiveSession(ctx, p)
}

// session returns a session the viewer may drive: one it created or
// loaded on this connection.
func (v *viewer) session(id acp.SessionId) (*session, error) {
	v.d.mu.Lock()
	defer v.d.mu.Unlock()
	s := v.sessions[id]
	if s == nil {
		return nil, acp.NewInvalidParams(map[string]any{"error": fmt.Sprintf("session %s is not loaded on this connection", id)})
	}
	return s, nil
}

func (v *viewer) listStored(ctx context.Context, _ string, _ jsontext.Value) (any, *acp.RequestError) {
	rows, err := v.d.store.Sessions(ctx)
	if err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	out := make([]StoredSession, len(rows))
	v.d.mu.Lock()
	for i, r := range rows {
		out[i].SessionRow = r
		if s := v.d.sessions[acp.SessionId(r.ID)]; s != nil {
			s.fill(&out[i])
		}
	}
	v.d.mu.Unlock()
	return map[string]any{"sessions": out}, nil
}

func (v *viewer) search(ctx context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
	req, rerr := decode[SearchRequest](params)
	if rerr != nil {
		return nil, rerr
	}
	if req.Limit <= 0 {
		return nil, acp.NewInvalidParams(map[string]any{"error": "limit must be positive"})
	}
	hits, err := v.d.store.Search(ctx, req.Query, req.SessionID, req.Limit)
	if err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	return map[string]any{"hits": hits}, nil
}

func (v *viewer) preview(ctx context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
	req, rerr := decode[PreviewRequest](params)
	if rerr != nil {
		return nil, rerr
	}
	if req.SessionID == "" {
		return nil, acp.NewInvalidParams(map[string]any{"error": "sessionId is required"})
	}
	events, total, err := v.d.store.RecentEvents(ctx, req.SessionID, req.Limit)
	if err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	if events == nil {
		events = []acp.SessionUpdate{}
	}
	return PreviewResponse{Events: events, Total: total}, nil
}

func (v *viewer) reload(context.Context, string, jsontext.Value) (any, *acp.RequestError) {
	if err := v.d.reload(v.getProfile()); err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	return map[string]any{}, nil
}

// ShutdownRequest is the params of MethodShutdown.
type ShutdownRequest struct {
	// Force stops the daemon even while turns are running or waiting.
	Force bool `json:"force,omitempty"`
}

func (v *viewer) stopDaemon(ctx context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
	req, rerr := decode[ShutdownRequest](params)
	if rerr != nil {
		return nil, rerr
	}
	if !req.Force {
		if active := v.d.activeSessions(); len(active) > 0 {
			e := acp.NewInternalError(map[string]any{"sessions": active})
			e.Message = fmt.Sprintf("%d session(s) running or waiting for permission: %s", len(active), strings.Join(active, ", "))
			return nil, e
		}
	}
	if !acp.AfterResponse(ctx, v.d.shutdown) {
		v.d.shutdown()
	}
	return map[string]any{}, nil
}

func (v *viewer) profiles(context.Context, string, jsontext.Value) (any, *acp.RequestError) {
	def, err := v.d.resolve("")
	if err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	names := []string{def.Name}
	if v.d.opts.Profiles != nil {
		names = v.d.opts.Profiles()
	}
	return map[string]any{"profiles": names, "default": def.Name}, nil
}

func (v *viewer) options(ctx context.Context, _ string, params jsontext.Value) (any, *acp.RequestError) {
	p, rerr := decode[struct {
		Profile string `json:"profile,omitzero"`
	}](params)
	if rerr != nil {
		return nil, rerr
	}
	name := p.Profile
	if name == "" {
		name = v.getProfile()
	}
	prof, err := v.d.resolve(name)
	if err != nil {
		return nil, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	opts, err := v.d.store.Options(ctx, prof.Name)
	if err != nil {
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	if opts == nil {
		opts = []acp.SessionConfigOption{}
	} else {
		opts = overlayProfileOptions(opts, prof.SessionOptions)
	}
	return struct {
		Profile       string                    `json:"profile"`
		ConfigOptions []acp.SessionConfigOption `json:"configOptions"`
	}{prof.Name, opts}, nil
}

func isModeSelect(s *acp.SessionConfigOptionSelect) bool {
	return s != nil && ((s.Category != nil && *s.Category == acp.SessionConfigOptionCategoryMode) || s.Id == "mode")
}

func isAutoValue(value, name string) bool {
	return strings.EqualFold(value, "auto") || strings.EqualFold(name, "auto")
}

func modeSelectOption(opts []acp.SessionConfigOption) *acp.SessionConfigOptionSelect {
	for _, o := range opts {
		if isModeSelect(o.Select) {
			return o.Select
		}
	}
	return nil
}

func isAutoMode(opts []acp.SessionConfigOption, modes *acp.SessionModeState) bool {
	if s := modeSelectOption(opts); s != nil && s.CurrentValue != "" {
		var name string
		if c, ok := findSelectOption(s.Options, s.CurrentValue); ok {
			name = c.Name
		}
		return isAutoValue(string(s.CurrentValue), name)
	}
	if modes != nil && modes.CurrentModeId != "" {
		var name string
		for _, m := range modes.AvailableModes {
			if m.Id == modes.CurrentModeId {
				name = m.Name
				break
			}
		}
		return isAutoValue(string(modes.CurrentModeId), name)
	}
	return false
}

func requestedModeAuto(opts []acp.SessionConfigOption, modes *acp.SessionModeState, req acp.SetSessionConfigOptionRequest) (isMode, auto, valid bool) {
	if req.ValueId == nil {
		return false, false, false
	}
	if s := modeSelectOption(opts); s != nil {
		if req.ValueId.ConfigId != s.Id {
			return false, false, false
		}
		if c, ok := findSelectOption(s.Options, req.ValueId.Value); ok {
			return true, isAutoValue(string(c.Value), c.Name), true
		}
		return true, false, false
	}
	if req.ValueId.ConfigId != "mode" {
		return false, false, false
	}
	if modes != nil {
		want := acp.SessionModeId(req.ValueId.Value)
		for _, m := range modes.AvailableModes {
			if m.Id == want {
				return true, isAutoValue(string(m.Id), m.Name), true
			}
		}
	}
	return true, false, false
}

func requestedLegacyModeAuto(opts []acp.SessionConfigOption, modes *acp.SessionModeState, modeID acp.SessionModeId) (auto, valid bool) {
	if modes != nil {
		for _, m := range modes.AvailableModes {
			if m.Id == modeID {
				return isAutoValue(string(m.Id), m.Name), true
			}
		}
	}
	if s := modeSelectOption(opts); s != nil {
		if c, ok := findSelectOption(s.Options, acp.SessionConfigValueId(modeID)); ok {
			return isAutoValue(string(c.Value), c.Name), true
		}
	}
	return false, false
}

// syncConfigMode returns a non-mutating copy of opts with the mode select
// option updated to modeID when modeID is an offered choice.
func syncConfigMode(opts []acp.SessionConfigOption, modeID acp.SessionModeId) []acp.SessionConfigOption {
	if len(opts) == 0 || modeID == "" {
		return opts
	}
	val := acp.SessionConfigValueId(modeID)
	for i, o := range opts {
		if !isModeSelect(o.Select) {
			continue
		}
		if o.Select.CurrentValue == val || !hasSelectValue(o.Select.Options, val) {
			return opts
		}
		out := make([]acp.SessionConfigOption, len(opts))
		copy(out, opts)
		s := *o.Select
		s.CurrentValue = val
		out[i] = acp.SessionConfigOption{Select: &s}
		return out
	}
	return opts
}

// syncMode updates modes.CurrentModeId from the mode select option in opts
// so mode state stays aligned with config options after defaults apply.
func syncMode(modes *acp.SessionModeState, opts []acp.SessionConfigOption) {
	if modes == nil {
		return
	}
	if s := modeSelectOption(opts); s != nil && s.CurrentValue != "" {
		modes.CurrentModeId = acp.SessionModeId(s.CurrentValue)
	}
}

func cloneModes(m *acp.SessionModeState) *acp.SessionModeState {
	if m == nil {
		return nil
	}
	cp := *m
	return &cp
}

// overlayProfileOptions returns a copy of opts with matching profile
// SessionOptions applied as current values, without mutating opts.
func overlayProfileOptions(opts []acp.SessionConfigOption, values map[string]string) []acp.SessionConfigOption {
	if len(opts) == 0 || len(values) == 0 {
		return opts
	}
	out := make([]acp.SessionConfigOption, len(opts))
	for i, o := range opts {
		switch {
		case o.Select != nil:
			s := *o.Select
			if v, ok := values[string(s.Id)]; ok {
				val := acp.SessionConfigValueId(v)
				if hasSelectValue(s.Options, val) {
					s.CurrentValue = val
				}
			}
			out[i] = acp.SessionConfigOption{Select: &s}
		case o.Boolean != nil:
			b := *o.Boolean
			if v, ok := values[string(b.Id)]; ok {
				if on, err := strconv.ParseBool(v); err == nil {
					b.CurrentValue = on
				}
			}
			out[i] = acp.SessionConfigOption{Boolean: &b}
		default:
			out[i] = o
		}
	}
	return out
}

func findSelectOption(opts acp.SessionConfigSelectOptions, want acp.SessionConfigValueId) (acp.SessionConfigSelectOption, bool) {
	if opts.Ungrouped != nil {
		for _, c := range *opts.Ungrouped {
			if c.Value == want {
				return c, true
			}
		}
	}
	if opts.Grouped != nil {
		for _, g := range *opts.Grouped {
			for _, c := range g.Options {
				if c.Value == want {
					return c, true
				}
			}
		}
	}
	return acp.SessionConfigSelectOption{}, false
}

func hasSelectValue(opts acp.SessionConfigSelectOptions, want acp.SessionConfigValueId) bool {
	_, ok := findSelectOption(opts, want)
	return ok
}

func (v *viewer) watch(context.Context, string, jsontext.Value) (any, *acp.RequestError) {
	v.d.mu.Lock()
	v.d.watchers[v] = struct{}{}
	v.d.mu.Unlock()
	return map[string]any{}, nil
}
