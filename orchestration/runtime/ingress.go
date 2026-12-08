package runtime

import (
	"context"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/durable"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
)

// WithIngressMessages adds a typed record of a new root run's request when
// WithEvents selects message publication. Enable it after consumers can read
// requests from the run journal.
func WithIngressMessages() Option {
	return func(r *Runtime) { r.ingressMessages = true }
}

func (r *Runtime) pinIngress(in *Input) {
	req, hasRequest := event.RequestOf(in.Trigger.Data)
	in.RecordIngress = r.ingressMessages && r.events.Messages() && in.Lineage.ParentRun == "" && in.Parent == nil &&
		hasRequest && (req.Text != "" || len(req.Attachments) > 0)
}

func (r *Runtime) ingressEventCount(in Input) int {
	if in.RecordIngress && r.events.Messages() {
		return 1
	}
	return 0
}

// publishIngress puts the request after acceptance and before the first
// attempt. SeqAccepted+1 is reserved for its dual-mode status.
func (r *Runtime) publishIngress(ctx context.Context, in Input) error {
	if r.ingressEventCount(in) == 0 {
		return nil
	}
	_, err := durable.Step(ctx, "journal.ingress.v1", func(ctx context.Context) (struct{}, error) {
		// The step may crash between appending the event and sealing its
		// record. The prior delta proves the bus already has it, since
		// publish writes the bus first. A bus without a journal deduplicates
		// its fixed sequence when the step is retried.
		prior, err := durable.PriorDeltas(ctx)
		if err != nil || len(prior) > 0 {
			return struct{}{}, err
		}
		// An outbox commits the primary acceptance before a run can start.
		// Its dual status can race the worker after enqueue. Put that status
		// on the bus before the request as well, using its original sequence.
		if _, status, err := r.accepted(in); err != nil {
			return struct{}{}, durable.NonRetryable(err)
		} else if status != nil {
			if err := r.bus.Publish(ctx, *status); err != nil {
				return struct{}{}, err
			}
		}
		req, _ := event.RequestOf(in.Trigger.Data)
		body, err := journal.EncodeMessage(ingressMessage(req), nil)
		if err != nil {
			return struct{}{}, durable.NonRetryable(err)
		}
		return struct{}{}, r.publish(ctx, in, SeqAccepted+2, body)
	})
	return err
}

// ingressMessage records what arrived on the surface. Host context and
// per-turn prompt additions only belong on the path that executes the turn.
func ingressMessage(req event.Request) types.UserMessage {
	parts := make([]types.UserPart, 0, len(req.Attachments)+1)
	if req.Text != "" {
		parts = append(parts, types.Text(req.Text))
	}
	for _, a := range req.Attachments {
		var source types.Source
		switch {
		case a.Validate() != nil:
			source.Unresolved = "invalid attachment reference"
		case a.Unread != "":
			source.Filename = a.Name
			source.Unresolved = "attachment could not be read"
		default:
			source = types.Source{
				Filename: a.Name, MediaType: types.MediaType(a.MediaType), Size: a.Size, Digest: a.Digest,
				Unresolved: "attachment content is not in the journal",
			}
		}
		parts = append(parts, types.File(source))
	}
	return types.UserMsg(parts...)
}
