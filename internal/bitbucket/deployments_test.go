package bitbucket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestDeleteEnvironmentRechecksRepositoryIdentity(t *testing.T) {
	const replacementUUID = "{dddddddd-dddd-4ddd-8ddd-dddddddddddd}"
	c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/2.0/repositories/ws/repo-a" {
			t.Errorf("unexpected request for the replaced repository: %s %s", r.Method, r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q}`, replacementUUID)
	})
	if err := c.DeleteEnvironment(t.Context(), "repo-a", Repository{UUID: testRepoUUID}, "{cccccccc-cccc-4ccc-8ccc-cccccccccccc}"); err == nil {
		t.Fatal("repository replacement did not block deletion")
	}
}

func TestCreateDeploymentEnvironment(t *testing.T) {
	c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/2.0/repositories/ws/repo-a" {
			_, _ = fmt.Fprintf(w, `{"slug":"repo-a","uuid":%q}`, testRepoUUID)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/2.0/repositories/ws/"+testRepoUUID+"/environments" {
			t.Errorf("request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["type"] != "deployment_environment" || body["name"] != "Preview" || body["environment_type"].(map[string]any)["name"] != "Test" {
			t.Errorf("body: %v", body)
		}
		_, _ = w.Write([]byte(`{"uuid":"{environment-id}","name":"Preview"}`))
	})
	env, err := c.CreateEnvironment(context.Background(), "repo-a", Repository{UUID: testRepoUUID}, "Preview", "Test")
	if err != nil || env.UUID != "{environment-id}" {
		t.Fatalf("environment: %+v, %v", env, err)
	}
}

func TestDeploymentCollectionFiltersLocallyAndPreservesStatus(t *testing.T) {
	c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pagelen") != "50" || r.URL.Path != "/2.0/repositories/ws/repo-a/deployments" {
			t.Errorf("query: %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"values":[{"uuid":"other", "environment":{"uuid":"{other}"}},{"uuid":"wanted","environment":{"uuid":"{env-id}"},"state":{"name":"COMPLETED","status":{"name":"SUCCESSFUL"}}}]}`))
	})
	ds, err := c.ListDeployments(context.Background(), "repo-a", "{env-id}", 50)
	if err != nil || len(ds.Values) != 1 || ds.Values[0].UUID != "wanted" || ds.Values[0].State.Status.Name != "SUCCESSFUL" {
		t.Fatalf("deployments: %+v %v", ds, err)
	}
}
