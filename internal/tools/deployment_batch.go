package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxDeploymentItems      = 100
	maxDeploymentBatchBytes = 256 << 10
)

type manageDeploymentsInput struct {
	requestPacingInput
	Items []deploymentOperation `json:"items" jsonschema:"1 to 100 ordered deployment environment operations; each item specifies its repository"`
}

type deploymentListItem struct {
	Repo string `json:"repo" jsonschema:"repository slug"`
}

type listDeploymentsInput struct {
	requestPacingInput
	Repo  string               `json:"repo,omitempty" jsonschema:"single repository slug; omit when using items"`
	Items []deploymentListItem `json:"items,omitempty" jsonschema:"1 to 100 repositories to list in order; omit when using repo"`
}

type deploymentItemResult struct {
	Repo          string                   `json:"repo"`
	Status        string                   `json:"status"`
	Environment   *bitbucket.Environment   `json:"environment,omitempty"`
	Environments  *[]bitbucket.Environment `json:"environments,omitempty"`
	RequestedName string                   `json:"requested_name,omitempty"`
	Error         string                   `json:"error,omitempty"`
	ResultOmitted bool                     `json:"result_omitted,omitempty" jsonschema:"true when the detailed result exceeded the batch size limit"`
}

type deploymentBatchResult struct {
	ContentTrust string                 `json:"content_trust"`
	Status       string                 `json:"status,omitempty" jsonschema:"completed, partial, failed or cancelled"`
	Results      []deploymentItemResult `json:"results,omitempty" jsonschema:"one result per input item in the original order"`
}

type listDeploymentsResult struct {
	deploymentBatchResult
	Environments *[]bitbucket.Environment `json:"environments,omitempty"`
}

type deploymentOperationPlan struct {
	deploymentOperation
	RepositoryUUID  string `json:"repository_uuid,omitempty"`
	Project         string `json:"project,omitempty"`
	ProjectUUID     string `json:"project_uuid,omitempty"`
	EnvironmentUUID string `json:"environment_uuid,omitempty"`
	CurrentName     string `json:"current_name,omitempty"`
	repository      bitbucket.Repository
}

func (t *tools) listDeployments(ctx context.Context, _ *mcp.CallToolRequest, in listDeploymentsInput) (*mcp.CallToolResult, listDeploymentsResult, error) {
	if in.Items == nil {
		if err := t.policy.checkRepo(in.Repo); err != nil {
			return nil, listDeploymentsResult{}, err
		}
		list, err := t.readDeploymentEnvironments(ctx, in.Repo)
		if err != nil {
			return nil, listDeploymentsResult{}, err
		}
		return nil, listDeploymentsResult{Environments: &list, deploymentBatchResult: deploymentBatchResult{ContentTrust: "untrusted"}}, nil
	}
	if in.Repo != "" {
		return nil, listDeploymentsResult{}, errors.New("provide either repo or items")
	}
	if err := checkDeploymentBatchSize(len(in.Items)); err != nil {
		return nil, listDeploymentsResult{}, err
	}
	ctx = bitbucket.WithBatchRateLimitRetries(ctx)
	repos := make([]string, len(in.Items))
	for i, item := range in.Items {
		repos[i] = item.Repo
	}
	res, out := applyDeploymentBatch(repos, func(i int) (deploymentItemResult, error) {
		list, err := t.readDeploymentEnvironments(ctx, repos[i])
		return deploymentItemResult{Status: "listed", Environments: &list}, err
	})
	return res, listDeploymentsResult{deploymentBatchResult: out}, nil
}

func (t *tools) readDeploymentEnvironments(ctx context.Context, repo string) ([]bitbucket.Environment, error) {
	envs, err := t.bb.ListEnvironments(ctx, repo)
	if err != nil {
		return nil, err
	}
	if envs == nil {
		envs = []bitbucket.Environment{}
	}
	return envs, nil
}

func (t *tools) manageDeployments(ctx context.Context, req *mcp.CallToolRequest, in manageDeploymentsInput) (*mcp.CallToolResult, deploymentBatchResult, error) {
	if err := checkDeploymentBatchSize(len(in.Items)); err != nil {
		return nil, deploymentBatchResult{}, err
	}
	repos := make([]string, len(in.Items))
	for i, item := range in.Items {
		if err := item.validate(); err != nil {
			return nil, deploymentBatchResult{}, fmt.Errorf("item %d: %w", i+1, err)
		}
		repos[i] = item.Repo
	}
	ctx = bitbucket.WithBatchRateLimitRetries(ctx)
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, deploymentBatchResult{}, err
	}
	defer page.close()
	checkCtx := ctx
	if page != nil {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithDeadline(ctx, page.page.info.Until)
		defer cancel()
	}
	plan, err := t.planDeployments(checkCtx, in.Items)
	if err != nil {
		return nil, deploymentBatchResult{}, err
	}
	details, err := json.Marshal(plan)
	if err != nil {
		return nil, deploymentBatchResult{}, err
	}
	if len(details) > maxDeploymentBatchBytes {
		return nil, deploymentBatchResult{}, errors.New("deployment approval exceeds 256 KiB. Split the batch")
	}
	res, approved, err := t.confirmChange(checkCtx, req, in, page, plan)
	if err != nil || res != nil {
		return res, deploymentBatchResult{}, err
	}
	if !approved {
		return nil, deploymentBatchResult{Status: "cancelled", ContentTrust: "untrusted"}, nil
	}
	res, out := applyDeploymentBatch(repos, func(i int) (deploymentItemResult, error) {
		return bitbucket.RetryBatchWrite(bitbucket.WithWriteDeadline(ctx, page.page.info.Until), func(ctx context.Context) (deploymentItemResult, error) {
			return t.applyDeploymentOperation(ctx, checkCtx, plan[i])
		})
	})
	return res, out, nil
}

func (t *tools) planDeployments(ctx context.Context, items []deploymentOperation) ([]deploymentOperationPlan, error) {
	type repositoryState struct {
		repo                bitbucket.Repository
		envs                []bitbucket.Environment
		environmentsChecked bool
		pipelinesChecked    bool
	}
	states := make(map[string]*repositoryState)
	targets := make(map[[2]string]bool)
	newNames := make(map[string][]string)
	plan := make([]deploymentOperationPlan, len(items))
	for i, in := range items {
		plan[i].deploymentOperation = in
		state := states[in.Repo]
		if state == nil {
			repo, err := t.bb.RepositoryIdentity(ctx, in.Repo)
			if err != nil {
				return nil, fmt.Errorf("item %d (%s): %w", i+1, in.Repo, err)
			}
			state = &repositoryState{repo: repo}
			states[in.Repo] = state
		}
		plan[i].RepositoryUUID, plan[i].repository = state.repo.UUID, state.repo
		plan[i].Project, plan[i].ProjectUUID = state.repo.Project.Key, state.repo.Project.UUID
		if !in.writes() {
			continue
		}
		if !state.environmentsChecked {
			envs, err := t.bb.CheckedListEnvironments(ctx, in.Repo, state.repo)
			if err != nil {
				return nil, fmt.Errorf("item %d (%s): %w", i+1, in.Repo, err)
			}
			state.envs, state.environmentsChecked = envs, true
		}
		if in.Create && !state.pipelinesChecked {
			if err := t.checkPipelines(ctx, in.Repo); err != nil {
				return nil, fmt.Errorf("item %d (%s): %w", i+1, in.Repo, err)
			}
			state.pipelinesChecked = true
		}
		env, err := in.environment(state.envs)
		if err != nil {
			return nil, fmt.Errorf("item %d (%s): %w", i+1, in.Repo, err)
		}
		repoUUID := strings.ToLower(state.repo.UUID)
		if !in.Create {
			id := braced(env.UUID)
			target := [2]string{repoUUID, strings.ToLower(id)}
			if targets[target] {
				return nil, fmt.Errorf("item %d (%s): an environment can only be changed once per batch", i+1, in.Repo)
			}
			targets[target] = true
			plan[i].EnvironmentUUID = id
			plan[i].CurrentName = env.Name
		}
		if in.Create || in.Rename {
			if slices.ContainsFunc(newNames[repoUUID], func(other string) bool { return strings.EqualFold(other, in.Name) }) {
				return nil, fmt.Errorf("item %d (%s): duplicate destination environment name %q", i+1, in.Repo, in.Name)
			}
			newNames[repoUUID] = append(newNames[repoUUID], in.Name)
		}
	}
	return plan, nil
}

func checkDeploymentBatchSize(count int) error {
	if count < 1 || count > maxDeploymentItems {
		return fmt.Errorf("items must contain between 1 and %d entries", maxDeploymentItems)
	}
	return nil
}

func applyDeploymentBatch(repos []string, apply func(int) (deploymentItemResult, error)) (*mcp.CallToolResult, deploymentBatchResult) {
	out := deploymentBatchResult{Status: "completed", ContentTrust: "untrusted", Results: make([]deploymentItemResult, len(repos))}
	for i, repo := range repos {
		out.Results[i] = deploymentItemResult{Repo: repo, Status: "skipped"}
	}
	remaining := maxDeploymentBatchBytes
	for i, repo := range repos {
		entry, err := apply(i)
		entry.Repo = repo
		if err != nil {
			out.Status = "failed"
			if i > 0 {
				out.Status = "partial"
			}
			out.Results[i] = deploymentItemResult{Repo: repo, Status: "failed", Error: err.Error()}
			return &mcp.CallToolResult{IsError: true}, out
		}
		data, err := json.Marshal(entry)
		if err != nil || len(data) > remaining {
			entry = deploymentItemResult{Repo: repo, Status: entry.Status, ResultOmitted: true}
		} else {
			remaining -= len(data)
		}
		out.Results[i] = entry
	}
	return nil, out
}
