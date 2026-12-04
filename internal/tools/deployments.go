package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

type deploymentOperation struct {
	Repo            string `json:"repo" jsonschema:"repository slug"`
	Name            string `json:"name" jsonschema:"current name for a lookup or deletion, or the desired name for creation or renaming"`
	Create          bool   `json:"create,omitempty" jsonschema:"create a new environment explicitly"`
	Rename          bool   `json:"rename,omitempty" jsonschema:"rename the existing environment identified by uuid to name"`
	UUID            string `json:"uuid,omitempty" jsonschema:"environment UUID from list_deployments, required for rename: true"`
	Delete          bool   `json:"delete,omitempty" jsonschema:"delete the existing deployment environment explicitly"`
	EnvironmentType string `json:"environment_type,omitempty" jsonschema:"required for creation: Test, Staging or Production"`
}

func (in deploymentOperation) writes() bool {
	return in.Create || in.Delete || in.Rename
}

func (in deploymentOperation) validate() error {
	if strings.TrimSpace(in.Name) == "" || strings.TrimSpace(in.Name) != in.Name {
		return errors.New("a nonempty name without surrounding whitespace is required")
	}
	if in.Create && (in.Rename || in.Delete) || in.Delete && in.Rename {
		return errors.New("use only one of create: true, rename: true or delete: true")
	}
	if in.Rename {
		uuid := braced(in.UUID)
		if !bitbucket.ValidRepositoryUUID(uuid) || in.UUID != uuid && in.UUID != strings.Trim(uuid, "{}") {
			return errors.New("rename: true requires a valid environment UUID")
		}
	} else if in.UUID != "" {
		return errors.New("uuid requires rename: true")
	}
	if !in.Create {
		if in.EnvironmentType != "" {
			return errors.New("environment_type requires create: true")
		}
		return nil
	}
	switch in.EnvironmentType {
	case "Test", "Staging", "Production":
		return nil
	default:
		return errors.New("environment_type must be Test, Staging or Production")
	}
}

func (in deploymentOperation) environment(envs []bitbucket.Environment) (bitbucket.Environment, error) {
	var selected bitbucket.Environment
	uuid := braced(in.UUID)
	for _, env := range envs {
		if in.Create && strings.EqualFold(env.Name, in.Name) {
			return bitbucket.Environment{}, fmt.Errorf("deployment environment %q already exists", in.Name)
		}
		match := env.Name == in.Name
		if in.Rename {
			match = strings.EqualFold(braced(env.UUID), uuid)
		}
		if match {
			if selected.Name != "" || selected.UUID != "" {
				return bitbucket.Environment{}, errors.New("multiple environments match the requested deployment")
			}
			selected = env
		} else if in.Rename && strings.EqualFold(env.Name, in.Name) {
			return bitbucket.Environment{}, fmt.Errorf("deployment environment %q already exists", in.Name)
		}
	}
	if in.Rename && selected.UUID == "" {
		return bitbucket.Environment{}, fmt.Errorf("deployment environment UUID %q not found", in.UUID)
	}
	if !in.Create && selected.Name == "" {
		return bitbucket.Environment{}, fmt.Errorf("deployment environment %q not found", in.Name)
	}
	if in.writes() && !in.Create && !bitbucket.ValidRepositoryUUID(braced(selected.UUID)) {
		return bitbucket.Environment{}, errors.New("bitbucket returned no usable deployment environment UUID")
	}
	return selected, nil
}

func (t *tools) applyDeploymentOperation(ctx, checkCtx context.Context, plan deploymentOperationPlan) (deploymentItemResult, error) {
	in := plan.deploymentOperation
	if in.writes() {
		unlock, err := t.lockRepositoryMutation(checkCtx, in.Repo)
		if err != nil {
			return deploymentItemResult{}, err
		}
		defer unlock()
	}
	var env bitbucket.Environment
	var err error
	// Planning checks for an existing name. Bitbucket returns 409 if that
	// name is taken between planning and creation.
	if !in.Create {
		envs, err := t.bb.CheckedListEnvironments(checkCtx, in.Repo, plan.repository)
		if err != nil {
			return deploymentItemResult{}, err
		}
		env, err = in.environment(envs)
		if err != nil {
			return deploymentItemResult{}, err
		}
		if !in.writes() {
			return deploymentItemResult{Status: "existing", Environment: &env}, nil
		}
		if !strings.EqualFold(braced(env.UUID), plan.EnvironmentUUID) || env.Name != plan.CurrentName {
			return deploymentItemResult{}, errors.New("the deployment environment changed while awaiting approval. Call the tool again")
		}
	}
	if err = checkCtx.Err(); err != nil {
		return deploymentItemResult{}, err
	}
	until, _ := checkCtx.Deadline()
	writeCtx := bitbucket.WithWriteDeadline(ctx, until)
	out := deploymentItemResult{Environment: &env}
	switch {
	case in.Create:
		env, err = t.bb.CreateEnvironment(writeCtx, in.Repo, plan.repository, in.Name, in.EnvironmentType)
		out.Status = "created"
	case in.Delete:
		err = t.bb.DeleteEnvironment(writeCtx, in.Repo, plan.repository, plan.EnvironmentUUID)
		out.Status = "deleted"
	default:
		err = t.bb.RenameEnvironment(writeCtx, in.Repo, plan.repository, plan.EnvironmentUUID, in.Name)
		out.Status, out.RequestedName = "rename_requested", in.Name
	}
	if err != nil {
		return deploymentItemResult{}, err
	}
	t.log.InfoContext(ctx, "changed deployment environment", "repo", in.Repo, "environment", env.UUID, "status", out.Status)
	return out, nil
}
