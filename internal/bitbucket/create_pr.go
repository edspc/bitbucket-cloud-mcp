package bitbucket

import (
	"context"
	"net/http"
)

type PullRequestBranch struct {
	Branch struct {
		Name string `json:"name"`
	} `json:"branch"`
}

type PullRequestReviewer struct {
	UUID string `json:"uuid"`
}

type PullRequestCreate struct {
	Title             string                `json:"title"`
	Description       string                `json:"description,omitempty"`
	Source            PullRequestBranch     `json:"source"`
	Destination       PullRequestBranch     `json:"destination"`
	Reviewers         []PullRequestReviewer `json:"reviewers,omitempty"`
	Draft             bool                  `json:"draft"`
	CloseSourceBranch bool                  `json:"close_source_branch"`
}

func (c *Client) PullRequestRepository(ctx context.Context, repo string) (Repository, error) {
	target, err := c.lookupRepository(ctx, repo, "uuid,slug,project.key,project.uuid,mainbranch.name")
	if err != nil {
		return Repository{}, err
	}
	if err = c.checkRepositoryLookup(repo, target); err != nil {
		return Repository{}, err
	}
	return target, nil
}

func (c *Client) CreatePullRequest(ctx context.Context, repo string, before Repository, body PullRequestCreate) (int, error) {
	checkCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	if err := c.checkRepositoryIdentity(checkCtx, repo, before); err != nil {
		return 0, err
	}
	var result struct {
		ID int `json:"id"`
	}
	err := c.sendUnchecked(ctx, http.MethodPost, APIURL+c.repoPath(before.UUID, "pullrequests"), c.basicAuth, body, &result)
	return result.ID, err
}
