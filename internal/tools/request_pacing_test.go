package tools

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManageRepositoryRequestInterval(t *testing.T) {
	const interval = 20 * time.Millisecond
	var starts []time.Time
	cs := connectUUID(t, Policy{}, func(w http.ResponseWriter, r *http.Request) {
		starts = append(starts, time.Now())
		if !serveBatchRepo(w, r) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	args := map[string]any{"repos": []string{"repo-a", "repo-b"}, "request_interval_ms": 60001}
	if result, failed := call(t, cs, "manage_repository", args); !failed || !strings.Contains(result, "request_interval_ms") || len(starts) != 0 {
		t.Fatal("invalid request interval reached Bitbucket")
	}
	args["request_interval_ms"] = interval.Milliseconds()
	out := decodeResult[manageRepositoryResult](t, mustCall(t, cs, "manage_repository", args))
	if out.Status != "completed" || len(starts) != 4 {
		t.Fatalf("batch completed %d requests with status %q", len(starts), out.Status)
	}
	for i := 1; i < len(starts); i++ {
		if gap := starts[i].Sub(starts[i-1]); gap < interval-time.Millisecond {
			t.Errorf("request %d started after %s, expected at least %s", i+1, gap, interval)
		}
	}
	list, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"manage_repository": true, "watch_pipeline": true, "get_file": true, "search_code": true}
	for _, tool := range list.Tools {
		if want[tool.Name] {
			schema := tool.InputSchema.(map[string]any)
			if _, advertised := schema["properties"].(map[string]any)["request_interval_ms"]; !advertised {
				t.Errorf("tool %s does not advertise request_interval_ms", tool.Name)
			}
			delete(want, tool.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("tools missing from discovery: %v", want)
	}
}
