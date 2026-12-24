//go:build httpserver

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/edspc/bitbucket-cloud-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPStatelessApprovalAndSecrets(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var writes atomic.Int32
	api := fakeAPITransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if r.Header.Get(gatewayHeader) != "" {
			t.Error("gateway secret reached Bitbucket")
		}
		if r.Method == "POST" {
			writes.Add(1)
			var payload struct{ Secret string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Secret != "local-value" || r.Header.Get("Authorization") != "Bearer user-a" {
				t.Error("wrong credential or submitted secret")
			}
			w.WriteHeader(201)
		} else {
			_, _ = fmt.Fprint(w, `{"uuid":"authenticated"}`)
		}
		return w.Result(), nil
	})
	bb := bitbucket.New(&http.Client{Transport: api}, bitbucket.Config{Workspace: "ws"})
	impl := &mcp.Implementation{Name: "server", Version: "1"}
	h := httpHandler(ctx, impl, bb, slog.New(slog.DiscardHandler), tools.Policy{APIProxyEnabled: true}, "gateway-secret", true)
	server := httptest.NewServer(h)
	defer server.Close()
	connect := func(token string) *mcp.ClientSession {
		client := mcp.NewClient(impl, &mcp.ClientOptions{
			MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
			Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}},
			ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				return &mcp.ElicitResult{Action: "decline"}, nil
			},
		})
		cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: gatewayClient(token, true), MaxRetries: -1, DisableStandaloneSSE: true}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	a, b := connect("user-a"), connect("user-b")
	defer func() { _ = a.Close(); _ = b.Close() }()
	call := func(cs *mcp.ClientSession, p *mcp.CallToolParams, fail bool) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, p)
		if err != nil || res.IsError != fail {
			t.Fatalf("%s result: %+v error: %v", p.Name, res, err)
		}
		return res
	}
	approve := func(p *mcp.CallToolParams) *mcp.CallToolResult {
		t.Helper()
		first := call(a, p, false)
		prompt, ok := first.InputRequests["secrets"].(*mcp.ElicitParams)
		if !ok {
			t.Fatalf("no approval prompt for %s", p.Name)
		}
		page, err := http.Get(prompt.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = page.Body.Close()
		resp, err := http.PostForm(page.Request.URL.String(), url.Values{"approval.action": {"confirm"}, "secret": {"local-value"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("submission: %d", resp.StatusCode)
		}
		p.InputResponses = mcp.InputResponseMap{"secrets": &mcp.ElicitResult{Action: "accept"}}
		p.RequestState = first.RequestState
		call(b, p, true)
		result := call(a, p, false)
		call(a, p, true)
		return result
	}
	saved := approve(&mcp.CallToolParams{Name: "store_secret", Arguments: map[string]string{"description": "test key"}})
	var ref struct {
		Ref string `json:"secret_ref"`
	}
	data, err := json.Marshal(saved.StructuredContent)
	if err != nil || json.Unmarshal(data, &ref) != nil || ref.Ref == "" {
		t.Fatal("missing secret reference")
	}
	request := &mcp.CallToolParams{Name: "api_request", Arguments: map[string]any{
		"method": "POST", "path": "/repositories/ws/repo/hooks", "body": map[string]any{"secret": map[string]string{"$secret": "signing"}},
		"secrets": map[string]any{"signing": map[string]string{"secret_ref": ref.Ref}},
	}}
	call(b, request, true)
	approve(request)
	if writes.Load() != 1 {
		t.Fatalf("writes: %d", writes.Load())
	}
}
