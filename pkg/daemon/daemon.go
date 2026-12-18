package daemon

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
)

// Options configures a daemon.
type Options struct {
	// Profile resolves a profile name to its agent, "" naming the default
	// profile.
	Profile func(name string) (agent.Profile, error)
	// Profiles lists the profile names for MethodProfiles.
	Profiles func() []string
	Socket   string // unix socket to listen on
	DB       string // SQLite database path
	Logger   *slog.Logger
}

// Daemon runs one agent process per profile and multiplexes each
// between viewers.
type Daemon struct {
	opts  Options
	store *Store
	log   *slog.Logger
	ctx   context.Context
	// shutdown ends ctx, which stops the daemon.
	shutdown context.CancelFunc

	mu       sync.Mutex
	ups      map[string]*upstream   // by profile name
	profMu   map[string]*sync.Mutex // serializes start/reload per profile outside d.mu
	sessions map[acp.SessionId]*session
	watchers map[*viewer]struct{}
}

// upstream is one agent process and the ACP connection to it.
type upstream struct {
	profile  agent.Profile
	proc     *agent.Process
	conn     *acp.ClientSideConnection
	init     acp.InitializeResponse
	cancel   context.CancelFunc
	stopOnce sync.Once
	dead     bool // set under d.mu when Serve exits
}

// session is the daemon's view of one agent session.
type session struct {
	id  acp.SessionId
	cwd string
	// profile names the agent the session belongs to.
	profile string
	// up is the agent connection the session is loaded in; a session is
	// live only while up is its profile's current upstream.
	up              *upstream
	config          []acp.SessionConfigOption
	modes           *acp.SessionModeState
	prompts         int // pending prompts; the session is busy while there are any
	turnAutoApprove bool
	modeGen         uint64
	deleted         bool // set under d.mu once upstream delete succeeds
	// upstreamDeleted remembers that the agent already deleted the session
	// so a retried DeleteSession after a local SQLite failure skips the RPC.
	upstreamDeleted bool
	viewers         map[*viewer]struct{}
	perms           map[*permission]struct{}
	// quiet is set while the agent replays the session into replay;
	// attached viewers already have that transcript, and the store is
	// replaced atomically once LoadSession succeeds.
	quiet  bool
	replay []acp.SessionUpdate
	text   textIndex
	turn   sync.RWMutex // prompts share it; delete takes it alone
	load   sync.Mutex   // orders loads
}

// Run listens on o.Socket and serves viewers until ctx ends. It fails when
// another daemon holds the socket.
func Run(ctx context.Context, o Options) error {
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(filepath.Dir(o.Socket), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(o.Socket+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("another wist daemon is serving %s", o.Socket)
	}
	store, err := OpenStore(o.DB)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := os.Remove(o.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", o.Socket)
	if err != nil {
		return err
	}
	if err := os.Chmod(o.Socket, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(o.Socket)
		return err
	}
	defer func() { _ = os.Remove(o.Socket) }()
	ctx, shutdown := context.WithCancel(ctx)
	defer shutdown()
	d := &Daemon{
		opts:     o,
		store:    store,
		log:      log,
		ctx:      ctx,
		shutdown: shutdown,
		sessions: map[acp.SessionId]*session{},
		watchers: map[*viewer]struct{}{},
		ups:      map[string]*upstream{},
		profMu:   map[string]*sync.Mutex{},
	}
	teardownDone := make(chan struct{})
	go func() {
		defer close(teardownDone)
		<-ctx.Done()
		_ = ln.Close()
		// Tear down upstreams before wg.Wait so detached towa_socket prompts
		// unblock instead of stalling shutdown.
		d.stopAllUpstreams()
	}()
	log.Info("listening", "socket", o.Socket)
	var wg sync.WaitGroup
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		wg.Go(func() { d.serve(c) })
	}
	shutdown()
	<-teardownDone
	wg.Wait()
	d.stopAllUpstreams()
	return nil
}

func (d *Daemon) stopAllUpstreams() {
	d.mu.Lock()
	ups := d.ups
	d.ups = map[string]*upstream{}
	d.mu.Unlock()
	for _, up := range ups {
		up.stop()
	}
}

func (d *Daemon) profileLock(name string) *sync.Mutex {
	d.mu.Lock()
	defer d.mu.Unlock()
	m := d.profMu[name]
	if m == nil {
		m = &sync.Mutex{}
		d.profMu[name] = m
	}
	return m
}

// resolve returns the profile named name, or the default profile.
func (d *Daemon) resolve(name string) (agent.Profile, error) {
	p, err := d.opts.Profile(name)
	if err != nil {
		return p, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	return p, nil
}

// currentProfile returns the latest configuration of up's profile, falling
// back to the profile up started with if resolving fails.
func (d *Daemon) currentProfile(up *upstream) agent.Profile {
	p, err := d.resolve(up.profile.Name)
	if err != nil {
		d.log.Warn("resolve profile", "profile", up.profile.Name, "err", err)
		return up.profile
	}
	return p
}

// publishUpstream installs up as name's active upstream only if the daemon
// is still running and up's connection is still alive. If rejected, up is
// stopped before returning an error.
func (d *Daemon) publishUpstream(name string, up *upstream) error {
	d.mu.Lock()
	if d.ctx.Err() != nil {
		d.mu.Unlock()
		up.stop()
		return d.ctx.Err()
	}
	select {
	case <-up.conn.Done():
		up.dead = true
	default:
	}
	if up.dead {
		d.mu.Unlock()
		up.stop()
		return fmt.Errorf("agent %q disconnected during startup", name)
	}
	d.ups[name] = up
	d.mu.Unlock()
	return nil
}

// agent returns the running agent of the profile, starting it when there
// is none. Startup is serialized per profile so d.mu is never held across
// subprocess launch or Initialize RPCs.
func (d *Daemon) agent(profile string) (*upstream, error) {
	p, err := d.resolve(profile)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	if up := d.ups[p.Name]; up != nil {
		d.mu.Unlock()
		return up, nil
	}
	d.mu.Unlock()

	pm := d.profileLock(p.Name)
	pm.Lock()
	defer pm.Unlock()

	d.mu.Lock()
	if up := d.ups[p.Name]; up != nil {
		d.mu.Unlock()
		return up, nil
	}
	d.mu.Unlock()

	up, err := d.start(p)
	if err != nil {
		return nil, err
	}
	if err := d.publishUpstream(p.Name, up); err != nil {
		return nil, err
	}
	return up, nil
}

func (d *Daemon) start(p agent.Profile) (*upstream, error) {
	// upCtx owns the upstream's Serve loop and is cancelled only by up.stop(),
	// so daemon shutdown cancels it through stopAllUpstreams rather than racing
	// with Serve's cleanup goroutine over d.ups.
	upCtx, cancel := context.WithCancel(context.Background())
	startCtx := upCtx
	if p.TowaSocket != "" {
		// Socket dial/poll must abort immediately if the daemon shuts down.
		startCtx = d.ctx
	}
	o := p.Options("", "")
	d.log.Info("starting agent", "profile", p.Name, "command", p.Command)
	proc, err := agent.Start(startCtx, o)
	if err != nil {
		cancel()
		return nil, err
	}
	up := &upstream{profile: p, proc: proc, cancel: cancel}
	up.conn = acp.NewClientSideConnection(&client{d: d, up: up}, proc.Stdin, proc.Stdout, d.log)
	go func() {
		err := up.conn.Serve(upCtx)
		d.log.Info("agent connection closed", "profile", p.Name, "err", err)
		d.mu.Lock()
		up.dead = true
		if d.ups[p.Name] == up {
			delete(d.ups, p.Name)
		}
		d.mu.Unlock()
		// Reap and close log on unexpected disconnect (idempotent via stopOnce).
		up.stop()
	}()
	title := "wist"
	initCtx, cancelInit := context.WithCancel(d.ctx)
	defer cancelInit()
	up.init, err = up.conn.Initialize(initCtx, acp.InitializeRequest{
		ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo:      &acp.Implementation{Name: "wist", Title: &title, Version: "0.1.0"},
		ClientCapabilities: acp.ClientCapabilities{
			Plan: &acp.PlanCapabilities{},
			Session: &acp.ClientSessionCapabilities{
				Compaction:    &acp.CompactionCapabilities{},
				ConfigOptions: &acp.SessionConfigOptionsCapabilities{Boolean: &acp.BooleanConfigOptionCapabilities{}},
				Notices:       &acp.NoticeCapabilities{},
				TokenUsage:    &acp.TokenUsageCapabilities{},
			},
		},
	})
	if err != nil {
		up.stop()
		return nil, fmt.Errorf("initialize agent: %w (log: %s)", err, o.Log)
	}
	return up, nil
}

func (u *upstream) stop() {
	u.stopOnce.Do(func() {
		// Close stdin and wait for graceful exit before cancelling upCtx,
		// except for socket connections where closing stdin closes the conn.
		u.proc.Stop(2 * time.Second)
		u.cancel()
	})
}

// reload restarts the profile's agent so it reads its config again.
// Viewers load their sessions again afterwards.
func (d *Daemon) reload(profile string) error {
	p, err := d.resolve(profile)
	if err != nil {
		return err
	}
	pm := d.profileLock(p.Name)
	pm.Lock()
	defer pm.Unlock()

	d.mu.Lock()
	for _, s := range d.sessions {
		if s.prompts > 0 && s.profile == p.Name {
			d.mu.Unlock()
			return fmt.Errorf("a turn is running in session %s", s.id)
		}
	}
	old := d.ups[p.Name]
	delete(d.ups, p.Name)
	d.mu.Unlock()
	if old != nil {
		old.stop()
	}
	up, err := d.start(p)
	if err != nil {
		return err
	}
	return d.publishUpstream(p.Name, up)
}

// sessionLocked returns the session, creating it. d.mu must be held.
func (d *Daemon) sessionLocked(id acp.SessionId, cwd string) *session {
	s := d.sessions[id]
	if s == nil {
		s = &session{id: id, viewers: map[*viewer]struct{}{}, perms: map[*permission]struct{}{}}
		d.sessions[id] = s
	}
	if cwd != "" {
		s.cwd = cwd
	}
	return s
}

// attachLocked adds v to s's viewers and asks it any pending permission
// question. d.mu must be held.
func (d *Daemon) attachLocked(s *session, v *viewer) {
	s.viewers[v] = struct{}{}
	v.sessions[s.id] = s
	for p := range s.perms {
		go p.ask(v)
	}
	d.changedLocked(s)
}

// activeSessions lists the sessions with a running turn or a pending
// permission question.
func (d *Daemon) activeSessions() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var ids []string
	for _, s := range d.sessions {
		if s.prompts > 0 || len(s.perms) > 0 {
			ids = append(ids, string(s.id))
		}
	}
	slices.Sort(ids)
	return ids
}

// fill copies the session's live state into r.
func (s *session) fill(r *StoredSession) {
	r.Busy, r.Viewers, r.Waiting = s.prompts > 0, len(s.viewers), len(s.perms)
}

// changedLocked tells the watchers about s's current state. d.mu must be
// held.
func (d *Daemon) changedLocked(s *session) {
	if len(d.watchers) == 0 {
		return
	}
	row, err := d.store.Session(d.ctx, s.id)
	if err != nil {
		d.log.Warn("read session", "session", s.id, "err", err)
		return
	}
	m := StoredSession{SessionRow: row}
	s.fill(&m)
	for w := range d.watchers {
		w.enqueue(m)
	}
}

// broadcastLocked sends an update to the session's viewers except skip.
// d.mu must be held.
func (d *Daemon) broadcastLocked(s *session, skip *viewer, u acp.SessionUpdate) {
	if s.quiet {
		return
	}
	n := acp.SessionNotification{SessionId: s.id, Update: u}
	for v := range s.viewers {
		if v != skip {
			v.notify(n)
		}
	}
}

// recordLocked stores an update and indexes its text. d.mu must be held.
func (d *Daemon) recordLocked(s *session, u acp.SessionUpdate) {
	switch {
	case u.ConfigOptionUpdate != nil:
		s.config = u.ConfigOptionUpdate.ConfigOptions
		syncMode(s.modes, s.config)
	case u.CurrentModeUpdate != nil:
		if s.modes != nil {
			s.modes.CurrentModeId = u.CurrentModeUpdate.CurrentModeId
		}
		s.config = syncConfigMode(s.config, u.CurrentModeUpdate.CurrentModeId)
	}
	if err := d.store.Append(d.ctx, s.id, u); err != nil {
		d.log.Warn("store update", "session", s.id, "err", err)
	}
	if kind, text, ok := messageText(u); ok {
		if done, flush := s.text.add(kind, text); flush {
			d.index(s.id, done)
		}
	} else if done, flush := s.text.flush(); flush {
		d.index(s.id, done)
	}
}

func (d *Daemon) flushLocked(s *session) {
	if done, flush := s.text.flush(); flush {
		d.index(s.id, done)
	}
}

func (d *Daemon) index(id acp.SessionId, m message) {
	if err := d.store.Index(d.ctx, id, m.kind, m.text); err != nil {
		d.log.Warn("index message", "session", id, "err", err)
	}
}

// serve speaks ACP to one viewer until it disconnects.
func (d *Daemon) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	v := &viewer{d: d, raw: c, sessions: map[acp.SessionId]*session{}}
	v.conn = acp.NewAgentSideConnection(v, c, c, d.log)
	for method, h := range map[string]acp.MethodHandler{
		MethodSessions: v.listStored,
		MethodSearch:   v.search,
		MethodPreview:  v.preview,
		MethodReload:   v.reload,
		MethodShutdown: v.stopDaemon,
		MethodWatch:    v.watch,
		MethodProfiles: v.profiles,
		MethodOptions:  v.options,
	} {
		if err := v.conn.RegisterExtensionRequest(method, h); err != nil {
			d.log.Error("register extension", "method", method, "err", err)
			return
		}
	}
	err := v.conn.Serve(d.ctx)
	d.log.Debug("viewer closed", "err", err)
	d.mu.Lock()
	delete(d.watchers, v)
	for _, s := range v.sessions {
		delete(s.viewers, v)
		d.changedLocked(s)
	}
	d.mu.Unlock()
}

// permission is one session/request_permission from the agent, asked of
// every viewer of the session. The first answer wins; the others are
// cancelled.
type permission struct {
	req    acp.RequestPermissionRequest
	ctx    context.Context
	answer chan acp.RequestPermissionOutcome
}

func (p *permission) ask(v *viewer) {
	resp, err := v.conn.RequestPermission(p.ctx, p.req)
	if err != nil {
		return
	}
	select {
	case p.answer <- resp.Outcome:
	default:
	}
}

// client is the daemon's ACP client end of the agent connection.
type client struct {
	nopClient
	d  *Daemon
	up *upstream
}

var _ acp.Client = (*client)(nil)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	d := c.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.sessions[n.SessionId]; s != nil && s.deleted {
		return nil
	}
	s := d.sessionLocked(n.SessionId, "")
	s.profile = c.up.profile.Name
	if s.quiet {
		s.replay = append(s.replay, n.Update)
		return nil
	}
	wasAuto := isAutoMode(s.config, s.modes)
	d.recordLocked(s, n.Update)
	if n.Update.ConfigOptionUpdate != nil || n.Update.CurrentModeUpdate != nil {
		d.syncTurnAutoApproveLocked(s, wasAuto)
	}
	d.broadcastLocked(s, nil, n.Update)
	if n.Update.SessionInfoUpdate != nil {
		d.changedLocked(s)
	}
	return nil
}

// applyDefaults sets the profile's option values on a new session and
// returns the session's options afterwards. An option the agent does not
// offer, or rejects, is logged and skipped.
func (d *Daemon) applyDefaults(ctx context.Context, up *upstream, id acp.SessionId, opts []acp.SessionConfigOption) []acp.SessionConfigOption {
	prof := d.currentProfile(up)
	for _, key := range slices.Sorted(maps.Keys(prof.SessionOptions)) {
		value := prof.SessionOptions[key]
		var req acp.SetSessionConfigOptionRequest
		for _, o := range opts {
			switch {
			case o.Select != nil && string(o.Select.Id) == key:
				req.ValueId = &acp.SetSessionConfigOptionValueId{SessionId: id, ConfigId: o.Select.Id, Value: acp.SessionConfigValueId(value)}
			case o.Boolean != nil && string(o.Boolean.Id) == key:
				on, err := strconv.ParseBool(value)
				if err != nil {
					d.log.Warn("profile option is not a boolean", "profile", prof.Name, "option", key, "value", value)
					continue
				}
				req.Boolean = &acp.SetSessionConfigOptionBoolean{SessionId: id, ConfigId: o.Boolean.Id, Value: on}
			}
		}
		if req.ValueId == nil && req.Boolean == nil {
			d.log.Warn("the agent offers no such option", "profile", prof.Name, "option", key)
			continue
		}
		resp, err := up.conn.SetSessionConfigOption(ctx, req)
		if err != nil {
			d.log.Warn("set profile option", "profile", prof.Name, "option", key, "value", value, "err", err)
			continue
		}
		opts = resp.ConfigOptions
	}
	return opts
}

// autoAnswer picks the allow option for a profile with AutoApprove,
// preferring a one-time allow so the agent stores no lasting rule.
func autoAnswer(req acp.RequestPermissionRequest) (acp.PermissionOptionId, bool) {
	for _, kind := range []acp.PermissionOptionKind{acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways} {
		for _, o := range req.Options {
			if o.Kind == kind {
				return o.OptionId, true
			}
		}
	}
	return "", false
}

// autoApprovePendingLocked approves any pending permission requests on s
// that offer an allow option. d.mu must be held.
func autoApprovePendingLocked(s *session) {
	for p := range s.perms {
		if id, ok := autoAnswer(p.req); ok {
			select {
			case p.answer <- acp.NewRequestPermissionOutcomeSelected(id):
			default:
			}
		}
	}
}

// syncTurnAutoApproveLocked updates s.turnAutoApprove after a mode change.
// Moving into auto mid-turn enables turn-scoped auto-approval and resolves
// pending permission requests; leaving auto disables it. d.mu must be held.
func (d *Daemon) syncTurnAutoApproveLocked(s *session, wasAuto bool) {
	nowAuto := isAutoMode(s.config, s.modes)
	if !nowAuto {
		s.turnAutoApprove = false
		return
	}
	if !wasAuto && (s.prompts > 0 || len(s.perms) > 0) {
		s.turnAutoApprove = true
		autoApprovePendingLocked(s)
	}
}

func (c *client) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	d := c.d
	if d.currentProfile(c.up).AutoApprove {
		if id, ok := autoAnswer(req); ok {
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(id)}, nil
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p := &permission{req: req, ctx: ctx, answer: make(chan acp.RequestPermissionOutcome, 1)}
	d.mu.Lock()
	s := d.sessionLocked(req.SessionId, "")
	if s.turnAutoApprove {
		if id, ok := autoAnswer(req); ok {
			d.mu.Unlock()
			return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(id)}, nil
		}
	}
	s.perms[p] = struct{}{}
	for v := range s.viewers {
		go p.ask(v)
	}
	d.changedLocked(s)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(s.perms, p)
		d.changedLocked(s)
		d.mu.Unlock()
	}()
	select {
	case out := <-p.answer:
		return acp.RequestPermissionResponse{Outcome: out}, nil
	case <-ctx.Done():
		return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
	}
}

// message is one finished user or agent message for the search index.
type message struct {
	kind, text string
}

// textIndex joins streamed chunks into whole messages.
type textIndex struct {
	kind string
	buf  strings.Builder
}

func (t *textIndex) add(kind, text string) (message, bool) {
	var done message
	var flushed bool
	if kind != t.kind {
		done, flushed = t.flush()
		t.kind = kind
	}
	t.buf.WriteString(text)
	return done, flushed
}

func (t *textIndex) flush() (message, bool) {
	if t.buf.Len() == 0 {
		return message{}, false
	}
	m := message{kind: t.kind, text: t.buf.String()}
	t.buf.Reset()
	t.kind = ""
	return m, true
}

func messageText(u acp.SessionUpdate) (kind, text string, ok bool) {
	switch {
	case u.UserMessageChunk != nil && u.UserMessageChunk.Content.Text != nil:
		return "user", u.UserMessageChunk.Content.Text.Text, true
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		return "agent", u.AgentMessageChunk.Content.Text.Text, true
	}
	return "", "", false
}

func decode[T any](params jsontext.Value) (T, *acp.RequestError) {
	var v T
	if len(params) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(params, &v); err != nil {
		return v, acp.NewInvalidParams(map[string]any{"error": err.Error()})
	}
	return v, nil
}
