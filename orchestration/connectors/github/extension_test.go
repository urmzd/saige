package github_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/connectors/github"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

var commitSHA = strings.Repeat("a", 40)

func TestApplicationPolicyOnlySeesVerifiedAndAllowedEvents(t *testing.T) {
	calls := 0
	c, _ := start(t, github.Config{Owners: []string{"acme"}, Automation: func(github.Hook) (string, bool) { calls++; return "review", true }})
	body := `{"action":"labeled","repository":{"name":"repo","owner":{"login":"acme"}},"sender":{"type":"User"},"issue":{"number":42},"label":{"name":"auto"}}`
	unsigned := httptest.NewRequest("POST", "/github", strings.NewReader(body))
	c.ServeHTTP(httptest.NewRecorder(), unsigned)
	c.ServeHTTP(httptest.NewRecorder(), deliver(t, "issues", "blocked", strings.Replace(body, "acme", "other", 1)))
	if calls != 0 {
		t.Fatal("unverified or disallowed event reached application policy")
	}
	c.ServeHTTP(httptest.NewRecorder(), deliver(t, "issues", "allowed", body))
	if calls != 1 {
		t.Fatalf("policy calls=%d", calls)
	}
}

func TestBaseConnectorHasNoProductMutationToolsOrReviewInterpretation(t *testing.T) {
	api := github.NewFake()
	c := sinkConnector(t, api)
	for _, a := range c.Actions() {
		if a.Name == "github_apply_changes" || a.Name == "github_run_checks" {
			t.Fatal("product command exposed by transport")
		}
	}
	if err := c.Deliver(context.Background(), target, ev(1, event.TypeCompleted, `{"text":"ordinary answer"}`)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(api.Comments()[0].Body, "ordinary answer") {
		t.Fatal("missing ordinary answer")
	}
}

// A merged pull request is published as closed, with the commit its merge
// made, only when the host's automation asks for it, and a bot's merge
// counts: a merge queue merges as a bot.
func TestAClosedPullRequestIsPublishedOnlyWhenAutomationAsks(t *testing.T) {
	merge := strings.Repeat("b", 40)
	body := `{"action":"closed","repository":{"name":"repo","owner":{"login":"acme"}},"sender":{"login":"merge-queue[bot]","type":"Bot"},` +
		`"pull_request":{"number":7,"title":"Fix","state":"closed","merged":true,"merge_commit_sha":"` + merge + `","head":{"ref":"fix","sha":"` + commitSHA + `"},"base":{"ref":"main"},"user":{"login":"ada","id":3}}}`

	off, offTags := start(t, github.Config{Owners: []string{"acme"}})
	off.ServeHTTP(httptest.NewRecorder(), deliver(t, "pull_request", "closed-off", body))
	select {
	case e := <-offTags:
		t.Fatalf("with no automation a closed pull request published %s", e.Type)
	default:
	}

	c, tags := start(t, github.Config{Owners: []string{"acme"}, Automation: func(h github.Hook) (string, bool) { return "merged", true }})
	c.ServeHTTP(httptest.NewRecorder(), deliver(t, "pull_request", "closed-on", body))
	var e event.Envelope
	select {
	case e = <-tags:
	default:
		t.Fatal("a merged pull request published nothing")
	}
	got, ok := e.Data.(event.GitHubPullClosed)
	if e.Type != event.TypeGitHubPullClosed || !ok {
		t.Fatalf("published %s %T, want %s", e.Type, e.Data, event.TypeGitHubPullClosed)
	}
	if !got.Merged || got.MergeCommitSHA != merge || got.Number != 7 || got.Text != "merged" {
		t.Errorf("body %+v, want merged #7 with its merge commit", got)
	}
	_, context, _ := event.Prompt(got)
	if context["github_merged"] != "true" || context["github_merge_commit_sha"] != merge {
		t.Errorf("trigger context %v, want the merge named", context)
	}
}
