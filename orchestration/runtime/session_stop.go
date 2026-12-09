package runtime

import (
	"context"
	"encoding/json"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// sessionStop fails closed on a ledger read failure at the child admission
// boundary. An absent stop is meaningful only after that read succeeded.
func (r *Runtime) sessionStop(ctx context.Context, in Input) (*native.Stop, error) {
	if r.stops == nil {
		return nil, nil
	}
	stop, found, err := r.StopRequested(ctx, in.Trigger.Tenant, in.runID())
	if err != nil || !found {
		return nil, err
	}
	return &native.Stop{Reason: stop.Reason, By: stop.By}, nil
}

// stoppedSessionWait resolves every question of a parked batch as stopped
// when a stop is recorded on the run, before the batch starts anything, and
// returns what each resolution record then holds.
func (r *Runtime) stoppedSessionWait(ctx context.Context, in Input, qs []event.Question) ([]resolution, bool, error) {
	stop, err := r.sessionStop(ctx, in)
	if err != nil || stop == nil {
		return nil, false, err
	}
	body, _ := json.Marshal(event.StopRequest{RunID: in.runID(), Reason: stop.Reason, By: stop.By})
	if err := r.stopSessionChildren(context.WithoutCancel(ctx), in, body); err != nil {
		return nil, false, err
	}
	out := make([]resolution, len(qs))
	for i, q := range qs {
		res, err := r.resolve(ctx, in.runID(), resolution{QuestionID: q.ID, Stopped: stop})
		if err != nil {
			return nil, true, err
		}
		out[i] = res
	}
	return out, true, nil
}
