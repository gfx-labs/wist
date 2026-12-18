package agent

import acp "github.com/gfx-labs/go-acp"

// AddUsage adds the counts of a token_usage update to sum, which may be
// nil, and returns the sum. A count that no update reported stays nil.
func AddUsage(sum *acp.Usage, u acp.Usage) *acp.Usage {
	if sum == nil {
		sum = &acp.Usage{}
	}
	sum.TotalTokens += u.TotalTokens
	sum.InputTokens = addCount(sum.InputTokens, u.InputTokens)
	sum.OutputTokens = addCount(sum.OutputTokens, u.OutputTokens)
	sum.ThoughtTokens = addCount(sum.ThoughtTokens, u.ThoughtTokens)
	sum.CachedReadTokens = addCount(sum.CachedReadTokens, u.CachedReadTokens)
	sum.CachedWriteTokens = addCount(sum.CachedWriteTokens, u.CachedWriteTokens)
	return sum
}

func addCount(a, b *int) *int {
	switch {
	case b == nil:
		return a
	case a == nil:
		return new(*b)
	}
	return new(*a + *b)
}

// Count is n, or 0 when the agent did not report it.
func Count(n *int) int {
	if n == nil {
		return 0
	}
	return *n
}
