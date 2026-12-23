package bitbucket

import (
	"fmt"
	"net/http"
	"testing"
)

func TestStartPipelineStepHandlesAcceptedAndConflict(t *testing.T) {
	const pipelineUUID = "{aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa}"
	const stepUUID = "{bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb}"
	const repo = "/2.0/repositories/ws/repo-a"
	const stepPath = "/2.0/repositories/ws/" + testRepoUUID + "/pipelines/" + pipelineUUID + "/steps/" + stepUUID
	for _, status := range []int{http.StatusAccepted, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var writes int
			c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == repo:
					_, _ = fmt.Fprintf(w, `{"uuid":%q,"slug":"repo-a"}`, testRepoUUID)
				case r.Method == http.MethodGet && r.URL.Path == stepPath:
					_, _ = fmt.Fprintf(w, `{"uuid":%q,"state":{"name":"PENDING","stage":{"name":"HALTED"}}}`, stepUUID)
				case r.Method == http.MethodPost && r.URL.Path == stepPath+"/start":
					writes++
					if r.Body != nil || r.URL.RawQuery != "" {
						t.Error("resume request must have an empty body and query")
					}
					w.Header().Set("Location", APIURL+"/repositories/ws/repo-a/pipelines/"+pipelineUUID+"/steps/"+stepUUID)
					w.WriteHeader(status)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			err := c.StartPipelineStep(t.Context(), "repo-a", Repository{UUID: testRepoUUID}, pipelineUUID, stepUUID)
			if writes != 1 || status == http.StatusAccepted && err != nil || status == http.StatusConflict && !IsStatus(err, status) {
				t.Fatalf("status = %d, writes = %d, error = %v", status, writes, err)
			}
		})
	}
}
