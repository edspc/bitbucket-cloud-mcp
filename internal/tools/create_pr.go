package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type createPullRequestInput struct {
	requestPacingInput
	Repo              string   `json:"repo" jsonschema:"repository slug"`
	Title             string   `json:"title" jsonschema:"nonblank pull request title"`
	Description       string   `json:"description,omitempty" jsonschema:"raw Markdown description"`
	SourceBranch      string   `json:"source_branch" jsonschema:"branch containing the changes"`
	DestinationBranch string   `json:"destination_branch,omitempty" jsonschema:"target branch; defaults to the repository main branch"`
	Reviewers         []string `json:"reviewers,omitempty" jsonschema:"up to 100 distinct Bitbucket user UUIDs with or without braces"`
	Draft             bool     `json:"draft,omitempty" jsonschema:"create a draft PR; defaults to false"`
	CloseSourceBranch bool     `json:"close_source_branch,omitempty" jsonschema:"request deletion of the source branch after merge; defaults to false"`
}

type createPullRequestResult struct {
	Status      string `json:"status"`
	PullRequest int    `json:"pull_request,omitempty"`
	URL         string `json:"url,omitempty"`
}

func (in createPullRequestInput) payload() (bitbucket.PullRequestCreate, error) {
	var body bitbucket.PullRequestCreate
	if in.Repo == "" || strings.TrimSpace(in.Title) == "" || in.SourceBranch == "" {
		return body, errors.New("repo, title and source_branch are required")
	}
	if strings.ContainsAny(in.SourceBranch, " \t\r\n") || strings.ContainsAny(in.DestinationBranch, " \t\r\n") || in.SourceBranch == in.DestinationBranch {
		return body, errors.New("source_branch and destination_branch must be distinct branch names without whitespace")
	}
	if len(in.Reviewers) > 100 {
		return body, errors.New("at most 100 reviewers are supported")
	}
	body.Title, body.Description = in.Title, in.Description
	body.Draft, body.CloseSourceBranch = in.Draft, in.CloseSourceBranch
	body.Source.Branch.Name = in.SourceBranch
	body.Destination.Branch.Name = in.DestinationBranch
	seen := make(map[string]bool)
	for _, reviewer := range in.Reviewers {
		id, err := normalizeUUID(reviewer, "reviewer")
		if err != nil {
			return body, err
		}
		key := strings.ToLower(id)
		if seen[key] {
			return body, errors.New("reviewers must be distinct")
		}
		seen[key] = true
		body.Reviewers = append(body.Reviewers, bitbucket.PullRequestReviewer{UUID: id})
	}
	return body, nil
}

func (t *tools) createPullRequest(ctx context.Context, req *mcp.CallToolRequest, in createPullRequestInput) (*mcp.CallToolResult, createPullRequestResult, error) {
	var out createPullRequestResult
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, out, err
	}
	defer page.close()
	body, err := in.payload()
	if err != nil {
		return nil, out, err
	}
	before, err := t.bb.PullRequestRepository(ctx, in.Repo)
	if err != nil {
		return nil, out, err
	}
	if in.DestinationBranch == "" {
		if before.MainBranch == nil || before.MainBranch.Name == "" {
			return nil, out, errors.New("no main branch available; specify destination_branch")
		}
		if before.MainBranch.Name == in.SourceBranch {
			return nil, out, errors.New("source_branch is the main branch; specify a different destination_branch")
		}
		body.Destination.Branch.Name = before.MainBranch.Name
	}
	details := struct {
		createPullRequestInput
		UUID        string `json:"repository_uuid"`
		ProjectKey  string `json:"project_key,omitempty"`
		ProjectUUID string `json:"project_uuid,omitempty"`
	}{in, before.UUID, before.Project.Key, before.Project.UUID}
	details.DestinationBranch = body.Destination.Branch.Name
	res, approved, err := t.confirmChange(ctx, req, in, page, details)
	if err != nil || res != nil {
		return res, out, err
	}
	if !approved {
		return nil, createPullRequestResult{Status: "cancelled"}, nil
	}
	if err = approvalLive(page); err != nil {
		return nil, out, err
	}
	id, err := t.bb.CreatePullRequest(bitbucket.WithWriteDeadline(ctx, page.page.info.Until), in.Repo, before, body)
	if err != nil {
		return nil, out, fmt.Errorf("pull request creation failed; check list_pull_requests before retrying: %w", err)
	}
	if id < 1 {
		return nil, out, errors.New("bitbucket returned no valid PR ID; check list_pull_requests before retrying")
	}
	return nil, createPullRequestResult{Status: "created", PullRequest: id, URL: t.bb.PullRequestURL(in.Repo, id)}, nil
}
