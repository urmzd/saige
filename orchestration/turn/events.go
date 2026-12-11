package turn

import "context"

// Events is which event types a run publishes: the run types orchestration has always
// published, humagen's message model (run.message.v1 and run.message.delta.v1),
// or both. It is one switch for a deployment, set on the host's runtime
// (runtime.WithEvents) and read by a turn from its context.
type Events int

const (
	// EventsLegacy publishes the run types orchestration has always published, and
	// nothing of the message model. It is the zero value: a deployment that
	// sets nothing publishes what it always did.
	EventsLegacy Events = iota
	// EventsDual publishes both: every legacy run type, and the message
	// model's messages and deltas beside them. A consumer moves to the
	// message model while the legacy types keep the old one working.
	EventsDual
	// EventsMessages publishes the message model alone: the run's
	// announcement is its accepted status message, in run.accepted.v1's
	// place. The control types are still published. A turn runtime that
	// emits only legacy bodies publishes no conversation under it.
	EventsMessages
)

// Legacy reports whether the legacy run types are published.
func (e Events) Legacy() bool { return e != EventsMessages }

// Messages reports whether the message model is published.
func (e Events) Messages() bool { return e == EventsDual || e == EventsMessages }

// String names the mode.
func (e Events) String() string {
	switch e {
	case EventsLegacy:
		return "legacy"
	case EventsDual:
		return "dual"
	case EventsMessages:
		return "messages"
	default:
		return "unknown"
	}
}

type eventsKey struct{}

// WithEvents returns a context on which a turn reads which event types its run
// publishes.
func WithEvents(ctx context.Context, e Events) context.Context {
	return context.WithValue(ctx, eventsKey{}, e)
}

// EventsFrom returns which event types the run of a turn under ctx publishes:
// EventsLegacy when the host said nothing.
func EventsFrom(ctx context.Context) Events {
	e, _ := ctx.Value(eventsKey{}).(Events)
	return e
}
