package bustest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/bus"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// GroupRecords holds a backend to what it keeps about its consumer groups
// (bus.Groups) and to the retrying handler that relies on it (bus.Handle):
// lag counted only over what a group accepts, dead events kept per group
// and tenant, a handler that retries, records an event dead and goes on, and
// a dead event handled again. Run calls it.
func GroupRecords(t *testing.T, newBus Factory) {
	groupsOf := func(t *testing.T, b bus.Bus) bus.Groups {
		t.Helper()
		g, ok := b.(bus.Groups)
		if !ok {
			t.Fatalf("%T does not keep consumer group records (bus.Groups)", b)
		}
		return g
	}

	t.Run("LagCountsOnlyWhatTheGroupAccepts", func(t *testing.T) {
		b := newBus(t, Config{Retention: 64, Backlog: 64, Lease: time.Second})
		g := groupsOf(t, b)
		messages := bus.Subscription{Tenant: Tenant, Channels: []string{Channel}, Types: []string{event.TypeMessagePosted}}

		lag, err := g.Lag(t.Context(), "notes", messages)
		if err != nil {
			t.Fatal(err)
		}
		if lag.Pending != 0 || lag.Cursor != 0 || !lag.Oldest.IsZero() {
			t.Errorf("an empty bus's lag = %+v, want nothing pending", lag)
		}

		publish(t, b, message(Channel, "m1", "one"), text(Channel, "run_1", 1), message(Channel, "m2", "two"),
			text(Channel, "run_1", 2), message(Channel, "m3", "three"))
		s := consume(t, b, context.WithoutCancel(t.Context()), "notes", messages)
		first := recvGroup(t, s, 1)
		if err := s.Commit(t.Context(), first[0].Pos); err != nil {
			t.Fatal(err)
		}

		lag, err = g.Lag(t.Context(), "notes", messages)
		if err != nil {
			t.Fatal(err)
		}
		if lag.Pending != 2 {
			t.Errorf("Pending = %d, want the 2 messages after the cursor and none of the run events", lag.Pending)
		}
		if lag.Cursor != first[0].Pos {
			t.Errorf("Cursor = %d, want the committed %d", lag.Cursor, first[0].Pos)
		}
		if lag.Top < lag.Cursor+4 {
			t.Errorf("Top = %d, want the tenant's newest position, at least %d", lag.Top, lag.Cursor+4)
		}
		if lag.Oldest.IsZero() {
			t.Error("Oldest is zero, want when m2 was published")
		}
		if lag.Group != "notes" || lag.Tenant != Tenant {
			t.Errorf("lag names %s/%s, want notes/%s", lag.Group, lag.Tenant, Tenant)
		}

		other := messages
		other.Tenant = "globex"
		if lag, err := g.Lag(t.Context(), "notes", other); err != nil || lag.Pending != 0 || lag.Cursor != 0 {
			t.Errorf("another tenant's lag = %+v, %v, want nothing", lag, err)
		}
		if _, err := g.Lag(t.Context(), "", messages); !errors.Is(err, bus.ErrInvalid) {
			t.Errorf("Lag of no group = %v, want bus.ErrInvalid", err)
		}
	})

	t.Run("DeadEventsAreKeptPerGroupAndTenantNewestFirst", func(t *testing.T) {
		b := newBus(t, Config{Retention: 64, Backlog: 64})
		g := groupsOf(t, b)
		bury := func(group, tenant string, pos uint64, why string) {
			t.Helper()
			e := message(Channel, fmt.Sprintf("m%d", pos), "hello")
			e.Tenant = tenant
			if err := g.Bury(t.Context(), bus.Dead{Group: group, Tenant: tenant, Pos: pos, Event: e, Err: why, Tries: 5}); err != nil {
				t.Fatalf("Bury: %v", err)
			}
		}
		bury("notes", Tenant, 3, "first")
		bury("notes", Tenant, 7, "second")
		bury("notes", Tenant, 5, "third")
		bury("labels", Tenant, 4, "elsewhere")
		bury("notes", "globex", 9, "another tenant")
		// Burying the same position again updates it.
		bury("notes", Tenant, 5, "third, again")

		dead, err := g.DeadEvents(t.Context(), "notes", Tenant, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var got []uint64
		for _, d := range dead {
			got = append(got, d.Pos)
		}
		if !slices.Equal(got, []uint64{7, 5, 3}) {
			t.Fatalf("dead positions %v, want [7 5 3]", got)
		}
		if dead[1].Err != "third, again" || dead[1].Tries != 5 || dead[1].Event.ID != "m5" || dead[1].At.IsZero() {
			t.Errorf("dead event at 5 = %+v, want the newer record with its event", dead[1])
		}
		if page, _ := g.DeadEvents(t.Context(), "notes", Tenant, 7, 1); len(page) != 1 || page[0].Pos != 5 {
			t.Errorf("one page before 7 = %v, want the event at 5", page)
		}
		if lag, err := g.Lag(t.Context(), "notes", on(Channel)); err != nil || lag.Dead != 3 {
			t.Errorf("lag's dead count = %d, %v, want 3", lag.Dead, err)
		}

		d, err := g.Unbury(t.Context(), "notes", Tenant, 5)
		if err != nil || d.Pos != 5 {
			t.Fatalf("Unbury = %+v, %v", d, err)
		}
		if _, err := g.Unbury(t.Context(), "notes", Tenant, 5); !errors.Is(err, bus.ErrNotDead) {
			t.Errorf("a second Unbury = %v, want bus.ErrNotDead", err)
		}
		if dead, _ := g.DeadEvents(t.Context(), "labels", Tenant, 0, 10); len(dead) != 1 {
			t.Errorf("another group's dead events = %v, want its own one", dead)
		}
		if err := g.Bury(t.Context(), bus.Dead{Group: "notes", Tenant: Tenant}); !errors.Is(err, bus.ErrInvalid) {
			t.Errorf("Bury with no position = %v, want bus.ErrInvalid", err)
		}
	})

	t.Run("AHandlerRetriesThenRecordsTheEventDeadAndGoesOn", func(t *testing.T) {
		b := newBus(t, Config{Retention: 64, Backlog: 64, Lease: time.Second})
		g := groupsOf(t, b)
		sub := bus.Subscription{Tenant: Tenant, Channels: []string{Channel}, Types: []string{event.TypeMessagePosted}}
		publish(t, b, message(Channel, "ok-1", "fine"), message(Channel, "bad", "fails"), message(Channel, "ok-2", "fine"))

		var (
			mu       sync.Mutex
			calls    = map[string]int{}
			handled  []string
			failures []bus.Failure
		)
		done := make(chan struct{})
		ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
		defer cancel()
		stopped := make(chan error, 1)
		go func() {
			stopped <- bus.Handle(ctx, b, "notes", sub, func(_ context.Context, d bus.Delivery) error {
				mu.Lock()
				defer mu.Unlock()
				calls[d.Event.ID]++
				if d.Event.ID == "bad" {
					return errors.New("cannot handle it")
				}
				handled = append(handled, d.Event.ID)
				if d.Event.ID == "ok-2" {
					close(done)
				}
				return nil
			}, bus.WithTries(3), bus.WithBackoff(time.Millisecond, 4*time.Millisecond), bus.WithOnFailure(func(f bus.Failure) {
				mu.Lock()
				failures = append(failures, f)
				mu.Unlock()
			}))
		}()
		select {
		case <-done:
		case <-time.After(waitLong):
			t.Fatal("the handler never reached the event after the one that failed")
		}

		mu.Lock()
		if calls["bad"] != 3 {
			t.Errorf("the failing event was tried %d times, want 3", calls["bad"])
		}
		if !slices.Equal(handled, []string{"ok-1", "ok-2"}) {
			t.Errorf("handled %v, want [ok-1 ok-2] in order", handled)
		}
		if len(failures) != 3 || !failures[2].Dead || failures[0].Dead || failures[2].Try != 3 || failures[0].Group != "notes" {
			t.Errorf("failures reported %+v, want three, the last one dead", failures)
		}
		mu.Unlock()

		dead, err := g.DeadEvents(t.Context(), "notes", Tenant, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(dead) != 1 || dead[0].Event.ID != "bad" || dead[0].Tries != 3 || dead[0].Err != "cannot handle it" {
			t.Fatalf("dead events %+v, want the failing one with 3 tries", dead)
		}
		waitFor(t, func() bool {
			lag, err := g.Lag(t.Context(), "notes", sub)
			return err == nil && lag.Pending == 0
		}, "the group to commit past every event")

		cancel()
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("Handle returned %v after its context ended, want nil", err)
			}
		case <-time.After(waitLong):
			t.Fatal("Handle did not return after its context ended")
		}

		// Handled again, the dead event is no longer dead.
		var again []string
		redo := func(_ context.Context, d bus.Delivery) error {
			again = append(again, d.Event.ID)
			if len(again) == 1 {
				return errors.New("still failing")
			}
			return nil
		}
		if err := bus.Redeliver(t.Context(), g, "notes", Tenant, dead[0].Pos, redo); err == nil || err.Error() != "still failing" {
			t.Fatalf("a failed Redeliver = %v, want the handler's error", err)
		}
		if still, _ := g.DeadEvents(t.Context(), "notes", Tenant, 0, 10); len(still) != 1 || still[0].Tries != 4 || still[0].Err != "still failing" {
			t.Fatalf("after a failed Redeliver the dead event is %+v, want 4 tries and the new error", still)
		}
		if err := bus.Redeliver(t.Context(), g, "notes", Tenant, dead[0].Pos, redo); err != nil {
			t.Fatalf("Redeliver: %v", err)
		}
		if still, _ := g.DeadEvents(t.Context(), "notes", Tenant, 0, 10); len(still) != 0 {
			t.Errorf("after Redeliver the dead events are %+v, want none", still)
		}
		if err := bus.Redeliver(t.Context(), g, "notes", Tenant, dead[0].Pos, redo); !errors.Is(err, bus.ErrNotDead) {
			t.Errorf("Redeliver of an event no longer dead = %v, want bus.ErrNotDead", err)
		}
	})

	t.Run("AHandlerStartedAgainResumesAfterItsCursor", func(t *testing.T) {
		b := newBus(t, Config{Retention: 64, Backlog: 64, Lease: 300 * time.Millisecond})
		sub := bus.Subscription{Tenant: Tenant, Channels: []string{Channel}, Types: []string{event.TypeMessagePosted}}
		publish(t, b, message(Channel, "a", "1"), message(Channel, "b", "2"))
		run := func(want int) []string {
			t.Helper()
			var (
				mu  sync.Mutex
				got []string
			)
			ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				_ = bus.Handle(ctx, b, "notes", sub, func(_ context.Context, d bus.Delivery) error {
					mu.Lock()
					got = append(got, d.Event.ID)
					mu.Unlock()
					return nil
				})
			}()
			waitFor(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return len(got) >= want
			}, fmt.Sprintf("%d events handled", want))
			// What was handled was committed before the next event was read.
			waitFor(t, func() bool {
				lag, err := b.(bus.Groups).Lag(t.Context(), "notes", sub)
				return err == nil && lag.Pending == 0
			}, "the cursor to reach the last event handled")
			cancel()
			<-stopped
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(got)
		}
		if got := run(2); !slices.Equal(got, []string{"a", "b"}) {
			t.Fatalf("first run handled %v, want [a b]", got)
		}
		publish(t, b, message(Channel, "c", "3"))
		if got := run(1); !slices.Equal(got, []string{"c"}) {
			t.Fatalf("after a restart the handler got %v, want only [c]", got)
		}
	})

	t.Run("HandleNeedsAGroupAndATenant", func(t *testing.T) {
		b := newBus(t, Config{Retention: 64, Backlog: 64})
		none := func(context.Context, bus.Delivery) error { return nil }
		if err := bus.Handle(t.Context(), b, "", on(Channel), none); !errors.Is(err, bus.ErrInvalid) {
			t.Errorf("Handle with no group = %v, want bus.ErrInvalid", err)
		}
	})
}

// waitFor polls cond until it holds or the suite's patience runs out.
func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(waitLong)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
