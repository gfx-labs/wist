package daemon

import (
	"strings"

	acp "github.com/gfx-labs/go-acp"
)

// coalesce shortens a replay without changing the transcript it builds.
// Agents stream text a few tokens per update, so a long session stores tens
// of thousands of chunks; consecutive text chunks of one message become one
// update, and only the last usage update is kept, since each replaces the
// one before. Tool call updates fold into their tool call (see foldTools).
func coalesce(us []acp.SessionUpdate) []acp.SessionUpdate {
	us = foldTools(us)
	lastUsage := -1
	for i, u := range us {
		if u.UsageUpdate != nil {
			lastUsage = i
		}
	}
	out := make([]acp.SessionUpdate, 0, len(us))
	var text strings.Builder
	flush := func() {
		if text.Len() == 0 {
			return
		}
		last := &out[len(out)-1]
		*chunkText(last) = text.String()
		text.Reset()
	}
	for i, u := range us {
		if u.UsageUpdate != nil && i != lastUsage {
			continue
		}
		if t := chunkText(&u); t != nil && len(out) > 0 && sameMessage(&out[len(out)-1], &u) {
			if text.Len() == 0 {
				text.WriteString(*chunkText(&out[len(out)-1]))
			}
			text.WriteString(*t)
			continue
		}
		flush()
		if t := chunkText(&u); t != nil {
			// Own a copy, since the merged text is written into it.
			u = copyChunk(u)
		}
		out = append(out, u)
	}
	flush()
	return out
}

// chunkText points at the text of a plain text message chunk, or is nil.
func chunkText(u *acp.SessionUpdate) *string {
	var c *acp.ContentBlock
	var meta map[string]any
	switch {
	case u.AgentMessageChunk != nil:
		c, meta = &u.AgentMessageChunk.Content, u.AgentMessageChunk.Meta
	case u.AgentThoughtChunk != nil:
		c, meta = &u.AgentThoughtChunk.Content, u.AgentThoughtChunk.Meta
	case u.UserMessageChunk != nil:
		c, meta = &u.UserMessageChunk.Content, u.UserMessageChunk.Meta
	}
	if c == nil || c.Text == nil || meta != nil || c.Text.Meta != nil || c.Text.Annotations != nil {
		return nil
	}
	return &c.Text.Text
}

// sameMessage reports whether b continues a's message: the same kind of
// text chunk with the same message id.
func sameMessage(a, b *acp.SessionUpdate) bool {
	if chunkText(a) == nil || chunkText(b) == nil {
		return false
	}
	id := func(m *acp.MessageId) string {
		if m == nil {
			return ""
		}
		return string(*m)
	}
	switch {
	case a.AgentMessageChunk != nil && b.AgentMessageChunk != nil:
		return id(a.AgentMessageChunk.MessageId) == id(b.AgentMessageChunk.MessageId)
	case a.AgentThoughtChunk != nil && b.AgentThoughtChunk != nil:
		return id(a.AgentThoughtChunk.MessageId) == id(b.AgentThoughtChunk.MessageId)
	case a.UserMessageChunk != nil && b.UserMessageChunk != nil:
		return id(a.UserMessageChunk.MessageId) == id(b.UserMessageChunk.MessageId)
	}
	return false
}

func copyChunk(u acp.SessionUpdate) acp.SessionUpdate {
	switch {
	case u.AgentMessageChunk != nil:
		c := *u.AgentMessageChunk
		t := *c.Content.Text
		c.Content.Text = &t
		u.AgentMessageChunk = &c
	case u.AgentThoughtChunk != nil:
		c := *u.AgentThoughtChunk
		t := *c.Content.Text
		c.Content.Text = &t
		u.AgentThoughtChunk = &c
	case u.UserMessageChunk != nil:
		c := *u.UserMessageChunk
		t := *c.Content.Text
		c.Content.Text = &t
		u.UserMessageChunk = &c
	}
	return u
}

// foldTools folds every update of a tool call into the first event for that
// call. Clients replace each field an update sets, so the folded event
// leaves the same final state, and agents that stream tool output resend the
// whole content with each update, which makes the unfolded history large.
func foldTools(us []acp.SessionUpdate) []acp.SessionUpdate {
	at := map[acp.ToolCallId]int{}
	out := make([]acp.SessionUpdate, 0, len(us))
	for _, u := range us {
		switch {
		case u.ToolCall != nil:
			if i, ok := at[u.ToolCall.ToolCallId]; ok {
				out[i] = u
				continue
			}
			at[u.ToolCall.ToolCallId] = len(out)
		case u.ToolCallUpdate != nil:
			t := u.ToolCallUpdate
			if i, ok := at[t.ToolCallId]; ok {
				out[i] = applyToolUpdate(out[i], t)
				continue
			}
			at[t.ToolCallId] = len(out)
			c := *t
			u.ToolCallUpdate = &c
		}
		out = append(out, u)
	}
	return out
}

// applyToolUpdate returns a copy of a tool call event with the fields set in
// t replaced. The stored events are not changed.
func applyToolUpdate(u acp.SessionUpdate, t *acp.SessionToolCallUpdate) acp.SessionUpdate {
	if c := u.ToolCall; c != nil {
		n := *c
		if t.Meta != nil {
			n.Meta = t.Meta
		}
		if t.Content != nil {
			n.Content = t.Content
		}
		if t.Kind != nil {
			n.Kind = *t.Kind
		}
		if t.Locations != nil {
			n.Locations = t.Locations
		}
		if t.Name != nil {
			n.Name = t.Name
		}
		if t.RawInput != nil {
			n.RawInput = t.RawInput
		}
		if t.RawOutput != nil {
			n.RawOutput = t.RawOutput
		}
		if t.Status != nil {
			n.Status = *t.Status
		}
		if t.Title != nil {
			n.Title = *t.Title
		}
		u.ToolCall = &n
		return u
	}
	n := *u.ToolCallUpdate
	if t.Meta != nil {
		n.Meta = t.Meta
	}
	if t.Content != nil {
		n.Content = t.Content
	}
	if t.Kind != nil {
		n.Kind = t.Kind
	}
	if t.Locations != nil {
		n.Locations = t.Locations
	}
	if t.Name != nil {
		n.Name = t.Name
	}
	if t.RawInput != nil {
		n.RawInput = t.RawInput
	}
	if t.RawOutput != nil {
		n.RawOutput = t.RawOutput
	}
	if t.Status != nil {
		n.Status = t.Status
	}
	if t.Title != nil {
		n.Title = t.Title
	}
	u.ToolCallUpdate = &n
	return u
}
