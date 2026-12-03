package types

import (
	"errors"
	"testing"
)

func TestUsageSeparatesProviderAndResponseCaches(t *testing.T) {
	delta := UsageDelta{PromptTokens: 100, CompletionTokens: 20, CachedPromptTokens: 60, CacheWriteTokens: 10}
	usage := UsageFromDelta(delta)
	if usage.InputTokens != 30 || usage.CachedInputTokens != 60 || usage.CacheWriteTokens != 10 || usage.Total() != 120 || usage.Requests != 1 {
		t.Fatalf("wrong billing tiers: %+v", usage)
	}
	delta.CacheHit = true
	if usage = UsageFromDelta(delta); usage.Total() != 0 || usage.Requests != 0 {
		t.Fatal("response replay billed")
	}
}

func TestServerToolUsageSettlesBudgetAndSkipsCacheReplay(t *testing.T) {
	usage := UsageDelta{ServerToolUses: map[ServerToolKind]int{ServerToolWebSearch: 2}}
	pricing := Pricing{ServerToolFees: map[ServerToolKind]Fee{ServerToolWebSearch: {PerUse: 0.01}}}
	budget := NewBudget(BudgetPolicy{Limit: USD(0.015)})
	if _, err := budget.Reserve("search", pricing); err != nil {
		t.Fatal(err)
	}
	if err := budget.Settle("search", "search-model", pricing, UsageFromDelta(usage), false); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("settlement error = %v, want ErrBudgetExceeded", err)
	}
	if status := budget.Status(); status != BudgetStatusExceeded {
		t.Fatalf("status = %v, want budget exceeded status", status)
	}
	usage.CacheHit = true
	if _, err := budget.Record("search-model", pricing, UsageFromDelta(usage)); err != nil {
		t.Fatal(err)
	}
	if got := budget.Spent(); got != USD(0.02) {
		t.Errorf("spent = %v, want $0.02 from the original call", got)
	}
	usage.CacheHit = false
	pricing.ServerToolFees = nil
	pricing.InputPerMTok = 1
	if _, err := budget.Record("search-model", pricing, UsageFromDelta(usage)); !errors.Is(err, ErrUnpriced) {
		t.Errorf("missing search fee error = %v, want ErrUnpriced", err)
	}
}
