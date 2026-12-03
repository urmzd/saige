package github

import (
	"strings"
	"testing"

	"github.com/urmzd/saige/flow/address"
)

// A review a host's tool submits posts once, with its inline comments, and
// is returned again, not posted, when the same run submits on the same
// commit; the run's delivery afterwards posts nothing more.
func TestSubmitReviewPostsOnceAndDeliveryPostsNoOther(t *testing.T) {
	a := newApprovalCase(t)
	planned := 0
	plan := func(files []ContextFile) (Review, error) {
		planned++
		if len(files) != 1 {
			t.Fatalf("plan got %d files, want the pull request's one", len(files))
		}
		return Review{CommitID: a.sha, Event: "REQUEST_CHANGES", Body: "One problem", Comments: []ReviewComment{{FindingID: "f1", Path: "a.go", Line: 1, Body: "Check input"}}}, nil
	}
	c, err := New(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	view := View{Tenant: "tenant", RunID: "r1", Channel: a.target.String(), Agent: "reviewer"}
	first, err := c.SubmitReview(t.Context(), a.target, view, plan)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == 0 || first.URL == "" {
		t.Fatalf("result = %+v, want an id and an address", first)
	}
	again, err := c.SubmitReview(t.Context(), a.target, view, plan)
	if err != nil || again != first || planned != 1 {
		t.Fatalf("second submit = %+v, %v after %d plans, want the first review and no new plan", again, err, planned)
	}
	if err := c.Deliver(t.Context(), a.target, a.env); err != nil {
		t.Fatal(err)
	}
	posted := a.api.SubmittedReviews()
	if len(posted) != 1 {
		t.Fatalf("posted %d reviews, want 1", len(posted))
	}
	got := posted[0].Review
	if got.Event != "REQUEST_CHANGES" || len(got.Comments) != 1 || got.Comments[0].Path != "a.go" {
		t.Fatalf("posted %+v, want the planned change request with its inline comment", got)
	}
	if !strings.Contains(got.Body, ReviewMarker("tenant", "r1", a.sha)) || !submittedReview(got.Body) {
		t.Fatalf("body %q lacks the delivery and submitted markers", got.Body)
	}
	if bodyReviewMarker(got.Body) != ReviewMarker("tenant", "r1", a.sha) {
		t.Fatal("a submitted review is not attributed to its run")
	}
}

// Only the host approves a submitted review: an APPROVE posts when
// MayApprove says yes, and a no posts it as a comment.
func TestSubmitReviewApprovesOnlyThroughTheHook(t *testing.T) {
	for _, yes := range []bool{true, false} {
		a := newApprovalCase(t)
		a.cfg.MayApprove = a.hook(yes)
		c, err := New(a.cfg)
		if err != nil {
			t.Fatal(err)
		}
		view := View{Tenant: "tenant", RunID: "r1", Channel: a.target.String()}
		if _, err := c.SubmitReview(t.Context(), a.target, view, func([]ContextFile) (Review, error) {
			return Review{CommitID: a.sha, Event: "APPROVE", Body: "Clean"}, nil
		}); err != nil {
			t.Fatal(err)
		}
		posted := a.api.SubmittedReviews()
		want := map[bool]string{true: "APPROVE", false: "COMMENT"}[yes]
		if len(posted) != 1 || posted[0].Review.Event != want || len(a.asked) != 1 {
			t.Fatalf("hook said %v: posted %+v after %d asks, want one %s", yes, posted, len(a.asked), want)
		}
	}
}

// A submitted review needs a pull request at a pinned head, a run, and a
// connector that posts reviews.
func TestSubmitReviewRefusesWhatItCannotPin(t *testing.T) {
	a := newApprovalCase(t)
	c, err := New(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	plan := func([]ContextFile) (Review, error) { return Review{CommitID: a.sha, Event: "COMMENT", Body: "x"}, nil }
	view := View{Tenant: "tenant", RunID: "r1"}
	for name, target := range map[string]address.Address{
		"no head":  address.MustParse("github://acme/project/pull/7"),
		"an issue": address.MustParse("github://acme/project/issues/7").WithParam("head_sha", a.sha),
	} {
		if _, err := c.SubmitReview(t.Context(), target, view, plan); err == nil {
			t.Errorf("%s: submitted", name)
		}
	}
	if _, err := c.SubmitReview(t.Context(), a.target, View{Tenant: "tenant"}, plan); err == nil {
		t.Error("submitted without a run")
	}
	a.cfg.Review = nil
	bare, err := New(a.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bare.SubmitReview(t.Context(), a.target, view, plan); err != ErrNoReviews {
		t.Errorf("connector without reviews: %v, want ErrNoReviews", err)
	}
	if n := len(a.api.SubmittedReviews()); n != 0 {
		t.Fatalf("posted %d reviews", n)
	}
}
