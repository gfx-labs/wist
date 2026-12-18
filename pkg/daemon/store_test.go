package daemon

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	acp "github.com/gfx-labs/go-acp"
)

func strPtr(s string) *string { return &s }

func textUpdate(user bool, text string) acp.SessionUpdate {
	blk := acp.ContentBlock{Text: &acp.ContentBlockText{Text: text}}
	if user {
		return acp.SessionUpdate{UserMessageChunk: &acp.SessionUpdateUserMessageChunk{Content: blk}}
	}
	return acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: blk}}
}

func updateText(u acp.SessionUpdate) string {
	switch {
	case u.UserMessageChunk != nil && u.UserMessageChunk.Content.Text != nil:
		return "user:" + u.UserMessageChunk.Content.Text.Text
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		return "agent:" + u.AgentMessageChunk.Content.Text.Text
	default:
		return ""
	}
}

func TestStoreRememberBatch(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Empty and nil slices are no-ops.
	if err := st.RememberBatch(ctx, nil, "prof-a"); err != nil {
		t.Fatalf("RememberBatch(nil): %v", err)
	}
	if err := st.RememberBatch(ctx, []acp.SessionInfo{}, "prof-a"); err != nil {
		t.Fatalf("RememberBatch(empty): %v", err)
	}

	t1 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 6, 1, 12, 0, 0, 123_456_789, time.UTC)
	tOlder := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)

	if err := st.RememberBatch(ctx, []acp.SessionInfo{
		{SessionId: "s1", Cwd: "/a", Title: strPtr("First"), UpdatedAt: strPtr(t1.Format(time.RFC3339))},
		{SessionId: "s2", Cwd: "/b", Title: strPtr("Second"), UpdatedAt: strPtr(t2.Format(time.RFC3339Nano))},
	}, "prof-a"); err != nil {
		t.Fatal(err)
	}
	indexedAt := time.Now().UnixMilli()
	if err := st.Index(ctx, "s1", "user", "keep my snippet"); err != nil {
		t.Fatal(err)
	}

	// Upsert with older timestamp & empty title for s1, newer timestamp & new title for s2.
	tNewer := time.Date(2026, 6, 2, 0, 0, 0, 500_000_000, time.UTC)
	if err := st.RememberBatch(ctx, []acp.SessionInfo{
		{SessionId: "s1", Cwd: "/a2", Title: strPtr(""), UpdatedAt: strPtr(tOlder.Format(time.RFC3339))},
		{SessionId: "s2", Cwd: "/b", Title: strPtr("Second Updated"), UpdatedAt: strPtr(tNewer.Format(time.RFC3339Nano))},
	}, "prof-a"); err != nil {
		t.Fatal(err)
	}

	s1, err := st.Session(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if s1.Title != "First" || s1.UpdatedAt < indexedAt || s1.Cwd != "/a2" || s1.Profile != "prof-a" {
		t.Fatalf("s1 = %+v; want title=First updatedAt>=%d cwd=/a2 profile=prof-a", s1, indexedAt)
	}
	if s1.FirstPrompt != "keep my snippet" || s1.LastMessage != "keep my snippet" || s1.MessageCount != 1 {
		t.Fatalf("RememberBatch clobbered snippets: %+v", s1)
	}

	s2, err := st.Session(ctx, "s2")
	if err != nil {
		t.Fatal(err)
	}
	if s2.Title != "Second Updated" || s2.UpdatedAt != tNewer.UnixMilli() {
		t.Fatalf("s2 = %+v; want title='Second Updated' updatedAt=%d", s2, tNewer.UnixMilli())
	}
}

// TestStoreActivityTime checks that only messages and turns move a
// session's activity time, not opening, renaming or replaying it.
func TestStoreActivityTime(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	then := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	if err := st.RememberBatch(ctx, []acp.SessionInfo{
		{SessionId: "s", Cwd: "/a", Title: strPtr("Old"), UpdatedAt: strPtr(then.Format(time.RFC3339))},
		{SessionId: "untimed", Cwd: "/a"},
	}, "p"); err != nil {
		t.Fatal(err)
	}
	at := func(id acp.SessionId) int64 {
		t.Helper()
		row, err := st.Session(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.UpdatedAt
	}
	if got := at("untimed"); got != 0 {
		t.Fatalf("untimed session at %d; want 0", got)
	}

	title := "Replayed"
	// In order: the final title is the last one written.
	for _, op := range []struct {
		name string
		run  func() error
	}{
		{"Place", func() error { return st.Place(ctx, "s", "/b", "p") }},
		{"SetTitle", func() error { return st.SetTitle(ctx, "s", "Renamed") }},
		{"Append", func() error {
			return st.Append(ctx, "s", acp.SessionUpdate{SessionInfoUpdate: &acp.SessionSessionInfoUpdate{Title: acp.PatchSet(title)}})
		}},
		{"Replace", func() error {
			return st.Replace(ctx, "s", []acp.SessionUpdate{{SessionInfoUpdate: &acp.SessionSessionInfoUpdate{Title: acp.PatchSet(title)}}},
				[]message{{kind: "user", text: "old prompt"}, {kind: "agent", text: "old answer"}})
		}},
		{"Remember untimed", func() error { return st.RememberBatch(ctx, []acp.SessionInfo{{SessionId: "s", Cwd: "/b"}}, "p") }},
	} {
		if err := op.run(); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if got := at("s"); got != then.UnixMilli() {
			t.Fatalf("%s moved activity time to %d; want %d", op.name, got, then.UnixMilli())
		}
	}
	row, _ := st.Session(ctx, "s")
	if row.Title != "Replayed" || row.Cwd != "/b" || row.LastMessage != "old answer" || row.LastKind != "agent" {
		t.Fatalf("after ops: %+v", row)
	}

	before := time.Now().UnixMilli()
	if err := st.Index(ctx, "s", "user", "new prompt"); err != nil {
		t.Fatal(err)
	}
	row, _ = st.Session(ctx, "s")
	if row.UpdatedAt < before || row.LastKind != "user" {
		t.Fatalf("after Index: %+v; want updatedAt>=%d lastKind=user", row, before)
	}
}

func TestStoreSessionSnippets(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	sid := acp.SessionId("s-snip")
	if err := st.Touch(ctx, sid, "/work", "default"); err != nil {
		t.Fatal(err)
	}

	// Agent message before any user message sets LastMessage and MessageCount, leaving FirstPrompt empty.
	if err := st.Index(ctx, sid, "agent", "welcome\n\t  aboard"); err != nil {
		t.Fatal(err)
	}
	// Whitespace-only text is ignored.
	if err := st.Index(ctx, sid, "user", "   \n\t  "); err != nil {
		t.Fatal(err)
	}
	// First real user prompt sets FirstPrompt (truncated cleanly to 240 runes).
	longPrompt := "  " + strings.Repeat("é", 250) + "  "
	if err := st.Index(ctx, sid, "user", longPrompt); err != nil {
		t.Fatal(err)
	}
	// Second user prompt must not overwrite FirstPrompt, but updates LastMessage and MessageCount.
	if err := st.Index(ctx, sid, "user", "follow   up\nquestion"); err != nil {
		t.Fatal(err)
	}
	if err := st.Index(ctx, sid, "agent", "final   answer"); err != nil {
		t.Fatal(err)
	}

	row, err := st.Session(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(row.FirstPrompt) != 240 || row.FirstPrompt != strings.Repeat("é", 240) {
		t.Fatalf("FirstPrompt = %q (runes=%d); want 240 'é'", row.FirstPrompt, utf8.RuneCountInString(row.FirstPrompt))
	}
	if row.LastMessage != "final answer" || row.MessageCount != 4 {
		t.Fatalf("after Index: %+v", row)
	}

	// Sessions() returns the same enriched columns.
	rows, err := st.Sessions(ctx)
	if err != nil || len(rows) != 1 || rows[0] != row {
		t.Fatalf("Sessions() = %+v, %v; want [%+v]", rows, err, row)
	}

	// Replace recomputes FirstPrompt, LastMessage, and MessageCount from non-empty messages.
	title := "Replayed"
	if err := st.Replace(ctx, sid, []acp.SessionUpdate{
		{SessionInfoUpdate: &acp.SessionSessionInfoUpdate{Title: acp.PatchSet(title)}},
	}, []message{
		{kind: "user", text: "   "},
		{kind: "agent", text: "intro"},
		{kind: "user", text: "first\n  replayed   prompt"},
		{kind: "user", text: "second prompt"},
		{kind: "agent", text: "done\there"},
	}); err != nil {
		t.Fatal(err)
	}
	row, err = st.Session(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if row.Title != "Replayed" || row.FirstPrompt != "first replayed prompt" || row.LastMessage != "done here" || row.MessageCount != 4 {
		t.Fatalf("after Replace: %+v", row)
	}

	// Reset clears snippet metadata and count.
	if err := st.Reset(ctx, sid); err != nil {
		t.Fatal(err)
	}
	row, err = st.Session(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if row.FirstPrompt != "" || row.LastMessage != "" || row.MessageCount != 0 {
		t.Fatalf("after Reset: %+v", row)
	}
}

func TestOpenStoreBackfillMigration(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// Build a legacy database lacking profile, first_prompt, last_message, and msg_count.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	legacySchema := `
CREATE TABLE sessions (
	id TEXT PRIMARY KEY,
	cwd TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);
CREATE TABLE events (
	session TEXT NOT NULL,
	seq INTEGER NOT NULL,
	body BLOB NOT NULL,
	PRIMARY KEY (session, seq)
);
CREATE TABLE profile_options (
	profile TEXT PRIMARY KEY,
	body BLOB NOT NULL
);
CREATE VIRTUAL TABLE messages USING fts5(session UNINDEXED, kind UNINDEXED, text);
INSERT INTO sessions (id, cwd, title, updated_at) VALUES
	('s-both', '/a', 'Both', 300),
	('s-agent', '/b', 'AgentOnly', 200),
	('s-empty', '/c', 'Empty', 100);
`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	for _, m := range []struct{ sid, kind, text string }{
		{"s-both", "agent", "system greeting"},
		{"s-both", "user", "fix   the\nlogin bug"},
		{"s-both", "user", "second prompt"},
		{"s-both", "agent", "all   fixed!"},
		{"s-agent", "agent", "only agent text"},
	} {
		if _, err := rawDB.Exec(`INSERT INTO messages (session, kind, text) VALUES (?, ?, ?)`, m.sid, m.kind, m.text); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore on legacy DB: %v", err)
	}

	both, err := st.Session(ctx, "s-both")
	if err != nil {
		t.Fatal(err)
	}
	if both.FirstPrompt != "fix the login bug" || both.LastMessage != "all fixed!" || both.LastKind != "agent" || both.MessageCount != 4 {
		t.Fatalf("s-both = %+v", both)
	}

	agentOnly, err := st.Session(ctx, "s-agent")
	if err != nil {
		t.Fatal(err)
	}
	if agentOnly.FirstPrompt != "" || agentOnly.LastMessage != "only agent text" || agentOnly.MessageCount != 1 {
		t.Fatalf("s-agent = %+v", agentOnly)
	}

	empty, err := st.Session(ctx, "s-empty")
	if err != nil {
		t.Fatal(err)
	}
	if empty.FirstPrompt != "" || empty.LastMessage != "" || empty.MessageCount != 0 {
		t.Fatalf("s-empty = %+v", empty)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopening is idempotent and preserves backfilled values.
	st2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = st2.Close() }()
	both2, err := st2.Session(ctx, "s-both")
	if err != nil || both2 != both {
		t.Fatalf("after reopen: %+v, %v; want %+v", both2, err, both)
	}
}

func TestStoreRecentEvents(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	// Unknown session returns empty slice and 0 total.
	ev, total, err := st.RecentEvents(ctx, "missing", 10)
	if err != nil || total != 0 || len(ev) != 0 {
		t.Fatalf("missing session: ev=%d total=%d err=%v", len(ev), total, err)
	}

	sid := acp.SessionId("s-events")
	for i := 1; i <= 5; i++ {
		if err := st.Append(ctx, sid, textUpdate(i%2 == 1, fmt.Sprintf("msg-%d", i))); err != nil {
			t.Fatal(err)
		}
	}

	// Request trailing 3 events; must arrive in chronological order (3, 4, 5).
	ev, total, err = st.RecentEvents(ctx, sid, 3)
	if err != nil {
		t.Fatal(err)
	}
	if total != 5 || len(ev) != 3 {
		t.Fatalf("len=%d total=%d; want len=3 total=5", len(ev), total)
	}
	want := []string{"user:msg-3", "agent:msg-4", "user:msg-5"}
	for i, w := range want {
		if got := updateText(ev[i]); got != w {
			t.Fatalf("event[%d] = %q; want %q", i, got, w)
		}
	}

	// Verify default (200) and cap (500) limits.
	big := acp.SessionId("s-big")
	updates := make([]acp.SessionUpdate, 505)
	for i := range updates {
		updates[i] = textUpdate(true, fmt.Sprintf("e-%d", i+1))
	}
	if err := st.Replace(ctx, big, updates, nil); err != nil {
		t.Fatal(err)
	}

	ev, total, err = st.RecentEvents(ctx, big, 0)
	if err != nil || total != 505 || len(ev) != 200 || updateText(ev[0]) != "user:e-306" || updateText(ev[199]) != "user:e-505" {
		t.Fatalf("default limit: len=%d total=%d first=%q last=%q err=%v", len(ev), total, updateText(ev[0]), updateText(ev[len(ev)-1]), err)
	}
	ev, total, err = st.RecentEvents(ctx, big, 999)
	if err != nil || total != 505 || len(ev) != 500 || updateText(ev[0]) != "user:e-6" || updateText(ev[499]) != "user:e-505" {
		t.Fatalf("capped limit: len=%d total=%d first=%q last=%q err=%v", len(ev), total, updateText(ev[0]), updateText(ev[len(ev)-1]), err)
	}
}

func TestStoreSearchPrefix(t *testing.T) {
	ctx := t.Context()
	st, err := OpenStore(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.Touch(ctx, "s1", "/proj", "default"); err != nil {
		t.Fatal(err)
	}
	if err := st.Index(ctx, "s1", "user", "debug authentication middleware and token-refresh"); err != nil {
		t.Fatal(err)
	}
	if err := st.Index(ctx, "s1", "agent", `checked "OR" branch with foo.bar and ---`); err != nil {
		t.Fatal(err)
	}

	// Partial word prefix search.
	hits, err := st.Search(ctx, "auth tok", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Session != "s1" || hits[0].Kind != "user" {
		t.Fatalf("prefix search 'auth tok': %+v", hits)
	}

	// FTS5 operator words and punctuation tokens must not cause FTS5 syntax errors.
	for _, q := range []string{"", "   ", "OR", "NOT", "foo.", `"OR"`, `"foo"`, `""`, `"""`, "---", "auth ---", "auth-mid", "foo*", "foo:bar", "a\x00b", "日本語"} {
		if _, err := st.Search(ctx, q, "", 10); err != nil {
			t.Fatalf("Search(%q) returned error: %v", q, err)
		}
	}

	// Quoted operator literal still matches stored message.
	hits, err = st.Search(ctx, "OR bran", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Kind != "agent" {
		t.Fatalf("operator literal search: %+v", hits)
	}
}
