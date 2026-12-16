package triage

import "strings"

// Price is what a model costs, in US dollars per million tokens.
type Price struct {
	Input, Output, CacheRead, CacheWrite float64
}

// prices is the pricing table. The numbers come from Anthropic's published
// pricing as quoted in the Claude API docs (claude-api skill, shared/models.md
// and shared/prompt-caching.md): Claude Opus 5.5 is $4 per million input tokens
// and $20 per million output tokens, cache reads $0.20 (0.05x input) and cache
// writes at the 5-minute TTL 1.25x input ($5). The adapter uses the 5-minute TTL
// only. Opus 5 and Opus 4.8 ($5 / $25, the server-side fallback targets) use the
// 0.1x cache read and 1.25x write multipliers the docs give for models without a
// special rate; that is an assumption for those two, since the docs quote only
// the base prices. Update this table when pricing changes: nothing fetches it.
var prices = map[string]Price{
	"claude-opus-5-5": {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5},
	"claude-opus-5":   {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25},
	"claude-opus-4-8": {Input: 5, Output: 25, CacheRead: 0.50, CacheWrite: 6.25},
}

// unknownPrice is used for a model that is neither a stub nor in the table: the
// highest rates above, so cost is over- rather than under-reported.
var unknownPrice = prices["claude-opus-5"]

// PriceFor returns the price of a model and whether it is known. The stub models
// (names starting "stub") are free.
func PriceFor(model string) (Price, bool) {
	if strings.HasPrefix(model, "stub") {
		return Price{}, true
	}
	if p, ok := prices[model]; ok {
		return p, true
	}
	return unknownPrice, false
}

// CostUSD is what a call's usage cost on model, in US dollars. known is false
// when the model is not in the table and the highest known rates were used.
func CostUSD(model string, u Usage) (usd float64, known bool) {
	p, known := PriceFor(model)
	const perMillion = 1e6
	usd = (float64(u.InputTokens)*p.Input + float64(u.OutputTokens)*p.Output +
		float64(u.CacheReadTokens)*p.CacheRead + float64(u.CacheWriteTokens)*p.CacheWrite) / perMillion
	return usd, known
}
