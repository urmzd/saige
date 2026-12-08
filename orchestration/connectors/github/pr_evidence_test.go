package github_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/address"
	"github.com/urmzd/humagen-sdk/orchestration/connectors/github"
)

func TestReadPRLifecycleDoesNotReportProspectiveMergeSHA(t *testing.T) {
	for _, merged := range []bool{false, true} {
		t.Run(strconv.FormatBool(merged), func(t *testing.T) {
			sha := strings.Repeat("b", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/repo/issues/7":
					fmt.Fprint(w, `{"number":7,"state":"open","pull_request":{"url":"https://api.github.com/repos/acme/repo/pulls/7"}}`)
				case "/repos/acme/repo/pulls/7":
					fmt.Fprintf(w, `{"head":{"sha":%q},"state":"closed","draft":false,"merged":%t,"merge_commit_sha":%q}`, commitSHA, merged, sha)
				default:
					fmt.Fprint(w, "[]")
				}
			}))
			t.Cleanup(server.Close)
			api := github.NewHTTPAPIAt(server.URL, "test", server.Client())
			c, err := github.New(github.Config{API: api})
			if err != nil {
				t.Fatal(err)
			}
			result, err := readContextAction(t, c)(address.MustParse("github://acme/repo/pull/7"), `{}`)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(result, `"draft":false`) {
				t.Fatalf("missing ready status: %s", result)
			}
			var value github.Context
			if err := json.Unmarshal([]byte(result), &value); err != nil {
				t.Fatal(err)
			}
			wantSHA := ""
			if merged {
				wantSHA = sha
			}
			if value.Subject.Merged == nil || *value.Subject.Merged != merged || value.Subject.MergeCommitSHA != wantSHA || value.Subject.State != "closed" {
				t.Fatalf("wrong PR lifecycle: %+v", value.Subject)
			}
		})
	}
}

func TestRepositoryPullPagesKeepDraftStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/repo":
			fmt.Fprint(w, `{"default_branch":"main"}`)
		case "/repos/acme/repo/readme":
			http.NotFound(w, r)
		case "/repos/acme/repo/issues":
			fmt.Fprint(w, "[]")
		case "/repos/acme/repo/pulls":
			if r.URL.Query().Get("state") != "open" || r.URL.Query().Get("per_page") != "10" {
				t.Errorf("unbounded pull request: %s", r.URL.String())
			}
			if r.URL.Query().Get("page") == "2" {
				fmt.Fprint(w, `[{"number":11,"title":"Next","draft":true}]`)
				return
			}
			items := make([]map[string]any, github.RepositoryItems)
			for i := range items {
				items[i] = map[string]any{"number": i + 1, "draft": false}
			}
			_ = json.NewEncoder(w).Encode(items)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	c, err := github.New(github.Config{API: github.NewHTTPAPIAt(server.URL, "test", server.Client()), ReadRepositories: []string{"acme/repo"}})
	if err != nil {
		t.Fatal(err)
	}
	read := readContextAction(t, c)
	for _, page := range []struct {
		number, count, next int
		draft               bool
	}{{1, github.RepositoryItems, 2, false}, {2, 1, 0, true}} {
		result, err := read(address.MustParse("slack://T01/C01"), fmt.Sprintf(`{"address":"acme/repo","page":%d}`, page.number))
		if err != nil {
			t.Fatal(err)
		}
		var got github.RepositoryContext
		if err := json.Unmarshal([]byte(result), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.PullRequests) != page.count || got.NextPullPage != page.next || got.PullRequests[0].Draft == nil || *got.PullRequests[0].Draft != page.draft {
			t.Fatalf("page %d: %+v", page.number, got)
		}
	}
}

func TestWorkflowJobToolPinsAttemptAndRejectsWrongCommit(t *testing.T) {
	for _, matching := range []bool{false, true} {
		t.Run(strconv.FormatBool(matching), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/repo/actions/runs/123":
					fmt.Fprintf(w, `{"id":123,"head_sha":%q,"run_attempt":2}`, commitSHA)
				case "/repos/acme/repo/actions/runs/123/attempts/2/jobs":
					if r.URL.Query().Get("page") != "1" {
						t.Errorf("wrong jobs page: %s", r.URL.String())
					}
					sha := commitSHA
					if !matching {
						sha = strings.Repeat("b", 40)
					}
					fmt.Fprintf(w, `{"total_count":31,"jobs":[{"id":55,"run_id":123,"head_sha":%q,"name":"Build","status":"completed","conclusion":"success"}]}`, sha)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			api := github.NewHTTPAPIAt(server.URL, "test", server.Client())
			c, err := github.New(github.Config{API: api})
			if err != nil {
				t.Fatal(err)
			}
			for _, action := range c.Actions() {
				if action.Name != "github_workflow_status" {
					continue
				}
				target := address.MustParse("github://acme/repo/pull/7").WithParam("head_sha", commitSHA)
				_, err := action.Invoke(t.Context(), target, json.RawMessage(`{"run_id":123,"jobs":true,"attempt":1}`))
				if err == nil || !strings.Contains(err.Error(), "attempt changed") {
					t.Fatalf("accepted stale attempt: %v", err)
				}
				result, err := action.Invoke(t.Context(), target, json.RawMessage(`{"run_id":123,"jobs":true,"attempt":2}`))
				if !matching {
					if err == nil || !strings.Contains(err.Error(), "requested run and commit") {
						t.Fatalf("accepted wrong commit: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var got github.WorkflowJobPage
				if err := json.Unmarshal(result.Data, &got); err != nil {
					t.Fatal(err)
				}
				if got.NextPage != 2 || len(got.Jobs) != 1 || got.Jobs[0].Name != "Build" || got.Jobs[0].Conclusion != "success" {
					t.Fatalf("jobs %+v", got)
				}
				return
			}
			t.Fatal("workflow status action was not registered")
		})
	}
}
