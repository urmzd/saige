package runtime

import (
	"context"
	"slices"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
	turnrt "github.com/urmzd/humagen-sdk/orchestration/turn"
)

// WithEvents sets which event types the runtime's runs publish: the legacy
// run types (turnrt.EventsLegacy, the default), saige's message model beside
// them (turnrt.EventsDual), or the message model alone
// (turnrt.EventsMessages). It is the one switch: the runtime publishes the
// lifecycle and the records accordingly, and hands the mode to every turn on
// its context (turnrt.EventsFrom), where the native runtime reads it.
//
// Under the message model each lifecycle event is also an internal status
// message, and each record (usage, compaction, repository guidance, an
// action) an internal system message, mapped by journal.Record. The ledger
// stays the authority on whether a run is over: a status message is published
// after the ledger step it reports, as the lifecycle event is.
func WithEvents(e turnrt.Events) Option {
	return func(r *Runtime) { r.events = e }
}

// publishedText is a turn's immediately preceding frame when it was legacy
// text and the bus accepted it.
type publishedText struct {
	seq  uint64
	body event.Text
}

// band returns the sequence band of an attempt, laid out for the runtime's
// events.
func (r *Runtime) band(attempt int) (band, error) {
	b, err := newBand(r.stride, attempt)
	if err != nil || r.events != turnrt.EventsDual {
		return b, err
	}
	return b.withStatus(), nil
}

// publishBody publishes one body a turn emitted: the body itself, unless it
// is a legacy type the deployment no longer publishes, and its record in the
// message model, when it is a record and the deployment publishes the message
// model. Each takes the next sequence of the band.
func (r *Runtime) publishBody(ctx context.Context, in Input, b *band, body event.Body, lastText *publishedText) error {
	previous := *lastText
	*lastText = publishedText{}
	if d, ok := body.(event.MessageDelta); ok {
		body = r.textProvenance(d, previous, b.next)
	}
	if r.events.Legacy() || !journal.Legacy(body.Type()) {
		seq := b.next
		if err := r.publishNext(ctx, in, b, body); err != nil {
			return err
		}
		if text, ok := body.(event.Text); ok && r.events.Messages() {
			*lastText = publishedText{seq: seq, body: text}
		}
	}
	if !r.events.Messages() {
		return nil
	}
	twin, ok, err := r.record(body)
	if err != nil || !ok {
		return err
	}
	return r.publishNext(ctx, in, b, twin)
}

// textProvenance resolves a turn's claim to have emitted paired frames using
// the actual publication mode and the frame this publisher accepted before it.
func (r *Runtime) textProvenance(d event.MessageDelta, previous publishedText, seq uint64) event.MessageDelta {
	twin := d.TextProvenance == event.TextTwin
	d.TextProvenance, d.LegacyTextSeq = "", 0
	if !twin || !r.events.Messages() {
		return d
	}
	delta, parent, err := journal.DecodeDelta(d)
	part, text := delta.(saigetypes.PartDelta)
	if err != nil || !text || part.Text == "" || part.Validate() != nil {
		return d
	}
	if !r.events.Legacy() {
		d.TextProvenance = event.TextSole
		return d
	}
	if previous.seq > 0 && previous.seq+1 == seq && slices.Equal(previous.body.Parent, parent) && journal.Clip(previous.body.Text) == part.Text {
		d.TextProvenance, d.LegacyTextSeq = event.TextTwin, previous.seq
	}
	return d
}

func (r *Runtime) publishNext(ctx context.Context, in Input, b *band, body event.Body) error {
	seq, err := b.delta()
	if err != nil {
		return err
	}
	return r.publish(ctx, in, seq, body)
}

// record returns the run.message.v1 body that records body, when body is a
// record (journal.Record).
func (r *Runtime) record(body event.Body) (event.Body, bool, error) {
	m, ok, err := journal.Record(body)
	if err != nil || !ok {
		return nil, false, err
	}
	b, err := journal.EncodeMessage(m, nil)
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// lifecycle publishes a lifecycle event at seq, the band's open or close, and
// its status message beside it: the sequence after open, or before close,
// under turnrt.EventsDual, and seq itself under turnrt.EventsMessages, where
// the legacy event is not published. Sequences only ever increase, so the one
// before close is published first.
func (r *Runtime) lifecycle(ctx context.Context, in Input, b band, seq uint64, body event.Body) error {
	if !r.events.Messages() {
		return r.publish(ctx, in, seq, body)
	}
	twin, ok, err := r.record(body)
	if err != nil {
		return err
	}
	if !ok || r.events == turnrt.EventsMessages {
		if !ok {
			twin = body
		}
		return r.publish(ctx, in, seq, twin)
	}
	if seq == b.open {
		if err := r.publish(ctx, in, seq, body); err != nil {
			return err
		}
		return r.publish(ctx, in, seq+1, twin)
	}
	if err := r.publish(ctx, in, seq-1, twin); err != nil {
		return err
	}
	return r.publish(ctx, in, seq, body)
}

// accepted returns the events that announce a run the ledger has taken: the
// legacy run.accepted.v1 at SeqAccepted, and, under the message model, its
// accepted status message, on the sequence after it under turnrt.EventsDual
// and in its place under turnrt.EventsMessages. The second is nil when there
// is none. Both come before the first attempt's band.
func (r *Runtime) accepted(in Input) (event.Envelope, *event.Envelope, error) {
	legacy := r.event(in, SeqAccepted, event.Accepted{})
	if !r.events.Messages() {
		return legacy, nil, nil
	}
	twin, _, err := r.record(event.Accepted{})
	if err != nil {
		return event.Envelope{}, nil, err
	}
	if r.events == turnrt.EventsMessages {
		return r.event(in, SeqAccepted, twin), nil, nil
	}
	status := r.event(in, SeqAccepted+1, twin)
	return legacy, &status, nil
}
