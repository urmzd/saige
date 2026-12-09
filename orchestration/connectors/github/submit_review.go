package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/urmzd/humagen-sdk/orchestration/address"
	"github.com/urmzd/humagen-sdk/orchestration/connector"
	"github.com/urmzd/humagen-sdk/orchestration/connectors/internal/httpjson"
)

// ErrNoReviews is SubmitReview on a connector that posts no native reviews:
// one built without Config.Review.
var ErrNoReviews = errors.New("github: this connector posts no native reviews")

// ErrHeadMoved is a review of a commit that is no longer the pull request's
// head: nothing is posted, and the host asks for a review of the new head.
var ErrHeadMoved = errors.New("github: the pull request's head moved off the reviewed commit")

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
// and address for it, the event it posted with, and any inline comment it
// had to move into the body. target is the pull request with its pinned
// head (head_sha); view names the tenant, the run and the agent. plan builds
// the review from the pull request's changed files at that head, read just
// before posting, so the host decides the event for the head it posts on. An
// error from plan posts nothing and is returned as it is.
//
// It is the review sink's path in every other respect: the same delivery
// marker, so ReviewMarker attributes it to its run; the same location
// checks; and only the host approves, an APPROVE posting only when
// Config.MayApprove says yes, under the sink's single-use grant, confirmed
// once posted. A no posts it as a comment, and the result says COMMENT.
//
// A head that moved off the pinned commit is refused with ErrHeadMoved and
// nothing is posted. When GitHub refuses the inline comments (422), the
// review is posted once more without them: each is listed in the body and
// returned in DroppedComments.
//
// Callers must claim the run's one review before calling: across processes
// the caller's claim, atomic in a store they share, is the only guard
// against two posts. Within one process SubmitReview is safe to call twice
// for one run and head: calls for the same tenant, run and head take turns,
// and a call that finds the review posted returns it and posts nothing.
// Each review carries the delivery marker of the tenant, the run and the
// head. A call that posts and then finds an earlier one, which another
// process posted while it worked, returns the earlier one and dismisses its
// own where GitHub allows; GitHub cannot dismiss a comment. The run's
// delivery finds a submitted review and posts no other.
func (c *Connector) SubmitReview(ctx context.Context, target address.Address, view View, plan func(files []ContextFile) (Review, error)) (ReviewResult, error) {
	s, ok := c.reviewSurface()
	if !ok {
		return ReviewResult{}, ErrNoReviews
	}
	ref, err := c.ref(target)
	if err != nil {
		return ReviewResult{}, err
	}
	if kind := target.Path[1]; kind != pullPath {
		return ReviewResult{}, fmt.Errorf("%w: github: a review needs a pull request, not %s", connector.ErrUndeliverable, kind)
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
	unlock := c.submits.lock(view.Tenant + "\x00" + view.RunID + "\x00" + strings.ToLower(pinned))
	defer unlock()
	if row, found, err := s.postedReview(ctx, ref, pinned, marker); err != nil {
		return ReviewResult{}, err
	} else if found {
		return s.submitted(ctx, ref, pinned, row)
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
	sealed := review
	sealed.Body += "\n\n" + marker + "\n\n" + submittedMarker(view, review)
	result, err := s.post(ctx, ref, sealed, approve, seen)
	var dropped []ReviewComment
	if commentsRefused(err) && len(review.Comments) > 0 {
		// GitHub would not anchor a comment the diff check let through.
		// The review posts once more with every inline comment in its body.
		dropped = slices.Clone(review.Comments)
		review.Body += droppedCommentsNote(dropped)
		review.Comments = nil
		sealed = review
		sealed.Body += "\n\n" + marker + "\n\n" + submittedMarker(view, review)
		result, err = s.post(ctx, ref, sealed, approve, seen)
	}
	if err != nil {
		return ReviewResult{}, err
	}
	result.Event, result.DroppedComments = sealed.Event, dropped
	// Another call for the same run and head may have posted while this one
	// worked: the earliest stands.
	if first, found, err := s.postedReview(ctx, ref, pinned, marker); err == nil && found && first.ID != result.ID {
		if first.ID < result.ID {
			s.withdraw(ctx, ref, result.ID, sealed.Event)
			return s.submitted(ctx, ref, pinned, first)
		}
	}
	// The review posted; telling the host where its findings landed is
	// best effort, as AfterDelivery is.
	if err := s.observeReview(ctx, target, ref, result.ID, sealed, view); err != nil {
		c.log().Warn("github: could not observe a submitted review", "pull_request", ref.String(), "review", result.ID, "error", err)
	}
	return result, nil
}

// submitted is a review SubmitReview posted before, as its result. An
// approval whose response was lost was never confirmed: the set of reviews
// the hook was shown is gone, so any outstanding change request dismisses it.
func (s reviewSurface) submitted(ctx context.Context, ref Ref, pinned string, row ReviewRecord) (ReviewResult, error) {
	if !submittedReview(row.Body) {
		return ReviewResult{}, fmt.Errorf("github: this run's review was already delivered with its answer")
	}
	if row.State == reviewApproved && s.dismiss != nil {
		s.confirmApproval(ctx, ref, pinned, row.ID, nil, false)
	}
	result := row.ReviewResult
	result.Event = eventOfState[row.State]
	return result, nil
}

// pullPath is a pull request's kind in a github address.
const pullPath = "pull"

// eventOfState is the event a review GitHub lists in a state was posted
// with; a dismissed one is DISMISSED.
var eventOfState = func() map[string]string {
	out := map[string]string{reviewDismissed: reviewDismissed}
	for _, event := range []string{commentEvent, changesEvent, approveEvent} {
		out[reviewState(event)] = event
	}
	return out
}()

// approveEvent, commentEvent and changesEvent are GitHub's events for an
// approval, a comment and a change request.
const (
	approveEvent = "APPROVE"
	commentEvent = "COMMENT"
	changesEvent = "REQUEST_CHANGES"
)

// withdraw dismisses a duplicate review this call posted, where GitHub
// allows: an approval or a change request. A comment cannot be dismissed; it
// stays, and is logged.
func (s reviewSurface) withdraw(ctx context.Context, ref Ref, id int64, event string) {
	log := s.c.log().With("connector", Name, "pull_request", ref.String(), "review", id)
	if s.dismiss == nil || event == commentEvent {
		log.Warn("github: a second review was posted for one run and head; the earlier one stands")
		return
	}
	if err := s.dismiss.DismissReview(context.WithoutCancel(ctx), ref, id, "A review of this run was already posted on this commit."); err != nil {
		log.Warn("github: could not dismiss a second review of one run and head", "error", err)
	}
}

// commentsRefused reports whether err is GitHub refusing a review's inline
// comments: 422 Unprocessable Entity.
func commentsRefused(err error) bool {
	var response *httpjson.Error
	return errors.As(err, &response) && response.Status == http.StatusUnprocessableEntity
}

// droppedCommentsNote lists inline comments GitHub would not anchor, under
// the review's body, each at its path and line.
func droppedCommentsNote(dropped []ReviewComment) string {
	var b strings.Builder
	b.WriteString("\n\n<details><summary>Comments GitHub would not place on the diff</summary>\n")
	for _, comment := range dropped {
		fmt.Fprintf(&b, "\n**`%s:%d`**\n\n%s\n", comment.Path, comment.Line, comment.Body)
	}
	b.WriteString("\n</details>")
	return b.String()
}

// reviewSurface is the review sink's surface, when the connector posts
// native reviews.
func (c *Connector) reviewSurface() (reviewSurface, bool) {
	if c.reviewsSink == nil {
		return reviewSurface{}, false
	}
	return c.reviews, true
}

// keyedLocks are mutexes by key, held while in use and dropped after, so
// calls for one key take turns and the set stays as small as the calls in
// flight.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	sync.Mutex
	users int
}

// lock takes key's mutex and returns its release.
func (k *keyedLocks) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyedLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyedLock{}
		k.locks[key] = l
	}
	l.users++
	k.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		k.mu.Lock()
		if l.users--; l.users == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}
