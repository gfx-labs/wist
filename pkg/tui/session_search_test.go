package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/gfx-labs/go-acp"
	"github.com/rivo/uniseg"
)

func makePreparedEntry(e sessionEntry) sessionEntry {
	e.prepare()
	return e
}

func TestSessionSearchRankingPriority(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// Full priority chain on query "session picker" (with "session" common across
	// background sessions so "picker" has much higher IDF):
	// exact title > multi-word phrase > high-IDF user prompt > assistant > cwd (recency) > typo fuzzy.
	chain := []sessionEntry{
		makePreparedEntry(sessionEntry{
			ID:        "exact-title",
			Title:     "session picker",
			Cwd:       "/work/a",
			UpdatedAt: now.Add(-10 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "phrase-title",
			Title:     "build fast session picker",
			Cwd:       "/work/a",
			UpdatedAt: now.Add(-9 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:          "user-prompt",
			Title:       "session work",
			FirstPrompt: "refactor the picker interactions",
			Cwd:         "/work/a",
			UpdatedAt:   now.Add(-8 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:          "assistant-reply",
			Title:       "session work",
			LastMessage: "fixed the picker rendering bug",
			Cwd:         "/work/a",
			UpdatedAt:   now.Add(-7 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "cwd-older",
			Title:     "session work",
			Cwd:       "/work/picker",
			UpdatedAt: now.Add(-6 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "cwd-newer",
			Title:     "session work",
			Cwd:       "/work/picker",
			UpdatedAt: now.Add(-1 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "typo-only",
			Title:     "session picekr",
			Cwd:       "/work/a",
			UpdatedAt: now,
		}),
	}
	for i := range 25 {
		chain = append(chain, makePreparedEntry(sessionEntry{
			ID:        acp.SessionId(fmt.Sprintf("noise-%02d", i)),
			Title:     fmt.Sprintf("generic session %d", i),
			Cwd:       "/work/noise",
			UpdatedAt: now.Add(-time.Duration(i) * time.Minute),
		}))
	}

	matches := rankSessions(chain, scopeAll, "/work/a", "session picker", nil, nil)
	got := make([]acp.SessionId, len(matches))
	for i, m := range matches {
		got[i] = chain[m.Index].ID
	}
	want := []acp.SessionId{
		"exact-title",
		"phrase-title",
		"user-prompt",
		"assistant-reply",
		"cwd-newer",
		"cwd-older",
		"typo-only",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("ranking order mismatch:\n got: %v\nwant: %v", got, want)
	}

	// Verify exact ID prefix (>=6 chars) ranks first.
	idEntries := []sessionEntry{
		makePreparedEntry(sessionEntry{
			ID:        "other-id-1",
			Title:     "mention deadbeef in title",
			UpdatedAt: now,
		}),
		makePreparedEntry(sessionEntry{
			ID:        "deadbeef12345678",
			Title:     "unrelated title",
			UpdatedAt: now.Add(-24 * time.Hour),
		}),
	}
	idMatches := rankSessions(idEntries, scopeAll, "", "deadbeef", nil, nil)
	if len(idMatches) != 2 || idEntries[idMatches[0].Index].ID != "deadbeef12345678" {
		t.Fatalf("expected ID prefix match first, got %+v", idMatches)
	}
	if !idMatches[0].Rank.exactField {
		t.Fatalf("expected exactField=true for >=6 char ID prefix")
	}

	// Verify 4+ word phrase compact & 80% sliding window matching outranks scattered words.
	phraseEntries := []sessionEntry{
		makePreparedEntry(sessionEntry{
			ID:          "scattered",
			Title:       "implement",
			FirstPrompt: "session",
			LastMessage: "search ranking engine",
			UpdatedAt:   now,
		}),
		makePreparedEntry(sessionEntry{
			ID:        "window",
			Title:     "implement fast session search ranking engine",
			UpdatedAt: now.Add(-2 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "compact",
			Title:     "implement session search ranking engine",
			UpdatedAt: now.Add(-3 * time.Hour),
		}),
	}
	pMatches := rankSessions(phraseEntries, scopeAll, "", "implement session search ranking engine", nil, nil)
	if len(pMatches) != 3 {
		t.Fatalf("expected 3 matches, got %d", len(pMatches))
	}
	if phraseEntries[pMatches[0].Index].ID != "compact" ||
		phraseEntries[pMatches[1].Index].ID != "window" ||
		phraseEntries[pMatches[2].Index].ID != "scattered" {
		t.Fatalf("unexpected 4+ word phrase order: %v, %v, %v",
			phraseEntries[pMatches[0].Index].ID,
			phraseEntries[pMatches[1].Index].ID,
			phraseEntries[pMatches[2].Index].ID)
	}
	if pMatches[1].Rank.phraseScore == 0 {
		t.Fatalf("expected sliding-window phraseScore > 0 for window entry")
	}
}

func TestSessionSearchMultiTokenAndTranscript(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	entries := []sessionEntry{
		makePreparedEntry(sessionEntry{
			ID:        "s-title",
			Title:     "OAuth token refresh flow",
			Cwd:       "/proj/api",
			UpdatedAt: now.Add(-3 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:          "s-prompt",
			Title:       "Auth debugging",
			FirstPrompt: "Refresh the expired OAuth token automatically",
			Cwd:         "/proj/api",
			UpdatedAt:   now.Add(-2 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:          "s-reply",
			Title:       "Auth debugging",
			FirstPrompt: "Check login",
			LastMessage: "Added OAuth token refresh retry loop",
			Cwd:         "/proj/api",
			UpdatedAt:   now.Add(-1 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "s-fts-user",
			Title:     "Misc refactor",
			Cwd:       "/proj/api",
			UpdatedAt: now.Add(-4 * time.Hour),
		}),
		makePreparedEntry(sessionEntry{
			ID:        "s-fts-agent",
			Title:     "Misc refactor",
			Cwd:       "/proj/api",
			UpdatedAt: now,
		}),
		makePreparedEntry(sessionEntry{
			ID:        "s-partial-only",
			Title:     "OAuth setup",
			Cwd:       "/proj/api",
			UpdatedAt: now,
		}),
		makePreparedEntry(sessionEntry{
			ID:        "s-archived",
			Title:     "OAuth refresh archived",
			Cwd:       "/proj/api",
			Archived:  true,
			UpdatedAt: now,
		}),
	}

	hits := map[acp.SessionId]transcriptHit{
		"s-fts-user": {
			Kind:    "user",
			Snippet: "…please fix [refresh] for [oauth] items[0]…",
			Rank:    0,
		},
		"s-fts-agent": {
			Kind:    "agent",
			Snippet: "…handled [oauth] [refresh] cleanly…",
			Rank:    1,
		},
	}

	// Reversed token order ("refresh oauth") must match all AND-complete sessions.
	matches := rankSessions(entries, scopeAll, "/proj/api", "refresh oauth", hits, nil)
	byID := make(map[acp.SessionId]sessionMatch, len(matches))
	order := make([]acp.SessionId, len(matches))
	for i, m := range matches {
		id := entries[m.Index].ID
		byID[id] = m
		order[i] = id
	}

	if _, ok := byID["s-partial-only"]; ok {
		t.Fatalf("partial single-token session should not match AND query")
	}
	if _, ok := byID["s-archived"]; ok {
		t.Fatalf("archived session should be excluded")
	}

	// Title match has no redundant snippet since displayTitle already contains both tokens.
	if m := byID["s-title"]; m.TranscriptOnly || m.Snippet != "" || m.SnippetLabel != "" {
		t.Fatalf("title match should have empty snippet and TranscriptOnly=false, got %+v", m)
	}
	// FirstPrompt match populates "prompt" snippet.
	if m := byID["s-prompt"]; m.TranscriptOnly || m.SnippetLabel != "prompt" || !strings.Contains(m.Snippet, "OAuth") {
		t.Fatalf("expected prompt snippet, got %+v", m)
	}
	// LastMessage match populates "reply" snippet.
	if m := byID["s-reply"]; m.TranscriptOnly || m.SnippetLabel != "reply" || !strings.Contains(m.Snippet, "retry loop") {
		t.Fatalf("expected reply snippet, got %+v", m)
	}
	// FTS5 transcript-only hits set TranscriptOnly=true, label="transcript", strip '[...]' markers while preserving 'items[0]'.
	if m := byID["s-fts-user"]; !m.TranscriptOnly || m.SnippetLabel != "transcript" || m.Snippet != "…please fix refresh for oauth items[0]…" {
		t.Fatalf("unexpected user transcript hit: %+v", m)
	}
	if m := byID["s-fts-agent"]; !m.TranscriptOnly || m.SnippetLabel != "transcript" {
		t.Fatalf("unexpected agent transcript hit: %+v", m)
	}

	// User FTS5 hit (weight 8) must outrank agent FTS5 hit (weight 4) even though agent hit is newer.
	userPos := slices.Index(order, "s-fts-user")
	agentPos := slices.Index(order, "s-fts-agent")
	if userPos < 0 || agentPos < 0 || userPos >= agentPos {
		t.Fatalf("expected user FTS5 hit before agent FTS5 hit; order=%v", order)
	}

	// Scope filtering: scopeActive & empty query recency sorting.
	scopeEntries := []sessionEntry{
		makePreparedEntry(sessionEntry{ID: "idle-new", Cwd: "/proj/api", UpdatedAt: now}),
		makePreparedEntry(sessionEntry{ID: "busy-old", Cwd: "/proj/other", Busy: true, UpdatedAt: now.Add(-2 * time.Hour)}),
		makePreparedEntry(sessionEntry{ID: "wait-mid", Cwd: "/proj/other", Waiting: 1, UpdatedAt: now.Add(-1 * time.Hour)}),
		makePreparedEntry(sessionEntry{ID: "view-cur", Cwd: "/proj/api", Viewers: 2, UpdatedAt: now.Add(-3 * time.Hour)}),
	}
	active := rankSessions(scopeEntries, scopeActive, "/proj/api", "", nil, nil)
	if len(active) != 3 ||
		scopeEntries[active[0].Index].ID != "wait-mid" ||
		scopeEntries[active[1].Index].ID != "busy-old" ||
		scopeEntries[active[2].Index].ID != "view-cur" {
		t.Fatalf("unexpected scopeActive recency results: %+v", active)
	}

	// Scope labels & displayTitle fallback chain.
	if scopeHere.label() != "here" || scopeAll.label() != "all" || scopeActive.label() != "active" {
		t.Fatalf("unexpected scope labels")
	}
	ePrompt := sessionEntry{ID: "1234567890abcdef", FirstPrompt: "  hello\n\tworld  "}
	if got := ePrompt.displayTitle(); got != "hello world" {
		t.Fatalf("displayTitle fallback to FirstPrompt = %q", got)
	}
	eID := sessionEntry{ID: "1234567890abcdef"}
	if got := eID.displayTitle(); got != "12345678" {
		t.Fatalf("displayTitle fallback to shortSessionID = %q", got)
	}
	if got := shortSessionID("short-id"); got != "short-id" {
		t.Fatalf("shortSessionID short = %q", got)
	}
}

func TestWordIsClose(t *testing.T) {
	cases := []struct {
		token string
		word  string
		want  bool
	}{
		// Adjacent transpositions (edit distance 1)
		{"sesison", "session", true},
		{"picekr", "picker", true},
		{"Sesison", "session", true},
		// Substitutions, insertions, deletions (len 4..8, max 1 edit)
		{"piker", "picker", true},
		{"pickerr", "picker", true},
		{"pocker", "picker", true},
		// Len 4..8 rejects 2 edits
		{"sesison", "sessions", false},
		{"abcd", "wxyz", false},
		{"pker", "picker", false},
		// Len 9+ allows up to 2 edits
		{"configrution", "configuration", true},
		{"confgurtion", "configuration", true},
		{"authentictaion", "authentication", true},
		// Len 9+ rejects 3 edits
		{"cnfgurtin", "configuration", false},
		// Short tokens (<4) and non-alphabetic tokens rejected
		{"cat", "cut", false},
		{"abc", "abd", false},
		{"v1.2", "v1.3", false},
		{"1234", "1235", false},
		{"foo_bar", "foo_baz", false},
		// Oversized word (>128) rejected
		{"aaaaaaaaaa", strings.Repeat("a", 129), false},
		// Unicode letters
		{"café", "cafè", true},
		{"résume", "résumé", true},
	}

	for _, tc := range cases {
		if got := wordIsClose(tc.token, tc.word); got != tc.want {
			t.Errorf("wordIsClose(%q, %q) = %v, want %v", tc.token, tc.word, got, tc.want)
		}
	}

	// Ensure prose-safe typo matching works end-to-end in rankSessions without subsequence noise.
	entries := []sessionEntry{
		makePreparedEntry(sessionEntry{ID: "real", Title: "Fast session picker"}),
		makePreparedEntry(sessionEntry{ID: "noise", Title: "some extra stuff in separate organized notes"}),
	}
	matches := rankSessions(entries, scopeAll, "", "sesison picekr", nil, nil)
	if len(matches) != 1 || entries[matches[0].Index].ID != "real" {
		t.Fatalf("expected only typo match 'real', got %+v", matches)
	}
	if matches[0].Rank.literal {
		t.Fatalf("expected literal=false for typo match")
	}
}

func TestSameProject(t *testing.T) {
	tmp := t.TempDir()
	fakeHome := filepath.Join(tmp, "home")
	t.Setenv("HOME", fakeHome)

	// 1. Standard repo + subdirectory + linked git worktree.
	repo := filepath.Join(fakeHome, "repo")
	repoSub := filepath.Join(repo, "pkg", "tui")
	wtDir := filepath.Join(fakeHome, "repo-wt")
	wtSub := filepath.Join(wtDir, "cmd")
	otherRepo := filepath.Join(fakeHome, "other-repo")
	siblingPrefix := filepath.Join(fakeHome, "repo2")

	for _, d := range []string{
		filepath.Join(repo, ".git", "worktrees", "repo-wt"),
		repoSub,
		wtSub,
		filepath.Join(otherRepo, ".git"),
		siblingPrefix,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Linked worktree .git file and commondir pointing back to repo/.git.
	wtGitDir := filepath.Join(repo, ".git", "worktrees", "repo-wt")
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Bare-repo + two sibling worktrees (relative gitdir & commondir).
	bareRoot := filepath.Join(fakeHome, "bare-project")
	bareGit := filepath.Join(bareRoot, ".bare")
	wtA := filepath.Join(bareRoot, "main")
	wtB := filepath.Join(bareRoot, "feat")
	for _, d := range []string{
		filepath.Join(bareGit, "worktrees", "main"),
		filepath.Join(bareGit, "worktrees", "feat"),
		wtA,
		wtB,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"main", "feat"} {
		wt := filepath.Join(bareRoot, name)
		if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../.bare/worktrees/"+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bareGit, "worktrees", name, "commondir"), []byte("../..\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cache := make(map[string]string)

	// Exact match (including trailing slash normalization).
	if !sameProject(repo+"/", repo, cache) {
		t.Errorf("expected exact match for cleaned paths")
	}
	// Empty paths never match.
	if sameProject("", repo, cache) || sameProject(repo, "", cache) {
		t.Errorf("expected empty paths to return false")
	}
	// Subdirectory match.
	if !sameProject(repo, repoSub, cache) {
		t.Errorf("expected subdir to match parent project")
	}
	// Prefix trap: repo2 is not inside repo.
	if sameProject(repo, siblingPrefix, cache) {
		t.Errorf("expected sibling prefix dir %q not to match %q", siblingPrefix, repo)
	}
	// $HOME non-wildcard guard: $HOME matches $HOME, NOT arbitrary projects inside $HOME.
	if !sameProject(fakeHome, fakeHome, cache) {
		t.Errorf("expected $HOME to match itself")
	}
	if sameProject(fakeHome, otherRepo, cache) {
		t.Errorf("expected $HOME not to act as wildcard for %q", otherRepo)
	}
	// Linked worktree matches main repo and vice versa (including nested subdirs).
	if !sameProject(repo, wtDir, cache) {
		t.Errorf("expected linked worktree %q to match main repo %q", wtDir, repo)
	}
	if !sameProject(wtSub, repoSub, cache) {
		t.Errorf("expected worktree subdir %q to match repo subdir %q", wtSub, repoSub)
	}
	// Bare-repo sibling worktrees match each other.
	if !sameProject(wtA, wtB, cache) {
		t.Errorf("expected sibling bare worktrees %q and %q to match", wtA, wtB)
	}
	// Distinct repos do not match.
	if sameProject(repo, otherRepo, cache) || sameProject(wtA, repo, cache) {
		t.Errorf("expected distinct git repos not to match")
	}
	// Verify memoization populated cache for visited directories.
	if cache[wtSub] != filepath.Join(repo, ".git") {
		t.Errorf("expected cache[%q] = %q, got %q", wtSub, filepath.Join(repo, ".git"), cache[wtSub])
	}
}

func TestCompactDir(t *testing.T) {
	t.Setenv("HOME", "/home/alice")

	cases := []struct {
		dir      string
		maxWidth int
		want     string
	}{
		{"/home/alice", 20, "~"},
		{"/home/alice/code/wist", 30, "~/code/wist"},
		// Ensure /home/alice2 does not become ~2.
		{"/home/alice2/code", 30, "/home/alice2/code"},
		// Keep trailing whole path components with "…/".
		{"/home/alice/Projects/repos/github.com/gfx-labs/wist/master", 16, "…/wist/master"},
		{"/home/alice/Projects/repos/github.com/gfx-labs/wist/master", 10, "…/master"},
		// Even one component too wide: truncate final segment cleanly.
		{"/home/alice/very-long-directory-name", 10, "…/very-lo…"},
		{"/home/alice/very-long-directory-name", 3, "ve…"},
		// Wide CJK runes stay within display width.
		{"/home/alice/プロジェクト/作業", 12, "…/作業"},
		{"", 10, ""},
		{"/home/alice/a", 0, ""},
	}

	for _, tc := range cases {
		got := compactDir(tc.dir, tc.maxWidth)
		if got != tc.want {
			t.Errorf("compactDir(%q, %d) = %q, want %q", tc.dir, tc.maxWidth, got, tc.want)
		}
		if tc.maxWidth > 0 && uniseg.StringWidth(got) > tc.maxWidth {
			t.Errorf("compactDir(%q, %d) width %d exceeds maxWidth", tc.dir, tc.maxWidth, uniseg.StringWidth(got))
		}
	}
}

func TestCompactAge(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		t    time.Time
		want string
	}{
		{time.Time{}, ""},
		{now.Add(10 * time.Second), "now"},
		{now.Add(-30 * time.Second), "now"},
		{now.Add(-5 * time.Minute), "5m"},
		{now.Add(-2 * time.Hour), "10:00"},
		{now.Add(-13 * time.Hour), "Mon"},
		{now.Add(-6 * 24 * time.Hour), "Wed"},
		{now.Add(-7 * 24 * time.Hour), "Dec 1"},
		{now.Add(-330 * 24 * time.Hour), "Jan 12"},
		{time.Date(2025, 11, 15, 0, 0, 0, 0, time.UTC), "2025-11-15"},
	}

	for _, tc := range cases {
		if got := compactAge(tc.t, now); got != tc.want {
			t.Errorf("compactAge(%v, now) = %q, want %q", tc.t, got, tc.want)
		}
	}
}

func TestFitFooterHelp(t *testing.T) {
	segs := []string{"↑↓ move", "enter resume", "tab scope", "esc close"}

	if got := fitFooterHelp(segs, 60); got != "↑↓ move · enter resume · tab scope · esc close" {
		t.Errorf("wide footer = %q", got)
	}
	if got := fitFooterHelp(segs, 25); got != "↑↓ move · enter resume" {
		t.Errorf("tight footer (25) = %q, want whole segments only", got)
	}
	if got := fitFooterHelp(segs, 10); got != "↑↓ move" {
		t.Errorf("tight footer (10) = %q", got)
	}
	if got := fitFooterHelp(segs, 4); got != "" {
		t.Errorf("too-narrow footer (4) = %q, want empty", got)
	}
}

func TestHighlightMask(t *testing.T) {
	// ASCII multi-token case-insensitive + multiple occurrences.
	text := "Session Picker for session"
	mask := highlightMask(text, []string{"SESSION", "pick"})
	runes := []rune(text)
	if len(mask) != len(runes) {
		t.Fatalf("mask len %d != rune len %d", len(mask), len(runes))
	}
	var highlighted strings.Builder
	for i, r := range runes {
		if mask[i] {
			highlighted.WriteRune(r)
		} else {
			highlighted.WriteByte('.')
		}
	}
	if got, want := highlighted.String(), "Session.Pick.......session"; got != want {
		t.Errorf("ASCII highlight = %q, want %q", got, want)
	}

	// UTF-8 multi-byte runes.
	utfText := "Café 日本語 résumé café"
	utfMask := highlightMask(utfText, []string{"café", "語"})
	utfRunes := []rune(utfText)
	if len(utfMask) != len(utfRunes) {
		t.Fatalf("utf mask len %d != rune len %d", len(utfMask), len(utfRunes))
	}
	for i, wantOn := range []bool{
		true, true, true, true, // Café
		false,              // ' '
		false, false, true, // 日本語
		false,                                    // ' '
		false, false, false, false, false, false, // résumé
		false,                  // ' '
		true, true, true, true, // café
	} {
		if utfMask[i] != wantOn {
			t.Errorf("utfMask[%d] (%q) = %v, want %v", i, utfRunes[i], utfMask[i], wantOn)
		}
	}

	// Empty inputs.
	if m := highlightMask("", []string{"a"}); len(m) != 0 {
		t.Errorf("expected empty mask for empty text, got %d", len(m))
	}
	if m := highlightMask("abc", nil); len(m) != 3 || m[0] || m[1] || m[2] {
		t.Errorf("expected all-false mask for nil tokens, got %v", m)
	}
}

func BenchmarkRankSessions1000(b *testing.B) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	dirs := []string{
		"/home/dev/repos/wist/master",
		"/home/dev/repos/wist/feature-picker",
		"/home/dev/repos/other/main",
		"/home/dev/repos/api/main",
	}
	branches := []string{"master", "feat/session-picker", "fix/auth-refresh", "main"}
	topics := []string{
		"Fix terminal scroll flickering on resize",
		"Implement fast session search and resume picker",
		"Refactor OAuth token refresh middleware",
		"Investigate SQLite FTS5 query latency",
		"Update Go 1.27 dependencies and CI workflow",
		"Add keyboard navigation to modal overlay",
		"Debug image rendering inside tmux panes",
		"Clean up daemon shutdown synchronization",
	}

	entries := make([]sessionEntry, 1000)
	for i := range entries {
		e := sessionEntry{
			ID:          acp.SessionId(fmt.Sprintf("sess-%06d-abcdef1234", i)),
			Title:       fmt.Sprintf("%s #%d", topics[i%len(topics)], i),
			Cwd:         dirs[i%len(dirs)],
			Branch:      branches[i%len(branches)],
			Profile:     "claude",
			FirstPrompt: fmt.Sprintf("Please help with %s in module %d", topics[(i+3)%len(topics)], i%17),
			LastMessage: fmt.Sprintf("Completed changes and verified unit tests for task %d", i),
			UpdatedAt:   now.Add(-time.Duration(i) * time.Minute),
		}
		e.prepare()
		entries[i] = e
	}

	gitCache := map[string]string{
		"/home/dev/repos/wist/master":         "/home/dev/repos/wist/.bare",
		"/home/dev/repos/wist/feature-picker": "/home/dev/repos/wist/.bare",
		"/home/dev/repos/other/main":          "/home/dev/repos/other/.git",
		"/home/dev/repos/api/main":            "/home/dev/repos/api/.git",
	}
	hits := map[acp.SessionId]transcriptHit{
		entries[42].ID:  {Kind: "user", Snippet: "…fast [session] [picker] ranking…", Rank: 0},
		entries[256].ID: {Kind: "agent", Snippet: "…updated [picker] [session] layout…", Rank: 1},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := rankSessions(entries, scopeHere, "/home/dev/repos/wist/master", "session picker", hits, gitCache)
		if len(res) == 0 {
			b.Fatal("expected non-empty matches")
		}
	}
}
