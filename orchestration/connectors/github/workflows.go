package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/urmzd/humagen-sdk/orchestration/address"
	"github.com/urmzd/humagen-sdk/orchestration/connector"
)

// WorkflowAPI reads actual CI results and reruns an existing immutable run.
// Rerunning by run ID avoids dispatching a mutable branch at a different SHA.
type WorkflowAPI interface {
	WorkflowRun(context.Context, Ref, int64) (WorkflowRun, error)
	WorkflowRuns(context.Context, Ref, string, int) (WorkflowPage, error)
	RerunWorkflow(context.Context, Ref, int64, string, int) (WorkflowRun, error)
}

// WorkflowRun records GitHub's observed attempt, status and conclusion.
// Requested marks a rerun request, never a claim that execution passed.
type WorkflowRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Attempt    int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
	Requested  bool   `json:"requested,omitempty"`
}

// WorkflowPage is a page of workflow runs for exactly one commit.
type WorkflowPage struct {
	Runs     []WorkflowRun `json:"workflow_runs"`
	NextPage int           `json:"next_page,omitempty"`
}

// WorkflowJobsAPI reads one page of jobs for an observed workflow attempt.
type WorkflowJobsAPI interface {
	WorkflowJobs(context.Context, Ref, WorkflowRun, int) (WorkflowJobPage, error)
}

type WorkflowJob struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"run_id"`
	HeadSHA    string `json:"head_sha"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"html_url"`
}

type WorkflowJobPage struct {
	Workflow WorkflowRun   `json:"workflow"`
	Jobs     []WorkflowJob `json:"jobs"`
	NextPage int           `json:"next_page,omitempty"`
}

// WorkflowJobs pins the attempt so a rerun cannot silently change the evidence.
func (a *HTTPAPI) WorkflowJobs(ctx context.Context, ref Ref, run WorkflowRun, page int) (WorkflowJobPage, error) {
	if err := validReadRef(ref, page); err != nil {
		return WorkflowJobPage{}, err
	}
	if run.ID <= 0 || run.Attempt <= 0 || !validSHA(run.HeadSHA) {
		return WorkflowJobPage{}, fmt.Errorf("github: workflow jobs need a run ID, attempt and full commit SHA")
	}
	const pageSize = 30
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d", ref.Owner, ref.Repo, run.ID, run.Attempt, pageSize, page)
	var response struct {
		Total int           `json:"total_count"`
		Jobs  []WorkflowJob `json:"jobs"`
	}
	if err := a.client.Do(ctx, http.MethodGet, path, nil, &response); err != nil {
		return WorkflowJobPage{}, fmt.Errorf("github: list workflow jobs: %w", err)
	}
	if len(response.Jobs) > pageSize {
		return WorkflowJobPage{}, fmt.Errorf("github: workflow jobs response exceeded its page size")
	}
	for _, job := range response.Jobs {
		if job.ID <= 0 || job.RunID != run.ID || job.HeadSHA != run.HeadSHA {
			return WorkflowJobPage{}, fmt.Errorf("github: workflow job did not match requested run and commit")
		}
	}
	result := WorkflowJobPage{Workflow: run, Jobs: response.Jobs}
	if result.Jobs == nil {
		result.Jobs = []WorkflowJob{}
	}
	if response.Total > 0 && page < (response.Total-1)/pageSize+1 {
		result.NextPage = page + 1
	}
	return result, nil
}

// WorkflowRun reads a run from the bound repository.
func (a *HTTPAPI) WorkflowRun(ctx context.Context, ref Ref, id int64) (WorkflowRun, error) {
	if err := validReadRef(ref, 1); err != nil {
		return WorkflowRun{}, err
	}
	if id <= 0 {
		return WorkflowRun{}, fmt.Errorf("github: workflow needs a positive run ID")
	}
	var run WorkflowRun
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", ref.Owner, ref.Repo, id)
	if err := a.client.Do(ctx, http.MethodGet, path, nil, &run); err != nil {
		return WorkflowRun{}, fmt.Errorf("github: read workflow run: %w", err)
	}
	if run.ID != id || run.Attempt <= 0 || !validSHA(run.HeadSHA) {
		return WorkflowRun{}, fmt.Errorf("github: incomplete workflow run response")
	}
	return run, nil
}

// WorkflowRuns reads one page filtered to the exact commit.
func (a *HTTPAPI) WorkflowRuns(ctx context.Context, ref Ref, sha string, page int) (WorkflowPage, error) {
	if err := validReadRef(ref, page); err != nil {
		return WorkflowPage{}, err
	}
	if !validSHA(sha) {
		return WorkflowPage{}, fmt.Errorf("github: workflows require a full commit SHA")
	}
	var out WorkflowPage
	path := fmt.Sprintf("/repos/%s/%s/actions/runs?head_sha=%s&per_page=30&page=%d", ref.Owner, ref.Repo, sha, page)
	if err := a.client.Do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return WorkflowPage{}, fmt.Errorf("github: list workflow runs: %w", err)
	}
	for _, run := range out.Runs {
		if run.HeadSHA != sha {
			return WorkflowPage{}, fmt.Errorf("github: workflow response did not match requested commit")
		}
	}
	if len(out.Runs) == 30 {
		out.NextPage = page + 1
	}
	return out, nil
}

// RerunWorkflow requests the next attempt only if the observed attempt still
// matches the one authorized by the user. Newer or running attempts are returned
// as observations so a retried action does not start another completed run.
func (a *HTTPAPI) RerunWorkflow(ctx context.Context, ref Ref, id int64, sha string, attempt int) (WorkflowRun, error) {
	current, err := a.WorkflowRun(ctx, ref, id)
	if err != nil {
		return WorkflowRun{}, err
	}
	if current.HeadSHA != sha || attempt <= 0 || current.Attempt < attempt {
		return WorkflowRun{}, fmt.Errorf("github: workflow does not match authorized commit and attempt")
	}
	if current.Attempt > attempt || current.Status != "completed" {
		return current, nil
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/rerun", ref.Owner, ref.Repo, id)
	if err := a.client.Do(ctx, http.MethodPost, path, struct{}{}, nil); err != nil {
		return WorkflowRun{}, fmt.Errorf("github: rerun workflow: %w", err)
	}
	current.Requested = true
	current.Status = "requested"
	current.Conclusion = ""
	return current, nil
}

func (c *Connector) workflowStatusAction() connector.Action {
	return connector.Action{Name: "github_workflow_status", Description: "Read real GitHub Actions workflow attempts and results. Supply run_id to poll a run, or omit it to list runs for a commit. Set jobs=true with run_id to read individual job results. Reuse the returned attempt and full SHA for subsequent pages. Follow next_page for more results.", Schema: json.RawMessage(`{"type":"object","properties":{"address":{"type":"string","description":"Optional issue/PR reference in a granted repository."},"run_id":{"type":"integer","minimum":1},"jobs":{"type":"boolean"},"attempt":{"type":"integer","minimum":1,"description":"Pin the observed attempt when listing job pages."},"ref":{"type":"string","description":"Full commit SHA; defaults to this run's pinned head."},"page":{"type":"integer","minimum":1}},"additionalProperties":false}`), Invoke: c.workflowStatus}
}

func (c *Connector) workflowStatus(ctx context.Context, target address.Address, raw json.RawMessage) (connector.Result, error) {
	if target.Connector == Name {
		if _, err := c.ref(target); err != nil {
			return connector.Result{}, err
		}
	}
	var args struct {
		Address string `json:"address"`
		RunID   int64  `json:"run_id"`
		Jobs    bool   `json:"jobs"`
		Attempt int    `json:"attempt"`
		Ref     string `json:"ref"`
		Page    int    `json:"page"`
	}
	if err := decodeArguments(raw, &args); err != nil {
		return connector.Result{}, err
	}
	if args.RunID < 0 || args.Page < 0 || args.Attempt < 0 {
		return connector.Result{}, fmt.Errorf("github: run ID, page and attempt must be positive")
	}
	if args.Jobs && args.RunID == 0 || args.Attempt > 0 && !args.Jobs {
		return connector.Result{}, fmt.Errorf("github: listing jobs needs a run ID; attempt applies only to job lists")
	}
	ctx, target, err := c.readTarget(ctx, target, args.Address)
	if err != nil {
		return connector.Result{}, err
	}
	ref, err := c.ref(target)
	if err != nil {
		return connector.Result{}, err
	}
	if args.Ref == "" {
		args.Ref = target.Params["head_sha"]
	}
	api, ok := c.cfg.API.(WorkflowAPI)
	if !ok {
		return connector.Result{}, fmt.Errorf("%w: GitHub workflow reads", connector.ErrUnsupported)
	}
	var result any
	if args.RunID != 0 {
		run, err := api.WorkflowRun(ctx, ref, args.RunID)
		if err != nil {
			return connector.Result{}, err
		}
		if args.Ref != "" && run.HeadSHA != args.Ref {
			return connector.Result{}, fmt.Errorf("github: workflow belongs to a different commit")
		}
		if args.Jobs {
			jobs, ok := c.cfg.API.(WorkflowJobsAPI)
			if !ok {
				return connector.Result{}, fmt.Errorf("%w: GitHub workflow job reads", connector.ErrUnsupported)
			}
			if args.Attempt != 0 && args.Attempt != run.Attempt {
				return connector.Result{}, fmt.Errorf("github: workflow attempt changed; restart the job listing")
			}
			page, err := jobs.WorkflowJobs(ctx, ref, run, max(args.Page, 1))
			if err != nil {
				return connector.Result{}, err
			}
			result = struct {
				Notice string `json:"notice"`
				WorkflowJobPage
			}{untrustedNotice, page}
		} else {
			result = run
		}
	} else {
		if args.Page == 0 {
			args.Page = 1
		}
		runs, err := api.WorkflowRuns(ctx, ref, args.Ref, args.Page)
		if err != nil {
			return connector.Result{}, err
		}
		result = runs
	}
	data, _ := json.Marshal(result)
	return connector.Result{Summary: string(data), Data: data, Address: refAddress(ref, target.Path[1])}, nil
}

var _ WorkflowAPI = (*HTTPAPI)(nil)
