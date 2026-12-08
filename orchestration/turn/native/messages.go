package native

import (
	"encoding/json"
	"log/slog"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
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
// never published, and neither are media bytes. Tool execution deltas carry
// the same sanitized arguments as their legacy events. They are shown to
// people and never sent to a model, including nested agents' and streaming
// tools' output.
type messages struct {
	t      *Translator
	logger *slog.Logger
	send   func(event.Body) error
	asm    journal.Assembler
	// calls maps an open tool call part of the turn's own agent to its id,
	// by part index, for a part that ends without one.
	calls map[int]string
}

func newMessages(t *Translator, send func(event.Body) error, logger *slog.Logger) *messages {
	if logger == nil {
		logger = slog.Default()
	}
	return &messages{t: t, send: send, logger: logger, calls: map[int]string{}}
}

// delta publishes d and folds it into the turn's messages. Its translated
// legacy body supplies sanitized tool arguments and identifies text that has
// a legacy representation.
func (p *messages) delta(d saigetypes.Delta, translated event.Body) error {
	if out, ok := p.t.sanitize(d, translated); ok {
		// A delta the wire codec cannot write is left out, not the turn:
		// the stream is for people, and the messages still carry the turn.
		b, err := journal.EncodeDelta(out)
		if err != nil {
			p.logger.Warn("orchestration/turn/native: a delta was not published", "error", err)
		} else {
			if _, text := translated.(event.Text); text {
				// The turn already emitted the translated frame. A host
				// publishing only messages marks this as sole instead.
				b.TextProvenance = event.TextTwin
			}
			if err := p.send(b); err != nil {
				return err
			}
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
			p.asm.Args(id, p.t.requested(keyInScope("", id)).json)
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
		d := saigetypes.CitationDelta{
			Citation: saigetypes.Citation{
				Ordinal: c.Index + 1, Kind: saigetypes.CitationRetrieval,
				URI: c.Source.SourceURI, Title: c.Source.DocumentTitle, Quote: c.Text, Start: -1, End: -1,
			},
			Retrieval: &saigetypes.RetrievalSource{
				Label: c.Label, DocumentID: c.Source.DocumentUUID, SectionID: c.Source.SectionUUID,
				SectionHeading: c.Source.SectionHeading, SectionIndex: c.Source.SectionIndex,
			},
		}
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
func (t *Translator) sanitize(d saigetypes.Delta, translated event.Body) (saigetypes.Delta, bool) {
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
		// A streaming tool or nested agent can stream any amount at once.
		v.Text, v.Thinking = journal.Clip(v.Text), journal.Clip(v.Thinking)
		v.Refusal, v.Transcript = journal.Clip(v.Refusal), journal.Clip(v.Transcript)
		return v, true
	case saigetypes.PartEnd:
		v.Part = t.publishedPart(v.Part)
		return v, true
	case saigetypes.ToolExecStartDelta:
		v.Arguments = nil
		if c, ok := translated.(event.ToolCall); ok && c.Phase == event.PhaseExecuting {
			v.Arguments = publishedToolArguments(c.Arguments, c.ArgumentsBytes, false)
		}
		return v, true
	case saigetypes.HandoffDelta, saigetypes.TruncatedDelta:
		return v, true
	case saigetypes.CitationDelta:
		// Only the turn's retrieval publisher can set host coordinates.
		v.Retrieval = nil
		v.Citation.Quote = journal.Clip(v.Citation.Quote)
		return v, true
	case saigetypes.ToolExecEndDelta:
		// The result's text is published, bounded; its parts are not, and
		// neither are the quotes of its citations past the bound.
		v.Parts = nil
		v.Result, v.Error = journal.Clip(v.Result), journal.Clip(v.Error)
		v.Citations = clippedCitations(v.Citations)
		v.Arguments = nil
		if c, ok := translated.(event.ToolDone); ok {
			v.Arguments = publishedToolArguments(c.Arguments, c.ArgumentsBytes, c.ArgumentsFromExecution)
		}
		return v, true
	case saigetypes.ToolExecDelta:
		inner, ok := t.sanitize(v.Inner, translated)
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

func publishedToolArguments(args json.RawMessage, size int, fromExecution bool) *saigetypes.ToolExecArguments {
	if len(args) == 0 && size == 0 && !fromExecution {
		return nil
	}
	return &saigetypes.ToolExecArguments{JSON: args, Bytes: size, FromExecution: fromExecution}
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
		v.Text = journal.Clip(v.Text)
		return v
	case saigetypes.TextPart:
		v.Text = journal.Clip(v.Text)
		return v
	case saigetypes.RefusalPart:
		v.Text = journal.Clip(v.Text)
		return v
	case saigetypes.ServerToolResultPart:
		// The provider's own payload is kept only while it is small, and
		// the media the tool produced is published as metadata: its type,
		// size, digest and locators, never its bytes.
		v.Text = journal.Clip(v.Text)
		if len(v.Result) > event.MaxToolOutput {
			v.Result = nil
		}
		outputs := make([]saigetypes.Part, 0, len(v.Outputs))
		for _, o := range v.Outputs {
			outputs = append(outputs, withoutBytes(o))
		}
		v.Outputs = outputs
		return v
	case saigetypes.AudioOutPart, saigetypes.ImageOutPart, saigetypes.VideoOutPart:
		return nil
	default:
		return p
	}
}

// withoutBytes returns a media part with its source's bytes dropped and its
// metadata kept, and any other part bounded or as it is.
func withoutBytes(p saigetypes.Part) saigetypes.Part {
	p = saigetypes.ClonePart(p)
	switch v := p.(type) {
	case saigetypes.ImagePart:
		v.Source.Inline = nil
		return v
	case saigetypes.AudioPart:
		v.Source.Inline = nil
		return v
	case saigetypes.VideoPart:
		v.Source.Inline = nil
		return v
	case saigetypes.DocumentPart:
		v.Source.Inline = nil
		return v
	case saigetypes.FilePart:
		v.Source.Inline = nil
		return v
	case saigetypes.AudioOutPart:
		v.Source.Inline = nil
		return v
	case saigetypes.ImageOutPart:
		v.Source.Inline = nil
		return v
	case saigetypes.VideoOutPart:
		v.Source.Inline = nil
		return v
	case saigetypes.TextPart:
		v.Text = journal.Clip(v.Text)
		return v
	}
	return p
}

func clippedCitations(cs []saigetypes.Citation) []saigetypes.Citation {
	if len(cs) == 0 {
		return cs
	}
	out := make([]saigetypes.Citation, len(cs))
	for i, c := range cs {
		c.Quote = journal.Clip(c.Quote)
		out[i] = c
	}
	return out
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
