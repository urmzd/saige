package runtime

import (
	"context"
	"fmt"

	"github.com/urmzd/humagen-sdk/durable"
)

// ActivityCommit is the durable activity that publishes a recorded turn's
// staged effects. Its input is part of the workflow's replay contract.
const ActivityCommit = "orchestration.turn.commit.v1"

// TurnActivity identifies one agent activity and the attempt that produced
// its outcome. Key spans retries of the activity. Attempt identifies which
// attempt's staged effects to read. A resumed turn has a new key.
type TurnActivity struct {
	Tenant  string `json:"tenant"`
	RunID   string `json:"run_id"`
	Key     string `json:"key"`
	Attempt int    `json:"attempt"`
}

// CommitActivity publishes staged effects for a recorded activity. A store
// must deduplicate writes by tenant and activity key. Worker loss after the
// callback succeeds can call it again with the same TurnActivity.
type CommitActivity func(context.Context, TurnActivity) error

// WithActivityCommit enables the host to stage effects during execution and
// publish them after its outcome is durably recorded. The callback runs before
// the runtime publishes the answer or an approval question. Failed and stopped
// activities leave their staged effects unpublished. Existing recorded
// outcomes that have no activity reference do not call it on replay.
func WithActivityCommit(commit CommitActivity) Option {
	return func(r *Runtime) { r.activityCommit = commit }
}

type turnActivityKey struct{}

// ActivityFrom returns the active turn's identity when staging is enabled.
// A host can stage changes under this identity during execution and look them
// up again from its commit callback. A nested caller must check the run ID
// before using an inherited activity identity.
func ActivityFrom(ctx context.Context) (TurnActivity, bool) {
	activity, ok := ctx.Value(turnActivityKey{}).(TurnActivity)
	return activity, ok
}

func (r *Runtime) activityContext(ctx context.Context, req Request) (context.Context, *TurnActivity) {
	if r.activityCommit == nil {
		return ctx, nil
	}
	key := durable.IdempotencyKey(ctx)
	if key == "" {
		return ctx, nil
	}
	a := TurnActivity{Tenant: req.Tenant, RunID: req.RunID, Key: key, Attempt: req.Attempt}
	return context.WithValue(ctx, turnActivityKey{}, a), &a
}

func (r *Runtime) publishActivity(ctx context.Context, activity TurnActivity) (struct{}, error) {
	if r.activityCommit == nil {
		return struct{}{}, fmt.Errorf("%w: activity commit handler is unavailable for %s", ErrInvalid, activity.Key)
	}
	return struct{}{}, r.activityCommit(ctx, activity)
}

func (r *Runtime) commitOutcome(ctx context.Context, out Outcome, err error) error {
	if err != nil || out.RecordedActivity == nil {
		return err
	}
	_, err = r.commit.Call(ctx, *out.RecordedActivity)
	return err
}
