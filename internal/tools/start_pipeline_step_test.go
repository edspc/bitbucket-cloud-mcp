package tools

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

const resumableStepUUID = "{bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb}"

func TestStartPipelineStepConfirmsResolvedTarget(t *testing.T) {
	forEachProtocol(t, func(t *testing.T, version string) {
		f := newFake()
		p := f.addRun("repo-a", running(), bitbucket.Step{UUID: resumableStepUUID, Name: "Deploy",
			State: bitbucket.State{Name: "PENDING", Stage: &bitbucket.StateDetail{Name: "PAUSED"}}})
		user := &fakeUser{pages: f.pages, action: "accept", values: url.Values{}}
		cs := connectWith(t, f, clientOptions(user.elicit), version)
		args := map[string]any{"repo": "repo-a", "pipeline": "1", "step": strings.Trim(resumableStepUUID, "{}")}
		out := decodeResult[statusResult](t, mustCall(t, cs, "start_pipeline_step", args))
		if out.Status != "start_requested" {
			t.Fatalf("result = %+v", out)
		}
		for _, want := range []string{fakeSourceUUID, p.UUID, resumableStepUUID, "Deploy", "main"} {
			if !strings.Contains(f.pages.openedPage(), want) {
				t.Fatalf("approval page omitted %s", want)
			}
		}
		want := []string{"POST /2.0/repositories/ws/" + fakeSourceUUID + "/pipelines/" + p.UUID + "/steps/" + resumableStepUUID + "/start"}
		if got := f.mutationList(); !slices.Equal(got, want) {
			t.Fatalf("writes = %v, want %v", got, want)
		}
	})
}

func TestStartPipelineStepAppliesTagPolicyToAnnotatedTags(t *testing.T) {
	for _, tc := range []struct {
		tag     string
		allowed bool
	}{{"v2", true}, {"v1", false}} {
		t.Run(tc.tag, func(t *testing.T) {
			f := newFake()
			p := f.addRun("repo-a", running(), bitbucket.Step{UUID: resumableStepUUID,
				State: bitbucket.State{Name: "PENDING", Stage: &bitbucket.StateDetail{Name: "PAUSED"}}})
			p.Target = bitbucket.RefTarget("annotated_tag", tc.tag, "")
			policy := Policy{Refs: []string{"tag:v2"}, ConfirmationTools: []string{"run_pipeline"}}
			cs := connectClient(t, newTestServer(t, f, policy), clientOptions(nil), "")
			out, failed := call(t, cs, "start_pipeline_step", map[string]any{"repo": "repo-a", "pipeline": p.UUID, "step": resumableStepUUID})
			writes := f.mutationList()
			if tc.allowed {
				if failed || !strings.Contains(out, "start_requested") || len(writes) != 1 {
					t.Fatalf("allowed annotated tag did not start: %s, writes = %v", out, writes)
				}
			} else if !failed || !strings.Contains(out, "ref is not allowed") || len(writes) != 0 {
				t.Fatalf("denied annotated tag reached start: %s, writes = %v", out, writes)
			}
		})
	}
}

func TestStartPipelineStepRechecksTargetAfterBrowserWait(t *testing.T) {
	for _, change := range []string{"step state", "repository UUID"} {
		t.Run(change, func(t *testing.T) {
			f := newFake()
			p := f.addRun("repo-a", running(), bitbucket.Step{UUID: resumableStepUUID,
				State: bitbucket.State{Name: "PENDING", Stage: &bitbucket.StateDetail{Name: "HALTED"}}})
			cs := connectRetryingItself(t, f)
			args := map[string]any{"repo": "repo-a", "pipeline": p.UUID, "step": resumableStepUUID}
			first, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "start_pipeline_step", Arguments: args})
			if err != nil || first.IsError || len(first.InputRequests) != 1 || len(f.mutationList()) != 0 {
				t.Fatalf("initial approval = %+v, error = %v", first, err)
			}
			prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
			done := retryWaitingForBrowser(t, cs, "start_pipeline_step", args, first)
			want := "repository identity or project changed"
			f.mu.Lock()
			if change == "step state" {
				f.steps[p.UUID][0].State = running()
				want = "Current state is"
			} else {
				f.repoUUIDs["repo-a"] = fakeTargetUUID
			}
			f.mu.Unlock()
			if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
				t.Fatalf("approval form status = %d", status)
			}
			select {
			case result := <-done:
				if !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, want) || len(f.mutationList()) != 0 {
					t.Fatalf("result = %+v, writes = %v", result, f.mutationList())
				}
			case <-time.After(time.Second):
				t.Fatal("start request did not finish")
			}
		})
	}
}

func TestStartPipelineStepRejectsIneligibleOrUnauthorizedStep(t *testing.T) {
	for _, tc := range []struct {
		name, step, branch, stage, want string
		policy                          Policy
	}{
		{name: "invalid UUID", step: "../start", want: "step must be a step UUID"},
		{name: "unknown step", step: fakeSourceUUID, want: "404"},
		{name: "unpaused pending step", step: resumableStepUUID, want: "Current state is"},
		{name: "repository policy", step: resumableStepUUID, stage: "PAUSED", policy: Policy{Repositories: []string{"repo-b"}}, want: "repository is not allowed"},
		{name: "project policy", step: resumableStepUUID, stage: "PAUSED", policy: Policy{Projects: []string{"OTHER"}}, want: "project is not allowed"},
		{name: "tool policy", step: resumableStepUUID, stage: "PAUSED", policy: Policy{Tools: []string{"!start_pipeline_step@repo-a"}}, want: "tool is denied"},
		{name: "ref policy", step: resumableStepUUID, branch: "release", stage: "HALTED", policy: Policy{Refs: []string{"branch:main"}}, want: "ref is not allowed"},
		{name: "browser confirmation", step: resumableStepUUID, stage: "HALTED", want: "URL elicitation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			p := f.addRun("repo-a", running(), bitbucket.Step{UUID: resumableStepUUID,
				State: bitbucket.State{Name: "PENDING", Stage: &bitbucket.StateDetail{Name: tc.stage}}})
			if tc.branch != "" {
				p.Target = bitbucket.RefTarget("branch", tc.branch, "")
			}
			cs := connectClient(t, newTestServer(t, f, tc.policy), clientOptions(nil), "")
			out, failed := call(t, cs, "start_pipeline_step", map[string]any{"repo": "repo-a", "pipeline": "1", "step": tc.step})
			if !failed || !strings.Contains(out, tc.want) || f.pages.served() || len(f.mutationList()) != 0 {
				t.Fatalf("failed = %v, result = %s, writes = %v", failed, out, f.mutationList())
			}
		})
	}
}
