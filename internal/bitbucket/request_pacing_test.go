package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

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
