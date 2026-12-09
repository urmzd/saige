package catalog

import (
	"slices"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// claudeRate is a Claude model's list price in USD per million tokens: input,
// output, a cache hit and a five-minute cache write. The catalog has one
// cache write rate, so the one-hour write price has no place in it.
type claudeRate struct{ in, out, hit, write float64 }

// claudeRow is what one Claude model identifier must resolve to.
type claudeRow struct {
	model  string
	family string
	limit  int
	rate   claudeRate
	// efforts are the reasoning effort values the model takes, nil when it
	// takes none.
	efforts []string
}

// Rates and limits as Anthropic publishes them, read 2026-11-28. Prices: the
// model pricing table of the pricing page. Limits: GET /v1/models (max_tokens)
// for a model the API serves, and the "All models" table of the models
// overview for a retired one. Effort values: the capabilities GET /v1/models
// reports, which agree with the effort page's lists of who takes xhigh and
// max.
var (
	rateFable52  = claudeRate{8, 40, 0.2, 10}
	rateFable51  = claudeRate{10, 50, 0.25, 12.5}
	rateFable5   = claudeRate{10, 50, 1, 12.5}
	rateOpus55   = claudeRate{4, 20, 0.2, 5}
	rateOpus     = claudeRate{5, 25, 0.5, 6.25} // Opus 4.5 to 5
	rateOpus4    = claudeRate{15, 75, 1.5, 18.75}
	rateSonnet55 = claudeRate{2, 10, 0.1, 2.5}
	rateSonnet5  = claudeRate{2, 10, 0.2, 2.5}
	rateSonnet4  = claudeRate{3, 15, 0.3, 3.75} // Sonnet 4 to 4.6
	rateHaiku55  = claudeRate{0.1, 0.5, 0.01, 0.125}
	rateHaiku45  = claudeRate{1, 5, 0.1, 1.25}

	effortsAll = []string{"low", "medium", "high", "xhigh", "max"}
	// Claude Opus 4.6 and Sonnet 4.6 take max and not xhigh.
	effortsMax = []string{"low", "medium", "high", "max"}
)

func checkClaudeRows(t *testing.T, rows []claudeRow) {
	t.Helper()
	for _, tt := range rows {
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
		p := c.Pricing
		if got := (claudeRate{p.InputPerMTok, p.OutputPerMTok, p.CachedInputPerMTok, p.CacheWritePerMTok}); got != tt.rate {
			t.Errorf("%s: price (input, output, cache hit, cache write) = %v, want %v", tt.model, got, tt.rate)
		}
		if !slices.Equal(c.ReasoningEfforts, tt.efforts) {
			t.Errorf("%s: effort values = %v, want %v", tt.model, c.ReasoningEfforts, tt.efforts)
		}
		if tt.rate == (claudeRate{}) {
			continue
		}
		// Unpriced usage is costed at zero, and a budget settled from
		// costs then lets a run spend without counting.
		if p.Unpriced(types.TokenUsage{InputTokens: 1, OutputTokens: 1}) {
			t.Errorf("%s: unpriced", tt.model)
		}
		// The batch API halves every rate, a cache hit included.
		if p.BatchDiscount != 0.5 || p.BatchCachedInputPerMTok != tt.rate.hit/2 {
			t.Errorf("%s: batch discount %v with cache hits at %v, want 0.5 and %v", tt.model, p.BatchDiscount, p.BatchCachedInputPerMTok, tt.rate.hit/2)
		}
	}
}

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
// Claude Opus 4.5 takes an effort of low, medium or high, and its row
// declares none. The adapter sends an effort together with adaptive thinking,
// which Opus 4.5 does not take: it is the one model with an effort and manual
// thinking only. Declaring the values would turn the refusal a caller gets
// before any request into one from the API.
//
// Claude Sonnet 3.7 is on neither page, so its limit and its cache write price
// stay unknown.
func TestClaudeFourFamilyOutputLimits(t *testing.T) {
	checkClaudeRows(t, []claudeRow{
		{"claude-opus-4-5", "claude-opus-4-5", 64_000, rateOpus, nil},
		{"claude-opus-4-5-20251101", "claude-opus-4-5", 64_000, rateOpus, nil},
		{"claude-opus-4-1", "claude-opus-4", 32_000, rateOpus4, nil},
		{"claude-opus-4-1-20250805", "claude-opus-4", 32_000, rateOpus4, nil},
		{"claude-opus-4-0", "claude-opus-4", 32_000, rateOpus4, nil},
		{"claude-opus-4-20250514", "claude-opus-4", 32_000, rateOpus4, nil},

		// Rows of their own: a longer identifier does not fall into
		// claude-opus-4-5, nor the reverse.
		{"claude-opus-4-6", "claude-opus-4-6", 128_000, rateOpus, effortsMax},
		{"claude-opus-4-7", "claude-opus-4-7", 128_000, rateOpus, effortsAll},
		{"claude-opus-4-8", "claude-opus-4-8", 128_000, rateOpus, effortsAll},

		{"claude-sonnet-4-5", "claude-sonnet-4", 64_000, rateSonnet4, nil},
		{"claude-sonnet-4-5-20250929", "claude-sonnet-4", 64_000, rateSonnet4, nil},
		{"claude-sonnet-4-0", "claude-sonnet-4", 64_000, rateSonnet4, nil},
		{"claude-sonnet-4-20250514", "claude-sonnet-4", 64_000, rateSonnet4, nil},
		{"claude-sonnet-4-6", "claude-sonnet-4-6", 128_000, rateSonnet4, effortsMax},

		{"claude-haiku-4-5", "claude-haiku-4", 64_000, rateHaiku45, nil},
		{"claude-haiku-4-5-20251001", "claude-haiku-4", 64_000, rateHaiku45, nil},

		// Retired, and on no page: what the catalog held is kept.
		{"claude-3-7-sonnet-20250219", "claude-3-7-sonnet", 0, claudeRate{3, 15, 0.3, 0}, nil},
	})
}

// Every Claude 5 model the pricing page prices is priced here, each point
// release by its own row: a later release is cheaper than the one before it,
// and its cache hits are cheaper still.
//
// claude-haiku-5 is the one row left unpriced. No Claude Haiku 5 is on the
// pricing page, on the models overview or in the API's list of models, so
// there is no figure to give it. Claude Haiku 5.5 has a second rate card for
// a prompt over 100,000 tokens ($0.50 / $2.50), which a single rate cannot
// hold: the row declares the first.
func TestClaudeFiveFamilyRates(t *testing.T) {
	checkClaudeRows(t, []claudeRow{
		{"claude-fable-5-2", "claude-fable-5-2", 128_000, rateFable52, effortsAll},
		{"claude-mythos-5-2", "claude-mythos-5-2", 128_000, rateFable52, effortsAll},
		{"claude-fable-5-1", "claude-fable-5-1", 128_000, rateFable51, effortsAll},
		{"claude-mythos-5-1", "claude-mythos-5-1", 128_000, rateFable51, effortsAll},
		{"claude-fable-5", "claude-fable-5", 128_000, rateFable5, effortsAll},
		{"claude-mythos-5", "claude-mythos-5", 128_000, rateFable5, effortsAll},

		{"claude-opus-5-5", "claude-opus-5-5", 128_000, rateOpus55, effortsAll},
		{"claude-opus-5", "claude-opus-5", 128_000, rateOpus, effortsAll},

		{"claude-sonnet-5-5", "claude-sonnet-5-5", 128_000, rateSonnet55, effortsAll},
		{"claude-sonnet-5", "claude-sonnet-5", 128_000, rateSonnet5, effortsAll},

		{"claude-haiku-5-5", "claude-haiku-5-5", 128_000, rateHaiku55, effortsAll},
		{"claude-haiku-5", "claude-haiku-5", 128_000, claudeRate{}, effortsAll},
	})
}
