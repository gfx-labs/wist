package daemon

import (
	"testing"

	acp "github.com/gfx-labs/go-acp"
)

// TestCoalesce checks replayed chunks merge per message and kind, other
// updates keep their order, and only the last usage update stays.
func TestCoalesce(t *testing.T) {
	text := func(s string) acp.ContentBlock { return acp.ContentBlock{Text: &acp.ContentBlockText{Text: s}} }
	thought := func(s string) acp.SessionUpdate {
		return acp.SessionUpdate{AgentThoughtChunk: &acp.SessionUpdateAgentThoughtChunk{Content: text(s)}}
	}
	msg := func(s string) acp.SessionUpdate {
		return acp.SessionUpdate{AgentMessageChunk: &acp.SessionUpdateAgentMessageChunk{Content: text(s)}}
	}
	usage := func(n int) acp.SessionUpdate { return acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Used: n}} }
	tool := acp.SessionUpdate{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "t", Title: "run"}}
	in := []acp.SessionUpdate{thought("a"), thought("b"), usage(1), msg("c"), msg("d"), tool, msg("e"), usage(2)}
	first := in[0].AgentThoughtChunk.Content.Text.Text

	out := coalesce(in)
	var got []string
	for _, u := range out {
		switch {
		case u.AgentThoughtChunk != nil:
			got = append(got, "thought:"+u.AgentThoughtChunk.Content.Text.Text)
		case u.AgentMessageChunk != nil:
			got = append(got, "msg:"+u.AgentMessageChunk.Content.Text.Text)
		case u.ToolCall != nil:
			got = append(got, "tool")
		case u.UsageUpdate != nil:
			got = append(got, "usage")
		}
	}
	want := []string{"thought:ab", "msg:cd", "tool", "msg:e", "usage"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	if out[len(out)-1].UsageUpdate.Used != 2 || in[0].AgentThoughtChunk.Content.Text.Text != first {
		t.Fatal("kept the wrong usage update or changed the stored updates")
	}
}

// TestCoalesceFoldsToolUpdates checks updates fold into their tool call in
// its original position, and an update without a tool call stays one event.
func TestCoalesceFoldsToolUpdates(t *testing.T) {
	str := func(s string) *string { return &s }
	done := acp.ToolCallStatusCompleted
	out := []acp.ToolCallContent{{Content: &acp.ToolCallContentContent{Content: acp.ContentBlock{Text: &acp.ContentBlockText{Text: "out"}}}}}
	in := []acp.SessionUpdate{
		{ToolCall: &acp.SessionUpdateToolCall{ToolCallId: "a", Title: "run"}},
		{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: "b", Title: str("orphan")}},
		{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: "a", Content: out}},
		{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: "b", Status: &done}},
		{ToolCallUpdate: &acp.SessionToolCallUpdate{ToolCallId: "a", Title: str("ran"), Status: &done}},
	}
	got := coalesce(in)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	a, b := got[0].ToolCall, got[1].ToolCallUpdate
	if a == nil || a.Title != "ran" || a.Status != done || len(a.Content) != 1 {
		t.Fatalf("folded tool call = %+v", a)
	}
	if b == nil || *b.Title != "orphan" || b.Status == nil || *b.Status != done {
		t.Fatalf("folded update = %+v", b)
	}
	if in[0].ToolCall.Title != "run" || in[1].ToolCallUpdate.Status != nil {
		t.Fatal("changed the stored updates")
	}
}
