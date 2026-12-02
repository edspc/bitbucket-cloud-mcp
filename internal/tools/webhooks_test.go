package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRepositoryWebhookOperations(t *testing.T) {
	const repoUUID = "{01234567-89ab-cdef-0123-456789abcdef}"
	const hookUUID = "{abcdef01-2345-6789-abcd-ef0123456789}"
	const repo = "/2.0/repositories/ws/repo-a"
	const pinned = "/2.0/repositories/ws/" + repoUUID + "/hooks"
	hook := map[string]any{
		"uuid": hookUUID, "url": "https://user:password@example.com/webhook/path-marker?token=hidden",
		"description": "Previous", "active": true, "events": []string{"repo:push"}, "secret_set": true, "secret": "never-return-this",
	}
	var writes []string
	cs := connectUUID(t, Policy{ConfirmationTools: []string{"delete_variable"}, Repositories: []string{"repo-a"}, Projects: []string{}}, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if r.Method == http.MethodGet {
			switch path {
			case repo:
				writeJSON(w, map[string]string{"uuid": repoUUID, "slug": "repo-a"})
			case repo + "/hooks":
				if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("pagelen") != "1" {
					t.Errorf("bad pagination query: %s", r.URL.RawQuery)
				}
				writeJSON(w, map[string]any{"values": []any{hook}, "next": "https://other.invalid/page/3"})
			case repo + "/hooks/" + hookUUID, pinned + "/" + hookUUID:
				writeJSON(w, hook)
			default:
				t.Errorf("unexpected GET %s", path)
			}
			return
		}
		var got, want map[string]any
		switch {
		case r.Method == http.MethodPost && path == pinned:
			want = map[string]any{"url": "https://example.com/webhook", "description": "CI", "active": true, "events": []any{"repo:push"}}
		case r.Method == http.MethodPut && path == pinned+"/"+hookUUID:
			want = map[string]any{"url": hook["url"], "events": []any{"repo:push"}}
			if len(writes) == 1 {
				want["active"], want["description"] = true, "Renamed"
			} else {
				want["active"], want["description"], want["secret"] = false, "", nil
			}
		case r.Method == http.MethodDelete && path == pinned+"/"+hookUUID:
			writes = append(writes, r.Method)
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			t.Errorf("unexpected write %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s payload = %#v, want %#v, error = %v", r.Method, got, want, err)
		}
		writes = append(writes, r.Method)
		writeJSON(w, hook)
	})
	run := func(tool string, args map[string]any) manageRepositoryResult {
		t.Helper()
		result := mustCall(t, cs, tool, map[string]any{"repo": "repo-a", "webhook": args})
		for _, secret := range []string{"password", "token=hidden", "never-return-this"} {
			if strings.Contains(result, secret) {
				t.Fatal("secret leaked into webhook result")
			}
		}
		return decodeResult[manageRepositoryResult](t, result)
	}
	out := run("get_repository", map[string]any{"page": 2, "limit": 1})
	if out.Webhooks == nil || len(*out.Webhooks) != 1 || out.NextPage != 3 ||
		(*out.Webhooks)[0].URL != "https://example.com/webhook/path-marker" || !(*out.Webhooks)[0].URLRedacted ||
		(*out.Webhooks)[0].URLRedaction != "query" || !strings.Contains((*out.Webhooks)[0].URLNotice, "truncated") {
		t.Fatalf("unexpected webhook page: %+v", out)
	}
	out = run("get_repository", map[string]any{"uuid": hookUUID, "url_redaction": "path+query"})
	if out.Webhook == nil || out.Webhook.UUID != hookUUID || !out.Webhook.SecretSet ||
		out.Webhook.URL != "https://example.com" || !out.Webhook.URLRedacted || out.Webhook.URLRedaction != "path+query" {
		t.Fatalf("unexpected webhook: %+v", out)
	}
	run("manage_repository", map[string]any{"action": "create", "set_secret": false, "settings": map[string]any{
		"url": "https://example.com/webhook", "description": "CI", "active": true, "events": []string{"repo:push"},
	}})
	run("manage_repository", map[string]any{"action": "update", "uuid": hookUUID, "settings": map[string]any{
		"description": "Renamed",
	}})
	run("manage_repository", map[string]any{"action": "update", "uuid": hookUUID, "remove_secret": true, "settings": map[string]any{
		"active": false, "description": "",
	}})
	out = run("manage_repository", map[string]any{"action": "delete", "uuid": hookUUID})
	if out.DeletedWebhookUUID != hookUUID || !reflect.DeepEqual(writes, []string{"POST", "PUT", "PUT", "DELETE"}) {
		t.Fatalf("unexpected delete result: %+v, writes = %v", out, writes)
	}
}

func TestWebhookSigningSecretRequiresBrowser(t *testing.T) {
	cs := connectUUID(t, Policy{ConfirmationTools: []string{"delete_variable"}}, func(w http.ResponseWriter, r *http.Request) {
		t.Error("default signed creation reached Bitbucket without secret entry")
		w.WriteHeader(http.StatusBadRequest)
	})
	out, failed := call(t, cs, "manage_repository", map[string]any{"repo": "repo-a", "webhook": map[string]any{
		"action":   "create",
		"settings": map[string]any{"url": "https://example.com/hooks", "description": "CI", "active": false, "events": []string{"repo:push"}},
	}})
	if !failed || !strings.Contains(out, "URL elicitation") {
		t.Fatalf("secret entry was bypassed: %s", out)
	}
}

func TestWebhookCreationCollectsSecretBeforeCheckingMixedBatch(t *testing.T) {
	const hookUUID = "{abcdef01-2345-6789-abcd-ef0123456789}"
	const destination = "https://example.com/previous?route=hidden"
	forEachProtocol(t, func(t *testing.T, version string) {
		f := newFake()
		var reads, writes, prompts atomic.Int32
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				reads.Add(1)
				if serveBatchRepo(w, r) {
					return
				}
				if r.URL.Path == batchRepoPath+fakeSourceUUID+"/hooks/"+hookUUID {
					writeJSON(w, bitbucket.Webhook{UUID: hookUUID, URL: destination, Events: []string{"repo:push"}})
					return
				}
			}
			if r.Method == http.MethodPost || r.Method == http.MethodPut {
				writes.Add(1)
				var fields bitbucket.WebhookWrite
				if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
					t.Error(err)
				}
				if r.Method == http.MethodPost && (fields.Secret == nil || *fields.Secret != "test-signing-value") {
					t.Error("creation did not receive the secret entered on the first page")
				}
				if r.Method == http.MethodPut && (fields.URL == nil || *fields.URL != destination || fields.Secret != nil) {
					t.Error("update did not preserve the saved destination and signing secret")
				}
				writeJSON(w, bitbucket.Webhook{UUID: hookUUID, URL: destination})
				return
			}
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		})
		respond := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			var values url.Values
			if prompts.Add(1) == 1 {
				if reads.Load() != 0 {
					t.Error("Bitbucket was queried before asking for the signing secret")
				}
				values = url.Values{"webhook_secret_1": {"test-signing-value"}}
			} else if reads.Load() == 0 || writes.Load() != 0 {
				t.Error("second approval must follow preflight and precede every write")
			}
			if status := f.pages.submit(req.Params.URL, values); status != http.StatusSeeOther {
				t.Errorf("approval returned %d", status)
			}
			if shown := f.pages.openedPage(); strings.Contains(shown, "route=hidden") || strings.Contains(shown, "test-signing-value") {
				t.Error("approval exposed server-side secrets")
			}
			return &mcp.ElicitResult{Action: "accept"}, nil
		}
		cs := connectWith(t, f, clientOptions(respond), version)
		f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{handler}}, bitbucket.Config{Workspace: "ws"})
		out := mustCall(t, cs, "manage_repository", map[string]any{
			"repo": "repo-a", "actions": []map[string]any{
				{"webhook": map[string]any{
					"action": "create", "settings": map[string]any{"url": "https://example.com/new", "description": "New", "active": true, "events": []string{"repo:push"}},
				}},
				{"webhook": map[string]any{"action": "update", "uuid": hookUUID, "settings": map[string]any{"description": "Renamed"}}},
			},
		})
		if prompts.Load() != 2 || writes.Load() != 2 || strings.Contains(out, "route=hidden") || strings.Contains(out, "test-signing-value") {
			t.Fatalf("mixed batch prompts = %d, writes = %d", prompts.Load(), writes.Load())
		}
	})
}

func TestWebhookCreateReportsProgressBeforeTheNextWrite(t *testing.T) {
	const createdUUID = "{abcdef01-2345-6789-abcd-ef0123456789}"
	f := newFake()
	progress := make(chan mcp.ProgressNotificationParams, 2)
	u := &fakeUser{pages: f.pages, action: "accept", values: url.Values{"webhook_secret_1": {"browser-secret"}}}
	opts := clientOptions(u.elicit)
	opts.ProgressNotificationHandler = func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
		progress <- *req.Params
	}
	cs := connectWith(t, f, opts, "")
	f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == strings.TrimSuffix(batchRepoPath, "/") {
			writeJSON(w, map[string]any{"values": []bitbucket.Repository{
				{UUID: fakeTargetUUID, Slug: "repo-b"},
				{UUID: fakeSourceUUID, Slug: "repo-a"},
			}})
			return
		}
		if r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Path == batchRepoPath+fakeTargetUUID+"/hooks" {
			select {
			case sent := <-progress:
				if sent.ProgressToken != "webhook-create" || sent.Progress != 1 || sent.Total != 2 ||
					!strings.Contains(sent.Message, "repo-a") || !strings.Contains(sent.Message, createdUUID) || strings.Contains(sent.Message, "hidden") {
					t.Errorf("unexpected first progress notification: %+v", sent)
				}
			case <-r.Context().Done():
				t.Error("next webhook POST started before delivery of the previous result")
				w.WriteHeader(http.StatusRequestTimeout)
				return
			}
		}
		writeJSON(w, bitbucket.Webhook{UUID: createdUUID, URL: "https://example.com/hook?hidden=secret"})
	})}}, bitbucket.Config{Workspace: "ws"})
	params := &mcp.CallToolParams{Name: "manage_repository", Arguments: map[string]any{
		"repos": []string{"repo-a", "repo-b"}, "webhook": map[string]any{
			"action": "create", "settings": map[string]any{"url": "https://example.com/hook", "description": "CI", "active": true, "events": []string{"repo:push"}},
		},
	}}
	params.SetProgressToken("webhook-create")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, params)
	if err != nil || res.IsError {
		t.Fatalf("creation failed: %+v, %v", res, err)
	}
	out := decodeResult[manageRepositoryResult](t, res.Content[0].(*mcp.TextContent).Text)
	if len(out.Results) != 2 || out.Results[0].CreatedWebhookUUID != createdUUID || out.Results[1].CreatedWebhookUUID != createdUUID {
		t.Fatalf("final result lacks per-webhook creation outcomes: %+v", out)
	}
	select {
	case sent := <-progress:
		if sent.Progress != 2 || !strings.Contains(sent.Message, "repo-b") {
			t.Errorf("unexpected final progress notification: %+v", sent)
		}
	case <-ctx.Done():
		t.Fatal("second webhook creation did not send progress")
	}
}

func TestWebhookServerRedactionCannotBeLoosenedByTheTool(t *testing.T) {
	cs := connectUUID(t, Policy{WebhookURLRedaction: "path+query"}, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"values": []bitbucket.Webhook{{URL: "https://example.com:8443/path-secret?query=hidden#fragment"}}})
	})
	result := mustCall(t, cs, "get_repository", map[string]any{
		"repo": "repo-a", "webhook": map[string]any{"url_redaction": "query"},
	})
	out := decodeResult[repositoryActionResult](t, result)
	if out.Webhooks == nil || len(*out.Webhooks) != 1 || (*out.Webhooks)[0].URL != "https://example.com:8443" ||
		!(*out.Webhooks)[0].URLRedacted || (*out.Webhooks)[0].URLRedaction != "path+query" {
		t.Fatalf("server redaction was bypassed: %s", result)
	}
}

func TestReadOnlyWebhookRespectsRepositoryPolicy(t *testing.T) {
	cs := connectUUID(t, Policy{ReadOnly: true, Repositories: []string{"repo-b"}}, func(http.ResponseWriter, *http.Request) {
		t.Error("repository denied by policy reached Bitbucket")
	})
	_, failed := call(t, cs, "get_repository", map[string]any{"repo": "repo-a", "webhook": map[string]any{}})
	if !failed {
		t.Fatal("webhook read bypassed repository policy")
	}
}

func TestWebhookApprovalRejectsChangedHiddenDestination(t *testing.T) {
	const repo = "/2.0/repositories/ws/repo-a"
	const hookUUID = "{abcdef01-2345-6789-abcd-ef0123456789}"
	f := newFake()
	cs := connectRetryingItself(t, f)
	destination := "https://example.com/hook?route=hidden-before"
	f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == repo:
			writeJSON(w, map[string]string{"uuid": "{01234567-89ab-cdef-0123-456789abcdef}", "slug": "repo-a"})
		case r.Method == http.MethodGet && r.URL.Path == batchRepoPath+"{01234567-89ab-cdef-0123-456789abcdef}/hooks/"+hookUUID:
			writeJSON(w, map[string]any{"uuid": hookUUID, "url": destination, "active": false})
		default:
			t.Errorf("unexpected request after destination changed: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})}}, bitbucket.Config{Workspace: "ws"})
	args := map[string]any{"repo": "repo-a", "webhook": map[string]any{
		"action": "update", "uuid": hookUUID, "settings": map[string]any{"active": true},
	}}
	first, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_repository", Arguments: args})
	if err != nil || first.IsError {
		t.Fatalf("initial approval: %+v, %v", first, err)
	}
	if strings.Contains(f.pages.openedPage(), "hidden-before") {
		t.Fatal("hidden destination leaked into approval")
	}
	destination = "https://example.com/hook?route=hidden-after"
	prompt := first.InputRequests[secretsInputID].(*mcp.ElicitParams)
	if status := f.pages.submit(prompt.URL, nil); status != http.StatusSeeOther {
		t.Fatal(status)
	}
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_repository", Arguments: args,
		RequestState:   first.RequestState,
		InputResponses: mcp.InputResponseMap{secretsInputID: &mcp.ElicitResult{Action: "accept"}},
	})
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "webhook changed") {
		t.Fatalf("changed destination was not rejected: %+v, %v", result, err)
	}
}
