package bus

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Handler handles one event a consumer group delivers. Delivery is at least
// once, so a handler must be idempotent: the same event handled twice does
// what handling it once did. An error asks for the event again.
type Handler func(ctx context.Context, d Delivery) error

// Defaults for Handle.
const (
	// DefaultTries is how many times Handle calls a handler with one event
	// before it records the event dead.
	DefaultTries = 5
	// DefaultFirstBackoff is the wait after a handler's first failure on
	// an event. Each later wait doubles it, up to DefaultMostBackoff.
	DefaultFirstBackoff = time.Second
	// DefaultMostBackoff is the longest wait between two tries.
	DefaultMostBackoff = 5 * time.Minute
)

// Failure is one failed try, as Handle reports it (WithOnFailure).
type Failure struct {
	Delivery
	Group string
	// Err is what the handler returned.
	Err error
	// Try counts the tries so far, from 1.
	Try int
	// Dead reports the last try: the event was recorded dead (Groups) and
	// the group moved past it.
	Dead bool
}

// HandleOption configures Handle.
type HandleOption func(*handleOptions)

type handleOptions struct {
	tries       int
	first, most time.Duration
	onFailure   func(Failure)
	wait        func(ctx context.Context, d time.Duration) error
}

// WithTries sets how many times a handler is called with one event before it
// is recorded dead (default DefaultTries). Values below 1 are ignored.
func WithTries(n int) HandleOption {
	return func(o *handleOptions) {
		if n > 0 {
			o.tries = n
		}
	}
}

// WithBackoff sets the wait after a first failure and the longest wait
// between tries (defaults DefaultFirstBackoff and DefaultMostBackoff).
// Non-positive values are ignored.
func WithBackoff(first, most time.Duration) HandleOption {
	return func(o *handleOptions) {
		if first > 0 {
			o.first = first
		}
		if most > 0 {
			o.most = most
		}
	}
}

// WithOnFailure is told of every failed try, the last one included. It runs
// on the handling goroutine and must not block.
func WithOnFailure(fn func(Failure)) HandleOption {
	return func(o *handleOptions) { o.onFailure = fn }
}

// backoff is the wait after try failures.
func (o handleOptions) backoff(try int) time.Duration {
	d := o.first
	for range try - 1 {
		if d >= o.most/2 {
			return o.most
		}
		d *= 2
	}
	return min(d, o.most)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Handle joins group for sub's tenant and calls fn with each event it
// delivers, in order, one at a time, until ctx ends. It commits each event
// once fn has handled it, so a member that takes over starts after it.
//
// When fn fails, Handle calls it again with the same event after a backoff
// that doubles from the first wait to the longest (WithBackoff), holding the
// group at that event meanwhile. After the last try (WithTries) it records
// the event dead (Groups.Bury), commits past it and goes on. A bus that does
// not keep dead events (one that is not Groups) is a configuration error.
//
// A member that loses its lease, or falls behind, joins the group again and
// resumes from the committed cursor, as at-least-once delivery has it. Handle
// returns nil once ctx ends, and an error only when it cannot join the group
// or cannot record a dead event.
func Handle(ctx context.Context, b Bus, group string, sub Subscription, fn Handler, opts ...HandleOption) error {
	o := handleOptions{tries: DefaultTries, first: DefaultFirstBackoff, most: DefaultMostBackoff, wait: sleep}
	for _, opt := range opts {
		opt(&o)
	}
	graves, ok := b.(Groups)
	if !ok {
		return fmt.Errorf("%w: %T keeps no dead events, so it cannot run a handler", ErrInvalid, b)
	}
	if err := validateGroup(group, sub); err != nil {
		return err
	}
	for {
		s, err := b.Consume(ctx, group, sub)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		err = handleTerm(ctx, graves, s, group, fn, o)
		_ = s.Close()
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, ErrLeaseLost), errors.Is(err, ErrSlowConsumer), errors.Is(err, ErrClosed):
			continue
		case err != nil:
			return err
		}
	}
}

// handleTerm handles what one membership of the group delivers, until it
// ends.
func handleTerm(ctx context.Context, graves Groups, s GroupStream, group string, fn Handler, o handleOptions) error {
	for {
		d, err := s.Recv(ctx)
		if err != nil {
			return err
		}
		var last Failure
		for try := 1; ; try++ {
			err := fn(ctx, d)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			last = Failure{Delivery: d, Group: group, Err: err, Try: try}
			if try >= o.tries {
				if berr := graves.Bury(ctx, Dead{Group: group, Tenant: d.Event.Tenant, Pos: d.Pos, Event: d.Event, Err: err.Error(), Tries: try}); berr != nil {
					if o.onFailure != nil {
						o.onFailure(last)
					}
					return fmt.Errorf("bus: %s could not record event %q dead: %w", group, d.Event.ID, berr)
				}
				break
			}
			if o.onFailure != nil {
				o.onFailure(last)
			}
			if err := o.wait(ctx, o.backoff(try)); err != nil {
				return err
			}
		}
		err = s.Commit(ctx, d.Pos)
		if last.Try == o.tries && o.onFailure != nil {
			last.Dead = err == nil
			o.onFailure(last)
		}
		if err != nil {
			return err
		}
	}
}

// Redeliver hands the dead event at pos to fn once more. When fn handles
// it, the event is no longer dead; when fn fails, it stays dead with the new
// error and one more try, and Redeliver returns fn's error. It needs no
// membership of the group: handlers are idempotent, so the event may be
// handled while the group goes on.
func Redeliver(ctx context.Context, graves Groups, group, tenant string, pos uint64, fn Handler) error {
	if pos == 0 || pos > maxPos {
		return ErrNotDead
	}
	page, err := graves.DeadEvents(ctx, group, tenant, pos+1, 1)
	if err != nil {
		return err
	}
	if len(page) == 0 || page[0].Pos != pos {
		return ErrNotDead
	}
	d := page[0]
	if herr := fn(ctx, Delivery{Event: d.Event, Pos: d.Pos}); herr != nil {
		d.Err, d.Tries, d.At = herr.Error(), d.Tries+1, time.Time{}
		if err := graves.Bury(ctx, d); err != nil {
			return errors.Join(herr, err)
		}
		return herr
	}
	if _, err := graves.Unbury(ctx, group, tenant, pos); err != nil && !errors.Is(err, ErrNotDead) {
		return err
	}
	return nil
}
