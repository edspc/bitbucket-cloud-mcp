package bitbucket

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"
)

func oauthTestClient(handler http.HandlerFunc) *Client {
	return New(&http.Client{Transport: handlerTransport{handler}}, Config{Workspace: "ws", OAuthClientID: "consumer", OAuthClientSecret: "private-secret"})
}

func TestOAuthConcurrentRefresh(t *testing.T) {
	var exchanges atomic.Int32
	c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.String() == "https://bitbucket.org/site/oauth2/access_token" {
			key, secret, ok := r.BasicAuth()
			if !ok || key != "consumer" || secret != "private-secret" || r.Method != "POST" || r.FormValue("grant_type") != "client_credentials" || len(r.Form) != 1 {
				t.Error("wrong token request")
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","token_type":"bearer","expires_in":3600}`, exchanges.Add(1))
			return
		}
		if r.URL.Host != "api.bitbucket.org" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer access-%d", exchanges.Load()) {
			t.Error("incorrect API authorization")
		}
		_, _ = fmt.Fprint(w, `{"uuid":"user"}`)
	})
	for round := int32(1); round <= 2; round++ {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				id, err := c.WithAllowedProjects(nil, nil).UserUUID(t.Context(), "me")
				if err != nil || id != "user" {
					t.Errorf("user lookup: %v", err)
				}
			})
		}
		wg.Wait()
		if exchanges.Load() != round {
			t.Fatalf("exchanges: %d", exchanges.Load())
		}
		c.oauth.token.Store(&oauth2.Token{AccessToken: "expired", Expiry: time.Now().Add(-time.Minute)})
	}
}

func TestOAuthDenialAndRedirect(t *testing.T) {
	for _, status := range []int{401, 307, 200} {
		calls := 0
		c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Location", "https://other.invalid/")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"error":"private-secret"}`)
		})
		_, err := c.UserUUID(t.Context(), "me")
		if err == nil || strings.Contains(err.Error(), "private-secret") || calls != 1 {
			t.Fatalf("status=%d calls=%d err=%v", status, calls, err)
		}
	}
}

func TestOAuthUnauthorizedWriteAndProxyRedaction(t *testing.T) {
	exchanges, writes := 0, 0
	c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Host == "bitbucket.org" {
			exchanges++
			_, _ = fmt.Fprint(w, `{"access_token":"private-access","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-access" {
			t.Error("missing access token")
		}
		if r.Method == "POST" {
			writes++
			w.WriteHeader(401)
			_, _ = fmt.Fprint(w, `{"error":{"message":"private-access"}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"nested":["private-secret","private-access"]}`)
	})
	err := c.call(t.Context(), "POST", "/repositories/ws/repo/hooks-test", nil, nil)
	if !IsStatus(err, 401) || strings.Contains(err.Error(), "private-") || writes != 1 {
		t.Fatalf("write: %v, count %d", err, writes)
	}
	out, err := c.DoAPIRequest(t.Context(), APIRequest{Method: "GET", Path: "/user"})
	if err != nil || exchanges != 2 || strings.Contains(fmt.Sprint(out.Body), "private-") || !strings.Contains(fmt.Sprint(out.Body), "[REDACTED]") {
		t.Fatalf("proxy redaction or token renewal failed: %v", err)
	}
}

func TestOAuthNeverOverridesProbeOrStorageAuth(t *testing.T) {
	c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Host {
		case "storage.invalid":
			if r.Header.Get("Authorization") != "" {
				t.Error("credentials leaked to storage")
			}
			_, _ = fmt.Fprint(w, "log")
		case "api.bitbucket.org":
			if strings.HasSuffix(r.URL.Path, "/log") {
				w.Header().Set("Location", "https://storage.invalid/log")
				w.WriteHeader(302)
			} else if r.URL.Query().Has("fields") {
				_, _ = fmt.Fprintf(w, `{"slug":"repo","uuid":%q}`, testRepoUUID)
			} else if r.Header.Get("Authorization") != "Bearer probe" {
				t.Error("probe used server credentials")
			}
		default:
			t.Error("unexpected host")
		}
	})
	c.oauth.token.Store(&oauth2.Token{AccessToken: "server", Expiry: time.Now().Add(time.Hour)})
	if err := c.CheckTokenAccess(t.Context(), "repo", Repository{UUID: testRepoUUID}, "probe", []string{"repository"}); err != nil {
		t.Fatal(err)
	}
	log, _, err := c.StepLog(t.Context(), "repo", "pipeline", "step", 100)
	if err != nil || string(log) != "log" {
		t.Fatalf("log read: %v", err)
	}
}

func TestOAuthRefreshAfterPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exchanges := 0
		c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Host == "bitbucket.org" {
				exchanges++
				_, _ = fmt.Fprint(w, `{"access_token":"fresh","expires_in":3600}`)
				return
			}
			if r.Header.Get("Authorization") != "Bearer fresh" {
				t.Error("dispatched expired credential")
			}
			_, _ = fmt.Fprint(w, `{"uuid":"user"}`)
		})
		c.pacer = NewRequestPacer(time.Minute)
		c.pacer.next = time.Now().Add(time.Minute)
		c.oauth.token.Store(&oauth2.Token{AccessToken: "stale", Expiry: time.Now().Add(20 * time.Second)})
		if _, err := c.UserUUID(t.Context(), "me"); err != nil || exchanges != 1 {
			t.Fatalf("exchanges=%d err=%v", exchanges, err)
		}
	})
}

func TestOAuthTokenEndpointRateLimit(t *testing.T) {
	c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "45")
		w.WriteHeader(429)
		_, _ = fmt.Fprint(w, "private-secret")
	})
	_, err := c.DoAPIRequest(t.Context(), APIRequest{Method: "GET", Path: "/user"})
	if wait, ok := RateLimited(err); !ok || wait != 45*time.Second || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("expected safe rate limit: %v", err)
	}
}

func TestOAuthRateLimitAfterWriteDoesNotReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := oauthTestClient(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		writes := 0
		_, err := RetryBatchWrite(WithBatchRateLimitRetries(t.Context()), func(ctx context.Context) (string, error) {
			writes++
			return c.UserUUID(ctx, "me")
		})
		if !IsStatus(err, 429) || writes != 1 {
			t.Fatalf("writes=%d err=%v", writes, err)
		}
	})
}
