package tools

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

func TestAPIProxyNotRegisteredByDefault(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cs := connectUUID(t, Policy{APIProxyEnabled: enabled}, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"ok":true}`)
		})
		list, err := cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range list.Tools {
			if tool.Name == "api_request" {
				found = true
				if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
					t.Fatal("proxy annotations promise read-only behavior")
				}
				if !strings.Contains(tool.Description, "Never put secrets in readable fields") {
					t.Fatal("proxy description does not tell the model to avoid readable fields")
				}
			}
		}
		if found != enabled {
			t.Fatalf("proxy registered %v, enabled %v", found, enabled)
		}
		if !enabled {
			if _, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "api_request", Arguments: map[string]any{"method": "GET", "path": "/user"}}); err == nil {
				t.Fatal("disabled proxy could be called by name")
			}
		} else {
			out := mustCall(t, cs, "api_request", map[string]any{"method": "GET", "path": "/user"})
			if !strings.Contains(out, `"content_trust":"untrusted"`) || !strings.Contains(out, `"status":200`) {
				t.Fatal(out)
			}
		}
	}
}

func TestAPIProxyBrowserSecretsAndSessionReferences(t *testing.T) {
	const oneTime = "  input-only-value\nsecond line  "
	const remembered = "stored-only-value"
	f := newFake()
	s := newTestServer(t, f, Policy{APIProxyEnabled: true, ConfirmationTools: []string{"run_pipeline"}})
	requests := 0
	f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/2.0/repositories/ws/repo-a/hooks" || r.URL.RawQuery != "" {
			t.Errorf("unexpected API destination %s %s", r.Method, r.URL)
		}
		var payload struct {
			Secret string `json:"secret"`
		}
		want := remembered
		if requests == 1 {
			want = oneTime
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Secret != want {
			t.Error("API request did not substitute the correct secret")
		}
		if requests == 3 {
			w.Header().Set("X-RateLimit-Resource", remembered)
			w.WriteHeader(http.StatusTooManyRequests)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		writeJSON(w, map[string]string{"echo": want, "encoded": "encoded-echo"})
	})}}, bitbucket.Config{Workspace: "ws", Token: "server-token"})
	u := &fakeUser{pages: f.pages, action: "accept", values: url.Values{
		"secret": {remembered}, "signing": {strings.ReplaceAll(oneTime, "\n", "\r\n")},
	}}
	cs := connectClient(t, s, clientOptions(u.elicit), "")
	args := map[string]any{
		"method": "POST", "path": "/repositories/ws/repo-a/hooks",
		"body":    map[string]any{"secret": map[string]string{"$secret": "signing"}},
		"secrets": map[string]any{"signing": map[string]string{"description": "one-time signing key"}},
	}
	checkResult := func(raw string) {
		t.Helper()
		if strings.Contains(raw, "input-only-value") || strings.Contains(raw, remembered) || strings.Contains(raw, "encoded-echo") {
			t.Fatal("secret-bearing upstream response reached the model")
		}
	}
	raw := mustCall(t, cs, "api_request", args)
	checkResult(raw)
	result := decodeResult[apiRequestResult](t, raw)
	opened := f.pages.openedPage()
	if !result.ResponseWithheld || result.Status != http.StatusCreated || requests != 1 ||
		!strings.Contains(opened, "one-time signing key") || !strings.Contains(opened, "<textarea") {
		t.Fatal("one-time secret did not use the protected browser flow")
	}
	raw = mustCall(t, cs, "store_secret", map[string]any{"description": "Reusable webhook signing key"})
	checkResult(raw)
	ref := decodeResult[storeSecretResult](t, raw).SecretRef
	if !strings.HasPrefix(ref, "sec_") || requests != 1 {
		t.Fatal("store_secret did not return an opaque reference")
	}
	args["secrets"] = map[string]any{"signing": map[string]string{"secret_ref": ref}}
	other := connectClient(t, s, clientOptions(nil), "")
	if out, failed := call(t, other, "api_request", args); !failed || !strings.Contains(out, "different or closed MCP session") || requests != 1 {
		t.Fatal("another session used the stored reference")
	}
	checkResult(mustCall(t, cs, "api_request", args))
	if page := f.pages.openedPage(); !strings.Contains(page, "Reusable webhook signing key") || strings.Contains(page, remembered) {
		t.Fatal("approval did not identify the reference safely")
	}
	raw, failed := call(t, cs, "api_request", args)
	checkResult(raw)
	if !failed || !strings.Contains(raw, "429") || !strings.Contains(raw, "Rate-limit headers were withheld") ||
		!strings.Contains(raw, "api-request-limits") || requests != 3 || len(u.asked()) != 4 {
		t.Fatal("reuse bypassed approval or hid the rate-limit status")
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		f.tools.mu.Lock()
		defer f.tools.mu.Unlock()
		return len(f.tools.sessionSecrets) == 0
	})
}

func TestAPIProxyRejectsInvalidSecretTemplatesBeforeBrowser(t *testing.T) {
	f := newFake()
	u := &fakeUser{pages: f.pages, action: "accept", values: url.Values{}}
	cs := connectClient(t, newTestServer(t, f, Policy{APIProxyEnabled: true}), clientOptions(u.elicit), "")
	for _, body := range []any{
		map[string]string{"secret": "literal"},
		map[string]any{"secret": map[string]string{"$secret": "undeclared"}},
		map[string]any{"secret": map[string]string{"$secret": "key", "other": "value"}},
		map[string]string{"description": "unused declaration"},
	} {
		_, failed := call(t, cs, "api_request", map[string]any{
			"method": "POST", "path": "/repositories/ws/repo-a/hooks", "body": body,
			"secrets": map[string]any{"key": map[string]string{}},
		})
		if !failed || f.pages.served() {
			t.Fatal("invalid secret template reached browser approval")
		}
	}
}

func TestAPIProxyHonorsRestrictionsBeforeAnyRequest(t *testing.T) {
	for _, policy := range []Policy{
		{Repositories: []string{}}, {Repositories: []string{"repo-a"}}, {Projects: []string{}},
		{Projects: []string{"APP"}}, {Refs: []string{}}, {Refs: []string{"branch:main"}}, {Tools: []string{"get_file"}},
		{Tools: []string{"*", "!set_variable@repo-a"}}, {Tools: []string{"*", "get_file@repo-a"}},
	} {
		policy.APIProxyEnabled = true
		cs := connectUUID(t, policy, func(http.ResponseWriter, *http.Request) { t.Error("restricted proxy reached API") })
		out, failed := call(t, cs, "api_request", map[string]any{"method": "GET", "path": "/repositories/ws/repo-a/issues"})
		if !failed || !strings.Contains(out, "policy") && !strings.Contains(out, "limits") {
			t.Fatalf("restriction bypassed: %s", out)
		}
	}
}

func TestAPIProxyWritesRequireBrowserApproval(t *testing.T) {
	forEachProtocol(t, func(t *testing.T, version string) {
		for _, action := range []string{"accept", "decline", "unsupported"} {
			f := newFake()
			s := newTestServer(t, f, Policy{APIProxyEnabled: true})
			requests := 0
			f.tools.bb = bitbucket.New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != "POST" || r.URL.Path != "/2.0/repositories/ws/repo-a/issues" {
					t.Fatal(r.URL)
				}
				_, _ = fmt.Fprint(w, `{"id":42}`)
			})}}, bitbucket.Config{Workspace: "ws", Email: "dev@example.com", Token: "api-secret"})
			u := &fakeUser{pages: f.pages, action: action, values: url.Values{}}
			opts := clientOptions(u.elicit)
			if action == "unsupported" {
				opts = clientOptions(nil)
			}
			cs := connectClient(t, s, opts, version)
			out, failed := call(t, cs, "api_request", map[string]any{"method": "POST", "path": "/repositories/ws/repo-a/issues", "body": map[string]any{"title": "requested issue"}})
			if action == "accept" {
				if failed || requests != 1 || !strings.Contains(f.pages.openedPage(), "requested issue") || !strings.Contains(f.pages.openedPage(), "POST") {
					t.Fatalf("approved request failed: %s, requests %d", out, requests)
				}
			} else if !failed || requests != 0 {
				t.Fatalf("unapproved request sent: %s, requests %d", out, requests)
			}
		}
	})
}

func TestAPIProxyConfirmationConfigurationAndValidation(t *testing.T) {
	for _, tc := range []struct {
		method  string
		confirm []string
		fails   bool
	}{
		{"GET", nil, false}, {"HEAD", nil, false}, {"OPTIONS", nil, false},
		{"POST", nil, true}, {"PUT", nil, true}, {"PATCH", nil, true}, {"DELETE", nil, true},
		{"GET", []string{"api_request"}, true}, {"POST", []string{"run_pipeline"}, false},
	} {
		requests := 0
		cs := connectUUID(t, Policy{APIProxyEnabled: true, ConfirmationTools: tc.confirm}, func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(http.StatusNoContent)
		})
		out, failed := call(t, cs, "api_request", map[string]any{"method": tc.method, "path": "/user"})
		if failed != tc.fails || (requests == 0) != tc.fails {
			t.Fatalf("%s confirm %v: %s requests %d", tc.method, tc.confirm, out, requests)
		}
	}
	f := newFake()
	u := &fakeUser{pages: f.pages, action: "accept", values: url.Values{}}
	cs := connectClient(t, newTestServer(t, f, Policy{APIProxyEnabled: true}), clientOptions(u.elicit), "")
	if out, failed := call(t, cs, "api_request", map[string]any{"method": "POST", "path": "/user", "body": map[string]any{"password": "secret-marker"}}); !failed || f.pages.served() {
		t.Fatalf("invalid secret-bearing request reached approval: %s", out)
	}
}
