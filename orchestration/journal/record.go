package journal

import (
	"encoding/json"
	"fmt"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// Record returns the internal message the message model holds for b, one of
// the run's records in its legacy form: a lifecycle event, a model call's or a
// child run's usage, a compaction, the repository guidance a turn was given,
// or an action a tool took. It reports false for every other body.
//
// It is the one mapping for these records. The runtime publishes what it
// returns in place of, or beside, the legacy body, and the legacy reader
// reads a stored legacy body through it, so the two agree.
//
// What a record carries that the run's other messages already hold is left
// out: a completed or stopped run's text is its assistant messages, and its
// usage is the sum of its usage messages.
func Record(b event.Body) (saigetypes.SystemMessage, bool, error) {
	part, ok, err := recordPart(b)
	if err != nil || !ok {
		return saigetypes.SystemMessage{}, ok, err
	}
	return saigetypes.InternalMsg(part), true, nil
}

// async reports whether a record is raised while tools run, and so is added
// without closing the messages a turn has open (see Assembler.Async).
func async(b event.Body) bool {
	switch b.(type) {
	case event.Action, event.UsageChild, event.ChildParked:
		return true
	}
	return false
}

//nolint:gocyclo // one case per legacy record type
func recordPart(b event.Body) (saigetypes.SystemPart, bool, error) {
	switch v := b.(type) {
	case event.Accepted:
		return saigetypes.StatusPart{Phase: saigetypes.RunAccepted, Attempt: v.Attempt}, true, nil
	case event.Started:
		return saigetypes.StatusPart{Phase: saigetypes.RunStarted, Attempt: v.Attempt}, true, nil
	case event.Resumed:
		answers := v.Answers
		if len(answers) == 0 && v.Answer != nil {
			answers = []event.Answer{*v.Answer}
		}
		raw, err := rawEach(answers)
		return saigetypes.StatusPart{Phase: saigetypes.RunResumed, Attempt: v.Attempt, Answers: raw}, err == nil, err
	case event.Parked:
		questions := v.Questions
		if len(questions) == 0 && v.Question != nil {
			questions = []event.Question{*v.Question}
		}
		raw, err := rawEach(questions)
		return saigetypes.StatusPart{Phase: saigetypes.RunParked, Attempt: v.Attempt, Reason: v.Reason, Questions: raw}, err == nil, err
	case event.ChildParked:
		raw, err := rawEach([]event.Question{v.Question})
		return saigetypes.StatusPart{Phase: saigetypes.RunParked, Run: v.RunID, Agent: v.Agent, Questions: raw}, err == nil, err
	case event.Completed:
		return saigetypes.StatusPart{Phase: saigetypes.RunCompleted, Attempt: v.Attempt,
			Forced: v.Forced, ForcedReason: v.ForcedReason}, true, nil
	case event.Failed:
		return saigetypes.StatusPart{Phase: saigetypes.RunFailed, Attempt: v.Attempt,
			Error: v.Error, Terminal: v.Terminal}, true, nil
	case event.Stopped:
		return saigetypes.StatusPart{Phase: saigetypes.RunStopped, Attempt: v.Attempt, Reason: v.Reason, By: v.By}, true, nil
	case event.UsageCall:
		return usageCall(v), true, nil
	case event.UsageChild:
		return usageChild(v), true, nil
	case event.Compaction:
		return saigetypes.CompactionPart{
			Strategy: v.Strategy, Trigger: saigetypes.CompactionTrigger(v.Trigger), By: v.By,
			TokensBefore: v.TokensBefore, TokensAfter: v.TokensAfter,
			SummarizedCount: v.Summarized, KeptCount: v.Kept,
		}, true, nil
	case event.ContextLoaded:
		return repositoryContext(v), true, nil
	case event.Action:
		return saigetypes.ActionPart{Name: v.Name, Target: v.Target, Summary: v.Summary, Address: v.Address,
			Detail: v.Data, Error: v.Error}, true, nil
	}
	return nil, false, nil
}

func usageCall(c event.UsageCall) saigetypes.UsagePart {
	p := saigetypes.UsagePart{
		AccountingID: c.AccountingID, CallID: c.SaigeAccountingID, Agent: c.Agent, Depth: c.Depth, Model: c.Model,
		Requests: c.Requests, PromptTokens: c.PromptTokens, CachedPromptTokens: c.CachedPromptTokens,
		CacheWriteTokens: c.CacheWriteTokens, CompletionTokens: c.CompletionTokens, CacheHit: c.ResponseCacheHit,
		ServerToolUses: toolUses(c.ServerToolUses),
		ContextWindow:  c.ContextWindow, FirstTokenMS: c.FirstTokenMS, DurationMS: c.DurationMS,
	}
	if c.Cost != nil {
		m := money(*c.Cost)
		p.Cost = &m
	}
	return p
}

func usageChild(c event.UsageChild) saigetypes.UsagePart {
	u := c.Usage
	p := saigetypes.UsagePart{
		AccountingID: c.AccountingID, Child: c.RunID, Agent: c.Agent, Depth: c.Depth,
		Calls: u.ModelCalls, Requests: u.Requests, PromptTokens: u.PromptTokens,
		CachedPromptTokens: u.CachedPromptTokens, CacheWriteTokens: u.CacheWriteTokens,
		CompletionTokens: u.CompletionTokens, ServerToolUses: toolUses(u.ServerToolUses), Unpriced: u.UnpricedCalls,
	}
	if u.Cost != nil {
		m := money(*u.Cost)
		p.Cost = &m
	}
	for _, o := range u.OtherCosts {
		p.OtherCosts = append(p.OtherCosts, money(o))
	}
	return p
}

func toolUses(uses map[string]int) map[saigetypes.ServerToolKind]int {
	if len(uses) == 0 {
		return nil
	}
	typed := make(map[saigetypes.ServerToolKind]int, len(uses))
	for name, count := range uses {
		typed[saigetypes.ServerToolKind(name)] = count
	}
	return typed
}

func money(c event.Cost) saigetypes.Money {
	return saigetypes.Money{Micros: c.Micros, Currency: c.Currency, AsOf: c.AsOf}
}

func repositoryContext(c event.ContextLoaded) saigetypes.RepositoryContextPart {
	p := saigetypes.RepositoryContextPart{Repository: c.Repository, Ref: c.Ref, Digest: c.Digest,
		Files: make([]saigetypes.RepositoryContext, 0, len(c.Files)), OfferedSkills: c.OfferedSkills}
	for _, f := range c.Files {
		p.Files = append(p.Files, saigetypes.RepositoryContext{Path: f.Path, Format: f.Format, Hash: f.Hash,
			Bytes: f.Bytes, Scope: f.Scope, Status: f.Status, Reason: f.Reason, Stripped: f.Stripped})
	}
	return p
}

// rawEach encodes each value as its own JSON document.
func rawEach[T any](vs []T) ([]json.RawMessage, error) {
	if len(vs) == 0 {
		return nil, nil
	}
	out := make([]json.RawMessage, 0, len(vs))
	for _, v := range vs {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("journal: encode %T: %w", v, err)
		}
		out = append(out, b)
	}
	return out, nil
}

// Questions reads the questions of a parked status as flow's questions.
func Questions(s saigetypes.StatusPart) ([]event.Question, error) {
	return decodeEach[event.Question](s.Questions)
}

// Answers reads the answers of a resumed status as flow's answers.
func Answers(s saigetypes.StatusPart) ([]event.Answer, error) {
	return decodeEach[event.Answer](s.Answers)
}

func decodeEach[T any](raw []json.RawMessage) ([]T, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]T, 0, len(raw))
	for _, r := range raw {
		var v T
		if err := json.Unmarshal(r, &v); err != nil {
			return nil, fmt.Errorf("journal: decode %T: %w", v, err)
		}
		out = append(out, v)
	}
	return out, nil
}
