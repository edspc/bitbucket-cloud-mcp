package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/edspc/go-bitbucket-cloud"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type managePullRequestInput struct {
	requestPacingInput
	pullRequestOperation
	Items []pullRequestOperation `json:"items,omitempty" jsonschema:"1 to 100 ordered PR operations instead of a single top-level operation"`
}

type pullRequestOperation struct {
	Repo              string    `json:"repo,omitempty" jsonschema:"repository slug, required for each operation"`
	Create            bool      `json:"create,omitempty" jsonschema:"explicitly create a new PR; incompatible with id"`
	ID                *int      `json:"id,omitempty" jsonschema:"positive ID of the open PR to edit"`
	Title             *string   `json:"title,omitempty" jsonschema:"nonblank title; required on creation"`
	Description       *string   `json:"description,omitempty" jsonschema:"raw Markdown; empty string clears it"`
	SourceBranch      *string   `json:"source_branch,omitempty" jsonschema:"source branch; required on creation"`
	DestinationBranch *string   `json:"destination_branch,omitempty" jsonschema:"target branch; defaults to the main branch only on creation"`
	Reviewers         *[]string `json:"reviewers,omitempty" jsonschema:"replacement list of up to 100 distinct Bitbucket user UUIDs; [] removes all reviewers"`
	Draft             *bool     `json:"draft,omitempty" jsonschema:"draft status; defaults to false on creation"`
	CloseSourceBranch *bool     `json:"close_source_branch,omitempty" jsonschema:"delete the source branch after merge; defaults to false on creation"`
}

type pullRequestOutcome struct {
	Status      string `json:"status"`
	Repo        string `json:"repo,omitempty"`
	PullRequest int    `json:"pull_request,omitempty"`
	URL         string `json:"url,omitempty"`
	Error       string `json:"error,omitempty"`
}

type managePullRequestResult struct {
	pullRequestOutcome
	Results []pullRequestOutcome `json:"results,omitempty"`
}

type pullRequestPlan struct {
	pullRequestOperation
	UUID        string `json:"repository_uuid"`
	ProjectKey  string `json:"project_key,omitempty"`
	ProjectUUID string `json:"project_uuid,omitempty"`
	repository  bitbucket.Repository
	reviewers   []bitbucket.PullRequestReviewer
}

func (op pullRequestOperation) plan() (pullRequestPlan, error) {
	p := pullRequestPlan{pullRequestOperation: op}
	if op.Repo == "" || op.Create && op.ID != nil || !op.Create && (op.ID == nil || *op.ID < 1) {
		return p, errors.New("supply repo and exactly one of create=true or a positive id")
	}
	if op.Create && (op.Title == nil || op.SourceBranch == nil) {
		return p, errors.New("title and source_branch are required to create a PR")
	}
	if op.Title == nil && op.Description == nil && op.SourceBranch == nil && op.DestinationBranch == nil && op.Reviewers == nil && op.Draft == nil && op.CloseSourceBranch == nil {
		return p, errors.New("supply at least one field to update")
	}
	if op.Title != nil && strings.TrimSpace(*op.Title) == "" {
		return p, errors.New("title cannot be blank")
	}
	for _, branch := range []*string{op.SourceBranch, op.DestinationBranch} {
		if branch != nil && (*branch == "" || strings.ContainsAny(*branch, " \t\r\n")) {
			return p, errors.New("branch names must be nonempty and contain no whitespace")
		}
	}
	if op.SourceBranch != nil && op.DestinationBranch != nil && *op.SourceBranch == *op.DestinationBranch {
		return p, errors.New("source_branch and destination_branch must differ")
	}
	if op.Reviewers != nil {
		if len(*op.Reviewers) > 100 {
			return p, errors.New("at most 100 reviewers are supported")
		}
		p.reviewers = make([]bitbucket.PullRequestReviewer, 0, len(*op.Reviewers))
		seen := make(map[string]bool)
		for _, reviewer := range *op.Reviewers {
			id, err := normalizeUUID(reviewer, "reviewer")
			if err != nil {
				return p, err
			}
			key := strings.ToLower(id)
			if seen[key] {
				return p, errors.New("reviewers must be distinct")
			}
			seen[key] = true
			p.reviewers = append(p.reviewers, bitbucket.PullRequestReviewer{UUID: id})
		}
	}
	return p, nil
}

func (t *tools) planPullRequests(ctx context.Context, in managePullRequestInput) ([]pullRequestPlan, error) {
	items := in.Items
	if items == nil {
		items = []pullRequestOperation{in.pullRequestOperation}
	} else if in.pullRequestOperation != (pullRequestOperation{}) || len(items) < 1 || len(items) > 100 {
		return nil, errors.New("use either a single operation or 1 to 100 items")
	}
	plan := make([]pullRequestPlan, len(items))
	for i, item := range items {
		p, err := item.plan()
		if err != nil {
			return nil, fmt.Errorf("operation %d: %w", i+1, err)
		}
		plan[i] = p
	}
	repos := make(map[string]bitbucket.Repository)
	for i := range plan {
		p := &plan[i]
		before, ok := repos[p.Repo]
		if !ok {
			var err error
			before, err = t.bb.PullRequestRepository(ctx, p.Repo)
			if err != nil {
				return nil, err
			}
			repos[p.Repo] = before
		}
		p.repository = before
		p.UUID, p.ProjectKey, p.ProjectUUID = before.UUID, before.Project.Key, before.Project.UUID
		if p.Create && p.DestinationBranch == nil {
			if before.MainBranch == nil || before.MainBranch.Name == "" || before.MainBranch.Name == *p.SourceBranch {
				return nil, errors.New("no distinct main branch available; specify destination_branch")
			}
			p.DestinationBranch = &before.MainBranch.Name
		}
	}
	return plan, nil
}

func prBranch(name *string) *bitbucket.PullRequestBranch {
	if name == nil {
		return nil
	}
	b := new(bitbucket.PullRequestBranch)
	b.Branch.Name = *name
	return b
}

func (t *tools) applyPullRequest(ctx context.Context, p pullRequestPlan) (pullRequestOutcome, error) {
	out := pullRequestOutcome{Repo: p.Repo}
	var err error
	if p.Create {
		body := bitbucket.PullRequestCreate{
			Title: *p.Title, Reviewers: p.reviewers,
			Draft:             p.Draft != nil && *p.Draft,
			CloseSourceBranch: p.CloseSourceBranch != nil && *p.CloseSourceBranch,
		}
		body.Source.Branch.Name = *p.SourceBranch
		body.Destination.Branch.Name = *p.DestinationBranch
		if p.Description != nil {
			body.Description = *p.Description
		}
		out.PullRequest, err = t.bb.CreatePullRequest(ctx, p.Repo, p.repository, body)
		if err != nil {
			return out, fmt.Errorf("pull request creation failed; check list_pull_requests before retrying: %w", err)
		}
		if out.PullRequest < 1 {
			return out, errors.New("bitbucket returned no valid PR ID; check list_pull_requests before retrying")
		}
		out.Status = "created"
	} else {
		body := bitbucket.PullRequestUpdate{
			Title: p.Title, Description: p.Description,
			Source: prBranch(p.SourceBranch), Destination: prBranch(p.DestinationBranch),
			Reviewers: p.reviewers, Draft: p.Draft, CloseSourceBranch: p.CloseSourceBranch,
		}
		out.PullRequest, err = t.bb.UpdatePullRequest(ctx, p.Repo, p.repository, *p.ID, body)
		if err != nil {
			return out, fmt.Errorf("pull request update failed; check get_pull_request before retrying: %w", err)
		}
		out.Status = "updated"
	}
	out.URL = t.bb.PullRequestURL(p.Repo, out.PullRequest)
	return out, nil
}

func (t *tools) managePullRequest(ctx context.Context, req *mcp.CallToolRequest, in managePullRequestInput) (*mcp.CallToolResult, managePullRequestResult, error) {
	var out managePullRequestResult
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, out, err
	}
	defer page.close()
	if in.Items != nil {
		ctx = bitbucket.WithBatchRateLimitRetries(ctx)
	}
	plan, err := t.planPullRequests(ctx, in)
	if err != nil {
		return nil, out, err
	}
	details, err := json.Marshal(plan)
	if err != nil {
		return nil, out, err
	}
	if len(details) > 256<<10 {
		return nil, out, errors.New("PR approval exceeds 256 KiB; split the request")
	}
	res, approved, err := t.confirmChange(ctx, req, in, page, plan)
	if err != nil || res != nil {
		return res, out, err
	}
	if !approved {
		out.Status = "cancelled"
		return nil, out, nil
	}
	if err = approvalLive(page); err != nil {
		return nil, out, err
	}
	ctx = bitbucket.WithWriteDeadline(ctx, page.page.info.Until)
	if in.Items == nil {
		out.pullRequestOutcome, err = t.applyPullRequest(ctx, plan[0])
		return nil, out, err
	}
	out.Status = "completed"
	out.Results = make([]pullRequestOutcome, len(plan))
	for i, p := range plan {
		out.Results[i] = pullRequestOutcome{Status: "skipped", Repo: p.Repo}
	}
	for i, p := range plan {
		entry, err := bitbucket.RetryBatchWrite(ctx, func(ctx context.Context) (pullRequestOutcome, error) { return t.applyPullRequest(ctx, p) })
		if err != nil {
			out.Status = "failed"
			if i > 0 {
				out.Status = "partial"
			}
			out.Results[i].Status = "failed"
			out.Results[i].Error = err.Error()
			return failedBatch(out), out, nil
		}
		out.Results[i] = entry
	}
	return nil, out, nil
}
