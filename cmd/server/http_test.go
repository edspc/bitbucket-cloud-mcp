//go:build httpserver

package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/edspc/bitbucket-cloud-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fakeAPITransport func(*http.Request) (*http.Response, error)

func (f fakeAPITransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func gatewayClient(token string, delegated bool) *http.Client {
	return &http.Client{Transport: fakeAPITransport(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+token)
		if delegated {
			r.Header.Set(gatewayHeader, "gateway-secret")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

func TestHTTPFlags(t *testing.T) {
	custom, handled, err := commandLine([]string{"--http-addr", "localhost:8081"}, io.Discard)
	if err != nil || handled || custom.httpAddr != "localhost:8081" {
		t.Fatalf("options %+v %v", custom, err)
	}
	opts, handled, err := commandLine([]string{"--per-user-oauth", "--read-only"}, io.Discard)
	if err != nil || handled || !opts.perUserOAuth || opts.httpAddr != "127.0.0.1:8080" || !opts.readOnly {
		t.Fatalf("options %+v %v", opts, err)
	}
	cfg, err := serverConfig(true, func(name string) (string, bool) {
		if name == "BITBUCKET_WORKSPACE" {
			return "ws", true
		}
		return "", false
	})
	if err != nil || cfg.Workspace != "ws" || cfg.Token != "" || cfg.OAuthClientID != "" {
		t.Fatal("per-user mode requires only a workspace")
	}
	t.Setenv("BITBUCKET_MCP_HTTP_TOKEN", "")
	if err = serve(t.Context(), custom, nil, nil, nil, tools.Policy{}); err == nil || !strings.Contains(err.Error(), "BITBUCKET_MCP_HTTP_TOKEN") {
		t.Fatal("missing HTTP secret not rejected")
	}
}

func TestStreamableHTTP(t *testing.T) {
	for _, secret := range []string{"", "gateway-secret"} {
		name := "per-user"
		if secret != "" {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			api := fakeAPITransport(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				if r.URL.Host != "api.bitbucket.org" || r.URL.Path != "/2.0/user" {
					t.Error("wrong Bitbucket endpoint")
				}
				id := ""
				if secret != "" {
					email, token, ok := r.BasicAuth()
					if !ok || email != "email" || token != "server-token" {
						t.Error("shared HTTP credential forwarded")
					}
					id = "service"
				} else {
					switch r.Header.Get("Authorization") {
					case "Bearer user-a":
						id = "alice"
					case "Bearer user-b":
						id = "bob"
					default:
						rec.WriteHeader(401)
					}
				}
				_, _ = fmt.Fprintf(rec, `{"uuid":%q}`, id)
				return rec.Result(), nil
			})
			bb := bitbucket.New(&http.Client{Transport: api}, bitbucket.Config{Workspace: "ws", Email: "email", Token: "server-token"})
			h := httpHandler(t.Context(), &mcp.Implementation{Name: "server", Version: "1"}, bb, slog.New(slog.DiscardHandler), tools.Policy{ReadOnly: true}, "gateway-secret", secret == "")
			server := httptest.NewServer(h)
			defer server.Close()
			endpoint := server.URL + "/mcp"
			for _, token := range []string{"", "wrong"} {
				r := httptest.NewRequest("POST", endpoint, nil)
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Fatalf("denial: %d", rec.Code)
				}
			}
			connect := func(token, version string) *mcp.ClientSession {
				client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
				hc := gatewayClient(token, secret == "")
				session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, MaxRetries: -1, DisableStandaloneSSE: true}, &mcp.ClientSessionOptions{ProtocolVersion: version})
				if err != nil {
					t.Fatal(err)
				}
				return session
			}
			check := func(s *mcp.ClientSession, want string) {
				result, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_uuid", Arguments: map[string]string{"user": "me"}})
				if err != nil || result.IsError || !strings.Contains(fmt.Sprint(result.StructuredContent), want) {
					t.Fatalf("get_uuid: %+v %v", result, err)
				}
			}
			if secret != "" {
				s := connect(secret, "2025-11-25")
				defer func() { _ = s.Close() }()
				check(s, "service")
				return
			}
			a := connect("user-a", "2025-11-25")
			defer func() { _ = a.Close() }()
			b := connect("user-b", "2025-11-25")
			defer func() { _ = b.Close() }()
			check(a, "alice")
			check(b, "bob")
			modern := connect("user-b", "2026-07-28")
			defer func() { _ = modern.Close() }()
			if modern.InitializeResult().ProtocolVersion != "2026-07-28" {
				t.Fatal("modern protocol not negotiated")
			}
			check(modern, "bob")
			r := httptest.NewRequest("DELETE", endpoint, nil)
			r.Header.Set("Mcp-Session-Id", a.ID())
			r.Header.Set("Authorization", "Bearer user-b")
			r.Header.Set(gatewayHeader, "gateway-secret")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != 403 {
				t.Fatalf("cross-session delete status %d", rec.Code)
			}
			check(a, "alice")
		})
	}
}
