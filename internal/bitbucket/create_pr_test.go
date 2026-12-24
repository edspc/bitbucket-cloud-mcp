package bitbucket

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestCreatePullRequestDefaults(t *testing.T) {
	c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q}`, testRepoUUID)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/2.0/repositories/ws/"+testRepoUUID+"/pullrequests" {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		if user, token, ok := r.BasicAuth(); !ok || user != testEmail || token != testToken {
			t.Error("missing shared auth")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 5 || string(body["destination"]) != `{"branch":{"name":"main"}}` || string(body["title"]) != `"Test"` || string(body["source"]) != `{"branch":{"name":"feature"}}` || string(body["draft"]) != "false" || string(body["close_source_branch"]) != "false" {
			t.Errorf("unexpected body %s, %v", body, err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"id":42}`)
	})
	body := PullRequestCreate{Title: "Test"}
	body.Source.Branch.Name = "feature"
	body.Destination.Branch.Name = "main"
	id, err := c.CreatePullRequest(t.Context(), "repo-a", Repository{UUID: testRepoUUID}, body)
	if err != nil || id != 42 {
		t.Fatalf("id=%d err=%v", id, err)
	}
}
