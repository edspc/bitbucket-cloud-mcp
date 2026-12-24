//go:build httpserver

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

func testGateway(api http.HandlerFunc) *gateway {
	bb := bitbucket.New(&http.Client{Transport: fakeAPITransport(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		api(rec, r)
		return rec.Result(), nil
	})}, bitbucket.Config{Workspace: "ws"})
	return newGateway("gateway-secret", true, bb, func(id string, client *bitbucket.Client) *httpCaller { return &httpCaller{id: id, bb: client} })
}

func TestGatewayChecksAndErrors(t *testing.T) {
	var calls int
	g := testGateway(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get(gatewayHeader) != "" {
			t.Error("gateway key leaked")
		}
		w.Header().Set("Retry-After", "37")
		w.WriteHeader([]int{401, 403, 429, 503}[calls-1])
		_, _ = fmt.Fprint(w, `{"error":{"message":"do not echo"}}`)
	})
	h := g.protect(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected success") }))
	for _, tc := range []struct {
		key, origin string
		status      int
	}{
		{"", "", 401}, {"wrong", "", 401}, {"gateway-secret", "https://example.invalid", 403},
		{"gateway-secret", "", 401}, {"gateway-secret", "", 403}, {"gateway-secret", "", 429}, {"gateway-secret", "", 503},
	} {
		r := httptest.NewRequest("POST", "/mcp", nil)
		if tc.key != "" {
			r.Header.Set(gatewayHeader, tc.key)
		}
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		r.Header.Set("Authorization", "Bearer delegated")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != tc.status || strings.Contains(rec.Body.String(), "do not echo") || (tc.status == 429 || tc.status == 503) && rec.Header().Get("Retry-After") != "37" {
			t.Fatalf("expected %d, got %d: %s", tc.status, rec.Code, rec.Body.String())
		}
	}
	if calls != 4 {
		t.Fatalf("validation attempts: %d", calls)
	}
}

func TestGatewayCoalescesAndExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		g := testGateway(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			time.Sleep(time.Second)
			_, _ = fmt.Fprint(w, `{"uuid":"alice"}`)
		})
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				if _, err := g.user(t.Context(), "one"); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		time.Sleep(29 * time.Second)
		if _, err := g.user(t.Context(), "one"); err != nil || calls.Load() != 1 {
			t.Fatalf("cache miss: %v, %d", err, calls.Load())
		}
		time.Sleep(time.Second)
		if _, err := g.user(t.Context(), "one"); err != nil || calls.Load() != 2 {
			t.Fatalf("stale cache: %v, %d", err, calls.Load())
		}
	})
}

func TestGatewayConcurrentIdentityAndRevocation(t *testing.T) {
	var rejected atomic.Bool
	g := testGateway(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "alice" && rejected.Load() {
			w.WriteHeader(401)
			return
		}
		_, _ = fmt.Fprintf(w, `{"uuid":%q}`, token)
	})
	var wg sync.WaitGroup
	for _, token := range []string{"alice", "bob"} {
		wg.Go(func() {
			principal, err := g.user(t.Context(), token)
			if err != nil {
				t.Error(err)
				return
			}
			id, err := principal.bb.UserUUID(t.Context(), "me")
			if err != nil || id != token {
				t.Error("mixed delegated identities")
			}
		})
	}
	wg.Wait()
	a, err := g.user(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	rejected.Store(true)
	if _, err = a.bb.UserUUID(t.Context(), "me"); !bitbucket.IsStatus(err, 401) {
		t.Fatal("expected 401")
	}
	if _, err = g.user(t.Context(), "alice"); !bitbucket.IsStatus(err, 401) {
		t.Fatal("reused invalid token")
	}
	if _, err = g.user(context.Background(), "renewed"); err != nil {
		t.Fatal(err)
	}
}

func TestOldSessionRejectionInvalidatesRenewedCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rejected := false
		g := testGateway(func(w http.ResponseWriter, r *http.Request) {
			if rejected {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"uuid":"alice"}`)
		})
		old, err := g.user(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(31 * time.Second)
		current, err := g.user(t.Context(), "alice")
		if err != nil || current == old {
			t.Fatalf("expected cache replacement: %v", err)
		}
		rejected = true
		if _, err = old.bb.UserUUID(t.Context(), "me"); !bitbucket.IsStatus(err, 401) {
			t.Fatal("expected old session rejection")
		}
		if _, err = g.user(t.Context(), "alice"); !bitbucket.IsStatus(err, 401) {
			t.Fatal("stale authorization survived a 401 on an old session")
		}
	})
}
