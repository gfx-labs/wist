package tui

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	acp "github.com/gfx-labs/go-acp"
	"github.com/gfx-labs/wist/pkg/render"
	"github.com/rivo/uniseg"
)

// sessionScope filters which sessions are eligible in the resume picker.
type sessionScope int

const (
	scopeHere sessionScope = iota
	scopeAll
	scopeActive
)

func (s sessionScope) label() string {
	switch s {
	case scopeHere:
		return "here"
	case scopeAll:
		return "all"
	case scopeActive:
		return "active"
	default:
		return "all"
	}
}

// sessionEntry holds one candidate session for the resume picker.
// Call prepare() once after populating metadata so per-keystroke ranking
// avoids repeated lowercasing and whitespace normalization.
type sessionEntry struct {
	ID           acp.SessionId
	Title        string
	Cwd          string
	UpdatedAt    time.Time
	Profile      string
	FirstPrompt  string
	LastMessage  string
	LastKind     string // who wrote LastMessage: "user" or "agent"
	MessageCount int
	Busy         bool
	Viewers      int
	Waiting      int
	Current      bool
	Archived     bool
	// Branch is the optional, lazy-cached git branch name without a leading "⎇ " icon.
	Branch string

	// Pre-lowercased fields built once via prepare()
	idLow          string
	titleLow       string
	cwdLow         string
	shortCwdLow    string
	branchLow      string
	profileLow     string
	firstPromptLow string
	lastMessageLow string
	corpusLow      string // combined metadata blob for fast IDF & boundary checks
	prepared       bool
}

// transcriptHit describes an FTS5 transcript match for a session.
type transcriptHit struct {
	Kind    string // "user" or "agent"
	Snippet string // FTS5 snippet (brackets '[...]' stripped or preserved cleanly)
	Rank    int    // 0-based hit order from FTS5
}

// searchRank orders matching sessions lexicographically from strongest match
// to weakest before falling back to recency.
type searchRank struct {
	exactField   bool
	phraseScore  int
	literal      bool
	sourceWeight int
	wholeTerms   int
	fuzzyScore   int
}

func (r searchRank) betterThan(other searchRank) bool {
	if r.exactField != other.exactField {
		return r.exactField
	}
	if r.phraseScore != other.phraseScore {
		return r.phraseScore > other.phraseScore
	}
	if r.literal != other.literal {
		return r.literal
	}
	if r.sourceWeight != other.sourceWeight {
		return r.sourceWeight > other.sourceWeight
	}
	if r.wholeTerms != other.wholeTerms {
		return r.wholeTerms > other.wholeTerms
	}
	return r.fuzzyScore > other.fuzzyScore
}

// sessionMatch is one ranked search result pointing back into the source slice.
type sessionMatch struct {
	Index          int        // index into source []sessionEntry
	Rank           searchRank // lexicographic relevance rank
	TranscriptOnly bool       // matched via FTS5 transcript hit rather than title/cwd
	Snippet        string     // optional match hint line (from FTS5 or firstPrompt/lastMessage)
	SnippetLabel   string     // "prompt", "reply", or "transcript"
}

// prepare pre-computes lowercased metadata fields and the combined corpus blob
// once so per-keystroke ranking allocates minimally.
func (e *sessionEntry) prepare() {
	e.idLow = strings.ToLower(string(e.ID))
	e.titleLow = strings.ToLower(cleanSingleLine(e.Title))
	e.cwdLow = strings.ToLower(e.Cwd)
	e.shortCwdLow = strings.ToLower(homeTilde(e.Cwd))
	e.branchLow = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(e.Branch, "⎇ ")))
	e.profileLow = strings.ToLower(strings.TrimSpace(e.Profile))
	e.firstPromptLow = strings.ToLower(cleanSingleLine(e.FirstPrompt))
	e.lastMessageLow = strings.ToLower(cleanSingleLine(e.LastMessage))

	var b strings.Builder
	parts := [8]string{
		e.titleLow,
		e.firstPromptLow,
		e.lastMessageLow,
		e.cwdLow,
		e.shortCwdLow,
		e.branchLow,
		e.profileLow,
		e.idLow,
	}
	total := 0
	for _, p := range parts {
		if p != "" {
			total += len(p) + 1
		}
	}
	b.Grow(total)
	for _, p := range parts {
		if p == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(p)
	}
	e.corpusLow = b.String()
	e.prepared = true
}

// displayTitle returns the primary display title for a session: cleaned Title,
// falling back to cleaned FirstPrompt, then a shortened session ID.
func (e *sessionEntry) displayTitle() string {
	if t := cleanSingleLine(e.Title); t != "" {
		return t
	}
	if p := cleanSingleLine(e.FirstPrompt); p != "" {
		return p
	}
	return shortSessionID(string(e.ID))
}

// shortSessionID returns the first 8 runes of id when id has more than 12
// runes, otherwise id unchanged.
func shortSessionID(id string) string {
	if len(id) <= 12 {
		return id
	}
	if utf8.RuneCountInString(id) <= 12 {
		return id
	}
	n := 0
	for i := range id {
		if n == 8 {
			return id[:i]
		}
		n++
	}
	return id
}

// --- git worktree & project matching ------------------------------------

// gitCommonDir walks upward from dir looking for .git and resolves the common
// git directory (including linked worktree commondir files) without spawning
// subprocesses. Every visited directory is memoized in cache when non-nil.
func gitCommonDir(dir string, cache map[string]string) string {
	if dir == "" {
		return ""
	}
	if cache != nil {
		if v, ok := cache[dir]; ok {
			return v
		}
	}
	clean := filepath.Clean(dir)
	if cache != nil && clean != dir {
		if v, ok := cache[clean]; ok {
			return v
		}
	}

	var visited []string
	memo := func(res string) string {
		if cache != nil {
			for _, v := range visited {
				cache[v] = res
			}
		}
		return res
	}

	for d := clean; ; d = filepath.Dir(d) {
		if cache != nil {
			if v, ok := cache[d]; ok {
				return memo(v)
			}
		}
		visited = append(visited, d)

		dotGit := filepath.Join(d, ".git")
		if st, err := os.Stat(dotGit); err == nil {
			if st.IsDir() {
				return memo(filepath.Clean(dotGit))
			}
			b, err := readFile(dotGit)
			if err != nil {
				return memo("")
			}
			gd, ok := strings.CutPrefix(strings.TrimSpace(b), "gitdir:")
			if !ok {
				return memo("")
			}
			gd = strings.TrimSpace(gd)
			if gd == "" {
				return memo("")
			}
			if !filepath.IsAbs(gd) {
				gd = filepath.Join(d, gd)
			}
			gd = filepath.Clean(gd)
			if cd, err := readFile(filepath.Join(gd, "commondir")); err == nil {
				cd = strings.TrimSpace(cd)
				if cd != "" {
					if !filepath.IsAbs(cd) {
						cd = filepath.Join(gd, cd)
					}
					return memo(filepath.Clean(cd))
				}
			}
			return memo(gd)
		}

		parent := filepath.Dir(d)
		if parent == d {
			return memo("")
		}
	}
}

// sameProject reports whether sessionDir belongs to the same project as
// currentDir: exact match, subdirectory of currentDir (guarding against $HOME
// acting as a wildcard), or sharing the same git common directory (including
// sibling git worktrees).
func sameProject(currentDir, sessionDir string, cache map[string]string) bool {
	if currentDir == "" || sessionDir == "" {
		return false
	}
	cur := filepath.Clean(currentDir)
	sess := filepath.Clean(sessionDir)
	if cur == sess || cache == nil {
		return cur == sess
	}

	home := ""
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		home = filepath.Clean(h)
	}
	if cur != home && cur != string(filepath.Separator) && isSubdirPath(cur, sess) {
		return true
	}

	curGit := gitCommonDir(cur, cache)
	if curGit == "" {
		return false
	}
	sessGit := gitCommonDir(sess, cache)
	return sessGit != "" && curGit == sessGit
}

func isSubdirPath(parent, child string) bool {
	if len(child) <= len(parent) || !strings.HasPrefix(child, parent) {
		return false
	}
	if len(parent) == 0 {
		return false
	}
	if parent[len(parent)-1] == filepath.Separator {
		return true
	}
	return child[len(parent)] == filepath.Separator
}

type scopeFilter struct {
	scope    sessionScope
	cur      string
	home     string
	curGit   string
	gitCache map[string]string
}

func newScopeFilter(scope sessionScope, currentDir string, gitCache map[string]string) scopeFilter {
	f := scopeFilter{scope: scope, gitCache: gitCache}
	if scope != scopeHere || currentDir == "" {
		return f
	}
	f.cur = filepath.Clean(currentDir)
	if gitCache == nil {
		return f // remote directories match by path alone
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		f.home = filepath.Clean(h)
	}
	f.curGit = gitCommonDir(f.cur, gitCache)
	return f
}

func (f *scopeFilter) match(e *sessionEntry) bool {
	if e.Archived {
		return false
	}
	switch f.scope {
	case scopeHere:
		if f.cur == "" || e.Cwd == "" {
			return false
		}
		if e.Cwd == f.cur {
			return true
		}
		sess := e.Cwd
		if f.gitCache == nil {
			return filepath.Clean(sess) == f.cur
		}
		if _, cached := f.gitCache[sess]; !cached {
			sess = filepath.Clean(sess)
		}
		if sess == f.cur {
			return true
		}
		if f.cur != f.home && f.cur != string(filepath.Separator) && isSubdirPath(f.cur, sess) {
			return true
		}
		if f.curGit == "" {
			return false
		}
		sessGit := gitCommonDir(sess, f.gitCache)
		return sessGit != "" && sessGit == f.curGit
	case scopeActive:
		return e.Busy || e.Waiting > 0 || e.Viewers > 0 || e.Current
	case scopeAll:
		return true
	default:
		return true
	}
}

// --- formatting helpers -------------------------------------------------

// homeTilde replaces a leading $HOME directory component with "~".
func homeTilde(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return clean
	}
	home = filepath.Clean(home)
	if home == string(filepath.Separator) {
		return clean
	}
	if clean == home {
		return "~"
	}
	if strings.HasPrefix(clean, home+string(filepath.Separator)) {
		return "~" + clean[len(home):]
	}
	return clean
}

// compactDir formats dir with a "~" home prefix and, when wider than maxWidth
// display cells, preserves as many whole trailing path components as fit with
// a "…/" prefix. Falls back to truncating the final segment if even one
// component is wider than maxWidth.
func compactDir(dir string, maxWidth int) string {
	if maxWidth <= 0 || dir == "" {
		return ""
	}
	s := homeTilde(dir)
	if uniseg.StringWidth(s) <= maxWidth {
		return s
	}

	rawParts := strings.Split(s, string(filepath.Separator))
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return render.Truncate(s, maxWidth)
	}
	if len(parts) == 1 {
		return render.Truncate(parts[0], maxWidth)
	}

	const prefix = "…/"
	prefixW := uniseg.StringWidth(prefix)
	last := parts[len(parts)-1]
	lastW := uniseg.StringWidth(last)
	if prefixW+lastW > maxWidth {
		if maxWidth >= prefixW+2 {
			return render.Truncate(prefix+last, maxWidth)
		}
		return render.Truncate(last, maxWidth)
	}

	start := len(parts) - 1
	used := prefixW + lastW
	for i := len(parts) - 2; i >= 0; i-- {
		segW := 1 + uniseg.StringWidth(parts[i]) // "/" + segment
		if used+segW > maxWidth {
			break
		}
		used += segW
		start = i
	}
	return prefix + strings.Join(parts[start:], "/")
}

// compactAge formats t for a session row: "now", minutes within the hour,
// the clock time today, the weekday within the past week, the date this
// year, else the full date. Zero timestamps return "".
func compactAge(t time.Time, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(now.Location())
	d := now.Sub(t)
	if d < time.Minute {
		return "now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return t.Format("15:04")
	case !t.Before(today.AddDate(0, 0, -6)):
		return t.Format("Mon")
	case t.Year() == now.Year():
		return t.Format("Jan 2")
	}
	return t.Format("2006-01-02")
}

// exactTime formats t as a full local date and time, with the year only
// when it differs from now's.
func exactTime(t time.Time, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(now.Location())
	if t.Year() != now.Year() {
		return t.Format("Mon Jan 2 2006 15:04")
	}
	return t.Format("Mon Jan 2 15:04")
}

// fitFooterHelp joins segments with " · ", dropping trailing whole segments
// instead of clipping mid-shortcut when maxWidth is tight.
func fitFooterHelp(segments []string, maxWidth int) string {
	if maxWidth <= 0 || len(segments) == 0 {
		return ""
	}
	const sep = " · "
	sepW := uniseg.StringWidth(sep)

	var b strings.Builder
	used := 0
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		sw := uniseg.StringWidth(seg)
		if b.Len() == 0 {
			if sw > maxWidth {
				return ""
			}
			b.WriteString(seg)
			used = sw
			continue
		}
		if used+sepW+sw > maxWidth {
			break
		}
		b.WriteString(sep)
		b.WriteString(seg)
		used += sepW + sw
	}
	return b.String()
}

// --- multi-stage ranking & fuzzy search ---------------------------------

// Source field weights ported from jcode.
const (
	weightTitle           = 8
	weightFirstPrompt     = 8
	weightTranscriptUser  = 8
	weightLastMessage     = 4
	weightTranscriptAgent = 4
	weightCwd             = 3
	weightBranch          = 3
	weightID              = 2
	weightProfile         = 2
)

// jcode-fuzzy scoring constants.
const (
	fuzzyMatch       = 16
	fuzzyConsecutive = 8
	fuzzyBoundary    = 9
	fuzzyFirst       = 12
	fuzzyGap         = -3
	fuzzyExact       = 32
	fuzzyLiteral     = 24
)

// rankSessions filters entries by scope, scores them against query (and any
// FTS5 transcript hits), and returns matches sorted best-first with recency
// and ID tie-breakers.
func rankSessions(
	entries []sessionEntry,
	scope sessionScope,
	currentDir string,
	query string,
	hits map[acp.SessionId]transcriptHit,
	gitCache map[string]string,
) []sessionMatch {
	sf := newScopeFilter(scope, currentDir, gitCache)
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		out := make([]sessionMatch, 0, len(entries))
		for i := range entries {
			if !sf.match(&entries[i]) {
				continue
			}
			out = append(out, sessionMatch{Index: i})
		}
		slices.SortFunc(out, func(a, b sessionMatch) int {
			ea, eb := &entries[a.Index], &entries[b.Index]
			if !ea.UpdatedAt.Equal(eb.UpdatedAt) {
				if ea.UpdatedAt.After(eb.UpdatedAt) {
					return -1
				}
				return 1
			}
			return strings.Compare(string(ea.ID), string(eb.ID))
		})
		return out
	}

	queryLow := strings.ToLower(trimmed)
	tokens := dedupeTokens(strings.Fields(queryLow))
	if len(tokens) == 0 {
		return nil
	}

	// Prepare local view only for entries that were not pre-prepared.
	var fallbackPrepared map[int]sessionEntry
	entryAt := func(i int) *sessionEntry {
		if entries[i].prepared {
			return &entries[i]
		}
		if fallbackPrepared == nil {
			fallbackPrepared = make(map[int]sessionEntry, len(entries))
		}
		if e, ok := fallbackPrepared[i]; ok {
			return &e
		}
		e := entries[i]
		e.prepare()
		fallbackPrepared[i] = e
		return &e
	}

	// Precompute corpus IDF per token across all entries.
	nEntries := len(entries)
	idf := make([]int, len(tokens))
	typoEligible := make([]bool, len(tokens))
	for ti, tok := range tokens {
		typoEligible[ti] = isTypoToken(tok)
		if nEntries == 0 {
			idf[ti] = 100
			continue
		}
		df := 0
		for i := range entries {
			e := entryAt(i)
			if strings.Contains(e.corpusLow, tok) {
				df++
			}
		}
		score := 10 + int(math.Round(math.Log(float64(nEntries+1)/float64(df+1))*100))
		idf[ti] = max(10, score)
	}

	queryWords := extractAlphaNumWords(queryLow)
	compactQuery := ""
	if len(queryWords) >= 4 {
		compactQuery = strings.Join(queryWords, "")
	}

	out := make([]sessionMatch, 0, min(len(entries), 64))
	for i := range entries {
		e := entryAt(i)
		if !sf.match(e) {
			continue
		}
		hit, hasHit := hits[e.ID]
		m, ok := scoreEntry(i, e, queryLow, tokens, idf, typoEligible, queryWords, compactQuery, hit, hasHit)
		if ok {
			out = append(out, m)
		}
	}

	slices.SortFunc(out, func(a, b sessionMatch) int {
		if a.Rank.betterThan(b.Rank) {
			return -1
		}
		if b.Rank.betterThan(a.Rank) {
			return 1
		}
		ea, eb := &entries[a.Index], &entries[b.Index]
		if !ea.UpdatedAt.Equal(eb.UpdatedAt) {
			if ea.UpdatedAt.After(eb.UpdatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(string(ea.ID), string(eb.ID))
	})
	return out
}

func dedupeTokens(raw []string) []string {
	if len(raw) <= 1 {
		return raw
	}
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

type scoredField struct {
	text   string
	weight int
}

func scoreEntry(
	idx int,
	e *sessionEntry,
	queryLow string,
	tokens []string,
	idf []int,
	typoEligible []bool,
	queryWords []string,
	compactQuery string,
	hit transcriptHit,
	hasHit bool,
) (sessionMatch, bool) {
	// Fast pre-check: reject non-matching entries before doing detailed scoring.
	// Every token must match either literally in corpusLow, via an FTS5 hit, or
	// via prose-safe typo distance.
	for ti, tok := range tokens {
		if strings.Contains(e.corpusLow, tok) {
			continue
		}
		if hasHit {
			continue
		}
		if !typoEligible[ti] || !entryHasCloseWord(e, tok) {
			return sessionMatch{}, false
		}
	}

	metaFields := [8]scoredField{
		{text: e.titleLow, weight: weightTitle},
		{text: e.firstPromptLow, weight: weightFirstPrompt},
		{text: e.lastMessageLow, weight: weightLastMessage},
		{text: e.cwdLow, weight: weightCwd},
		{text: e.shortCwdLow, weight: weightCwd},
		{text: e.branchLow, weight: weightBranch},
		{text: e.idLow, weight: weightID},
		{text: e.profileLow, weight: weightProfile},
	}

	hitWeight := 0
	hitSnippetClean := ""
	hitSnippetLow := ""
	if hasHit {
		if hit.Kind == "user" {
			hitWeight = weightTranscriptUser
		} else {
			hitWeight = weightTranscriptAgent
		}
		hitSnippetClean = cleanTranscriptSnippet(hit.Snippet)
		hitSnippetLow = strings.ToLower(hitSnippetClean)
	}

	allLiteral := true
	transcriptOnly := false
	totalWeight := 0
	totalWhole := 0
	totalFuzzy := 0

	for ti, tok := range tokens {
		bestW := 0
		bestFuzzy := math.MinInt
		tokLiteral := false
		tokWhole := false
		matchedMeta := false

		// 1. Literal substring checks across metadata fields.
		if strings.Contains(e.corpusLow, tok) {
			for _, f := range metaFields {
				if f.text == "" || !strings.Contains(f.text, tok) {
					continue
				}
				matchedMeta = true
				tokLiteral = true
				if f.weight > bestW {
					bestW = f.weight
				}
				fs, whole := scoreLiteralToken(tok, f.text)
				if whole {
					tokWhole = true
				}
				if fs > bestFuzzy {
					bestFuzzy = fs
				}
			}
		}

		// 2. FTS5 transcript hit contribution.
		if hasHit {
			tokLiteral = true
			if hitWeight > bestW {
				bestW = hitWeight
			}
			if !matchedMeta {
				transcriptOnly = true
			}
			if hitSnippetLow != "" && strings.Contains(hitSnippetLow, tok) {
				fs, whole := scoreLiteralToken(tok, hitSnippetLow)
				if whole {
					tokWhole = true
				}
				if fs > bestFuzzy {
					bestFuzzy = fs
				}
			} else if bestFuzzy == math.MinInt {
				bestFuzzy = len(tok)*fuzzyMatch + fuzzyLiteral
			}
		}

		// 3. Prose-safe typo fallback when token did not match literally.
		if !tokLiteral {
			if !typoEligible[ti] {
				return sessionMatch{}, false
			}
			cw, cf, ok := scoreTypoToken(e, tok)
			if !ok {
				return sessionMatch{}, false
			}
			allLiteral = false
			bestW = cw
			bestFuzzy = cf
		}

		if bestFuzzy == math.MinInt {
			bestFuzzy = 0
		}
		totalWeight += bestW * idf[ti]
		if tokWhole {
			totalWhole++
		}
		totalFuzzy += bestFuzzy
	}

	// Tie-break FTS5 hits gently by FTS5 rank when otherwise equal.
	if hasHit && transcriptOnly {
		totalFuzzy += max(0, 32-hit.Rank)
	}

	exactField := queryLow == e.idLow ||
		(len(queryLow) >= 6 && strings.HasPrefix(e.idLow, queryLow)) ||
		(e.titleLow != "" && queryLow == e.titleLow)

	phraseScore := 0
	if len(queryWords) >= 2 {
		titlePhrase := scorePhraseField(e.titleLow, queryLow, queryWords, compactQuery)
		if titlePhrase > 0 {
			titlePhrase += 50
		}
		promptPhrase := scorePhraseField(e.firstPromptLow, queryLow, queryWords, compactQuery)
		phraseScore = max(titlePhrase, promptPhrase)
	}

	snippet, snippetLabel := buildMatchSnippet(e, tokens, typoEligible, hitSnippetClean, hitSnippetLow, hasHit, transcriptOnly)

	return sessionMatch{
		Index: idx,
		Rank: searchRank{
			exactField:   exactField,
			phraseScore:  phraseScore,
			literal:      allLiteral,
			sourceWeight: totalWeight,
			wholeTerms:   totalWhole,
			fuzzyScore:   totalFuzzy,
		},
		TranscriptOnly: transcriptOnly,
		Snippet:        snippet,
		SnippetLabel:   snippetLabel,
	}, true
}

func buildMatchSnippet(
	e *sessionEntry,
	tokens []string,
	typoEligible []bool,
	hitSnippetClean string,
	hitSnippetLow string,
	hasHit bool,
	transcriptOnly bool,
) (string, string) {
	dispLow := e.titleLow
	if dispLow == "" {
		dispLow = e.firstPromptLow
	}
	if dispLow == "" {
		dispLow = shortSessionID(e.idLow)
	}
	var missingBuf [8]string
	missing := missingBuf[:0]
	for ti, tok := range tokens {
		if strings.Contains(dispLow, tok) {
			continue
		}
		if typoEligible[ti] && fieldHasCloseWord(dispLow, tok) {
			continue
		}
		missing = append(missing, tok)
	}
	if len(missing) == 0 {
		return "", ""
	}

	if transcriptOnly && hitSnippetClean != "" {
		return hitSnippetClean, "transcript"
	}

	countMatches := func(fieldLow string) int {
		if fieldLow == "" {
			return 0
		}
		c := 0
		for _, tok := range missing {
			if strings.Contains(fieldLow, tok) || (isTypoToken(tok) && fieldHasCloseWord(fieldLow, tok)) {
				c++
			}
		}
		return c
	}

	promptHits := 0
	// Only use FirstPrompt as snippet when it is not already shown as displayTitle().
	if e.titleLow != "" && e.firstPromptLow != "" {
		promptHits = countMatches(e.firstPromptLow)
	}
	replyHits := countMatches(e.lastMessageLow)
	transHits := 0
	if hasHit && hitSnippetClean != "" {
		transHits = countMatches(hitSnippetLow)
		if transHits == 0 && transcriptOnly {
			transHits = 1
		}
	}

	best := max(promptHits, max(replyHits, transHits))
	if best == 0 {
		if hasHit && hitSnippetClean != "" {
			return hitSnippetClean, "transcript"
		}
		return "", ""
	}
	switch {
	case promptHits == best:
		return excerptAroundMatch(cleanSingleLine(e.FirstPrompt), missing), "prompt"
	case transHits == best && transcriptOnly:
		return hitSnippetClean, "transcript"
	case replyHits == best:
		return excerptAroundMatch(cleanSingleLine(e.LastMessage), missing), "reply"
	default:
		return hitSnippetClean, "transcript"
	}
}

func excerptAroundMatch(text string, tokens []string) string {
	if len(text) <= 140 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= 140 {
		return text
	}
	lowerRunes := make([]rune, len(runes))
	for i, r := range runes {
		lowerRunes[i] = unicode.ToLower(r)
	}
	firstIdx := len(runes)
	for _, tok := range tokens {
		tr := []rune(tok)
		if len(tr) == 0 || len(tr) > len(lowerRunes) {
			continue
		}
		for i := 0; i <= len(lowerRunes)-len(tr); i++ {
			if slices.Equal(lowerRunes[i:i+len(tr)], tr) {
				if i < firstIdx {
					firstIdx = i
				}
				break
			}
		}
	}
	if firstIdx == len(runes) || firstIdx <= 40 {
		return text
	}
	start := max(0, firstIdx-24)
	for start > 0 && start < firstIdx && !unicode.IsSpace(runes[start-1]) {
		start++
	}
	if start >= firstIdx {
		start = max(0, firstIdx-24)
	}
	return "…" + strings.TrimSpace(string(runes[start:]))
}

// --- phrase scoring (jcode PhraseQuery) ---------------------------------

func scorePhraseField(fieldLow, queryLow string, queryWords []string, compactQuery string) int {
	if fieldLow == "" || len(queryWords) < 2 {
		return 0
	}

	if len(queryWords) <= 3 {
		var foundMask uint8
		wantMask := uint8((1 << len(queryWords)) - 1)
		orderIdx := 0
		lastIdx := len(queryWords) - 1
		lastAllowPrefix := len(queryWords[lastIdx]) >= 2
		forEachAlphaNumWord(fieldLow, func(fw string) bool {
			for qi, qw := range queryWords {
				if fw == qw || (qi == lastIdx && lastAllowPrefix && strings.HasPrefix(fw, qw)) {
					foundMask |= 1 << qi
				}
			}
			if orderIdx < len(queryWords) {
				qw := queryWords[orderIdx]
				if fw == qw || (orderIdx == lastIdx && lastAllowPrefix && strings.HasPrefix(fw, qw)) {
					orderIdx++
				}
			}
			return foundMask != wantMask || orderIdx < len(queryWords)
		})
		if foundMask != wantMask {
			return 0
		}
		if strings.Contains(fieldLow, queryLow) {
			return 220
		}
		if orderIdx == len(queryWords) {
			return 180
		}
		return 140
	}

	fieldWords := extractAlphaNumWords(fieldLow)
	if len(fieldWords) == 0 {
		return 0
	}

	// 4+ words: exact spaceless compact match when >= 16 chars, else >= 80%
	// sliding window match.
	if len(compactQuery) >= 16 {
		compactField := strings.Join(fieldWords, "")
		if strings.Contains(compactField, compactQuery) {
			return 300
		}
	}

	k := len(queryWords)
	winSize := k + k/4 + 1
	bestMatched := 0
	if len(fieldWords) <= winSize {
		bestMatched = countWindowWordMatches(fieldWords, queryWords)
	} else {
		for start := 0; start <= len(fieldWords)-winSize; start++ {
			m := countWindowWordMatches(fieldWords[start:start+winSize], queryWords)
			if m > bestMatched {
				bestMatched = m
				if bestMatched == k {
					break
				}
			}
		}
	}
	// Require >= 80% of query words inside a window.
	if bestMatched*5 >= k*4 {
		return 100 + bestMatched*20
	}
	return 0
}

func countWindowWordMatches(window, queryWords []string) int {
	matched := 0
	for qi, qw := range queryWords {
		allowPrefix := qi == len(queryWords)-1 && len(qw) >= 2
		for _, fw := range window {
			if fw == qw || (allowPrefix && strings.HasPrefix(fw, qw)) {
				matched++
				break
			}
		}
	}
	return matched
}

func extractAlphaNumWords(s string) []string {
	var words []string
	forEachAlphaNumWord(s, func(w string) bool {
		words = append(words, w)
		return true
	})
	return words
}

// --- literal & fuzzy token scoring --------------------------------------

func scoreLiteralToken(tok, field string) (score int, wholeTerm bool) {
	if tok == field {
		n := utf8.RuneCountInString(tok)
		return n*fuzzyMatch + max(0, n-1)*fuzzyConsecutive + fuzzyFirst + fuzzyExact + fuzzyLiteral, true
	}

	n := utf8.RuneCountInString(tok)
	base := n*fuzzyMatch + max(0, n-1)*fuzzyConsecutive + fuzzyLiteral
	best := math.MinInt
	offset := 0
	for offset <= len(field)-len(tok) {
		idx := strings.Index(field[offset:], tok)
		if idx < 0 {
			break
		}
		pos := offset + idx
		end := pos + len(tok)

		sc := base
		startBound := pos == 0
		if startBound {
			sc += fuzzyFirst
		} else {
			r, _ := utf8.DecodeLastRuneInString(field[:pos])
			if isBoundaryRune(r) {
				startBound = true
				sc += fuzzyBoundary
			}
		}

		endBound := end == len(field)
		if !endBound {
			r, _ := utf8.DecodeRuneInString(field[end:])
			if isBoundaryRune(r) {
				endBound = true
			}
		}

		if startBound && endBound {
			wholeTerm = true
			sc += fuzzyBoundary
		}
		if sc > best {
			best = sc
		}
		offset = pos + 1
	}
	if best == math.MinInt {
		return 0, false
	}
	return best, wholeTerm
}

func scoreTypoToken(e *sessionEntry, tok string) (bestWeight int, bestFuzzy int, ok bool) {
	proseFields := [6]scoredField{
		{text: e.titleLow, weight: weightTitle},
		{text: e.firstPromptLow, weight: weightFirstPrompt},
		{text: e.lastMessageLow, weight: weightLastMessage},
		{text: e.cwdLow, weight: weightCwd},
		{text: e.branchLow, weight: weightBranch},
		{text: e.profileLow, weight: weightProfile},
	}
	bestFuzzy = math.MinInt
	for _, f := range proseFields {
		if f.text == "" {
			continue
		}
		// Fields are ordered descending by weight; if we already found a
		// higher-weight field match, skip lower-weight fields.
		if ok && f.weight < bestWeight {
			break
		}
		forEachAlphaNumWord(f.text, func(w string) bool {
			if !wordIsClose(tok, w) {
				return true
			}
			ok = true
			if f.weight > bestWeight {
				bestWeight = f.weight
			}
			fs := scoreFuzzyPair(tok, w)
			if fs > bestFuzzy {
				bestFuzzy = fs
			}
			return true
		})
	}
	if !ok {
		return 0, 0, false
	}
	return bestWeight, bestFuzzy, true
}

// scoreFuzzyPair scores a close word match using the jcode-fuzzy constants.
func scoreFuzzyPair(tok, word string) int {
	tr := []rune(tok)
	wr := []rune(word)
	score := 0
	wi := 0
	prevMatched := -2
	for _, tc := range tr {
		found := -1
		for j := wi; j < len(wr); j++ {
			if wr[j] == tc {
				found = j
				break
			}
		}
		if found < 0 {
			score += fuzzyGap
			continue
		}
		score += fuzzyMatch
		if found == 0 {
			score += fuzzyFirst
		}
		if found == prevMatched+1 {
			score += fuzzyConsecutive
		} else if prevMatched >= 0 {
			score += (found - prevMatched - 1) * fuzzyGap
		}
		prevMatched = found
		wi = found + 1
	}
	return score
}

// --- prose-safe Damerau-Levenshtein typo tolerance ----------------------

const maxTypoWordLen = 128

func isTypoToken(tok string) bool {
	if len(tok) < 4 {
		return false
	}
	// Fast ASCII path.
	ascii := true
	for i := 0; i < len(tok); i++ {
		b := tok[i]
		if b >= utf8.RuneSelf {
			ascii = false
			break
		}
		if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
			return false
		}
	}
	if ascii {
		return true
	}
	n := 0
	for _, r := range tok {
		if !unicode.IsLetter(r) {
			return false
		}
		n++
	}
	return n >= 4
}

// wordIsClose reports whether token and word are within bounded
// Damerau-Levenshtein distance for prose-safe typo tolerance.
// Only triggers for alphabetic tokens of length >= 4 against words of
// length <= 128: length 4..=8 allows at most 1 edit; length 9+ allows at most 2.
func wordIsClose(token, word string) bool {
	if len(token) < 4 || len(word) == 0 {
		return false
	}

	// Fast pure-ASCII path (zero heap allocations).
	if isASCII(token) && isASCII(word) {
		m, n := len(token), len(word)
		if n > maxTypoWordLen {
			return false
		}
		for i := 0; i < m; i++ {
			b := token[i]
			if !((b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')) {
				return false
			}
		}
		maxEdits := 1
		if m >= 9 {
			maxEdits = 2
		}
		diff := m - n
		if diff < 0 {
			diff = -diff
		}
		if diff > maxEdits {
			return false
		}
		if maxEdits == 1 {
			return damerauWithin1ASCII(token, word)
		}
		return damerauWithin2ASCII(token, word)
	}

	// Unicode fallback using fixed stack buffers (zero heap allocations).
	var ta [maxTypoWordLen + 3]rune
	var wa [maxTypoWordLen + 1]rune
	m := 0
	for _, r := range token {
		if !unicode.IsLetter(r) {
			return false
		}
		if m >= len(ta) {
			return false
		}
		ta[m] = unicode.ToLower(r)
		m++
	}
	if m < 4 {
		return false
	}
	n := 0
	for _, r := range word {
		if n >= maxTypoWordLen {
			return false
		}
		wa[n] = unicode.ToLower(r)
		n++
	}
	if n == 0 {
		return false
	}
	maxEdits := 1
	if m >= 9 {
		maxEdits = 2
	}
	diff := m - n
	if diff < 0 {
		diff = -diff
	}
	if diff > maxEdits {
		return false
	}
	if maxEdits == 1 {
		return damerauWithin1Runes(ta[:m], wa[:n])
	}
	return damerauWithin2Runes(ta[:m], wa[:n])
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func eqASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func damerauWithin1ASCII(a, b string) bool {
	m, n := len(a), len(b)
	i := 0
	for i < m && i < n && lowerASCII(a[i]) == lowerASCII(b[i]) {
		i++
	}
	if i == m && i == n {
		return true
	}
	switch m - n {
	case 0:
		// Substitution.
		if eqASCIIFold(a[i+1:], b[i+1:]) {
			return true
		}
		// Adjacent transposition.
		if i+1 < m &&
			lowerASCII(a[i]) == lowerASCII(b[i+1]) &&
			lowerASCII(a[i+1]) == lowerASCII(b[i]) &&
			eqASCIIFold(a[i+2:], b[i+2:]) {
			return true
		}
		return false
	case 1:
		return eqASCIIFold(a[i+1:], b[i:])
	case -1:
		return eqASCIIFold(a[i:], b[i+1:])
	default:
		return false
	}
}

func damerauWithin2ASCII(a, b string) bool {
	const maxEdits = 2
	const inf = maxEdits + 1
	m, n := len(a), len(b)

	var rows [3][maxTypoWordLen + 1]uint8
	for j := 0; j <= n; j++ {
		if j <= maxEdits {
			rows[1][j] = uint8(j)
		} else {
			rows[1][j] = inf
		}
	}

	prev2Idx, prev1Idx, currIdx := 0, 1, 2
	for i := 1; i <= m; i++ {
		prev2 := &rows[prev2Idx]
		prev1 := &rows[prev1Idx]
		curr := &rows[currIdx]

		if i <= maxEdits {
			curr[0] = uint8(i)
		} else {
			curr[0] = inf
		}
		lo := max(1, i-maxEdits)
		hi := min(n, i+maxEdits)
		if lo > 1 {
			curr[lo-1] = inf
		}
		if hi < n {
			curr[hi+1] = inf
		}

		ai := lowerASCII(a[i-1])
		var aiPrev byte
		if i > 1 {
			aiPrev = lowerASCII(a[i-2])
		}

		rowMin := uint8(inf)
		for j := lo; j <= hi; j++ {
			bj := lowerASCII(b[j-1])
			cost := uint8(1)
			if ai == bj {
				cost = 0
			}
			d := min(prev1[j]+1, min(curr[j-1]+1, prev1[j-1]+cost))
			if i > 1 && j > 1 && ai == lowerASCII(b[j-2]) && aiPrev == bj {
				d = min(d, prev2[j-2]+1)
			}
			curr[j] = d
			if d < rowMin {
				rowMin = d
			}
		}
		if rowMin > maxEdits {
			return false
		}
		prev2Idx, prev1Idx, currIdx = prev1Idx, currIdx, prev2Idx
	}
	return rows[prev1Idx][n] <= maxEdits
}

func damerauWithin1Runes(a, b []rune) bool {
	m, n := len(a), len(b)
	i := 0
	for i < m && i < n && a[i] == b[i] {
		i++
	}
	if i == m && i == n {
		return true
	}
	switch m - n {
	case 0:
		if slices.Equal(a[i+1:], b[i+1:]) {
			return true
		}
		if i+1 < m && a[i] == b[i+1] && a[i+1] == b[i] && slices.Equal(a[i+2:], b[i+2:]) {
			return true
		}
		return false
	case 1:
		return slices.Equal(a[i+1:], b[i:])
	case -1:
		return slices.Equal(a[i:], b[i+1:])
	default:
		return false
	}
}

func damerauWithin2Runes(a, b []rune) bool {
	const maxEdits = 2
	const inf = maxEdits + 1
	m, n := len(a), len(b)

	var rows [3][maxTypoWordLen + 1]uint8
	for j := 0; j <= n; j++ {
		if j <= maxEdits {
			rows[1][j] = uint8(j)
		} else {
			rows[1][j] = inf
		}
	}

	prev2Idx, prev1Idx, currIdx := 0, 1, 2
	for i := 1; i <= m; i++ {
		prev2 := &rows[prev2Idx]
		prev1 := &rows[prev1Idx]
		curr := &rows[currIdx]

		if i <= maxEdits {
			curr[0] = uint8(i)
		} else {
			curr[0] = inf
		}
		lo := max(1, i-maxEdits)
		hi := min(n, i+maxEdits)
		if lo > 1 {
			curr[lo-1] = inf
		}
		if hi < n {
			curr[hi+1] = inf
		}

		rowMin := uint8(inf)
		for j := lo; j <= hi; j++ {
			cost := uint8(1)
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d := min(prev1[j]+1, min(curr[j-1]+1, prev1[j-1]+cost))
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d = min(d, prev2[j-2]+1)
			}
			curr[j] = d
			if d < rowMin {
				rowMin = d
			}
		}
		if rowMin > maxEdits {
			return false
		}
		prev2Idx, prev1Idx, currIdx = prev1Idx, currIdx, prev2Idx
	}
	return rows[prev1Idx][n] <= maxEdits
}

func entryHasCloseWord(e *sessionEntry, tok string) bool {
	return fieldHasCloseWord(e.titleLow, tok) ||
		fieldHasCloseWord(e.firstPromptLow, tok) ||
		fieldHasCloseWord(e.lastMessageLow, tok) ||
		fieldHasCloseWord(e.cwdLow, tok) ||
		fieldHasCloseWord(e.branchLow, tok) ||
		fieldHasCloseWord(e.profileLow, tok)
}

func fieldHasCloseWord(field, tok string) bool {
	if field == "" {
		return false
	}
	found := false
	if isASCII(tok) {
		m := len(tok)
		maxEdits := 1
		if m >= 9 {
			maxEdits = 2
		}
		minLen := m - maxEdits
		maxLen := min(maxTypoWordLen, m+maxEdits)
		forEachAlphaNumWord(field, func(w string) bool {
			if len(w) < minLen || len(w) > maxLen {
				if isASCII(w) {
					return true
				}
			} else if isASCII(w) {
				var close bool
				if maxEdits == 1 {
					close = damerauWithin1ASCII(tok, w)
				} else {
					close = damerauWithin2ASCII(tok, w)
				}
				if close {
					found = true
					return false
				}
				return true
			}
			if wordIsClose(tok, w) {
				found = true
				return false
			}
			return true
		})
		return found
	}
	forEachAlphaNumWord(field, func(w string) bool {
		if wordIsClose(tok, w) {
			found = true
			return false
		}
		return true
	})
	return found
}

// --- highlight mask -----------------------------------------------------

// highlightMask returns a slice of length len([]rune(text)) marking runes that
// belong to case-insensitive literal occurrences of any token in tokens.
func highlightMask(text string, tokens []string) []bool {
	runes := []rune(text)
	mask := make([]bool, len(runes))
	if len(runes) == 0 || len(tokens) == 0 {
		return mask
	}
	lowerRunes := make([]rune, len(runes))
	for i, r := range runes {
		lowerRunes[i] = unicode.ToLower(r)
	}
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		tokRunes := []rune(strings.ToLower(tok))
		tLen := len(tokRunes)
		if tLen == 0 || tLen > len(lowerRunes) {
			continue
		}
		for i := 0; i <= len(lowerRunes)-tLen; i++ {
			if slices.Equal(lowerRunes[i:i+tLen], tokRunes) {
				for j := i; j < i+tLen; j++ {
					mask[j] = true
				}
			}
		}
	}
	return mask
}

// --- text & boundary utilities ------------------------------------------

func isBoundaryRune(r rune) bool {
	switch r {
	case '/', '-', '_', ' ', '.', ':', '\t', '\n':
		return true
	default:
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func forEachAlphaNumWord(s string, fn func(word string) bool) {
	i := 0
	for i < len(s) {
		for i < len(s) {
			if b := s[i]; b < utf8.RuneSelf {
				if isASCIIAlphaNum(b) {
					break
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				break
			}
			i += sz
		}
		start := i
		for i < len(s) {
			if b := s[i]; b < utf8.RuneSelf {
				if !isASCIIAlphaNum(b) {
					break
				}
				i++
				continue
			}
			r, sz := utf8.DecodeRuneInString(s[i:])
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				break
			}
			i += sz
		}
		if i > start {
			if !fn(s[start:i]) {
				return
			}
		}
	}
}

func cleanSingleLine(s string) string {
	if s == "" {
		return ""
	}
	if isCleanSingleLine(s) {
		return s
	}
	cleaned := render.Clean(s)
	return strings.Join(strings.Fields(cleaned), " ")
}

func isCleanSingleLine(s string) bool {
	if s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	prevSpace := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b == 0x7f {
			return false
		}
		if b >= utf8.RuneSelf {
			// Fall back to full check if non-ASCII whitespace might appear.
			r, sz := utf8.DecodeRuneInString(s[i:])
			if unicode.IsSpace(r) {
				return false
			}
			prevSpace = false
			i += sz - 1
			continue
		}
		if b == ' ' {
			if prevSpace {
				return false
			}
			prevSpace = true
		} else {
			prevSpace = false
		}
	}
	return true
}

// cleanTranscriptSnippet normalizes an FTS5 snippet into a clean single line,
// stripping FTS5 '[...]' match delimiters without disturbing code indexing
// like "arr[0]".
func cleanTranscriptSnippet(s string) string {
	s = cleanSingleLine(s)
	if s == "" || !strings.ContainsRune(s, '[') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '[' {
			prevIdent := false
			if i > 0 {
				pr, _ := utf8.DecodeLastRuneInString(s[:i])
				prevIdent = unicode.IsLetter(pr) || unicode.IsDigit(pr) || pr == '_'
			}
			if !prevIdent {
				if closeRel := strings.IndexByte(s[i+1:], ']'); closeRel > 0 {
					end := i + 1 + closeRel
					b.WriteString(s[i+1 : end])
					i = end + 1
					continue
				}
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
