package tools

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func deploymentArgs(items ...map[string]any) map[string]any {
	return map[string]any{"items": items}
}

func TestListDeploymentsInReadOnlyMode(t *testing.T) {
	const path = "/2.0/repositories/ws/repo-a/environments"
	var requests int
	cs := connectUUID(t, Policy{ReadOnly: true, Repositories: []string{"repo-a"}}, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodGet || r.URL.Path != path {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		switch r.URL.Query().Get("page") {
		case "":
			writeJSON(w, map[string]any{
				"values": []bitbucket.Environment{{UUID: fakeSourceUUID, Name: "Staging"}},
				"next":   "https://api.bitbucket.org" + path + "?page=2",
			})
		case "2":
			writeJSON(w, map[string]any{"values": []bitbucket.Environment{{UUID: fakeTargetUUID, Name: "Production"}}})
		default:
			t.Error("unexpected page")
		}
	})
	out := decodeResult[listDeploymentsResult](t, mustCall(t, cs, "list_deployments", map[string]any{"repo": "repo-a"}))
	if out.Environments == nil || len(*out.Environments) != 2 || (*out.Environments)[0].Name != "Staging" || (*out.Environments)[1].UUID != fakeTargetUUID ||
		out.ContentTrust != "untrusted" || requests != 2 {
		t.Fatalf("list result = %+v after %d requests", out, requests)
	}
	if _, failed := call(t, cs, "list_deployments", map[string]any{"repo": "repo-b"}); !failed || requests != 2 {
		t.Fatal("repository policy allowed an unlisted deployment collection")
	}
}

func TestListDeploymentBatchReturnsEnvironmentsInOrder(t *testing.T) {
	var paths []string
	cs := connectUUID(t, Policy{ReadOnly: true}, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		name := "Staging"
		if r.URL.Path == batchRepoPath+"repo-b/environments" {
			name = "Production"
		}
		writeJSON(w, map[string]any{"values": []bitbucket.Environment{{Name: name}}})
	})
	out := decodeResult[listDeploymentsResult](t, mustCall(t, cs, "list_deployments", deploymentArgs(
		map[string]any{"repo": "repo-b"}, map[string]any{"repo": "repo-a"},
	)))
	wantPaths := []string{batchRepoPath + "repo-b/environments", batchRepoPath + "repo-a/environments"}
	if !slices.Equal(paths, wantPaths) || out.Status != "completed" || len(out.Results) != 2 {
		t.Fatalf("paths = %v, result = %+v", paths, out)
	}
	for i, wantName := range []string{"Production", "Staging"} {
		item := out.Results[i]
		if item.Status != "listed" || item.Environments == nil || len(*item.Environments) != 1 || (*item.Environments)[0].Name != wantName {
			t.Fatalf("unexpected result for item %d: %+v", i, item)
		}
	}
}

func TestListDeploymentBatchRetriesOnlyRateLimitedPage(t *testing.T) {
	const collection = batchRepoPath + "repo-a/environments"
	const first = collection + "?pagelen=100"
	const next = collection + "?page=2"
	const second = batchRepoPath + "repo-b/environments?pagelen=100"
	var requests []string
	cs := connectUUID(t, Policy{ReadOnly: true}, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.RequestURI()
		requests = append(requests, path)
		switch {
		case path == first:
			writeJSON(w, map[string]any{
				"values": []bitbucket.Environment{{Name: "Staging"}},
				"next":   "https://api.bitbucket.org" + next,
			})
		case path == next && len(requests) == 2:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		case path == next || path == second:
			writeJSON(w, map[string]any{"values": []bitbucket.Environment{{Name: "Production"}}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	out := decodeResult[listDeploymentsResult](t, mustCall(t, cs, "list_deployments", deploymentArgs(
		map[string]any{"repo": "repo-a"}, map[string]any{"repo": "repo-b"},
	)))
	if want := []string{first, next, next, second}; !slices.Equal(requests, want) ||
		out.Status != "completed" || len(out.Results) != 2 || out.Results[0].Environments == nil || len(*out.Results[0].Environments) != 2 {
		t.Fatalf("requests = %v, result = %+v", requests, out)
	}
}

func TestDeploymentBatchesCheckAllRepositoriesBeforeRequests(t *testing.T) {
	for _, tool := range []string{"manage_deployments", "list_deployments"} {
		t.Run(tool, func(t *testing.T) {
			cs := connectUUID(t, Policy{Tools: []string{"*", "!" + tool + "@repo-b"}}, func(http.ResponseWriter, *http.Request) {
				t.Error("batch with a denied repository reached Bitbucket")
			})
			items := []map[string]any{{"repo": "repo-a"}, {"repo": "repo-b"}}
			if tool == "manage_deployments" {
				for _, item := range items {
					item["name"] = "Staging"
				}
			}
			if out, failed := call(t, cs, tool, deploymentArgs(items...)); !failed || !strings.Contains(out, "denied") {
				t.Fatalf("expected repository-specific denial, got %s", out)
			}
		})
	}
}

func TestDeploymentCreateBatchListsOnceAndReturnsUpstreamConflict(t *testing.T) {
	const repo = batchRepoPath + "repo-a"
	const pinnedEnvironments = batchRepoPath + fakeSourceUUID + "/environments"
	var requests []string
	var creates int
	cs := connectUUID(t, Policy{ConfirmationTools: []string{"delete_variable"}}, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if serveBatchRepo(w, r) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + pinnedEnvironments:
			writeJSON(w, map[string]any{"values": []bitbucket.Environment{}})
		case "GET " + repo + "/pipelines_config":
			writeJSON(w, map[string]bool{"enabled": true})
		case "POST " + pinnedEnvironments:
			creates++
			if creates == 2 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			writeJSON(w, bitbucket.Environment{UUID: fakeTargetUUID, Name: "Preview"})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	result, failed := call(t, cs, "manage_deployments", deploymentArgs(
		map[string]any{"repo": "repo-a", "name": "Preview", "create": true, "environment_type": "Test"},
		map[string]any{"repo": "repo-a", "name": "Taken", "create": true, "environment_type": "Test"},
	))
	out := decodeResult[deploymentBatchResult](t, result)
	want := []string{
		"GET " + repo, "GET " + repo, "GET " + pinnedEnvironments, "GET " + repo + "/pipelines_config",
		"GET " + repo, "POST " + pinnedEnvironments,
		"GET " + repo, "POST " + pinnedEnvironments,
	}
	if !failed || !slices.Equal(requests, want) || out.Status != "partial" || len(out.Results) != 2 ||
		out.Results[0].Status != "created" || out.Results[1].Status != "failed" || !strings.Contains(out.Results[1].Error, "409") {
		t.Fatalf("requests = %v, failed = %t, result = %+v", requests, failed, out)
	}
}

func TestManageDeploymentBatchConfirmsAllItemsAndReportsPartialFailure(t *testing.T) {
	const envUUID = "{cccccccc-cccc-4ccc-8ccc-cccccccccccc}"
	f := newFake()
	f.envs["repo-b"] = []bitbucket.Environment{{UUID: envUUID, Name: "Staging"}}
	cs := connectRetryingItself(t, f)
	upstream := f.handler(t)
	var deletes int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes++
			if r.URL.Path != batchRepoPath+fakeTargetUUID+"/environments/"+envUUID {
				t.Errorf("unexpected delete path %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		upstream.ServeHTTP(w, r)
	})
	f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{handler}}, bitbucket.Config{Workspace: "ws"})
	params := &mcp.CallToolParams{Name: "manage_deployments", Arguments: deploymentArgs(
		map[string]any{"repo": "repo-a", "name": "Preview", "create": true, "environment_type": "Test"},
		map[string]any{"repo": "repo-b", "name": "Staging", "delete": true},
		map[string]any{"repo": "repo-a", "name": "Skipped", "create": true, "environment_type": "Test"},
	)}
	first, err := cs.CallTool(t.Context(), params)
	if err != nil || first.IsError || len(first.InputRequests) != 1 || len(f.mutationList()) != 0 || deletes != 0 {
		t.Fatalf("unexpected approval response: %+v, %v", first, err)
	}
	prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
	if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
		t.Fatalf("approval form status = %d", status)
	}
	if shown := f.pages.openedPage(); !strings.Contains(shown, fakeSourceUUID) || !strings.Contains(shown, fakeTargetUUID) ||
		!strings.Contains(shown, envUUID) || !strings.Contains(shown, "Skipped") {
		t.Fatal("the approval omitted part of the batch")
	}
	params.RequestState = first.RequestState
	params.InputResponses = mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}
	res, err := cs.CallTool(t.Context(), params)
	if err != nil || !res.IsError || deletes != 1 || res.StructuredContent == nil || len(res.Content) != 1 {
		t.Fatalf("expected delete to fail after creation: %+v, %v", res, err)
	}
	out := decodeResult[deploymentBatchResult](t, res.Content[0].(*mcp.TextContent).Text)
	if out.Status != "partial" || len(out.Results) != 3 || out.Results[0].Status != "created" ||
		out.Results[1].Status != "failed" || !strings.Contains(out.Results[1].Error, "403") || out.Results[2].Status != "skipped" {
		t.Fatalf("unexpected partial result: %+v", out)
	}
	wantWrites := []string{"POST " + batchRepoPath + fakeSourceUUID + "/environments"}
	if writes := f.mutationList(); !slices.Equal(writes, wantWrites) {
		t.Fatalf("writes = %v, want %v", writes, wantWrites)
	}
}

func TestDeploymentBatchLookupRejectsReplacedRepository(t *testing.T) {
	const repo = batchRepoPath + "repo-b"
	const replacementUUID = "{dddddddd-dddd-4ddd-8ddd-dddddddddddd}"
	f := newFake()
	cs := connectRetryingItself(t, f)
	upstream := f.handler(t)
	var created bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo && created:
			writeJSON(w, bitbucket.Repository{UUID: replacementUUID, Slug: "repo-b"})
		case r.Method == http.MethodGet &&
			(r.URL.Path == repo+"/environments" || r.URL.Path == batchRepoPath+fakeTargetUUID+"/environments"):
			t.Error("lookup reached an environment endpoint after the repository identity changed")
			w.WriteHeader(http.StatusBadRequest)
		default:
			upstream.ServeHTTP(w, r)
			if r.Method == http.MethodPost && r.URL.Path == batchRepoPath+fakeSourceUUID+"/environments" {
				created = true
			}
		}
	})
	f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{handler}}, bitbucket.Config{Workspace: "ws"})
	params := &mcp.CallToolParams{Name: "manage_deployments", Arguments: deploymentArgs(
		map[string]any{"repo": "repo-a", "name": "Preview", "create": true, "environment_type": "Test"},
		map[string]any{"repo": "repo-b", "name": "Production"},
	)}
	first, err := cs.CallTool(t.Context(), params)
	if err != nil || first.IsError || len(first.InputRequests) != 1 {
		t.Fatalf("approval = %+v, error = %v", first, err)
	}
	prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
	if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
		t.Fatalf("approval form status = %d", status)
	}
	if !strings.Contains(f.pages.openedPage(), fakeTargetUUID) {
		t.Fatal("approval omitted the lookup repository UUID")
	}
	params.RequestState = first.RequestState
	params.InputResponses = mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}
	res, err := cs.CallTool(t.Context(), params)
	if err != nil || !res.IsError || !created {
		t.Fatalf("result = %+v, error = %v, created = %t", res, err, created)
	}
	out := decodeResult[deploymentBatchResult](t, res.Content[0].(*mcp.TextContent).Text)
	if out.Status != "partial" || len(out.Results) != 2 || out.Results[0].Status != "created" ||
		out.Results[1].Status != "failed" || !strings.Contains(out.Results[1].Error, "repository identity or project changed") {
		t.Fatalf("unexpected batch result: %+v", out)
	}
}

func TestManageDeploymentConfirmsRenameAndDelete(t *testing.T) {
	const envUUID = "{cccccccc-cccc-4ccc-8ccc-cccccccccccc}"
	const replacementUUID = "{dddddddd-dddd-4ddd-8ddd-dddddddddddd}"
	for _, tc := range []struct {
		name       string
		deleteEnv  bool
		replaceEnv bool
	}{
		{name: "rename"},
		{name: "delete", deleteEnv: true},
		{name: "replacement", deleteEnv: true, replaceEnv: true},
		{name: "rename target replaced", replaceEnv: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			cs := connectRetryingItself(t, f)
			current := envUUID
			var writes int
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveBatchRepo(w, r) {
					return
				}
				if r.Method == http.MethodGet && r.URL.Path == batchRepoPath+fakeSourceUUID+"/environments" {
					writeJSON(w, map[string]any{"values": []bitbucket.Environment{{UUID: current, Name: "Staging"}}})
					return
				}
				writes++
				wantPath := batchRepoPath + fakeSourceUUID + "/environments/" + envUUID
				wantMethod, wantBody, status := http.MethodDelete, "", http.StatusNoContent
				if !tc.deleteEnv {
					wantPath += "/changes"
					wantMethod, wantBody, status = http.MethodPost, `{"change":{"name":"Preview"}}`, http.StatusAccepted
				}
				var body string
				if r.Body != nil {
					data, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					body = string(data)
				}
				if r.Method != wantMethod || r.URL.Path != wantPath || body != wantBody {
					t.Errorf("write = %s %s (%q)", r.Method, r.URL.Path, body)
				}
				w.WriteHeader(status)
			})
			f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{handler}}, bitbucket.Config{Workspace: "ws"})
			args := map[string]any{"repo": "repo-a", "name": "Staging"}
			wantStatus, wantName := "rename_requested", "Preview"
			if tc.deleteEnv {
				args["delete"] = true
				wantStatus, wantName = "deleted", ""
			} else {
				args["name"] = "Preview"
				args["uuid"] = envUUID
				args["rename"] = true
			}
			params := &mcp.CallToolParams{Name: "manage_deployments", Arguments: deploymentArgs(args)}
			first, err := cs.CallTool(t.Context(), params)
			if err != nil || first.IsError || len(first.InputRequests) != 1 || writes != 0 {
				t.Fatalf("approval = %+v, error = %v, writes = %d", first, err, writes)
			}
			prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
			if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
				t.Fatalf("approval form status = %d", status)
			}
			if shown := f.pages.openedPage(); !strings.Contains(shown, fakeSourceUUID) || !strings.Contains(shown, envUUID) {
				t.Fatal("approval omitted the repository or environment UUID")
			}
			if shown := f.pages.openedPage(); !tc.deleteEnv && (!strings.Contains(shown, "Staging") || !strings.Contains(shown, "Preview")) {
				t.Fatal("rename approval did not show both names")
			}
			if tc.replaceEnv {
				current = replacementUUID
			}
			params.RequestState = first.RequestState
			params.InputResponses = mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}}
			res, err := cs.CallTool(t.Context(), params)
			if tc.replaceEnv {
				if err != nil || !res.IsError || writes != 0 {
					t.Fatalf("approved a different environment: %+v, %v, writes = %d", res, err, writes)
				}
				return
			}
			if err != nil || res.IsError || writes != 1 {
				t.Fatalf("result = %+v, error = %v, writes = %d", res, err, writes)
			}
			out := decodeResult[deploymentBatchResult](t, res.Content[0].(*mcp.TextContent).Text)
			if len(out.Results) != 1 {
				t.Fatalf("unexpected deployment change result %+v", out)
			}
			item := out.Results[0]
			if item.Status != wantStatus || item.RequestedName != wantName || item.Environment == nil || item.Environment.UUID != envUUID {
				t.Fatalf("unexpected deployment change result %+v", out)
			}
		})
	}
}

func TestManageDeploymentRejectsConflictingOperations(t *testing.T) {
	cs := connectUUID(t, Policy{}, func(http.ResponseWriter, *http.Request) {
		t.Error("conflicting deployment operations reached Bitbucket")
	})
	for _, args := range []map[string]any{
		{"repo": "repo-a", "name": "Preview", "delete": true, "rename": true, "uuid": fakeSourceUUID},
		{"repo": "repo-a", "name": "Preview", "create": true, "rename": true, "uuid": fakeSourceUUID},
		{"repo": "repo-a", "name": "Staging", "create": true, "delete": true},
		{"repo": "repo-a", "name": "Preview", "rename": true},
		{"repo": "repo-a", "name": "Preview", "rename": true, "uuid": "invalid"},
		{"repo": "repo-a", "name": "Staging", "uuid": fakeSourceUUID},
	} {
		if out, failed := call(t, cs, "manage_deployments", deploymentArgs(args)); !failed {
			t.Fatalf("invalid deployment arguments accepted: %s", out)
		}
	}
}
