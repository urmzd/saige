package catalog

import "testing"

// Every Claude 4 model identifier, dated or not, resolves to a row with its
// own output limit and list price. A caller sends the limit as a request's
// output cap, and a cap above what the model takes is refused, also behind a
// gateway that still serves a model Anthropic's own API has retired. Cost
// accounting multiplies by the price.
//
// The rows are family prefixes, matched by the longest one. A row is right
// only while every model it matches agrees, so a model that differs has a row
// of its own: claude-opus-4-5 (64,000 tokens, $5 / $25) beside the
// claude-opus-4 row, which is what Claude Opus 4 and 4.1 take (32,000 tokens,
// $15 / $75). Claude Sonnet 4 and 4.5 agree, and Claude Haiku 4.5 is the only
// Haiku 4, so those two rows stand for their families.
//
// Sources, read 2026-11-28. Limits of the three models the API still serves
// (claude-opus-4-5, claude-sonnet-4-5, claude-haiku-4-5): GET /v1/models,
// max_tokens. Limits of the retired ones, and every price: the "All models"
// table of Anthropic's models overview and the tables of its pricing page.
// Claude Sonnet 3.7 is on neither page, so its limit stays unknown.
func TestClaudeFourFamilyOutputLimits(t *testing.T) {
	type price struct{ in, out, cached, batchCached float64 }
	var (
		opus45   = price{5, 25, 0.5, 0.25}
		opus4    = price{15, 75, 1.5, 0.75}
		sonnet4  = price{3, 15, 0.3, 0.15}
		haiku45  = price{1, 5, 0.1, 0.05}
		unpriced = price{}
	)
	for _, tt := range []struct {
		model  string
		family string
		limit  int
		price  price
	}{
		{"claude-opus-4-5", "claude-opus-4-5", 64_000, opus45},
		{"claude-opus-4-5-20251101", "claude-opus-4-5", 64_000, opus45},
		{"claude-opus-4-1", "claude-opus-4", 32_000, opus4},
		{"claude-opus-4-1-20250805", "claude-opus-4", 32_000, opus4},
		{"claude-opus-4-0", "claude-opus-4", 32_000, opus4},
		{"claude-opus-4-20250514", "claude-opus-4", 32_000, opus4},

		{"claude-sonnet-4-5", "claude-sonnet-4", 64_000, sonnet4},
		{"claude-sonnet-4-5-20250929", "claude-sonnet-4", 64_000, sonnet4},
		{"claude-sonnet-4-0", "claude-sonnet-4", 64_000, sonnet4},
		{"claude-sonnet-4-20250514", "claude-sonnet-4", 64_000, sonnet4},

		{"claude-haiku-4-5", "claude-haiku-4", 64_000, haiku45},
		{"claude-haiku-4-5-20251001", "claude-haiku-4", 64_000, haiku45},

		// Rows of their own, which this test does not price: a longer
		// identifier does not fall into claude-opus-4-5, nor the reverse.
		{"claude-opus-4-6", "claude-opus-4-6", 128_000, unpriced},
		{"claude-opus-4-7", "claude-opus-4-7", 128_000, unpriced},
		{"claude-opus-4-8", "claude-opus-4-8", 128_000, unpriced},
		{"claude-sonnet-4-6", "claude-sonnet-4-6", 128_000, unpriced},

		// Retired, and on no page that states its limit.
		{"claude-3-7-sonnet-20250219", "claude-3-7-sonnet", 0, sonnet4},
	} {
		c, _ := Lookup("anthropic", tt.model)
		if c.Family != tt.family {
			t.Errorf("%s: resolves to the %s row, want %s", tt.model, c.Family, tt.family)
		}
		if c.MaxOutputTokens != tt.limit {
			t.Errorf("%s: max output tokens = %d, want %d", tt.model, c.MaxOutputTokens, tt.limit)
		}
		if c.ContextWindow == 0 {
			t.Errorf("%s: no context window", tt.model)
		}
		got := price{c.Pricing.InputPerMTok, c.Pricing.OutputPerMTok, c.Pricing.CachedInputPerMTok, c.Pricing.BatchCachedInputPerMTok}
		if got != tt.price {
			t.Errorf("%s: price (input, output, cached input, batch cached input) = %v, want %v", tt.model, got, tt.price)
		}
	}
}
