package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/edspc/go-bitbucket-cloud"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Policy is operator configuration, never a tool argument. Repository, project and ref
// lists allow all when nil and deny all when empty. With both repository and project lists,
// a repository either list allows is allowed. Tool lists use defaults when empty and accept
// "*" for every tool. Ref limits apply to runs, manual step starts and schedules.
type Policy struct {
	LocalBrowser        bool // open local approval pages without client URL elicitation
	ReadOnly            bool
	WebhookURLRedaction string // query by default, path+query to restrict webhook results to the origin
	APIProxyEnabled     bool   // operator opt-in; never a tool argument
	Repositories        []string
	Projects            []string // exact project keys or UUIDs, checked by the client against live repository metadata
	Tools               []string // allow/deny rules: tool, !tool, tool@repo, !tool@repo; * matches all tools
	ConfirmationTools   []string // empty confirms writes; otherwise exact names or "*"
	Refs                []string // exact "branch:<name>" or "tag:<name>" entries
}

func (p Policy) checkRepo(repo string) error {
	if !bitbucket.ValidRepositorySlug(repo) {
		return errors.New("repo must be a repository slug, without path segments")
	}
	// With project limits, an unlisted repository may still be in an allowed project; the
	// Bitbucket client checks that before every request to it.
	if p.Repositories != nil && p.Projects == nil && !slices.Contains(p.Repositories, repo) {
		return errors.New("repository is not allowed by the server policy")
	}
	return nil
}

// allowsListed applies to a repository from a listing, with the project the listing shows, the
// rule that checkRepo and the client's project check apply to a request naming it.
func (p Policy) allowsListed(slug, projectKey, projectUUID string) bool {
	if p.checkRepo(slug) != nil {
		return false
	}
	if p.Projects == nil {
		return true
	}
	return slices.Contains(p.Repositories, slug) ||
		projectKey != "" && slices.Contains(p.Projects, projectKey) ||
		projectUUID != "" && slices.Contains(p.Projects, projectUUID)
}

func (p Policy) checkRef(kind, name string) error {
	if p.Refs != nil && !slices.Contains(p.Refs, kind+":"+name) {
		return errors.New("ref is not allowed by the server policy")
	}
	return nil
}

func (p Policy) check(name string, in any) error {
	if p.ReadOnly && isWriteTool(name) {
		return errors.New("tool is disabled in read-only mode")
	}
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var args struct {
		Repo   string   `json:"repo"`
		Create bool     `json:"create"`
		Repos  []string `json:"repos"`
		Source string   `json:"source_repo"`
		Target string   `json:"target_repo"`
		Scope  string   `json:"scope"`
		Branch string   `json:"branch"`
		Tag    string   `json:"tag"`
		Items  []struct {
			Repo   string `json:"repo"`
			Create bool   `json:"create"`
			Rename bool   `json:"rename"`
			Delete bool   `json:"delete"`
		} `json:"items"`
	}
	if err = json.Unmarshal(data, &args); err != nil {
		return err
	}
	repos := args.Repos
	for _, repo := range []string{args.Repo, args.Source, args.Target} {
		if repo != "" {
			repos = append(repos, repo)
		}
	}
	var restrictedChanges []string
	if name == "manage_pull_request" && !args.Create && args.Repo != "" {
		restrictedChanges = append(restrictedChanges, args.Repo)
	}
	for _, item := range args.Items {
		repos = append(repos, item.Repo)
		if item.Rename || item.Delete || name == "manage_pull_request" && !item.Create {
			restrictedChanges = append(restrictedChanges, item.Repo)
		}
	}
	for _, repo := range repos {
		if err = p.checkRepo(repo); err != nil {
			return err
		}
	}
	if err = p.checkTool(name, repos, restrictedChanges); err != nil {
		return err
	}
	if args.Scope == scopeWorkspace && (p.Repositories != nil || p.Projects != nil) {
		return errors.New("workspace variables are not allowed by the server policy when repository access is restricted")
	}
	if name == "run_pipeline" || name == "add_schedule" {
		if args.Branch != "" {
			return p.checkRef("branch", args.Branch)
		}
		if args.Tag != "" {
			return p.checkRef("tag", args.Tag)
		}
	}
	return nil
}

func guarded[In, Out any](t *tools, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	call := func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if err := t.policy.check(req.Params.Name, in); err != nil {
			var out Out
			return nil, out, fmt.Errorf("%w; nothing changed", err)
		}
		ctx, err := t.paceRequests(ctx, req, in)
		if err != nil {
			var out Out
			return nil, out, err
		}
		write := isWriteTool(req.Params.Name)
		if args, ok := any(in).(manageRepositoryInput); ok {
			// Batches handle their own approval across all actions, including reads.
			write = args.batch() || args.writes()
		}
		if !write && len(t.policy.ConfirmationTools) > 0 && t.policy.requiresConfirmation(req.Params.Name) {
			page, err := t.claimSecrets(req, in)
			if err != nil {
				var out Out
				return nil, out, err
			}
			defer page.close()
			res, approved, err := t.confirmChange(ctx, req, in, page, in)
			if err != nil || res != nil {
				var out Out
				return res, out, err
			}
			if !approved {
				var out Out
				return nil, out, errors.New("the operation was not approved")
			}
		}
		return handler(ctx, req, in)
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := call(ctx, req, in)
		if !t.policy.LocalBrowser {
			return res, out, err
		}
		for err == nil && res != nil && res.InputRequests[secretsInputID] != nil {
			params, ok := res.InputRequests[secretsInputID].(*mcp.ElicitParams)
			if !ok || params.Mode != "url" {
				return nil, out, errors.New("invalid local approval request; nothing changed")
			}
			if t.openBrowser == nil {
				err = errors.New("system browser is unavailable")
			} else {
				err = t.openBrowser(ctx, params.URL)
			}
			if err != nil {
				if page := t.takePending(res.RequestState); page != nil {
					page.close()
				}
				return nil, out, errors.New("cannot open the system browser for local approval; nothing changed")
			}
			retry := *req
			retryParams := *req.Params
			retry.Params = &retryParams
			retry.Params.RequestState = res.RequestState
			// This accepts only opening the page. The handler still waits for the browser's approval form.
			retry.Params.InputResponses = mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}
			res, out, err = call(ctx, &retry, in)
		}
		return res, out, err
	}
}

func (p Policy) requiresConfirmation(name string) bool {
	if len(p.ConfirmationTools) > 0 {
		return slices.ContainsFunc(p.ConfirmationTools, func(tool string) bool {
			return tool == "*" || canonicalToolName(tool) == name
		})
	}
	return isWriteTool(name)
}

func (p Policy) requiresCallConfirmation(name string, in any) bool {
	if args, ok := in.(manageRepositoryInput); ok && len(p.ConfirmationTools) == 0 {
		return slices.ContainsFunc(args.selectedActions(), repositoryAction.writes)
	}
	if args, ok := in.(manageDeploymentsInput); ok && len(p.ConfirmationTools) == 0 {
		return slices.ContainsFunc(args.Items, deploymentOperation.writes)
	}
	if name == "api_request" && len(p.ConfirmationTools) == 0 {
		if request, ok := in.(apiRequestInput); ok {
			return request.Method != "GET" && request.Method != "HEAD" && request.Method != "OPTIONS"
		}
	}
	return p.requiresConfirmation(name)
}

func isWriteTool(name string) bool {
	switch name {
	case "api_request", "store_secret", "link_repos_by_key", "link_repos_by_token", "set_variable", "delete_variable", "run_pipeline", "start_pipeline_step", "stop_pipeline", "add_schedule", "delete_schedule", "manage_deployments", "manage_repository", "manage_pull_request", "create_pull_request_comment":
		return true
	}
	return false
}
