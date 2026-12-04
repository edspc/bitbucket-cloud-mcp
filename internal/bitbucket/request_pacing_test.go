package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestSharedRequestPacerAndCallPacerReserveTheSameStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var requests []time.Duration
		c := New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests = append(requests, time.Since(start))
			_, _ = fmt.Fprint(w, `{"enabled":true}`)
		})}}, Config{Workspace: "ws", RequestInterval: 700 * time.Millisecond})
		restricted := c.WithAllowedProjects(nil, []string{"repo-a"})
		callCtx := NewRequestPacer(time.Second).WithContext(t.Context())
		for _, call := range []struct {
			client *Client
			ctx    context.Context
		}{{c, t.Context()}, {restricted, callCtx}, {restricted, callCtx}, {c, t.Context()}} {
			if _, err := call.client.PipelinesEnabled(call.ctx, "repo-a"); err != nil {
				t.Fatal(err)
			}
		}
		want := []time.Duration{0, 700 * time.Millisecond, 1700 * time.Millisecond, 2400 * time.Millisecond}
		if !slices.Equal(requests, want) {
			t.Fatalf("request starts = %v, want %v", requests, want)
		}
	})
}

func TestSharedRequestPacerSpacesConcurrentCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 50 * time.Millisecond
		const callers = 3
		start := time.Now()
		requests := make(chan time.Duration, callers)
		client := New(&http.Client{Transport: handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests <- time.Since(start)
			_, _ = fmt.Fprint(w, `{"enabled":true}`)
		})}}, Config{Workspace: "ws", RequestInterval: interval})
		startCalls := make(chan struct{})
		var calls sync.WaitGroup
		for range callers {
			scoped := client.WithAllowedProjects(nil, []string{"repo-a"})
			calls.Go(func() {
				<-startCalls
				if _, err := scoped.PipelinesEnabled(t.Context(), "repo-a"); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		close(startCalls)
		calls.Wait()
		close(requests)
		var got []time.Duration
		for timestamp := range requests {
			got = append(got, timestamp)
		}
		slices.Sort(got)
		if want := []time.Duration{0, interval, 2 * interval}; !slices.Equal(got, want) {
			t.Fatalf("concurrent request starts = %v, want %v", got, want)
		}
	})
}

func TestRequestPacerIncludesProjectChecksAndBlocksExpiredWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var requests []time.Duration
		c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, time.Since(start))
			switch r.URL.Path {
			case "/2.0/repositories/ws/repo-a":
				_, _ = fmt.Fprint(w, `{"project":{"key":"APP"}}`)
			case "/2.0/repositories/ws/repo-a/hooks":
				_, _ = fmt.Fprint(w, `{"values":[]}`)
			default:
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
		})
		ctx := NewRequestPacer(time.Second).WithContext(t.Context())
		policyClient := c.WithAllowedProjects([]string{"APP"}, nil)
		if _, err := policyClient.ListWebhooks(ctx, "repo-a", 1, 10, nil); err != nil {
			t.Fatal(err)
		}
		if len(requests) != 2 || requests[0] != 0 || requests[1] != time.Second {
			t.Fatalf("request starts = %v", requests)
		}

		deadline := time.Now().Add(500 * time.Millisecond)
		path := c.repoPath("repo-a", "hooks")
		err := c.sendUnchecked(WithWriteDeadline(ctx, deadline), http.MethodPost, APIURL+path, c.basicAuth, nil, nil)
		if !errors.Is(err, context.DeadlineExceeded) || len(requests) != 2 || !time.Now().Equal(deadline) {
			t.Fatalf("expired write reached transport or failed too late: %v, request starts = %v", err, requests)
		}
	})
}
