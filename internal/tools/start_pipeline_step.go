package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

type startPipelineStepInput struct {
	pipelineRef
	Step string `json:"step" jsonschema:"UUID of a resumable step from get_pipeline or watch_pipeline"`
}

func (t *tools) startPipelineStep(ctx context.Context, req *mcp.CallToolRequest, in startPipelineStepInput) (*mcp.CallToolResult, statusResult, error) {
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, statusResult{}, err
	}
	defer page.close()
	ref := in.pipelineRef
	if err = ref.validate(); err != nil {
		return nil, statusResult{}, err
	}
	if strings.HasPrefix(ref.Pipeline, "{") && !bitbucket.ValidRepositoryUUID(ref.Pipeline) {
		return nil, statusResult{}, errors.New("pipeline must be a build number or UUID")
	}
	stepUUID := braced(in.Step)
	if !bitbucket.ValidRepositoryUUID(stepUUID) || in.Step != stepUUID && in.Step != strings.Trim(stepUUID, "{}") {
		return nil, statusResult{}, errors.New("step must be a step UUID from get_pipeline or watch_pipeline")
	}

	checkCtx := ctx
	if page != nil {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithDeadline(ctx, page.page.info.Until)
		defer cancel()
	}
	repo, err := t.bb.RepositoryIdentity(checkCtx, ref.Repo)
	if err != nil {
		return nil, statusResult{}, err
	}
	pipeline, err := t.bb.GetPipeline(checkCtx, ref.Repo, ref.Pipeline)
	if err != nil {
		return nil, statusResult{}, err
	}
	pipelineUUID := braced(pipeline.UUID)
	if !bitbucket.ValidRepositoryUUID(pipelineUUID) {
		return nil, statusResult{}, errors.New("bitbucket returned no usable pipeline UUID")
	}
	if t.policy.Refs != nil {
		refType := pipeline.Target.RefType
		if refType == "annotated_tag" {
			refType = "tag"
		}
		if pipeline.Target.RefName == "" || refType != "branch" && refType != "tag" {
			return nil, statusResult{}, errors.New("could not verify the pipeline branch or tag against the server policy")
		}
		if err = t.policy.checkRef(refType, pipeline.Target.RefName); err != nil {
			return nil, statusResult{}, err
		}
	}
	step, err := t.bb.GetResumablePipelineStep(checkCtx, ref.Repo, repo, pipelineUUID, stepUUID)
	if err != nil {
		return nil, statusResult{}, err
	}
	details := struct {
		Repo           string `json:"repo"`
		RepositoryUUID string `json:"repository_uuid"`
		Project        string `json:"project,omitempty"`
		ProjectUUID    string `json:"project_uuid,omitempty"`
		PipelineUUID   string `json:"pipeline_uuid"`
		BuildNumber    int    `json:"build_number"`
		RefType        string `json:"ref_type,omitempty"`
		RefName        string `json:"ref_name,omitempty"`
		StepUUID       string `json:"step_uuid"`
		StepName       string `json:"step_name,omitempty"`
	}{
		Repo: ref.Repo, RepositoryUUID: repo.UUID, Project: repo.Project.Key, ProjectUUID: repo.Project.UUID,
		PipelineUUID: pipelineUUID, BuildNumber: pipeline.BuildNumber,
		RefType: pipeline.Target.RefType, RefName: pipeline.Target.RefName, StepUUID: stepUUID, StepName: step.Name,
	}
	res, approved, err := t.confirmChange(checkCtx, req, in, page, details)
	if err != nil || res != nil {
		return res, statusResult{}, err
	}
	if !approved {
		return nil, statusResult{Status: "cancelled", Message: "the user declined to start this step"}, nil
	}
	if err = t.bb.StartPipelineStep(bitbucket.WithWriteDeadline(ctx, page.page.info.Until), ref.Repo, repo, pipelineUUID, stepUUID); err != nil {
		return nil, statusResult{}, err
	}
	return nil, statusResult{
		Status:  "start_requested",
		Message: fmt.Sprintf("Bitbucket accepted the step start for pipeline #%d. Use get_pipeline or watch_pipeline to follow its execution", pipeline.BuildNumber),
	}, nil
}
