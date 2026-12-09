package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/urmzd/humagen-sdk/orchestration/connector"
)

// ReviewDismissAPI reads one pull request review and dismisses it. It is
// transport only: Connector.DismissReview is the host's entry point, and it
// checks that the review is the app's own before it dismisses anything. No
// model tool reaches it.
type ReviewDismissAPI interface {
	Review(ctx context.Context, ref Ref, reviewID int64) (ReviewRecord, error)
	DismissReview(ctx context.Context, ref Ref, reviewID int64, message string) error
}

// ErrNotOwnReview refuses to dismiss a review the connector's own login did
// not write, or one GitHub cannot dismiss (a comment, or one already dismissed).
var ErrNotOwnReview = errors.New("github: only the app's own approval or change request can be dismissed")

// Review reads one review of a pull request.
func (a *HTTPAPI) Review(ctx context.Context, ref Ref, reviewID int64) (ReviewRecord, error) {
	if err := validReadRef(ref, 1); err != nil {
		return ReviewRecord{}, err
	}
	if reviewID <= 0 {
		return ReviewRecord{}, fmt.Errorf("github: review needs a positive ID")
	}
	var out ReviewRecord
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews/%d", ref.Owner, ref.Repo, ref.Number, reviewID)
	if err := a.client.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return ReviewRecord{}, fmt.Errorf("github: read review %d on %s: %w", reviewID, ref, err)
	}
	if out.ID != reviewID || !reviewOn(out.PullRequestURL, ref) {
		return ReviewRecord{}, fmt.Errorf("github: review response did not match requested review")
	}
	return out, nil
}

// DismissReview dismisses one review with a message GitHub shows on it.
func (a *HTTPAPI) DismissReview(ctx context.Context, ref Ref, reviewID int64, message string) error {
	if err := validDismissal(ref, reviewID, message); err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews/%d/dismissals", ref.Owner, ref.Repo, ref.Number, reviewID)
	body := struct {
		Message string `json:"message"`
		Event   string `json:"event"`
	}{message, "DISMISS"}
	if err := a.client.Do(ctx, http.MethodPut, path, body, nil); err != nil {
		return fmt.Errorf("github: dismiss review %d on %s: %w", reviewID, ref, err)
	}
	return nil
}

// reviewOn reports whether a review's pull_request_url names ref's pull request.
func reviewOn(pullRequestURL string, ref Ref) bool {
	want := fmt.Sprintf("/repos/%s/%s/pulls/%d", ref.Owner, ref.Repo, ref.Number)
	return strings.HasSuffix(strings.ToLower(pullRequestURL), strings.ToLower(want))
}

// ownReviewAuthor reports whether a review's author is the app Config.Login
// names: its bot account, "<slug>[bot]", compared ignoring case. A person whose
// login is the slug is not the app, and an empty Login owns nothing.
func ownReviewAuthor(login, author string) bool {
	slug := appSlug(login)
	return slug != "" && strings.EqualFold(author, slug+"[bot]")
}

func validDismissal(ref Ref, reviewID int64, message string) error {
	if err := validReadRef(ref, 1); err != nil {
		return err
	}
	if reviewID <= 0 || strings.TrimSpace(message) == "" {
		return fmt.Errorf("github: a dismissal needs a positive review ID and a message")
	}
	return nil
}

// GitHub's states of a submitted review that can be dismissed.
const (
	reviewApproved         = "APPROVED"
	reviewChangesRequested = "CHANGES_REQUESTED"
)

// dismissable is GitHub's rule: only an approval or a change request can be
// dismissed.
func dismissable(state string) bool {
	return state == reviewApproved || state == reviewChangesRequested
}

// OwnReviews reads the reviews the app Config.Login names wrote on a pull
// request, as its bot account "<slug>[bot]": each with its ID, state, commit
// and author. The account is the app's, shared by every agent that posts
// through it: a host tells which agent wrote a review from its own records,
// such as the review IDs it kept or ReviewMarker. It reads up to 10 pages of 100 and fails when a pull request has
// 1000 or more reviews. With Config.Login empty it fails: no review is the
// app's own.
func (c *Connector) OwnReviews(ctx context.Context, owner, repo string, number int) ([]ReviewRecord, error) {
	ref, err := c.hostPull(owner, repo, number)
	if err != nil {
		return nil, err
	}
	api, ok := c.cfg.API.(ReviewHistoryAPI)
	if !ok {
		return nil, fmt.Errorf("%w: GitHub review history", connector.ErrUnsupported)
	}
	return ownReviews(ctx, api, c.cfg.Login, ref)
}

// ownReviews reads the reviews login's bot account wrote on ref, up to 10
// pages of 100.
func ownReviews(ctx context.Context, api ReviewHistoryAPI, login string, ref Ref) ([]ReviewRecord, error) {
	var out []ReviewRecord
	for page := 1; ; page++ {
		rows, err := api.ListReviews(ctx, ref, page)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if ownReviewAuthor(login, row.User.Login) {
				out = append(out, row)
			}
		}
		if len(rows) < 100 {
			return out, nil
		}
		if page == 10 {
			return nil, fmt.Errorf("github: pull request has 1000 or more reviews")
		}
	}
}

// outstandingReviews keeps the approvals and change requests of reviews, the
// ones GitHub has not dismissed, with the sink's delivery marker of each.
func outstandingReviews(reviews []ReviewRecord) []AppReview {
	var out []AppReview
	for _, review := range reviews {
		if dismissable(review.State) {
			out = append(out, AppReview{ID: review.ID, State: review.State, CommitID: review.CommitID, Marker: bodyReviewMarker(review.Body)})
		}
	}
	return out
}

// DismissReview dismisses the app's own approval or change request on a pull
// request, such as an approval left on an older head after a push, or a
// change request a later clean review clears. It reads the review first and
// refuses with ErrNotOwnReview unless the app's bot account ("<slug>[bot]",
// from Config.Login) wrote it and it is an approval or a change request. Like
// OwnReviews it knows the app, not the agent: a host that dismisses one
// agent's review checks its own records first. It is for the host: no model
// tool calls it.
func (c *Connector) DismissReview(ctx context.Context, owner, repo string, number int, reviewID int64, message string) error {
	ref, err := c.hostPull(owner, repo, number)
	if err != nil {
		return err
	}
	if err := validDismissal(ref, reviewID, message); err != nil {
		return err
	}
	api, ok := c.cfg.API.(ReviewDismissAPI)
	if !ok {
		return fmt.Errorf("%w: GitHub review dismissal", connector.ErrUnsupported)
	}
	review, err := api.Review(ctx, ref, reviewID)
	if err != nil {
		return err
	}
	if !ownReviewAuthor(c.cfg.Login, review.User.Login) || !dismissable(review.State) {
		return fmt.Errorf("%w: review %d is %s by %q", ErrNotOwnReview, reviewID, review.State, review.User.Login)
	}
	return api.DismissReview(ctx, ref, reviewID, message)
}

// hostPull checks a host's pull request reference the way a delivery address is
// checked: a served owner and a valid repository, and a login to act as.
func (c *Connector) hostPull(owner, repo string, number int) (Ref, error) {
	if appSlug(c.cfg.Login) == "" {
		return Ref{}, fmt.Errorf("%w: Config.Login names no app", ErrNotOwnReview)
	}
	ref, err := c.ref(refAddress(Ref{Owner: owner, Repo: repo, Number: number}, "pull"))
	if err != nil {
		return Ref{}, err
	}
	return ref, validReadRef(ref, 1)
}

var _ ReviewDismissAPI = (*HTTPAPI)(nil)
