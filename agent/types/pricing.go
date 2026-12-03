package types

import (
	"fmt"
	"maps"
	"strings"
)

// Cost is an amount of money in micro-units of its currency: 1_000_000 Cost is
// one dollar when the currency is USD.
//
// Integer micro-units rather than float dollars because costs are accumulated
// across thousands of calls and compared against a hard limit. Float addition
// drifts, and a budget that stops at 99.9997% of the limit because of rounding
// is a budget that does not stop.
type Cost int64

// Micro is one micro-unit; Cent and Unit are the obvious multiples.
const (
	Micro Cost = 1
	Cent  Cost = 10_000
	Unit  Cost = 1_000_000
)

// USD converts a float amount to Cost, rounding to the nearest micro-unit.
// Use it for limits, which humans write as "5.00", not for accumulating usage.
func USD(amount float64) Cost {
	if amount >= 0 {
		return Cost(amount*1e6 + 0.5)
	}
	return Cost(amount*1e6 - 0.5)
}

// Float returns the cost as a fractional currency amount, for display only.
func (c Cost) Float() float64 { return float64(c) / 1e6 }

// String renders the cost with enough precision to be useful at small
// magnitudes, where per-call costs actually live.
func (c Cost) String() string {
	if c == 0 {
		return "0"
	}
	if c < Cent && c > -Cent {
		return fmt.Sprintf("%.6f", c.Float())
	}
	return fmt.Sprintf("%.4f", c.Float())
}

// Pricing is what one model charges. Rates are per million tokens, matching how
// every vendor publishes them, so a row can be copied from a pricing page
// without unit conversion.
//
// Prices change without notice and differ by region, tier, and contract, so
// AsOf and Source are not decoration: a budget enforced against a stale rate
// card silently under-counts. A zero Pricing means unpriced, and a Budget
// treats unpriced usage as a hard error rather than as free.
type Pricing struct {
	// Currency is an ISO code. Empty is treated as "USD".
	Currency string
	// InputPerMTok is the rate for uncached prompt tokens.
	InputPerMTok float64
	// OutputPerMTok is the rate for generated tokens. Reasoning tokens are
	// billed at this rate by every provider that bills them separately from
	// visible output.
	OutputPerMTok float64
	// CachedInputPerMTok is the discounted rate for a prompt-cache read. Zero
	// means "same as input", not "free".
	CachedInputPerMTok float64
	// CacheWritePerMTok is the premium rate for populating a prompt cache. Zero
	// means "same as input".
	CacheWritePerMTok float64
	// PerRequest is a flat charge per model request.
	PerRequest float64
	// BatchDiscount is the fraction taken off every token rate for a call
	// made through the vendor's batch API, such as 0.5 for half price. Zero
	// means no batch discount is declared, and Batch then bills at the
	// interactive rates, which over-counts rather than under-counts.
	BatchDiscount float64
	// BatchCachedInputPerMTok is the cache-read rate through the batch API.
	// Vendors differ on whether the batch discount stacks with a cache
	// discount, so a cache read is billed at CachedInputPerMTok unless this
	// is set.
	BatchCachedInputPerMTok float64
	// AsOf is the date these rates were recorded, e.g. "2026-07-24". Stale
	// rates are the most likely reason a budget disagrees with an invoice.
	AsOf string
	// Source names where the numbers came from.
	Source string
	// Free marks a model that genuinely costs nothing to call, such as one
	// running locally under ollama. Without it a local model is
	// indistinguishable from an unpriced remote one, and a budget cannot tell
	// "this is free" from "I do not know what this costs".
	Free bool
	// Modal prices the modalities the vendor bills apart from text, per
	// million tokens of that modality. Text is always billed at the rates
	// above. A non-text modality with usage but no rate here for that
	// direction is unpriced (see Unpriced), even when the text rates are
	// set: billing it at text rates would under-count, as audio usually
	// costs more.
	Modal map[Modality]ModalityRate `json:",omitempty"`
	// ServerToolFees are flat charges per reported use, on top of token
	// and request charges. An absent fee leaves that tool unpriced.
	ServerToolFees map[ServerToolKind]Fee `json:",omitempty"`
}

// Unpriced reports whether u cannot be costed at these rates: usage on an
// all-zero card, or usage of a non-text modality the card has no rate for
// in that direction, or server tool use the card does not price in its
// currency. A Budget treats an unpriced call as it treats an
// unpriced model (ErrUnpriced unless the policy allows it).
func (p Pricing) Unpriced(u TokenUsage) bool {
	for kind, uses := range u.ServerToolUses {
		if _, priced := p.serverToolFee(kind); uses > 0 && !priced {
			return true
		}
	}
	if p.Free {
		return false
	}
	if p.baseRatesUnset() {
		return u.Total() > 0
	}
	for m, n := range u.InputByModality {
		if n > 0 && m != ModalityText && p.Modal[m].InputPerMTok <= 0 {
			return true
		}
	}
	for m, n := range u.OutputByModality {
		if n > 0 && m != ModalityText && p.Modal[m].OutputPerMTok <= 0 {
			return true
		}
	}
	return false
}

func (p Pricing) serverToolFee(kind ServerToolKind) (Fee, bool) {
	fee, ok := p.ServerToolFees[kind]
	currency := fee.Currency
	if currency == "" {
		currency = DefaultCurrency
	}
	return fee, ok && currency == p.currency()
}

// IsZero reports whether any rate is set. An all-zero Pricing means the model
// is unpriced, which is different from being free.
func (p Pricing) IsZero() bool {
	return p.baseRatesUnset() && len(p.ServerToolFees) == 0
}

func (p Pricing) baseRatesUnset() bool {
	return !p.Free && p.InputPerMTok == 0 && p.OutputPerMTok == 0 &&
		p.CachedInputPerMTok == 0 && p.CacheWritePerMTok == 0 && p.PerRequest == 0
}

// DefaultCurrency is assumed when a Pricing leaves Currency unset, which is the
// common case: every vendor in the catalog publishes in it.
const DefaultCurrency = "USD"

func (p Pricing) currency() string {
	if p.Currency == "" {
		return DefaultCurrency
	}
	return p.Currency
}

// TokenUsage is the usage breakdown a cost is computed from. It is separate
// from UsageDelta because a delta is a streaming increment while this is a
// settled total, and to separate input cache tiers from generated tokens.
type TokenUsage struct {
	// InputTokens are uncached prompt tokens.
	InputTokens int
	// CachedInputTokens were served from a prompt cache.
	CachedInputTokens int
	// CacheWriteTokens were written into a prompt cache.
	CacheWriteTokens int
	// OutputTokens are generated tokens, reasoning included.
	OutputTokens int
	// Requests is the number of billable calls, for per-request charges.
	Requests int
	// InputByModality and OutputByModality break the prompt and output
	// tokens down by modality where the vendor reports it. They are
	// subsets of the counts above, not additions, and nil where nothing
	// was reported.
	InputByModality  map[Modality]int `json:",omitempty"`
	OutputByModality map[Modality]int `json:",omitempty"`
	// ServerToolUses counts provider-executed tool billing units, such as
	// individual search queries.
	ServerToolUses map[ServerToolKind]int `json:",omitempty"`
}

// Add accumulates another usage into this one.
func (u *TokenUsage) Add(other TokenUsage) {
	u.InputTokens += other.InputTokens
	u.CachedInputTokens += other.CachedInputTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.OutputTokens += other.OutputTokens
	u.Requests += other.Requests
	u.InputByModality = mergeUsageCounts(u.InputByModality, other.InputByModality, false)
	u.OutputByModality = mergeUsageCounts(u.OutputByModality, other.OutputByModality, false)
	u.ServerToolUses = mergeUsageCounts(u.ServerToolUses, other.ServerToolUses, false)
}

func (u TokenUsage) clone() TokenUsage {
	u.InputByModality = maps.Clone(u.InputByModality)
	u.OutputByModality = maps.Clone(u.OutputByModality)
	u.ServerToolUses = maps.Clone(u.ServerToolUses)
	return u
}

// Total returns every token counted, cached and uncached.
func (u TokenUsage) Total() int {
	return u.InputTokens + u.CachedInputTokens + u.CacheWriteTokens + u.OutputTokens
}

// UsageFromDelta converts normalized usage to billing tiers. A response-cache
// replay makes no new request. Provider prompt-cache hits remain billable.
func UsageFromDelta(d UsageDelta) TokenUsage {
	if d.CacheHit {
		return TokenUsage{}
	}
	cached := max(0, d.CachedPromptTokens)
	written := max(0, d.CacheWriteTokens)
	return TokenUsage{
		InputTokens:       max(0, d.PromptTokens-cached-written),
		CachedInputTokens: cached,
		CacheWriteTokens:  written,
		OutputTokens:      d.CompletionTokens,
		Requests:          max(1, d.Requests),
		InputByModality:   maps.Clone(d.PromptByModality),
		OutputByModality:  maps.Clone(d.CompletionByModality),
		ServerToolUses:    maps.Clone(d.ServerToolUses),
	}
}

// Cost computes what the usage costs at these rates. Rates left zero fall back
// to the input rate for the cache tiers, since "unset" there means "not
// discounted", never "free". Tokens of a modality with a Modal rate are
// billed at that rate instead of the text rate: input ones out of the
// uncached input, as vendors report the modality of fresh input. Tokens of
// a modality with no rate stay at the text rates, a lower bound, and make
// the usage Unpriced.
func (p Pricing) Cost(u TokenUsage) Cost {
	var toolCost Cost
	for kind, uses := range u.ServerToolUses {
		if fee, priced := p.serverToolFee(kind); uses > 0 && priced {
			toolCost += USD(float64(uses) * fee.PerUse)
		}
	}
	if p.Free {
		return toolCost
	}
	var modal float64
	for m, n := range u.InputByModality {
		if r := p.Modal[m].InputPerMTok; m != ModalityText && n > 0 && r > 0 {
			n = min(n, u.InputTokens)
			u.InputTokens -= n
			modal += perMTok(n, r)
		}
	}
	for m, n := range u.OutputByModality {
		if r := p.Modal[m].OutputPerMTok; m != ModalityText && n > 0 && r > 0 {
			n = min(n, u.OutputTokens)
			u.OutputTokens -= n
			modal += perMTok(n, r)
		}
	}
	cachedRate := p.CachedInputPerMTok
	if cachedRate == 0 {
		cachedRate = p.InputPerMTok
	}
	writeRate := p.CacheWritePerMTok
	if writeRate == 0 {
		writeRate = p.InputPerMTok
	}
	total := perMTok(u.InputTokens, p.InputPerMTok) +
		perMTok(u.CachedInputTokens, cachedRate) +
		perMTok(u.CacheWriteTokens, writeRate) +
		perMTok(u.OutputTokens, p.OutputPerMTok) +
		float64(u.Requests)*p.PerRequest + modal
	return USD(total) + toolCost
}

func perMTok(tokens int, ratePerM float64) float64 {
	return float64(tokens) / 1e6 * ratePerM
}

// Batch returns the rate card for calls made through the vendor's batch API:
// input, output and cache-write rates reduced by BatchDiscount, and cache
// reads at BatchCachedInputPerMTok when declared, else at the interactive
// cache-read rate. Per-request charges are kept, since no vendor discounts
// them. The batch fields are cleared on the result, so applying Batch twice
// does not discount twice. Without a declared discount the interactive rates
// are returned, which over-counts rather than under-counts.
func (p Pricing) Batch() Pricing {
	d := p.BatchDiscount
	cached := p.BatchCachedInputPerMTok
	p.BatchDiscount, p.BatchCachedInputPerMTok = 0, 0
	if d <= 0 || d >= 1 || p.Free {
		return p
	}
	if cached == 0 {
		cached = p.CachedInputPerMTok
		if cached == 0 {
			cached = p.InputPerMTok // an unset cache rate means the input rate
		}
	}
	f := 1 - d
	if p.CacheWritePerMTok == 0 {
		p.CacheWritePerMTok = p.InputPerMTok
	}
	p.InputPerMTok *= f
	p.OutputPerMTok *= f
	p.CacheWritePerMTok *= f
	p.CachedInputPerMTok = cached
	p.Modal = scaleModal(p.Modal, f)
	if p.Source != "" {
		p.Source += " (batch)"
	}
	return p
}

// Describe renders the rate card for a CLI listing.
func (p Pricing) Describe() string {
	if p.Free {
		return "free (local execution)"
	}
	if p.IsZero() {
		return "unpriced"
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("in %.2f/Mtok", p.InputPerMTok))
	parts = append(parts, fmt.Sprintf("out %.2f/Mtok", p.OutputPerMTok))
	if p.CachedInputPerMTok > 0 {
		parts = append(parts, fmt.Sprintf("cached-in %.2f/Mtok", p.CachedInputPerMTok))
	}
	if p.PerRequest > 0 {
		parts = append(parts, fmt.Sprintf("%.4f/request", p.PerRequest))
	}
	if p.BatchDiscount > 0 {
		parts = append(parts, fmt.Sprintf("batch -%.0f%%", p.BatchDiscount*100))
	}
	s := p.currency() + " " + strings.Join(parts, ", ")
	if p.AsOf != "" {
		s += " (as of " + p.AsOf + ")"
	}
	return s
}

// scaleModal returns modal rates multiplied by f, as a discounted tier
// bills every token rate.
func scaleModal(rates map[Modality]ModalityRate, f float64) map[Modality]ModalityRate {
	if rates == nil {
		return nil
	}
	out := make(map[Modality]ModalityRate, len(rates))
	for m, r := range rates {
		out[m] = ModalityRate{InputPerMTok: r.InputPerMTok * f, OutputPerMTok: r.OutputPerMTok * f}
	}
	return out
}
