package native

import (
	"encoding/json"

	saigetypes "github.com/urmzd/saige/agent/types"
	"github.com/urmzd/saige/flow/event"
	"github.com/urmzd/saige/flow/journal"
)

// messages publishes a turn in saige's message model: each delta as a
// run.message.delta.v1, and the agent's messages, folded from those deltas by
// a journal.Assembler, as run.message.v1. It is used when the run publishes
// the message model (turn.EventsFrom); the run's records (usage, compaction,
// repository guidance) are published by the host from the legacy bodies the
// turn emits beside them (journal.Record).
//
// Deltas are published as people may see them, never as a model must: a tool
// call's arguments are those the translator publishes (redacted, and left out
// over event.MaxToolArguments), their fragments and a reasoning signature are
// never published, and neither are media bytes. Tool execution deltas are
// published, nested agents' and streaming tools' output included: they are
// shown to people and never sent to a model.
type messages struct {
	t    *Translator
	send func(event.Body) error
	asm  journal.Assembler
	// calls maps an open tool call part of the turn's own agent to its id,
	// by part index, for a part that ends without one.
	calls map[int]string
}

func newMessages(t *Translator, send func(event.Body) error) *messages {
	return &messages{t: t, send: send, calls: map[int]string{}}
}

// delta publishes d and folds it into the turn's messages. It is called after
// the translator has seen d, whose record of a call's arguments it reads.
func (p *messages) delta(d saigetypes.Delta) error {
	if out, ok := p.t.sanitize(d); ok {
		b, err := journal.EncodeDelta(out)
		if err != nil {
			return err
		}
		if err := p.send(b); err != nil {
			return err
		}
	}
	p.fold(d)
	return p.take()
}

// fold feeds a delta of the turn's own agent to the assembler. A nested
// agent's deltas (wrapped in ToolExecDelta) are not the turn's messages.
func (p *messages) fold(d saigetypes.Delta) {
	switch v := d.(type) {
	case saigetypes.PartStart:
		if v.Kind == saigetypes.KindToolCall {
			p.calls[v.Index] = v.ID
			p.asm.Call(v.ID, v.Name)
		}
	case saigetypes.PartDelta:
		p.asm.Text(v.Text)
		p.asm.Thinking(v.Thinking)
		p.asm.Refusal(v.Refusal)
	case saigetypes.PartEnd:
		id, open := p.calls[v.Index]
		delete(p.calls, v.Index)
		if c, ok := v.Part.(saigetypes.ToolCallPart); ok {
			id, open = c.ID, true
		}
		if open && id != "" {
			p.asm.Args(id, p.t.requested(callKey("", id)).json)
		}
	case saigetypes.ToolExecStartDelta:
		p.asm.Executing()
	case saigetypes.ToolExecEndDelta:
		p.asm.Result(v.ToolCallID, v.Result, v.Error)
	}
}

// citations publishes the turn's retrieved passages as citation deltas.
func (p *messages) citations(bodies []event.Body) error {
	for _, b := range bodies {
		c, ok := b.(event.Citation)
		if !ok {
			continue
		}
		d := saigetypes.CitationDelta{Citation: saigetypes.Citation{
			Ordinal: c.Index + 1, Kind: saigetypes.CitationRetrieval,
			URI: c.Source.SourceURI, Title: c.Source.DocumentTitle, Quote: c.Text, Start: -1, End: -1,
		}}
		out, err := journal.EncodeDelta(d)
		if err != nil {
			return err
		}
		if err := p.send(out); err != nil {
			return err
		}
	}
	return nil
}

// flush closes the turn's open messages and publishes them: before a record
// the host publishes, and when the turn ends.
func (p *messages) flush() error {
	p.asm.Flush()
	return p.take()
}

func (p *messages) take() error {
	for _, m := range p.asm.Take() {
		b, err := journal.EncodeMessage(m, nil)
		if err != nil {
			return err
		}
		if err := p.send(b); err != nil {
			return err
		}
	}
	return nil
}

// sanitize returns d as it may be published to people, and false for a delta
// that is not published at all: the run's lifecycle and accounting
// (ErrorDelta, DoneDelta, StoppedDelta, UsageDelta) are published as records
// by the host, and routing and conversion reports are the deployment's own.
//
//nolint:gocyclo // one case per delta kind
func (t *Translator) sanitize(d saigetypes.Delta) (saigetypes.Delta, bool) {
	switch v := d.(type) {
	case saigetypes.PartStart:
		return v, true
	case saigetypes.PartDelta:
		// Argument fragments cannot be redacted, a signature is for the
		// provider alone, and media bytes are not a journal's to keep.
		v.Args, v.Signature, v.Data = "", "", nil
		if v.Text == "" && v.Thinking == "" && v.Refusal == "" && v.Transcript == "" {
			return nil, false
		}
		return v, true
	case saigetypes.PartEnd:
		v.Part = t.publishedPart(v.Part)
		return v, true
	case saigetypes.ToolExecStartDelta, saigetypes.CitationDelta, saigetypes.HandoffDelta, saigetypes.TruncatedDelta:
		return v, true
	case saigetypes.ToolExecEndDelta:
		// The result's text is published, as the legacy tool.done body
		// publishes it; its media parts are not.
		v.Parts = nil
		return v, true
	case saigetypes.ToolExecDelta:
		inner, ok := t.sanitize(v.Inner)
		if !ok {
			return nil, false
		}
		v.Inner = inner
		return v, true
	case saigetypes.MarkerDelta:
		// The arguments are on the call's own events, redacted, and the
		// interrupt's payload is the call again.
		v.Arguments = nil
		if v.Interrupt != nil {
			in := *v.Interrupt
			in.Payload = nil
			v.Interrupt = &in
		}
		return v, true
	default:
		return nil, false
	}
}

// publishedPart returns a complete assistant part as it may be published: a
// tool call with the arguments the translator publishes, reasoning without
// its signature, and no media. Nil leaves the part to be read from the
// fragments, which is what a consumer does with a part it is not given.
func (t *Translator) publishedPart(p saigetypes.AssistantPart) saigetypes.AssistantPart {
	switch v := p.(type) {
	case saigetypes.ToolCallPart:
		args := v.Arguments
		v.Arguments = nil
		if v.ArgumentsError == "" {
			v.Arguments = decodeArgs(t.render(v.Name, args).json)
		}
		return v
	case saigetypes.ThinkingPart:
		v.Signature = ""
		return v
	case saigetypes.AudioOutPart, saigetypes.ImageOutPart, saigetypes.VideoOutPart:
		return nil
	default:
		return p
	}
}

// decodeArgs reads arguments the translator rendered back into a map: nil
// when they were left out.
func decodeArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}
