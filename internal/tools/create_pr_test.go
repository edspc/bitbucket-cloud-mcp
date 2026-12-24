package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func createPRArgs() map[string]any {
	return map[string]any{"repo": "repo-a", "title": "Add tests", "source_branch": "feature/tests"}
}

func TestCreatePullRequestApproval(t *testing.T) {
	f := newFake()
	args := createPRArgs()
	args["description"] = "**Review** this"
	args["destination_branch"] = "develop"
	args["draft"] = true
	args["close_source_branch"] = true
	args["reviewers"] = []string{"01234567-89ab-cdef-0123-456789abcdef", "{01234567-89ab-cdef-0123-456789abcdee}"}
	out := mustCall(t, connectApproving(t, f), "create_pull_request", args)
	var result createPullRequestResult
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
	mustCall(t, cs, "create_pull_request", args)
	if writes != 1 {
		t.Fatalf("writes = %d", writes)
	}
}

func TestCreatePullRequestDenied(t *testing.T) {
	for _, policy := range []Policy{{Repositories: []string{"other"}}, {Tools: []string{"*", "!create_pull_request@repo-a"}}, {Projects: []string{"OTHER"}}} {
		policy.ConfirmationTools = []string{"run_pipeline"}
		cs := connectUUID(t, policy, func(w http.ResponseWriter, r *http.Request) {
			if policy.Projects == nil || r.Method != http.MethodGet {
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
			}
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q,"project":{"key":"APP"}}`, fakeSourceUUID)
		})
		if _, failed := call(t, cs, "create_pull_request", createPRArgs()); !failed {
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
		if _, failed := call(t, cs, "create_pull_request", args); !failed || f.pages.served() || len(f.mutationList()) != 0 {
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
		out, failed := call(t, cs, "create_pull_request", createPRArgs())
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
			first, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "create_pull_request", Arguments: args})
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
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "create_pull_request", Arguments: args, RequestState: first.RequestState, InputResponses: mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}})
			if err != nil || !res.IsError || len(f.mutationList()) != 0 {
				t.Fatalf("target changed: %v %v", res, err)
			}
		})
	}
}
