package tools

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func createPRArgs() map[string]any {
	return map[string]any{"repo": "repo-a", "create": true, "title": "Add tests", "source_branch": "feature/tests"}
}

func TestCreatePullRequestApproval(t *testing.T) {
	f := newFake()
	args := createPRArgs()
	args["description"] = "**Review** this"
	args["destination_branch"] = "develop"
	args["draft"] = true
	args["close_source_branch"] = true
	args["reviewers"] = []string{"01234567-89ab-cdef-0123-456789abcdef", "{01234567-89ab-cdef-0123-456789abcdee}"}
	out := mustCall(t, connectApproving(t, f), "manage_pull_request", args)
	var result managePullRequestResult
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Status != "created" || result.PullRequest != 42 || result.URL != "https://bitbucket.org/ws/repo-a/pull-requests/42" || len(f.mutationList()) != 1 {
		t.Fatalf("create: %s (%v)", out, err)
	}
	for _, field := range []string{"Add tests", "**Review** this", "develop", "feature/tests", "draft", "close_source_branch", "01234567-89ab-cdef-0123-456789abcdef"} {
		if !strings.Contains(f.pages.openedPage(), field) {
			t.Errorf("approval missing %q", field)
		}
	}
}

func TestCreatePullRequestPayload(t *testing.T) {
	args := createPRArgs()
	args["destination_branch"] = "develop"
	args["description"] = "  **Review** this\n"
	args["reviewers"] = []string{"01234567-89ab-cdef-0123-456789abcdef"}
	args["draft"] = true
	args["close_source_branch"] = true
	policy := Policy{Projects: []string{"APP"}, ConfirmationTools: []string{"run_pipeline"}}
	writes := 0
	cs := connectUUID(t, policy, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"project":{"key":"APP"}}`, fakeSourceUUID)
			return
		}
		writes++
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		for key, want := range map[string]string{
			"title":               `"Add tests"`,
			"source":              `{"branch":{"name":"feature/tests"}}`,
			"destination":         `{"branch":{"name":"develop"}}`,
			"description":         `"  **Review** this\n"`,
			"reviewers":           `[{"uuid":"{01234567-89ab-cdef-0123-456789abcdef}"}]`,
			"draft":               "true",
			"close_source_branch": "true",
		} {
			if string(body[key]) != want {
				t.Errorf("%s = %s, want %s", key, body[key], want)
			}
		}
		_, _ = fmt.Fprint(w, `{"id":7}`)
	})
	mustCall(t, cs, "manage_pull_request", args)
	if writes != 1 {
		t.Fatalf("writes = %d", writes)
	}
}

func TestCreatePullRequestDenied(t *testing.T) {
	for _, policy := range []Policy{{Repositories: []string{"other"}}, {Tools: []string{"*", "!manage_pull_request@repo-a"}}, {Projects: []string{"OTHER"}}} {
		policy.ConfirmationTools = []string{"run_pipeline"}
		cs := connectUUID(t, policy, func(w http.ResponseWriter, r *http.Request) {
			if policy.Projects == nil || r.Method != http.MethodGet {
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
			}
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"project":{"key":"APP"}}`, fakeSourceUUID)
		})
		if _, failed := call(t, cs, "manage_pull_request", createPRArgs()); !failed {
			t.Error("policy failed to block PR creation")
		}
	}
}

func TestCreatePullRequestInvalid(t *testing.T) {
	f := newFake()
	cs := connectApproving(t, f)
	for key, value := range map[string]any{"title": " ", "source_branch": "", "destination_branch": "feature/tests", "reviewers": []string{"bad"}} {
		args := createPRArgs()
		args[key] = value
		if _, failed := call(t, cs, "manage_pull_request", args); !failed || f.pages.served() || len(f.mutationList()) != 0 {
			t.Errorf("accepted invalid %s", key)
		}
	}
}

func TestCreatePullRequestAmbiguousWrite(t *testing.T) {
	for _, status := range []int{201, 500} {
		calls := 0
		cs := connectUUID(t, Policy{ConfirmationTools: []string{"run_pipeline"}}, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"mainbranch":{"name":"main"}}`, fakeSourceUUID)
				return
			}
			calls++
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{}`)
		})
		out, failed := call(t, cs, "manage_pull_request", createPRArgs())
		if !failed || calls != 1 || !strings.Contains(out, "list_pull_requests") {
			t.Fatalf("status %d: %s, calls=%d", status, out, calls)
		}
	}
}

func TestCreatePullRequestPinsTarget(t *testing.T) {
	for _, change := range []string{"repository", "main branch"} {
		t.Run(change, func(t *testing.T) {
			f := newFake()
			cs := connectRetryingItself(t, f)
			args := createPRArgs()
			first, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_pull_request", Arguments: args})
			if err != nil || first.IsError {
				t.Fatalf("approval: %v %v", first, err)
			}
			prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
			if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
				t.Fatal(status)
			}
			if change == "repository" {
				f.repoUUIDs["repo-a"] = fakeTargetUUID
			} else {
				f.mainBranch = "develop"
			}
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_pull_request", Arguments: args, RequestState: first.RequestState, InputResponses: mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}})
			if err != nil || !res.IsError || len(f.mutationList()) != 0 {
				t.Fatalf("target changed: %v %v", res, err)
			}
		})
	}
}

func TestManagePullRequestUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
		want   string
	}{
		{"title", map[string]any{"title": "Updated"}, `{"title":"Updated"}`},
		{"clear", map[string]any{"description": "", "draft": false, "close_source_branch": false, "reviewers": []string{}}, `{"description":"","reviewers":[],"draft":false,"close_source_branch":false}`},
		{"branches", map[string]any{"source_branch": "feat/two", "destination_branch": "next"}, `{"source":{"branch":{"name":"feat/two"}},"destination":{"branch":{"name":"next"}}}`},
		{"reviewers", map[string]any{"reviewers": []string{"01234567-89ab-cdef-0123-456789abcdef"}}, `{"reviewers":[{"uuid":"{01234567-89ab-cdef-0123-456789abcdef}"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			cs := connectUUID(t, Policy{ConfirmationTools: []string{"run_pipeline"}}, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"mainbranch":{"name":"main"}}`, fakeSourceUUID)
					return
				}
				writes++
				if r.Method != http.MethodPut || r.URL.Path != "/2.0/repositories/ws/"+fakeSourceUUID+"/pullrequests/7" {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
				var body json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || string(body) != tc.want {
					t.Errorf("body=%s err=%v", body, err)
				}
				_, _ = fmt.Fprint(w, `{"id":7}`)
			})
			tc.fields["repo"] = "repo-a"
			tc.fields["id"] = 7
			result := decodeResult[managePullRequestResult](t, mustCall(t, cs, "manage_pull_request", tc.fields))
			if result.Status != "updated" || result.PullRequest != 7 || !strings.HasSuffix(result.URL, "/pull-requests/7") || writes != 1 {
				t.Fatalf("result=%+v writes=%d", result, writes)
			}
		})
	}
}

func TestManagePullRequestRejectsInvalidOperations(t *testing.T) {
	cs := connectUUID(t, Policy{}, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	for _, args := range []map[string]any{
		{"repo": "repo-a", "source_branch": "feature", "title": "Test"},
		{"repo": "repo-a", "create": true, "id": 7, "source_branch": "feature", "title": "Test"},
		{"repo": "repo-a", "id": 0, "title": "Test"},
		{"repo": "repo-a", "id": -1, "title": "Test"},
		{"repo": "repo-a", "id": 7},
		{"repo": "repo-a", "id": 7, "title": " "},
		{"repo": "repo-a", "id": 7, "reviewers": []string{"bad"}},
		{"repo": "repo-a", "id": 7, "description": "x", "items": []any{createPRArgs()}},
		{"items": []any{}},
		{"items": []any{createPRArgs(), map[string]any{"repo": "repo-a", "title": "test"}}},
	} {
		if _, failed := call(t, cs, "manage_pull_request", args); !failed {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestManagePullRequestBatchFailure(t *testing.T) {
	writes := 0
	cs := connectUUID(t, Policy{ConfirmationTools: []string{"run_pipeline"}}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"mainbranch":{"name":"main"}}`, fakeSourceUUID)
			return
		}
		writes++
		switch {
		case writes == 1 && r.Method == http.MethodPost:
			_, _ = fmt.Fprint(w, `{"id":9}`)
		case writes == 2 && r.Method == http.MethodPut:
			w.WriteHeader(http.StatusBadRequest)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
	})
	args := map[string]any{"items": []any{createPRArgs(), map[string]any{"repo": "repo-a", "id": 7, "draft": false}, map[string]any{"repo": "repo-a", "id": 8, "draft": true}}}
	out, failed := call(t, cs, "manage_pull_request", args)
	result := decodeResult[managePullRequestResult](t, out)
	if !failed || writes != 2 || result.Status != "partial" || len(result.Results) != 3 || result.Results[0].PullRequest != 9 || result.Results[0].Status != "created" || result.Results[1].Status != "failed" || !strings.Contains(result.Results[1].Error, "400") || result.Results[2].Status != "skipped" {
		t.Fatalf("batch=%s writes=%d", out, writes)
	}
}

func TestManagePullRequestLegacyPolicy(t *testing.T) {
	edit := map[string]any{"repo": "repo-a", "id": 7, "draft": false}
	p := Policy{Tools: []string{"create_pull_request@repo-a"}, ConfirmationTools: []string{"create_pull_request"}}
	if !p.requiresConfirmation("manage_pull_request") || p.check("manage_pull_request", createPRArgs()) != nil {
		t.Fatal("old creation policy was lost")
	}
	if p.check("manage_pull_request", edit) == nil || p.check("manage_pull_request", map[string]any{"items": []any{createPRArgs(), edit}}) == nil {
		t.Fatal("creation rule authorized editing")
	}
	p.Tools = []string{"*", "!create_pull_request@repo-a"}
	if p.check("manage_pull_request", createPRArgs()) == nil || p.check("manage_pull_request", edit) == nil {
		t.Fatal("legacy denial ignored")
	}
}

func TestManagePullRequestApprovalShowsExplicitClears(t *testing.T) {
	f := approvalFake()
	args := map[string]any{"repo": "repo-a", "id": 7, "reviewers": []string{}, "draft": false, "description": ""}
	out := mustCall(t, connectApproving(t, f), "manage_pull_request", args)
	details := html.UnescapeString(f.pages.openedPage())
	for _, field := range []string{`"id": 7`, `"draft": false`, `"reviewers": []`, `"description": ""`, fakeSourceUUID} {
		if !strings.Contains(details, field) {
			t.Errorf("missing approval field %s", field)
		}
	}
	if !strings.Contains(out, `"updated"`) || len(f.mutationList()) != 1 {
		t.Fatal(out)
	}
}
