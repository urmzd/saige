package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// ErrNotDead reports a position a consumer group holds no dead event at.
var ErrNotDead = errors.New("bus: no dead event at that position")

// Dead is an event a consumer group gave up on: its handler failed on it as
// many times as it may (WithTries), so the group recorded it here, committed
// past it and went on. It stays until it is handled again (Redeliver) or
// newer dead events push it out (MaxDead).
type Dead struct {
	// Group and Tenant name the consumer group and the tenant whose cursor
	// moved past the event.
	Group  string `json:"group"`
	Tenant string `json:"tenant"`
	// Pos is the event's position among its tenant's events.
	Pos uint64 `json:"pos"`
	// Event is the event as it was delivered.
	Event event.Envelope `json:"event"`
	// Err is the handler's last error, as text.
	Err string `json:"error"`
	// Tries is how many times the handler was called with the event.
	Tries int `json:"tries"`
	// At is when the event was last recorded dead.
	At time.Time `json:"at"`
}

// Lag is how far a consumer group is behind on one tenant: what it has not
// committed yet of what its subscription accepts.
type Lag struct {
	Group  string `json:"group"`
	Tenant string `json:"tenant"`
	// Cursor is the group's committed position, zero before its first
	// commit.
	Cursor uint64 `json:"cursor"`
	// Top is the tenant's newest position.
	Top uint64 `json:"top"`
	// Pending counts the retained events after Cursor that the subscription
	// accepts, at most MaxLagScan. Events the subscription does not accept
	// are not counted: a group that reads one type is not behind on the
	// others.
	Pending int `json:"pending"`
	// Oldest is when the oldest of them was published, zero when there is
	// none. Its age is how long the group has kept an event waiting.
	Oldest time.Time `json:"oldest,omitzero"`
	// Dead counts the dead events the group holds for the tenant.
	Dead int `json:"dead"`
}

// Limits on what a backend keeps and reads for its consumer groups.
const (
	// MaxDead is how many dead events a backend keeps for each group and
	// tenant. A newer one pushes the oldest out.
	MaxDead = 1000
	// MaxLagScan bounds the events one Lag call reads.
	MaxLagScan = 10_000
	// MaxDeadPage bounds the dead events one DeadEvents call returns.
	MaxDeadPage = 200
)

// Groups is what a backend reports and keeps about its consumer groups
// beyond their cursors and leases: how far each is behind, and the events
// each gave up on. Memory and Postgres implement it; bustest holds both to
// one contract.
//
// It changes no cursor and no lease, so any process may call it, whether or
// not it is a member of the group.
type Groups interface {
	// Lag reports how far group is behind on sub's tenant, counting only
	// the events sub accepts. A group that has never committed is behind
	// by everything retained, as a new member would start there.
	Lag(ctx context.Context, group string, sub Subscription) (Lag, error)

	// Bury records d as dead for its group and tenant, or updates the
	// record at its position. It moves no cursor: the member that buries
	// an event commits past it itself.
	Bury(ctx context.Context, d Dead) error

	// DeadEvents returns group's dead events on tenant, newest first, with
	// a position below before (zero for no bound), at most limit of them
	// and never more than MaxDeadPage.
	DeadEvents(ctx context.Context, group, tenant string, before uint64, limit int) ([]Dead, error)

	// Unbury removes the dead event at pos and returns it, or ErrNotDead.
	Unbury(ctx context.Context, group, tenant string, pos uint64) (Dead, error)
}

// deadPage clamps a page size to (0, MaxDeadPage].
func deadPage(limit int) int {
	if limit <= 0 || limit > MaxDeadPage {
		return MaxDeadPage
	}
	return limit
}

// checkDead validates a dead event before it is kept.
func checkDead(d Dead) error {
	switch {
	case d.Group == "" || d.Tenant == "":
		return fmt.Errorf("%w: a dead event names its group and tenant", ErrInvalid)
	case d.Pos == 0 || d.Pos > maxPos:
		return fmt.Errorf("%w: a dead event at position %d", ErrInvalid, d.Pos)
	}
	return nil
}

// header is what Subscription.Accepts reads of an event, built from what a
// backend keeps beside the body, so a lag scan decodes no body.
func header(tenant, typ, channel, run string, seq uint64) event.Envelope {
	return event.Envelope{Tenant: tenant, Type: typ, Channel: channel, Run: run, Seq: seq}
}
