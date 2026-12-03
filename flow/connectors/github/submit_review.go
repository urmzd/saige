package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/urmzd/saige/flow/address"
	"github.com/urmzd/saige/flow/connector"
)

// ErrNoReviews is SubmitReview on a connector that posts no native reviews:
// one built without Config.Review.
var ErrNoReviews = errors.New("github: this connector posts no native reviews")

// submittedPrefix opens the payload marker of a review SubmitReview posted.
// The review sink's own reviews carry humagen-review-payload instead, so a
// delivery tells the two apart.
const submittedPrefix = "<!-- humagen-review-submitted:"

// submittedReview reports whether body is a review SubmitReview posted.
func submittedReview(body string) bool {
	cut := strings.LastIndex(body, "\n\n"+submittedPrefix)
	return cut >= 0 && !strings.Contains(body[cut+2:], "\n") && strings.HasSuffix(body, " -->")
}

// submittedMarker binds a submitted review to its run and payload, as
// reviewPayloadMarker does for the sink's, without the run's answer text:
// the review is submitted while the run still works.
func submittedMarker(view View, review Review) string {
	view.Text = ""
	sum := strings.TrimSuffix(strings.TrimPrefix(reviewPayloadMarker(view, review), "<!-- humagen-review-payload:"), " -->")
	return submittedPrefix + sum + " -->"
}

// SubmitReview posts the native review a host's tool planned for a run, now
// rather than when the run's answer is delivered, and returns GitHub's id
// and address for it. target is the pull request with its pinned head
// (head_sha); view names the tenant, the run and the agent. plan builds the
// review from the pull request's changed files at that head.
//
// It is the review sink's path in every other respect: the same delivery
// marker, so ReviewMarker attributes it to its run; the same location
// checks; and only the host approves, an APPROVE posting only when
// Config.MayApprove says yes, under the sink's single-use grant, confirmed
// once posted. A no posts it as a comment.
//
// It is idempotent on the tenant, the run and the pinned commit: when this
// connector already posted a review for them, that review is returned and
// nothing is posted, so a retried or replayed call never posts twice. The
// run's delivery later finds the review and posts no other.
func (c *Connector) SubmitReview(ctx context.Context, target address.Address, view View, plan func(files []ContextFile) (Review, error)) (ReviewResult, error) {
	s, ok := c.reviewSurface()
	if !ok {
		return ReviewResult{}, ErrNoReviews
	}
	ref, err := c.ref(target)
	if err != nil {
		return ReviewResult{}, err
	}
	if target.Path[1] != "pull" {
		return ReviewResult{}, fmt.Errorf("%w: github: a review needs a pull request", connector.ErrUndeliverable)
	}
	pinned, _ := target.Param("head_sha")
	if !validSHA(pinned) {
		return ReviewResult{}, fmt.Errorf("%w: github: native review needs a pinned PR head", connector.ErrUndeliverable)
	}
	if view.Tenant == "" || view.RunID == "" {
		return ReviewResult{}, fmt.Errorf("github: a submitted review needs its tenant and run")
	}
	if c.cfg.DeliveryState != nil && view.Tenant != c.cfg.Tenant {
		return ReviewResult{}, fmt.Errorf("%w: review tenant does not match connector", connector.ErrUndeliverable)
	}
	marker := reviewMarker(view, pinned)
	row, found, err := s.postedReview(ctx, ref, pinned, marker)
	if err != nil {
		return ReviewResult{}, err
	}
	if found {
		if !submittedReview(row.Body) {
			return ReviewResult{}, fmt.Errorf("github: this run's review was already delivered with its answer")
		}
		// An approval whose response was lost was never confirmed. The set
		// of reviews the hook was shown is gone, so any outstanding change
		// request dismisses it.
		if row.State == reviewApproved && s.dismiss != nil {
			s.confirmApproval(ctx, ref, pinned, row.ID, nil, false)
		}
		return row.ReviewResult, nil
	}
	files, subject, err := s.readPinned(ctx, ref, pinned)
	if err != nil {
		return ReviewResult{}, err
	}
	review, err := plan(files)
	if err != nil {
		return ReviewResult{}, err
	}
	review, approve, seen, err := s.decide(ctx, ref, pinned, view, subject, files, review)
	if err != nil {
		return ReviewResult{}, err
	}
	review.Body += "\n\n" + marker + "\n\n" + submittedMarker(view, review)
	result, err := s.post(ctx, ref, review, approve, seen)
	if err != nil {
		return ReviewResult{}, err
	}
	// The review posted; telling the host where its findings landed is
	// best effort, as AfterDelivery is.
	if err := s.observeReview(ctx, target, ref, result.ID, review, view); err != nil {
		c.log().Warn("github: could not observe a submitted review", "pull_request", ref.String(), "review", result.ID, "error", err)
	}
	return result, nil
}

// reviewSurface is the review sink's surface, when the connector posts
// native reviews.
func (c *Connector) reviewSurface() (reviewSurface, bool) {
	if c.reviewsSink == nil {
		return reviewSurface{}, false
	}
	return c.reviews, true
}
