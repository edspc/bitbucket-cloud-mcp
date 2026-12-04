package tools

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

func unsignedWebhookBatch(repos []string) map[string]any {
	return map[string]any{"repos": repos, "webhook": map[string]any{
		"action": "create", "set_secret": false,
		"settings": map[string]any{"url": "https://example.invalid/hooks", "description": "CI", "active": true, "events": []string{"repo:push"}},
	}}
}

func TestWebhookBatchRetriesOnlyRefusedCreate(t *testing.T) {
	targets := []bitbucket.Repository{{Slug: "repo-a", UUID: fakeSourceUUID}, {Slug: "repo-b", UUID: fakeTargetUUID}}
	first := batchRepoPath + fakeSourceUUID + "/hooks"
	second := batchRepoPath + fakeTargetUUID + "/hooks"
	list := strings.TrimSuffix(batchRepoPath, "/")
	var requests []string
	var refused bool
	cs := connectUUID(t, Policy{ConfirmationTools: []string{"delete_variable"}}, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch r.Method + " " + r.URL.Path {
		case "GET " + list:
			writeJSON(w, map[string]any{"values": targets})
		case "GET " + batchRepoPath + "repo-b":
			writeJSON(w, targets[1])
		case "POST " + first:
			writeJSON(w, bitbucket.Webhook{UUID: fakeSourceUUID})
		case "POST " + second:
			if !refused {
				refused = true
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			writeJSON(w, bitbucket.Webhook{UUID: fakeTargetUUID})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	out := decodeResult[manageRepositoryResult](t, mustCall(t, cs, "manage_repository", unsignedWebhookBatch([]string{"repo-a", "repo-b"})))
	want := []string{"GET " + list, "POST " + first, "POST " + second, "GET " + batchRepoPath + "repo-b", "POST " + second}
	if !slices.Equal(requests, want) || out.Status != "completed" || len(out.Results) != 2 {
		t.Fatalf("requests = %v, result = %+v", requests, out)
	}
}

func TestWebhookCreateBulkPreflightRequestCount(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped=%t", scoped), func(t *testing.T) {
			const count = 10
			const fields = "uuid,slug,project.key,project.uuid"
			policy := Policy{ConfirmationTools: []string{"delete_variable"}}
			if scoped {
				policy.Repositories = []string{"repo-0"}
				policy.Projects = []string{"APP"}
			}
			var repos, want []string
			var targets []bitbucket.Repository
			want = append(want, "list")
			for i := range count {
				repo := fmt.Sprintf("repo-%d", i)
				uuid := fmt.Sprintf("{00000000-0000-4000-8000-%012x}", i)
				target := bitbucket.Repository{Slug: repo, UUID: uuid}
				target.Project.Key = "APP"
				if i == 0 {
					target.Project.Key = "OPS"
				}
				repos = append(repos, repo)
				targets = append(targets, target)
				if scoped && i > 0 {
					want = append(want, repo)
				}
				want = append(want, uuid+"/hooks")
			}
			var got []string
			cs := connectUUID(t, policy, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == strings.TrimSuffix(batchRepoPath, "/") {
					got = append(got, "list")
					query := r.URL.Query()
					for _, repo := range repos {
						if !strings.Contains(query.Get("q"), fmt.Sprintf("slug = %q", repo)) {
							t.Errorf("preflight failed to filter target %q", repo)
						}
					}
					writeJSON(w, map[string]any{"values": targets})
					return
				}
				path := strings.TrimPrefix(r.URL.Path, batchRepoPath)
				got = append(got, path)
				for _, target := range targets {
					if r.Method == http.MethodGet && path == target.Slug && r.URL.Query().Get("fields") == fields {
						writeJSON(w, target)
						return
					}
					if r.Method == http.MethodPost && path == target.UUID+"/hooks" {
						writeJSON(w, bitbucket.Webhook{UUID: target.UUID})
						return
					}
				}
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
			})
			result := decodeResult[manageRepositoryResult](t, mustCall(t, cs, "manage_repository", unsignedWebhookBatch(repos)))
			if result.Status != "completed" || len(result.Results) != count || !slices.Equal(got, want) {
				t.Fatalf("got %d requests %v, want %d requests %v", len(got), got, len(want), want)
			}
		})
	}
}

func TestWebhookCreateBlocksProjectMoveAfterBulkPreflight(t *testing.T) {
	for _, movedBeforePreflight := range []bool{false, true} {
		t.Run(fmt.Sprintf("movedBeforePreflight=%t", movedBeforePreflight), func(t *testing.T) {
			first := bitbucket.Repository{Slug: "repo-a", UUID: fakeSourceUUID}
			second := bitbucket.Repository{Slug: "repo-b", UUID: fakeTargetUUID}
			first.Project.Key, second.Project.Key = "APP", "APP"
			if movedBeforePreflight {
				second.Project.Key = "OPS"
			}
			var writes int
			cs := connectUUID(t, Policy{Projects: []string{"APP"}, ConfirmationTools: []string{"delete_variable"}}, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == strings.TrimSuffix(batchRepoPath, "/"):
					writeJSON(w, map[string]any{"values": []bitbucket.Repository{first, second}})
				case r.Method == http.MethodGet && r.URL.Path == batchRepoPath+"repo-b":
					writeJSON(w, second)
				case r.Method == http.MethodPost && r.URL.Path == batchRepoPath+fakeSourceUUID+"/hooks":
					writes++
					second.Project.Key = "OPS"
					writeJSON(w, bitbucket.Webhook{UUID: fakeSourceUUID})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			result, failed := call(t, cs, "manage_repository", unsignedWebhookBatch([]string{"repo-a", "repo-b"}))
			if !failed || !strings.Contains(result, "project is not allowed") {
				t.Fatalf("project move was not rejected: %s", result)
			}
			if movedBeforePreflight && writes != 0 || !movedBeforePreflight && (writes != 1 || !strings.Contains(result, `"status":"partial"`)) {
				t.Fatalf("unexpected writes after project move: %d", writes)
			}
		})
	}
}
