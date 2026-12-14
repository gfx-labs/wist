package tui

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/agent"
	"github.com/gfx-labs/wist/pkg/daemon"
	"github.com/gfx-labs/wist/pkg/sessions"
)

const (
	spBusyChromeDelay = 150 * time.Millisecond
	spPreviewHold     = 150 * time.Millisecond
	spSearchDebounce  = 60 * time.Millisecond
	spDoubleClickWin  = 400 * time.Millisecond
	spNoticeDuration  = 2500 * time.Millisecond
	spPreviewCacheMax = 32
	spPreviewLimit    = 200
	spSearchLimit     = 40
	spPageStep        = 6
)

type spMode int

const (
	spModeSearch spMode = iota
	spModeDeleteConfirm
	spModeRename
)

// --- preview LRU cache --------------------------------------------------

type previewKey struct {
	id        acp.SessionId
	updatedAt int64 // UnixMilli
}

type previewData struct {
	blocks []*block
	total  int
	loaded bool
	err    string
}

type previewLRU struct {
	cap     int
	order   []previewKey // oldest at 0, newest at len-1
	entries map[previewKey]previewData
}

func newPreviewLRU(capacity int) previewLRU {
	return previewLRU{
		cap:     capacity,
		entries: make(map[previewKey]previewData, capacity),
	}
}

func (c *previewLRU) get(k previewKey) (previewData, bool) {
	v, ok := c.entries[k]
	if !ok {
		return previewData{}, false
	}
	if i := slices.Index(c.order, k); i >= 0 && i < len(c.order)-1 {
		copy(c.order[i:], c.order[i+1:])
		c.order[len(c.order)-1] = k
	}
	return v, true
}

func (c *previewLRU) put(k previewKey, v previewData) {
	if c.entries == nil {
		c.entries = make(map[previewKey]previewData, c.cap)
	}
	if _, exists := c.entries[k]; exists {
		c.entries[k] = v
		if i := slices.Index(c.order, k); i >= 0 && i < len(c.order)-1 {
			copy(c.order[i:], c.order[i+1:])
			c.order[len(c.order)-1] = k
		}
		return
	}
	c.entries[k] = v
	c.order = append(c.order, k)
	for len(c.order) > c.cap {
		evict := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, evict)
	}
}

func (c *previewLRU) deleteID(id acp.SessionId) {
	kept := c.order[:0]
	for _, k := range c.order {
		if k.id == id {
			delete(c.entries, k)
			continue
		}
		kept = append(kept, k)
	}
	c.order = kept
}

// --- display rows & mouse hitboxes --------------------------------------

type spRowKind int

const (
	spRowHeader spRowKind = iota
	spRowSession
)

type spDisplayRow struct {
	kind       spRowKind
	header     string
	matchIdx   int // index into sp.matches for spRowSession
	lineHeight int // 1 for header, 2 or 3 for session
	yOffset    int // cumulative line offset in virtualized list
}

type spRect struct {
	x0, y0, x1, y1 int // half-open [x0, x1), [y0, y1)
}

func (r spRect) contains(x, y int) bool {
	return x >= r.x0 && x < r.x1 && y >= r.y0 && y < r.y1
}

type spTabHit struct {
	scope     sessionScope
	x0, x1, y int
}

type spRowHit struct {
	matchIdx int
	y0, y1   int
}

// --- sessionPicker state ------------------------------------------------

type sessionPicker struct {
	// Source data and lookup caches (UI goroutine only).
	entries      []sessionEntry
	byID         map[acp.SessionId]int
	gitCache     map[string]string // nil for SSH: match directories without local git lookups
	branchCache  map[string]string // cwd -> branch name without "⎇ "
	branchSeen   map[string]bool   // cwd -> resolved or in-flight
	localRemoved map[acp.SessionId]bool
	localRenamed map[acp.SessionId]bool
	now          func() time.Time

	// Scope & tab counts.
	scope          sessionScope
	scopePinned    bool // user explicitly chose scope (or /resume ambiguous)
	userInteracted bool
	hereCount      int
	allCount       int
	activeCount    int

	// Search input & async FTS5 state.
	query            []rune
	cursor           int
	searchGen        uint64
	searchTimer      *time.Timer
	searchCancel     context.CancelFunc
	hits             map[acp.SessionId]transcriptHit
	hitQuery         string
	movedAfterSearch bool
	searchDebounce   time.Duration

	// Ranked results & virtualized list geometry.
	matches        []sessionMatch
	rows           []spDisplayRow
	totalListLines int
	sel            int
	scrollTop      int
	lastListHeight int

	// Staged loading state.
	openedAt        time.Time
	localLoading    bool
	localDone       bool
	localOK         bool
	upstreamLoading bool
	upstreamDone    bool
	upstreamOK      bool
	seenLocal       map[acp.SessionId]bool
	seenUpstream    map[acp.SessionId]bool
	loadErr         string
	loadCtx         context.Context
	loadCancel      context.CancelFunc

	// Inline action state (delete confirmation / rename).
	mode        spMode
	actionID    acp.SessionId
	actionTitle string
	renameBuf   []rune
	renameCur   int

	// Picker-local flash notice shown in the bottom border.
	notice   string
	noticeAt time.Time

	// Live preview state.
	previewCache     previewLRU
	previewGen       uint64
	previewCancel    context.CancelFunc
	previewID        acp.SessionId // session currently displayed
	previewKey       previewKey
	previewBlocks    []*block
	previewTotal     int
	previewLoaded    bool
	previewErr       string
	previewTargetID  acp.SessionId // session currently being loaded
	previewLoading   bool
	previewHoldUntil time.Time
	previewScroll    int // lines scrolled up from bottom (0 = tail)
	previewManual    bool
	previewAutoID    acp.SessionId
	previewAutoQuery string
	previewMaxScroll int

	// Rendered hitboxes updated every draw.
	listRect    spRect
	previewRect spRect
	tabHits     []spTabHit
	rowHits     []spRowHit

	// Mouse click tracking.
	mouseDown   bool
	lastClickID acp.SessionId
	lastClickAt time.Time
}

func newSessionPicker(initialQuery string, initialScope sessionScope, scopePinned bool) *sessionPicker {
	now := time.Now()
	qr := []rune(cleanSingleLine(initialQuery))
	return &sessionPicker{
		byID:           make(map[acp.SessionId]int),
		gitCache:       make(map[string]string),
		branchCache:    make(map[string]string),
		branchSeen:     make(map[string]bool),
		localRemoved:   make(map[acp.SessionId]bool),
		localRenamed:   make(map[acp.SessionId]bool),
		seenLocal:      make(map[acp.SessionId]bool),
		seenUpstream:   make(map[acp.SessionId]bool),
		now:            time.Now,
		scope:          initialScope,
		scopePinned:    scopePinned,
		query:          qr,
		cursor:         len(qr),
		searchDebounce: spSearchDebounce,
		openedAt:       now,
		previewCache:   newPreviewLRU(spPreviewCacheMax),
	}
}

func (sp *sessionPicker) clock() time.Time {
	if sp.now != nil {
		return sp.now()
	}
	return time.Now()
}

func (sp *sessionPicker) setNotice(msg string) {
	sp.notice = msg
	sp.noticeAt = sp.clock()
}

func (sp *sessionPicker) showLoadingChrome() bool {
	if (!sp.localLoading && !sp.upstreamLoading) || len(sp.entries) > 0 {
		return false
	}
	return sp.clock().Sub(sp.openedAt) >= spBusyChromeDelay
}

func (sp *sessionPicker) tick(now time.Time) bool {
	redraw := false
	if sp.notice != "" && now.Sub(sp.noticeAt) >= spNoticeDuration {
		sp.notice = ""
		redraw = true
	}
	if (sp.localLoading || sp.upstreamLoading) && len(sp.entries) == 0 {
		redraw = true
	}
	if sp.previewLoading {
		redraw = true
	}
	return redraw
}

func (sp *sessionPicker) activeHits() map[acp.SessionId]transcriptHit {
	if len(sp.hits) == 0 {
		return nil
	}
	if strings.TrimSpace(string(sp.query)) != sp.hitQuery {
		return nil
	}
	return sp.hits
}

func (sp *sessionPicker) selectedEntry() *sessionEntry {
	if sp.sel < 0 || sp.sel >= len(sp.matches) {
		return nil
	}
	idx := sp.matches[sp.sel].Index
	if idx < 0 || idx >= len(sp.entries) {
		return nil
	}
	return &sp.entries[idx]
}

func (sp *sessionPicker) selectedID() acp.SessionId {
	if e := sp.selectedEntry(); e != nil {
		return e.ID
	}
	return ""
}

func (sp *sessionPicker) entryByID(id acp.SessionId) *sessionEntry {
	idx, ok := sp.byID[id]
	if !ok || idx < 0 || idx >= len(sp.entries) {
		return nil
	}
	return &sp.entries[idx]
}

func (sp *sessionPicker) rebuildIndex() {
	clear(sp.byID)
	for i := range sp.entries {
		sp.byID[sp.entries[i].ID] = i
	}
}

func (sp *sessionPicker) recountScopes(currentDir string) {
	hereF := newScopeFilter(scopeHere, currentDir, sp.gitCache)
	allF := newScopeFilter(scopeAll, currentDir, sp.gitCache)
	actF := newScopeFilter(scopeActive, currentDir, sp.gitCache)
	here, all, active := 0, 0, 0
	for i := range sp.entries {
		e := &sp.entries[i]
		if hereF.match(e) {
			here++
		}
		if allF.match(e) {
			all++
		}
		if actF.match(e) {
			active++
		}
	}
	sp.hereCount = here
	sp.allCount = all
	sp.activeCount = active
}

func (sp *sessionPicker) autoAdjustScope() {
	if sp.scopePinned || sp.userInteracted || sp.allCount == 0 {
		return
	}
	if sp.hereCount > 0 {
		sp.scope = scopeHere
	} else {
		sp.scope = scopeAll
	}
}

// rowLines is a session row's height: title, location, then a third line
// for the search match or, without one, the last message.
func (sp *sessionPicker) rowLines(m sessionMatch) int {
	if m.Snippet != "" || sp.entries[m.Index].LastMessage != "" {
		return 3
	}
	return 2
}

// rebuild re-ranks sessions, applies time/activity grouping when browsing
// without a query, computes virtualized display rows, and preserves selection
// on preserveID when non-empty.
func (sp *sessionPicker) rebuild(currentDir string, preserveID acp.SessionId) {
	sp.recountScopes(currentDir)
	q := strings.TrimSpace(string(sp.query))
	ranked := rankSessions(sp.entries, sp.scope, currentDir, q, sp.activeHits(), sp.gitCache)

	sp.rows = sp.rows[:0]
	y := 0

	if q == "" && sp.scope != scopeActive && len(ranked) > 0 {
		now := sp.clock()
		todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		yesterdayStart := todayStart.AddDate(0, 0, -1)
		weekStart := todayStart.AddDate(0, 0, -6)

		var buckets [5][]sessionMatch
		labels := [5]string{"⚡ Active", "Today", "Yesterday", "This Week", "Earlier"}
		for _, m := range ranked {
			e := &sp.entries[m.Index]
			var g int
			switch {
			case e.Busy || e.Waiting > 0 || e.Viewers > 0:
				g = 0
			case !e.UpdatedAt.IsZero() && !e.UpdatedAt.Before(todayStart):
				g = 1
			case !e.UpdatedAt.IsZero() && !e.UpdatedAt.Before(yesterdayStart):
				g = 2
			case !e.UpdatedAt.IsZero() && !e.UpdatedAt.Before(weekStart):
				g = 3
			default:
				g = 4
			}
			buckets[g] = append(buckets[g], m)
		}

		ordered := make([]sessionMatch, 0, len(ranked))
		for gi, grp := range buckets {
			if len(grp) == 0 {
				continue
			}
			sp.rows = append(sp.rows, spDisplayRow{
				kind:       spRowHeader,
				header:     labels[gi],
				matchIdx:   -1,
				lineHeight: 1,
				yOffset:    y,
			})
			y++
			for _, m := range grp {
				mi := len(ordered)
				ordered = append(ordered, m)
				lh := sp.rowLines(m)
				sp.rows = append(sp.rows, spDisplayRow{
					kind:       spRowSession,
					matchIdx:   mi,
					lineHeight: lh,
					yOffset:    y,
				})
				y += lh
			}
		}
		sp.matches = ordered
	} else {
		sp.matches = ranked
		for mi, m := range sp.matches {
			lh := sp.rowLines(m)
			sp.rows = append(sp.rows, spDisplayRow{
				kind:       spRowSession,
				matchIdx:   mi,
				lineHeight: lh,
				yOffset:    y,
			})
			y += lh
		}
	}
	sp.totalListLines = y

	// Restore or clamp selection.
	if len(sp.matches) == 0 {
		sp.sel = 0
		sp.scrollTop = 0
		return
	}
	found := false
	if preserveID != "" {
		for i, m := range sp.matches {
			if sp.entries[m.Index].ID == preserveID {
				sp.sel = i
				found = true
				break
			}
		}
	}
	if !found {
		if preserveID == "" {
			sp.sel = 0
		} else {
			sp.sel = min(max(sp.sel, 0), len(sp.matches)-1)
		}
	}
	if sp.lastListHeight > 0 {
		sp.ensureSelVisible(sp.lastListHeight)
	}
}

func (sp *sessionPicker) ensureSelVisible(listH int) {
	if listH <= 0 || len(sp.matches) == 0 {
		sp.scrollTop = 0
		return
	}
	for ri, r := range sp.rows {
		if r.kind != spRowSession || r.matchIdx != sp.sel {
			continue
		}
		wantTop := r.yOffset
		if ri > 0 && sp.rows[ri-1].kind == spRowHeader {
			wantTop = sp.rows[ri-1].yOffset
		}
		if r.lineHeight >= listH {
			sp.scrollTop = r.yOffset
		} else {
			if wantTop < sp.scrollTop {
				sp.scrollTop = wantTop
			}
			if r.yOffset+r.lineHeight > sp.scrollTop+listH {
				sp.scrollTop = r.yOffset + r.lineHeight - listH
			}
		}
		break
	}
	maxScroll := max(0, sp.totalListLines-listH)
	sp.scrollTop = min(max(sp.scrollTop, 0), maxScroll)
}

// --- UI entry points & lifecycle ----------------------------------------

func (u *UI) spBaseCtx() context.Context {
	if u.ctx != nil {
		return u.ctx
	}
	return context.Background()
}

func (u *UI) pickSession() {
	if !u.init.AgentCapabilities.LoadSession {
		u.info("the agent cannot load sessions")
		return
	}
	u.openSessionPicker("", scopeHere, false, nil)
}

// openSessionPicker immediately opens the session resume window on frame 0,
// pre-seeded from u.sessionCache (and any optional seed list), then launches
// Stage 1 (_wist/sessions) and Stage 2 (session/list) asynchronously.
func (u *UI) openSessionPicker(initialQuery string, initialScope sessionScope, scopePinned bool, seed []acp.SessionInfo) {
	if u.sp != nil {
		u.closeSessionPicker()
	}
	u.picker = nil
	u.comp = nil

	sp := newSessionPicker(initialQuery, initialScope, scopePinned)
	if u.opts.SSH != "" {
		sp.gitCache = nil
	}
	u.sp = sp

	// Pre-seed immediately from in-memory cache so reopen is 0ms.
	if len(u.sessionCache) > 0 {
		sp.entries = make([]sessionEntry, len(u.sessionCache))
		copy(sp.entries, u.sessionCache)
		for i := range sp.entries {
			sp.entries[i].Current = sp.entries[i].ID == u.session
			if !sp.entries[i].prepared {
				sp.entries[i].prepare()
			}
		}
		sp.rebuildIndex()
	}
	if len(seed) > 0 {
		u.spApplyUpstreamLocked(sp, seed)
	}
	sp.recountScopes(u.opts.Cwd)
	sp.autoAdjustScope()
	sp.rebuild(u.opts.Cwd, "")
	u.spLoadPreview()
	u.spResolveBranches()

	if countNonSpaceRunes(sp.query) >= 2 && u.conn != nil {
		u.spScheduleSearch(0)
	}

	if u.conn == nil {
		sp.localDone = true
		sp.upstreamDone = true
		return
	}

	loadCtx, loadCancel := context.WithCancel(u.spBaseCtx())
	sp.loadCtx = loadCtx
	sp.loadCancel = loadCancel

	// Stage 1: fast local daemon SQLite load (~1-3ms).
	sp.localLoading = true
	go func() {
		raw, err := u.conn.SendExtensionRequest(loadCtx, daemon.MethodSessions, map[string]any{})
		var resp struct {
			Sessions []daemon.StoredSession `json:"sessions"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &resp)
		}
		u.post(func(u *UI) {
			if u.sp != sp {
				return
			}
			sp.localLoading = false
			sp.localDone = true
			if err == nil {
				sp.localOK = true
				u.spMergeStored(resp.Sessions)
			} else if sp.upstreamDone && len(sp.entries) == 0 && loadCtx.Err() == nil {
				sp.loadErr = err.Error()
			}
		})
	}()

	// Stage 2: background upstream session/list across ALL directories.
	if u.init.AgentCapabilities.SessionCapabilities.List != nil {
		sp.upstreamLoading = true
		initResp := u.init
		go func() {
			all, err := sessions.ListAll(loadCtx, u.conn.ListSessions, acp.ListSessionsRequest{})
			u.post(func(u *UI) {
				if u.sp != sp {
					return
				}
				sp.upstreamLoading = false
				sp.upstreamDone = true
				if err == nil {
					sp.upstreamOK = true
					u.spMergeUpstream(all)
				} else if sp.localDone && len(sp.entries) == 0 && loadCtx.Err() == nil {
					sp.loadErr = agent.AuthError(err, initResp).Error()
				}
			})
		}()
	} else {
		sp.upstreamDone = true
		sp.upstreamOK = true
	}
}

func (u *UI) closeSessionPicker() {
	sp := u.sp
	if sp == nil {
		return
	}
	if sp.loadCancel != nil {
		sp.loadCancel()
	}
	if sp.searchTimer != nil {
		sp.searchTimer.Stop()
	}
	if sp.searchCancel != nil {
		sp.searchCancel()
	}
	if sp.previewCancel != nil {
		sp.previewCancel()
	}
	u.sp = nil
}

// --- staged merge & live sync -------------------------------------------

func (u *UI) spMergeStored(list []daemon.StoredSession) {
	sp := u.sp
	if sp == nil {
		return
	}
	prevSelID := sp.selectedID()
	for _, s := range list {
		id := acp.SessionId(s.ID)
		if id == "" || sp.localRemoved[id] {
			continue
		}
		sp.seenLocal[id] = true
		var updated time.Time
		if s.UpdatedAt > 0 {
			updated = time.UnixMilli(s.UpdatedAt)
		}
		if idx, ok := sp.byID[id]; ok {
			e := &sp.entries[idx]
			if s.Cwd != "" {
				if e.Cwd != s.Cwd {
					e.Branch = sp.branchCache[s.Cwd]
				}
				e.Cwd = s.Cwd
			}
			if s.Title != "" && !sp.localRenamed[id] {
				e.Title = s.Title
			}
			if updated.After(e.UpdatedAt) {
				e.UpdatedAt = updated
			}
			if s.Profile != "" {
				e.Profile = s.Profile
			}
			if s.FirstPrompt != "" {
				e.FirstPrompt = s.FirstPrompt
			}
			if s.LastMessage != "" {
				e.LastMessage, e.LastKind = s.LastMessage, s.LastKind
			}
			if s.MessageCount > 0 {
				e.MessageCount = s.MessageCount
			}
			e.Busy = s.Busy
			e.Viewers = s.Viewers
			e.Waiting = s.Waiting
			e.Current = id == u.session
			e.prepare()
		} else {
			e := sessionEntry{
				ID:           id,
				Title:        s.Title,
				Cwd:          s.Cwd,
				UpdatedAt:    updated,
				Profile:      s.Profile,
				FirstPrompt:  s.FirstPrompt,
				LastMessage:  s.LastMessage,
				LastKind:     s.LastKind,
				MessageCount: s.MessageCount,
				Busy:         s.Busy,
				Viewers:      s.Viewers,
				Waiting:      s.Waiting,
				Current:      id == u.session,
				Branch:       sp.branchCache[s.Cwd],
			}
			e.prepare()
			sp.byID[id] = len(sp.entries)
			sp.entries = append(sp.entries, e)
		}
	}
	sp.pruneStaleAfterBothStages()
	u.syncSessionCacheFromPicker()
	sp.recountScopes(u.opts.Cwd)
	sp.autoAdjustScope()
	sp.rebuild(u.opts.Cwd, prevSelID)
	u.spLoadPreview()
	u.spResolveBranches()
}

func (u *UI) spMergeUpstream(list []acp.SessionInfo) {
	sp := u.sp
	if sp == nil {
		return
	}
	prevSelID := sp.selectedID()
	u.spApplyUpstreamLocked(sp, list)
	sp.pruneStaleAfterBothStages()
	u.syncSessionCacheFromPicker()
	sp.recountScopes(u.opts.Cwd)
	sp.autoAdjustScope()
	sp.rebuild(u.opts.Cwd, prevSelID)
	u.spLoadPreview()
	u.spResolveBranches()
}

func (u *UI) spApplyUpstreamLocked(sp *sessionPicker, list []acp.SessionInfo) {
	for _, info := range list {
		id := info.SessionId
		if id == "" || sp.localRemoved[id] {
			continue
		}
		sp.seenUpstream[id] = true
		var updated time.Time
		if info.UpdatedAt != nil {
			if t, err := time.Parse(time.RFC3339Nano, *info.UpdatedAt); err == nil {
				updated = t
			}
		}
		title := deref(info.Title)
		archived := info.Archived != nil && *info.Archived

		if idx, ok := sp.byID[id]; ok {
			e := &sp.entries[idx]
			if info.Cwd != "" {
				if e.Cwd != info.Cwd {
					e.Branch = sp.branchCache[info.Cwd]
				}
				e.Cwd = info.Cwd
			}
			if title != "" && !sp.localRenamed[id] && (e.Title == "" || !updated.Before(e.UpdatedAt)) {
				e.Title = title
			}
			if updated.After(e.UpdatedAt) {
				e.UpdatedAt = updated
			}
			e.Archived = archived
			e.Current = id == u.session
			e.prepare()
		} else {
			e := sessionEntry{
				ID:        id,
				Title:     title,
				Cwd:       info.Cwd,
				UpdatedAt: updated,
				Archived:  archived,
				Current:   id == u.session,
				Branch:    sp.branchCache[info.Cwd],
			}
			e.prepare()
			sp.byID[id] = len(sp.entries)
			sp.entries = append(sp.entries, e)
		}
	}
}

// pruneStaleAfterBothStages drops entries that were pre-seeded from an older
// sessionCache but reported by neither Stage 1 nor Stage 2 once both succeed.
func (sp *sessionPicker) pruneStaleAfterBothStages() {
	if !sp.localDone || !sp.upstreamDone || !sp.localOK || !sp.upstreamOK {
		return
	}
	if len(sp.seenLocal) == 0 && len(sp.seenUpstream) == 0 {
		return
	}
	kept := sp.entries[:0]
	for _, e := range sp.entries {
		if sp.seenLocal[e.ID] || sp.seenUpstream[e.ID] {
			kept = append(kept, e)
		}
	}
	if len(kept) != len(sp.entries) {
		sp.entries = kept
		sp.rebuildIndex()
	}
}

func (u *UI) syncSessionCacheFromPicker() {
	if u.sp == nil {
		return
	}
	u.sessionCache = make([]sessionEntry, len(u.sp.entries))
	copy(u.sessionCache, u.sp.entries)
}

// spUpdateLive applies a live _wist/session notification to both u.sessionCache
// and u.sp (if open).
func (u *UI) spUpdateLive(s daemon.StoredSession) {
	id := acp.SessionId(s.ID)
	if id == "" {
		return
	}
	var updated time.Time
	if s.UpdatedAt > 0 {
		updated = time.UnixMilli(s.UpdatedAt)
	}

	// Update u.sessionCache.
	foundCache := false
	for i := range u.sessionCache {
		if u.sessionCache[i].ID == id {
			applyStoredToEntry(&u.sessionCache[i], s, updated, u.session, false)
			foundCache = true
			break
		}
	}
	if !foundCache {
		e := sessionEntry{ID: id}
		applyStoredToEntry(&e, s, updated, u.session, false)
		u.sessionCache = append(u.sessionCache, e)
	}

	sp := u.sp
	if sp == nil || sp.localRemoved[id] {
		return
	}
	sp.seenLocal[id] = true
	prevSelID := sp.selectedID()
	var prevUpdated time.Time
	if idx, ok := sp.byID[id]; ok {
		prevUpdated = sp.entries[idx].UpdatedAt
		applyStoredToEntry(&sp.entries[idx], s, updated, u.session, sp.localRenamed[id])
	} else {
		e := sessionEntry{ID: id, Branch: sp.branchCache[s.Cwd]}
		applyStoredToEntry(&e, s, updated, u.session, false)
		sp.byID[id] = len(sp.entries)
		sp.entries = append(sp.entries, e)
	}
	sp.rebuild(u.opts.Cwd, prevSelID)
	if sp.selectedID() == id && id != u.session && !updated.Equal(prevUpdated) {
		u.spLoadPreview()
	}
}

func applyStoredToEntry(e *sessionEntry, s daemon.StoredSession, updated time.Time, current acp.SessionId, keepTitle bool) {
	if s.Cwd != "" {
		e.Cwd = s.Cwd
	}
	if s.Title != "" && !keepTitle {
		e.Title = s.Title
	}
	if updated.After(e.UpdatedAt) {
		e.UpdatedAt = updated
	}
	if s.Profile != "" {
		e.Profile = s.Profile
	}
	if s.FirstPrompt != "" {
		e.FirstPrompt = s.FirstPrompt
	}
	if s.LastMessage != "" {
		e.LastMessage, e.LastKind = s.LastMessage, s.LastKind
	}
	if s.MessageCount > 0 {
		e.MessageCount = s.MessageCount
	}
	e.Busy = s.Busy
	e.Viewers = s.Viewers
	e.Waiting = s.Waiting
	e.Current = e.ID == current
	e.prepare()
}

// spResolveBranches lazily reads .git/HEAD for unique session cwds off the UI
// goroutine and caches them on sp.branchCache.
func (u *UI) spResolveBranches() {
	sp := u.sp
	if sp == nil || u.opts.SSH != "" {
		return
	}
	var todo []string
	for i := range sp.entries {
		cwd := sp.entries[i].Cwd
		if cwd == "" || sp.branchSeen[cwd] {
			continue
		}
		sp.branchSeen[cwd] = true
		todo = append(todo, cwd)
	}
	if len(todo) == 0 {
		return
	}
	go func() {
		resolved := make(map[string]string, len(todo))
		for _, dir := range todo {
			br := strings.TrimSpace(strings.TrimPrefix(readGitBranch(dir), "⎇ "))
			resolved[dir] = br
		}
		u.post(func(u *UI) {
			if u.sp != sp {
				return
			}
			changed := false
			for dir, br := range resolved {
				sp.branchCache[dir] = br
			}
			for i := range sp.entries {
				if br, ok := resolved[sp.entries[i].Cwd]; ok && sp.entries[i].Branch != br {
					sp.entries[i].Branch = br
					sp.entries[i].prepare()
					changed = true
				}
			}
			if changed {
				u.syncSessionCacheFromPicker()
				if strings.TrimSpace(string(sp.query)) != "" {
					sp.rebuild(u.opts.Cwd, sp.selectedID())
				}
			}
		})
	}()
}

// --- async FTS5 transcript search ---------------------------------------

func countNonSpaceRunes(rs []rune) int {
	n := 0
	for _, r := range rs {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func (u *UI) spQueryChanged() {
	sp := u.sp
	if sp == nil {
		return
	}
	sp.userInteracted = true
	sp.movedAfterSearch = false
	sp.searchGen++
	if sp.searchTimer != nil {
		sp.searchTimer.Stop()
		sp.searchTimer = nil
	}
	if sp.searchCancel != nil {
		sp.searchCancel()
		sp.searchCancel = nil
	}
	q := strings.TrimSpace(string(sp.query))
	if q == "" {
		sp.hits = nil
		sp.hitQuery = ""
	}
	sp.previewManual = false
	sp.previewScroll = 0
	sp.previewAutoQuery = ""
	sp.rebuild(u.opts.Cwd, "")
	u.spLoadPreview()

	if countNonSpaceRunes(sp.query) >= 2 && u.conn != nil {
		u.spScheduleSearch(sp.searchDebounce)
	}
}

func (u *UI) spScheduleSearch(delay time.Duration) {
	sp := u.sp
	if sp == nil || u.conn == nil {
		return
	}
	gen := sp.searchGen
	q := strings.TrimSpace(string(sp.query))
	if delay <= 0 {
		u.spRunSearch(sp, gen, q)
		return
	}
	sp.searchTimer = time.AfterFunc(delay, func() {
		u.post(func(u *UI) {
			if u.sp != sp || sp.searchGen != gen {
				return
			}
			u.spRunSearch(sp, gen, q)
		})
	})
}

func (u *UI) spRunSearch(sp *sessionPicker, gen uint64, q string) {
	if u.conn == nil || q == "" {
		return
	}
	if sp.searchCancel != nil {
		sp.searchCancel()
	}
	sctx, scancel := context.WithCancel(u.spBaseCtx())
	sp.searchCancel = scancel
	go func() {
		defer scancel()
		raw, err := u.conn.SendExtensionRequest(sctx, daemon.MethodSearch, daemon.SearchRequest{
			Query: q,
			Limit: spSearchLimit,
		})
		if err != nil {
			return
		}
		var resp struct {
			Hits []daemon.Hit `json:"hits"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return
		}
		u.post(func(u *UI) {
			if u.sp != sp || sp.searchGen != gen {
				return
			}
			hits := make(map[acp.SessionId]transcriptHit, len(resp.Hits))
			for i, h := range resp.Hits {
				sid := acp.SessionId(h.Session)
				if sid == "" || sp.localRemoved[sid] {
					continue
				}
				if _, exists := hits[sid]; !exists {
					hits[sid] = transcriptHit{
						Kind:    h.Kind,
						Snippet: h.Snippet,
						Rank:    i,
					}
				}
				// Ensure a hit session exists in sp.entries even if Stage 1 hasn't finished yet.
				if _, ok := sp.byID[sid]; !ok {
					e := sessionEntry{
						ID:      sid,
						Title:   h.Title,
						Cwd:     h.Cwd,
						Current: sid == u.session,
						Branch:  sp.branchCache[h.Cwd],
					}
					e.prepare()
					sp.byID[sid] = len(sp.entries)
					sp.entries = append(sp.entries, e)
				}
			}
			sp.hits = hits
			sp.hitQuery = q
			preserveID := acp.SessionId("")
			if sp.movedAfterSearch {
				preserveID = sp.selectedID()
			}
			sp.rebuild(u.opts.Cwd, preserveID)
			u.spLoadPreview()
		})
	}()
}

// --- live conversation preview ------------------------------------------

// replayBlocks turns stored ACP session updates into transcript blocks without
// touching live UI state.
func replayBlocks(updates []acp.SessionUpdate, remote bool) []*block {
	var blocks []*block
	tools := make(map[acp.ToolCallId]*block)

	appendText := func(kind blockKind, c acp.ContentBlock) {
		text := contentText(c, nil)
		if text == "" {
			return
		}
		var b *block
		if len(blocks) > 0 && blocks[len(blocks)-1].kind == kind {
			b = blocks[len(blocks)-1]
		}
		if b == nil {
			b = &block{kind: kind, cacheW: -1}
			blocks = append(blocks, b)
		}
		b.text += text
		b.dirty()
	}

	for _, up := range updates {
		switch {
		case up.AgentMessageChunk != nil:
			appendText(kindAgent, up.AgentMessageChunk.Content)
		case up.AgentThoughtChunk != nil:
			appendText(kindThought, up.AgentThoughtChunk.Content)
		case up.UserMessageChunk != nil:
			appendText(kindUser, up.UserMessageChunk.Content)
		case up.ToolCall != nil:
			t := up.ToolCall
			b := tools[t.ToolCallId]
			if b == nil {
				b = &block{kind: kindTool, toolID: t.ToolCallId, cacheW: -1, remote: remote}
				tools[t.ToolCallId] = b
				blocks = append(blocks, b)
			}
			b.title, b.toolKind, b.status = t.Title, t.Kind, t.Status
			b.content, b.locations, b.rawInput = t.Content, t.Locations, t.RawInput
			if b.status == "" {
				b.status = acp.ToolCallStatusPending
			}
			b.dirty()
		case up.ToolCallUpdate != nil:
			t := up.ToolCallUpdate
			b := tools[t.ToolCallId]
			if b == nil {
				b = &block{
					kind: kindTool, toolID: t.ToolCallId, status: acp.ToolCallStatusPending,
					cacheW: -1, remote: remote,
				}
				tools[t.ToolCallId] = b
				blocks = append(blocks, b)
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
			b.dirty()
		case up.Notice != nil:
			text := up.Notice.Title
			if d := up.Notice.Description; d != nil && *d != "" {
				text += ": " + *d
			}
			kind := kindNotice
			if up.Notice.Severity == acp.NoticeSeverityError {
				kind = kindError
			}
			blocks = append(blocks, &block{kind: kind, text: text, cacheW: -1})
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
			blocks = append(blocks, &block{kind: kindCompaction, text: text, cacheW: -1})
		}
	}
	return blocks
}

func (u *UI) spLoadPreview() {
	sp := u.sp
	if sp == nil {
		return
	}
	entry := sp.selectedEntry()
	if entry == nil {
		if sp.previewCancel != nil {
			sp.previewCancel()
			sp.previewCancel = nil
		}
		sp.previewGen++
		sp.previewLoading = false
		sp.previewID = ""
		sp.previewTargetID = ""
		sp.previewBlocks = nil
		sp.previewTotal = 0
		sp.previewLoaded = false
		sp.previewErr = ""
		return
	}

	// Current session shortcut: render live u.blocks directly with zero RPC.
	if entry.ID == u.session && u.session != "" {
		if sp.previewCancel != nil {
			sp.previewCancel()
			sp.previewCancel = nil
		}
		sp.previewGen++
		sp.previewLoading = false
		if sp.previewID != entry.ID {
			sp.previewScroll = 0
			sp.previewManual = false
		}
		sp.previewID = entry.ID
		sp.previewTargetID = entry.ID
		sp.previewKey = previewKey{id: entry.ID, updatedAt: entry.UpdatedAt.UnixMilli()}
		sp.previewBlocks = u.blocks
		sp.previewTotal = len(u.blocks)
		sp.previewLoaded = true
		sp.previewErr = ""
		return
	}

	key := previewKey{id: entry.ID, updatedAt: entry.UpdatedAt.UnixMilli()}
	if sp.previewLoaded && !sp.previewLoading && sp.previewID == entry.ID && sp.previewKey == key {
		return
	}
	if sp.previewLoading && sp.previewTargetID == entry.ID && sp.previewKey == key {
		return
	}

	// LRU cache hit: instant 0ms switch.
	if cached, ok := sp.previewCache.get(key); ok {
		if sp.previewCancel != nil {
			sp.previewCancel()
			sp.previewCancel = nil
		}
		sp.previewGen++
		sp.previewLoading = false
		if sp.previewID != entry.ID {
			sp.previewScroll = 0
			sp.previewManual = false
		}
		sp.previewID = entry.ID
		sp.previewTargetID = entry.ID
		sp.previewKey = key
		sp.previewBlocks = cached.blocks
		sp.previewTotal = cached.total
		sp.previewLoaded = cached.loaded
		sp.previewErr = cached.err
		return
	}

	// Uncached session: fetch via _wist/preview with 150ms anti-flicker hold.
	if sp.previewCancel != nil {
		sp.previewCancel()
		sp.previewCancel = nil
	}
	sp.previewGen++
	gen := sp.previewGen
	sp.previewTargetID = entry.ID
	sp.previewKey = key

	if u.conn == nil {
		sp.previewLoading = false
		if sp.previewID != entry.ID {
			sp.previewScroll = 0
			sp.previewManual = false
		}
		sp.previewID = entry.ID
		sp.previewBlocks = nil
		sp.previewTotal = 0
		sp.previewLoaded = true
		sp.previewErr = ""
		return
	}

	sp.previewLoading = true
	sp.previewHoldUntil = sp.clock().Add(spPreviewHold)

	pctx, pcancel := context.WithCancel(u.spBaseCtx())
	sp.previewCancel = pcancel
	sid := entry.ID
	go func() {
		defer pcancel()
		raw, err := u.conn.SendExtensionRequest(pctx, daemon.MethodPreview, daemon.PreviewRequest{
			SessionID: sid,
			Limit:     spPreviewLimit,
		})
		var resp daemon.PreviewResponse
		if err == nil {
			err = json.Unmarshal(raw, &resp)
		}
		var blocks []*block
		var errStr string
		if err == nil {
			blocks = replayBlocks(resp.Events, u.opts.SSH != "")
		} else {
			errStr = err.Error()
		}
		u.post(func(u *UI) {
			if u.sp != sp || sp.previewGen != gen {
				return
			}
			sp.previewLoading = false
			data := previewData{
				blocks: blocks,
				total:  resp.Total,
				loaded: true,
				err:    errStr,
			}
			if err == nil {
				sp.previewCache.put(key, data)
			}
			if sp.previewID != sid {
				sp.previewScroll = 0
				sp.previewManual = false
			}
			sp.previewID = sid
			sp.previewBlocks = data.blocks
			sp.previewTotal = data.total
			sp.previewLoaded = true
			sp.previewErr = data.err
		})
	}()
}

func (u *UI) spScrollPreview(delta int) {
	sp := u.sp
	if sp == nil {
		return
	}
	sp.previewManual = true
	next := sp.previewScroll + delta
	if next < 0 {
		next = 0
	}
	if sp.previewMaxScroll > 0 && next > sp.previewMaxScroll {
		next = sp.previewMaxScroll
	}
	sp.previewScroll = next
}

// --- navigation, scope, & inline actions --------------------------------

func (u *UI) spMoveSel(delta int) {
	sp := u.sp
	if sp == nil || len(sp.matches) == 0 {
		return
	}
	sp.userInteracted = true
	if strings.TrimSpace(string(sp.query)) != "" {
		sp.movedAfterSearch = true
	}
	next := min(max(sp.sel+delta, 0), len(sp.matches)-1)
	if next == sp.sel {
		return
	}
	sp.sel = next
	if sp.lastListHeight > 0 {
		sp.ensureSelVisible(sp.lastListHeight)
	}
	u.spLoadPreview()
}

func (u *UI) spCycleScope(dir int) {
	sp := u.sp
	if sp == nil {
		return
	}
	scopes := [3]sessionScope{scopeHere, scopeAll, scopeActive}
	cur := 0
	for i, s := range scopes {
		if s == sp.scope {
			cur = i
			break
		}
	}
	next := scopes[(cur+dir+len(scopes))%len(scopes)]
	u.spSetScope(next, true)
}

func (u *UI) spSetScope(scope sessionScope, pinned bool) {
	sp := u.sp
	if sp == nil {
		return
	}
	sp.userInteracted = true
	if pinned {
		sp.scopePinned = true
	}
	if sp.scope == scope {
		return
	}
	prevID := sp.selectedID()
	sp.scope = scope
	sp.scrollTop = 0
	sp.rebuild(u.opts.Cwd, prevID)
	u.spLoadPreview()
}

func (u *UI) spConfirmOpen() {
	sp := u.sp
	if sp == nil {
		return
	}
	entry := sp.selectedEntry()
	if entry == nil {
		return
	}
	info := acp.SessionInfo{
		SessionId: entry.ID,
		Cwd:       entry.Cwd,
	}
	u.closeSessionPicker()
	if p := u.foreignProfile(entry); p != "" {
		u.resumeInProfile(p, info)
		return
	}
	if u.busy {
		u.notify("wait for the turn to end first")
		return
	}
	if u.conn != nil {
		go u.attachSession(info)
	}
}

func (u *UI) spRemoveSession(id acp.SessionId) {
	// Remove from u.sessionCache.
	u.sessionCache = slices.DeleteFunc(u.sessionCache, func(e sessionEntry) bool {
		return e.ID == id
	})
	sp := u.sp
	if sp == nil {
		return
	}
	sp.localRemoved[id] = true
	delete(sp.hits, id)
	sp.previewCache.deleteID(id)

	// Preserve selection on another session if the user moved away while an
	// async delete/archive was in flight; otherwise keep the cursor at the
	// adjacent index without jumping scrollTop back to 0.
	preserveID := sp.selectedID()
	if preserveID == "" {
		preserveID = id
	}
	sp.entries = slices.DeleteFunc(sp.entries, func(e sessionEntry) bool {
		return e.ID == id
	})
	sp.rebuildIndex()
	sp.rebuild(u.opts.Cwd, preserveID)
	u.spLoadPreview()
}

func (u *UI) spUpdateTitle(id acp.SessionId, title string) {
	for i := range u.sessionCache {
		if u.sessionCache[i].ID == id {
			u.sessionCache[i].Title = title
			u.sessionCache[i].prepare()
			break
		}
	}
	if id == u.session {
		u.title = title
		if u.sc != nil {
			u.sc.SetTitle("wist · " + title)
		}
	}
	sp := u.sp
	if sp == nil {
		return
	}
	sp.localRenamed[id] = true
	if idx, ok := sp.byID[id]; ok {
		sp.entries[idx].Title = title
		sp.entries[idx].prepare()
		sp.rebuild(u.opts.Cwd, sp.selectedID())
	}
}

// foreignProfile returns e's profile when it is not this window's, ""
// otherwise. Sessions only the agent listed belong to this window's.
func (u *UI) foreignProfile(e *sessionEntry) string {
	if e.Profile != "" && e.Profile != u.opts.Profile.Name {
		return e.Profile
	}
	return ""
}

// spRefuseForeign reports whether e belongs to another profile, whose
// agent this window cannot ask to act on it, and says so.
func (u *UI) spRefuseForeign(e *sessionEntry, action string) bool {
	p := u.foreignProfile(e)
	if p != "" {
		u.sp.setNotice(fmt.Sprintf("belongs to profile %s; open it to %s it there", p, action))
	}
	return p != ""
}

func (u *UI) spStartDelete() {
	sp := u.sp
	if sp == nil {
		return
	}
	if u.init.AgentCapabilities.SessionCapabilities.Delete == nil {
		sp.setNotice("agent does not support deleting sessions")
		return
	}
	entry := sp.selectedEntry()
	if entry == nil || u.spRefuseForeign(entry, "delete") {
		return
	}
	sp.mode = spModeDeleteConfirm
	sp.actionID = entry.ID
	sp.actionTitle = entry.displayTitle()
}

func (u *UI) spExecDelete(id acp.SessionId, label string) {
	sp := u.sp
	if u.conn == nil {
		u.spRemoveSession(id)
		if u.sp == sp && sp != nil {
			sp.setNotice("deleted " + label)
		}
		return
	}
	go func() {
		_, err := u.conn.DeleteSession(u.spBaseCtx(), acp.DeleteSessionRequest{SessionId: id})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("delete: %v", err)
				if u.sp == sp && sp != nil {
					sp.setNotice("delete failed: " + err.Error())
				}
				return
			}
			u.spRemoveSession(id)
			if u.sp == sp && sp != nil {
				sp.setNotice("deleted " + label)
			}
			u.notify("deleted " + label)
			if id == u.session {
				u.lastSession = ""
				go u.newSession()
			}
		})
	}()
}

func (u *UI) spArchiveSelected() {
	sp := u.sp
	if sp == nil {
		return
	}
	if u.init.AgentCapabilities.SessionCapabilities.Archive == nil {
		sp.setNotice("agent does not support archiving sessions")
		return
	}
	entry := sp.selectedEntry()
	if entry == nil || u.spRefuseForeign(entry, "archive") {
		return
	}
	id := entry.ID
	label := entry.displayTitle()
	if u.conn == nil {
		u.spRemoveSession(id)
		sp.setNotice("archived " + label)
		return
	}
	go func() {
		_, err := u.conn.UnstableArchiveSession(u.spBaseCtx(), acp.UnstableArchiveSessionRequest{
			SessionId: acp.UnstableSessionId(id),
		})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("archive: %v", err)
				if u.sp == sp && sp != nil {
					sp.setNotice("archive failed: " + err.Error())
				}
				return
			}
			u.spRemoveSession(id)
			if u.sp == sp && sp != nil {
				sp.setNotice("archived " + label)
			}
			u.notify("archived " + string(id))
			if id == u.session {
				u.info(fmt.Sprintf("session %s archived; /new to start another", id))
			}
		})
	}()
}

func (u *UI) spStartRename() {
	sp := u.sp
	if sp == nil {
		return
	}
	if u.init.AgentCapabilities.SessionCapabilities.Title == nil {
		sp.setNotice("agent does not support renaming sessions")
		return
	}
	entry := sp.selectedEntry()
	if entry == nil || u.spRefuseForeign(entry, "rename") {
		return
	}
	sp.mode = spModeRename
	sp.actionID = entry.ID
	sp.actionTitle = entry.displayTitle()
	sp.renameBuf = []rune(cleanSingleLine(entry.Title))
	sp.renameCur = len(sp.renameBuf)
}

func (u *UI) spExecRename(id acp.SessionId, title string) {
	sp := u.sp
	title = strings.TrimSpace(title)
	if title == "" {
		if sp != nil {
			sp.setNotice("title cannot be empty")
		}
		return
	}
	if u.conn == nil {
		u.spUpdateTitle(id, title)
		if u.sp == sp && sp != nil {
			sp.setNotice("renamed → " + title)
		}
		return
	}
	go func() {
		_, err := u.conn.UnstableSetSessionTitle(u.spBaseCtx(), acp.UnstableSetSessionTitleRequest{
			SessionId: acp.UnstableSessionId(id),
			Title:     title,
		})
		u.post(func(u *UI) {
			if err != nil {
				u.errorf("rename: %v", err)
				if u.sp == sp && sp != nil {
					sp.setNotice("rename failed: " + err.Error())
				}
				return
			}
			u.spUpdateTitle(id, title)
			if u.sp == sp && sp != nil {
				sp.setNotice("renamed → " + title)
			}
			u.notify("renamed → " + title)
		})
	}()
}

func (u *UI) spCopySelectedID() {
	sp := u.sp
	if sp == nil {
		return
	}
	entry := sp.selectedEntry()
	if entry == nil {
		return
	}
	u.setClipboard(string(entry.ID))
	sp.setNotice("copied " + shortSessionID(string(entry.ID)))
}

// --- keyboard & mouse handlers ------------------------------------------

func (u *UI) sessionPickerKey(ev *tcell.EventKey) {
	sp := u.sp
	if sp == nil {
		return
	}
	if ev.Key() == tcell.KeyCtrlC {
		u.closeSessionPicker()
		return
	}
	switch sp.mode {
	case spModeDeleteConfirm:
		u.spDeleteConfirmKey(ev)
		return
	case spModeRename:
		u.spRenameKey(ev)
		return
	}

	mod := ev.Modifiers()
	switch ev.Key() {
	case tcell.KeyEscape:
		if len(sp.query) > 0 {
			sp.query = nil
			sp.cursor = 0
			u.spQueryChanged()
		} else {
			u.closeSessionPicker()
		}
	case tcell.KeyEnter:
		u.spConfirmOpen()
	case tcell.KeyTab:
		if mod&tcell.ModShift != 0 {
			u.spCycleScope(-1)
		} else {
			u.spCycleScope(1)
		}
	case tcell.KeyBacktab:
		u.spCycleScope(-1)
	case tcell.KeyUp:
		if mod&(tcell.ModShift|tcell.ModCtrl) != 0 {
			u.spScrollPreview(3)
		} else {
			u.spMoveSel(-1)
		}
	case tcell.KeyDown:
		if mod&(tcell.ModShift|tcell.ModCtrl) != 0 {
			u.spScrollPreview(-3)
		} else {
			u.spMoveSel(1)
		}
	case tcell.KeyCtrlP:
		u.spMoveSel(-1)
	case tcell.KeyCtrlN:
		u.spMoveSel(1)
	case tcell.KeyPgUp:
		u.spMoveSel(-spPageStep)
	case tcell.KeyPgDn:
		u.spMoveSel(spPageStep)
	case tcell.KeyCtrlD:
		u.spStartDelete()
	case tcell.KeyCtrlA:
		u.spArchiveSelected()
	case tcell.KeyCtrlR:
		u.spStartRename()
	case tcell.KeyCtrlY:
		u.spCopySelectedID()
	case tcell.KeyLeft:
		if sp.cursor > 0 {
			sp.cursor--
		}
	case tcell.KeyRight:
		if sp.cursor < len(sp.query) {
			sp.cursor++
		}
	case tcell.KeyHome:
		sp.cursor = 0
	case tcell.KeyEnd, tcell.KeyCtrlE:
		sp.cursor = len(sp.query)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if mod&(tcell.ModAlt|tcell.ModCtrl) != 0 {
			if cutWordLeft(&sp.query, &sp.cursor) {
				u.spQueryChanged()
			}
		} else if sp.cursor > 0 {
			sp.query = slices.Delete(sp.query, sp.cursor-1, sp.cursor)
			sp.cursor--
			u.spQueryChanged()
		}
	case tcell.KeyDelete:
		if sp.cursor < len(sp.query) {
			sp.query = slices.Delete(sp.query, sp.cursor, sp.cursor+1)
			u.spQueryChanged()
		}
	case tcell.KeyCtrlW:
		if cutWordLeft(&sp.query, &sp.cursor) {
			u.spQueryChanged()
		}
	case tcell.KeyCtrlU:
		if len(sp.query) > 0 {
			sp.query = nil
			sp.cursor = 0
			u.spQueryChanged()
		}
	case tcell.KeyRune:
		if mod&tcell.ModAlt != 0 {
			switch unicode.ToLower(ev.Rune()) {
			case 'k':
				u.spScrollPreview(3)
			case 'j':
				u.spScrollPreview(-3)
			case 's':
				u.spCycleScope(1)
			}
			return
		}
		if mod&tcell.ModCtrl != 0 {
			return
		}
		r := ev.Rune()
		if unicode.IsPrint(r) {
			sp.query = slices.Insert(sp.query, sp.cursor, r)
			sp.cursor++
			u.spQueryChanged()
		}
	}
}

func (u *UI) spDeleteConfirmKey(ev *tcell.EventKey) {
	sp := u.sp
	switch ev.Key() {
	case tcell.KeyEscape:
		sp.mode = spModeSearch
	case tcell.KeyEnter:
		id, label := sp.actionID, sp.actionTitle
		sp.mode = spModeSearch
		u.spExecDelete(id, label)
	case tcell.KeyRune:
		switch unicode.ToLower(ev.Rune()) {
		case 'y':
			id, label := sp.actionID, sp.actionTitle
			sp.mode = spModeSearch
			u.spExecDelete(id, label)
		case 'n':
			sp.mode = spModeSearch
		}
	}
}

func (u *UI) spRenameKey(ev *tcell.EventKey) {
	sp := u.sp
	mod := ev.Modifiers()
	switch ev.Key() {
	case tcell.KeyEscape:
		sp.mode = spModeSearch
	case tcell.KeyEnter:
		id, title := sp.actionID, string(sp.renameBuf)
		sp.mode = spModeSearch
		u.spExecRename(id, title)
	case tcell.KeyLeft:
		if sp.renameCur > 0 {
			sp.renameCur--
		}
	case tcell.KeyRight:
		if sp.renameCur < len(sp.renameBuf) {
			sp.renameCur++
		}
	case tcell.KeyHome, tcell.KeyCtrlA:
		sp.renameCur = 0
	case tcell.KeyEnd, tcell.KeyCtrlE:
		sp.renameCur = len(sp.renameBuf)
	case tcell.KeyBackspace, tcell.KeyBackspace2:
		if mod&(tcell.ModAlt|tcell.ModCtrl) != 0 {
			cutWordLeft(&sp.renameBuf, &sp.renameCur)
		} else if sp.renameCur > 0 {
			sp.renameBuf = slices.Delete(sp.renameBuf, sp.renameCur-1, sp.renameCur)
			sp.renameCur--
		}
	case tcell.KeyDelete:
		if sp.renameCur < len(sp.renameBuf) {
			sp.renameBuf = slices.Delete(sp.renameBuf, sp.renameCur, sp.renameCur+1)
		}
	case tcell.KeyCtrlW:
		cutWordLeft(&sp.renameBuf, &sp.renameCur)
	case tcell.KeyCtrlU:
		sp.renameBuf = nil
		sp.renameCur = 0
	case tcell.KeyRune:
		if mod&(tcell.ModCtrl|tcell.ModAlt) != 0 {
			return
		}
		r := ev.Rune()
		if unicode.IsPrint(r) {
			sp.renameBuf = slices.Insert(sp.renameBuf, sp.renameCur, r)
			sp.renameCur++
		}
	}
}

func (u *UI) sessionPickerPaste(text string) {
	sp := u.sp
	if sp == nil {
		return
	}
	clean := []rune(cleanSingleLine(text))
	if len(clean) == 0 {
		return
	}
	switch sp.mode {
	case spModeSearch:
		sp.query = slices.Insert(sp.query, sp.cursor, clean...)
		sp.cursor += len(clean)
		u.spQueryChanged()
	case spModeRename:
		sp.renameBuf = slices.Insert(sp.renameBuf, sp.renameCur, clean...)
		sp.renameCur += len(clean)
	}
}

func (u *UI) sessionPickerMouse(ev *tcell.EventMouse) {
	sp := u.sp
	if sp == nil {
		return
	}
	x, y := ev.Position()
	btn := ev.Buttons()

	switch {
	case btn == tcell.WheelUp:
		if sp.previewRect.contains(x, y) {
			u.spScrollPreview(3)
		} else if sp.listRect.contains(x, y) {
			u.spMoveSel(-1)
		}
	case btn == tcell.WheelDown:
		if sp.previewRect.contains(x, y) {
			u.spScrollPreview(-3)
		} else if sp.listRect.contains(x, y) {
			u.spMoveSel(1)
		}
	case btn&tcell.Button1 != 0:
		if sp.mouseDown {
			return
		}
		sp.mouseDown = true
		if sp.mode != spModeSearch {
			return
		}
		for _, tab := range sp.tabHits {
			if y == tab.y && x >= tab.x0 && x < tab.x1 {
				u.spSetScope(tab.scope, true)
				return
			}
		}
		if sp.listRect.contains(x, y) {
			for _, rh := range sp.rowHits {
				if y >= rh.y0 && y < rh.y1 && rh.matchIdx >= 0 && rh.matchIdx < len(sp.matches) {
					now := sp.clock()
					clickedID := sp.entries[sp.matches[rh.matchIdx].Index].ID
					if rh.matchIdx == sp.sel || (clickedID == sp.lastClickID && now.Sub(sp.lastClickAt) <= spDoubleClickWin) {
						sp.sel = rh.matchIdx
						u.spConfirmOpen()
						return
					}
					sp.userInteracted = true
					if strings.TrimSpace(string(sp.query)) != "" {
						sp.movedAfterSearch = true
					}
					sp.sel = rh.matchIdx
					sp.lastClickID = clickedID
					sp.lastClickAt = now
					if sp.lastListHeight > 0 {
						sp.ensureSelVisible(sp.lastListHeight)
					}
					u.spLoadPreview()
					return
				}
			}
		}
	case btn == tcell.ButtonNone:
		sp.mouseDown = false
	}
}

func cutWordLeft(buf *[]rune, cur *int) bool {
	if *cur <= 0 {
		return false
	}
	i := *cur
	for i > 0 && unicode.IsSpace((*buf)[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace((*buf)[i-1]) {
		i--
	}
	*buf = slices.Delete(*buf, i, *cur)
	*cur = i
	return true
}
