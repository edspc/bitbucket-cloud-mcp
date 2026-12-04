package bitbucket

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Deployment records a pipeline's deployment to an environment.
type Deployment struct {
	UUID        string          `json:"uuid"`
	State       DeploymentState `json:"state"`
	Environment Environment     `json:"environment"`
	Release     struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"release"`
	LastUpdateTime string `json:"last_update_time"`
}

type EnvironmentType struct {
	Name string `json:"name"`
}

// CheckedListEnvironments reads the approved repository and rechecks its identity before each page.
func (c *Client) CheckedListEnvironments(ctx context.Context, repo string, before Repository) ([]Environment, error) {
	var envs []Environment
	err := walkCollectionPages(ctx, APIURL+c.repoPath(before.UUID, "environments"), func(next string) (apiPage[Environment], error) {
		if err := c.checkRepositoryIdentity(ctx, repo, before); err != nil {
			return apiPage[Environment]{}, err
		}
		return readPageUnchecked[Environment](c.repositoryReadRetryContext(ctx, repo, &before), c, next, collectionPageSize)
	}, func(page []Environment) bool {
		envs = append(envs, page...)
		return true
	})
	if err != nil {
		return nil, err
	}
	return envs, nil
}

func (c *Client) CreateEnvironment(ctx context.Context, repo string, before Repository, name, kind string) (Environment, error) {
	var env Environment
	body := struct {
		Type            string          `json:"type"`
		Name            string          `json:"name"`
		EnvironmentType EnvironmentType `json:"environment_type"`
	}{"deployment_environment", name, EnvironmentType{kind}}
	err := c.writeEnvironment(ctx, repo, before, http.MethodPost, body, &env)
	return env, err
}

func (c *Client) RenameEnvironment(ctx context.Context, repo string, before Repository, environmentUUID, name string) error {
	// The changes endpoint expects an envelope that the public OpenAPI schema omits.
	body := struct {
		Change struct {
			Name string `json:"name"`
		} `json:"change"`
	}{}
	body.Change.Name = name
	return c.writeEnvironment(ctx, repo, before, http.MethodPost, body, nil, environmentUUID, "changes")
}

func (c *Client) DeleteEnvironment(ctx context.Context, repo string, before Repository, environmentUUID string) error {
	return c.writeEnvironment(ctx, repo, before, http.MethodDelete, nil, nil, environmentUUID)
}

func (c *Client) writeEnvironment(ctx context.Context, repo string, before Repository, method string, body, out any, parts ...string) error {
	checkCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	if err := c.checkRepositoryIdentity(checkCtx, repo, before); err != nil {
		return err
	}
	path := c.repoPath(before.UUID, append([]string{"environments"}, parts...)...)
	return c.sendUnchecked(ctx, method, APIURL+path, c.basicAuth, body, out)
}

func (c *Client) ListDeployments(ctx context.Context, repo, environment string, limit int) (Page[Deployment], error) {
	q := url.Values{"sort": {"-release.created_on"}, "pagelen": {strconv.Itoa(limit)}}
	page, err := readPage[Deployment](ctx, c, APIURL+c.repoPath(repo, "deployments")+"?"+q.Encode(), limit)
	if err != nil {
		return Page[Deployment]{}, err
	}
	out := make([]Deployment, 0, len(page.Values))
	for _, d := range page.Values {
		if strings.EqualFold(strings.Trim(d.Environment.UUID, "{}"), strings.Trim(environment, "{}")) {
			out = append(out, d)
		}
	}
	return Page[Deployment]{Values: out, More: page.Next != ""}, nil
}

// DeploymentState carries the deployment result under status, unlike a pipeline's result.
type DeploymentState struct {
	Name           string       `json:"name"`
	Status         *StateDetail `json:"status,omitempty"`
	StartDate      string       `json:"start_date,omitempty"`
	CompletionDate string       `json:"completion_date,omitempty"`
}
