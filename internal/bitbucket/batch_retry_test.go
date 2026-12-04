package bitbucket

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestBatchReadHonorsRetryAfterAndBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var requests []time.Duration
		c := newTestClient(func(w http.ResponseWriter, _ *http.Request) {
			requests = append(requests, time.Since(start))
			switch len(requests) {
			case 1:
				w.Header().Set("Retry-After", "3")
				w.Header().Set("X-RateLimit-Reset", "30")
				w.WriteHeader(http.StatusTooManyRequests)
			case 2:
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				_, _ = fmt.Fprint(w, `{"values":[]}`)
			}
		})
		if _, err := c.ListEnvironments(WithBatchRateLimitRetries(t.Context()), "repo-a"); err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{0, 3 * time.Second, 5 * time.Second}; !slices.Equal(requests, want) {
			t.Fatalf("request starts = %v, want %v", requests, want)
		}
	})
}

func TestRateLimitRetryPreservesTheFinalResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		batch      bool
		retryAfter string
		status     int
		wantCalls  int
	}{
		{name: "single call", status: 429, wantCalls: 1},
		{name: "retry budget", batch: true, status: 429, wantCalls: 3},
		{name: "long Retry-After", batch: true, retryAfter: "7200", status: 429, wantCalls: 1},
		{name: "other status", batch: true, status: 503, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls int
				c := newTestClient(func(w http.ResponseWriter, _ *http.Request) {
					calls++
					w.Header().Set("Retry-After", tc.retryAfter)
					if tc.retryAfter != "" {
						w.Header().Set("X-RateLimit-Reset", "60")
					}
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, `{"error":{"message":"upstream marker"}}`)
				})
				ctx := t.Context()
				if tc.batch {
					ctx = WithBatchRateLimitRetries(ctx)
				}
				_, err := c.ListEnvironments(ctx, "repo-a")
				if !IsStatus(err, tc.status) || calls != tc.wantCalls {
					t.Fatalf("calls = %d, error = %v", calls, err)
				}
				if tc.retryAfter != "" && !strings.Contains(err.Error(), "Wait at least 7200 seconds before retrying (Retry-After)") {
					t.Fatalf("returned advice conflicts with the retry decision: %v", err)
				}
			})
		})
	}
}

func TestBatchReadRechecksProjectBeforeRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		project := "APP"
		var reads int
		c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/2.0/repositories/ws/repo-a" {
				_, _ = fmt.Fprintf(w, `{"project":{"key":%q}}`, project)
				return
			}
			reads++
			project = "OPS"
			w.WriteHeader(http.StatusTooManyRequests)
		}).WithAllowedProjects([]string{"APP"}, nil)
		_, err := c.ListEnvironments(WithBatchRateLimitRetries(t.Context()), "repo-a")
		if err == nil || IsStatus(err, http.StatusTooManyRequests) || reads != 1 {
			t.Fatalf("reads = %d, error = %v", reads, err)
		}
	})
}

func TestBatchWriteRefusesRetryPastApprovalDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var writes int
		c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				t.Errorf("unexpected method %s", r.Method)
			}
			writes++
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		ctx := WithWriteDeadline(t.Context(), time.Now().Add(time.Second))
		_, err := RetryBatchWrite(ctx, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, c.call(ctx, http.MethodPost, c.repoPath("repo-a", "hooks"), nil, nil)
		})
		if !IsStatus(err, http.StatusTooManyRequests) || writes != 1 {
			t.Fatalf("writes = %d, error = %v", writes, err)
		}
	})
}

func TestBatchWriteDoesNotReplayWhenVerificationIsRateLimited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var writes, reads int
		c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				writes++
				w.WriteHeader(http.StatusCreated)
				return
			}
			reads++
			w.WriteHeader(http.StatusTooManyRequests)
		})
		path := c.repoPath("repo-a", "hooks")
		_, err := RetryBatchWrite(WithBatchRateLimitRetries(t.Context()), func(ctx context.Context) (struct{}, error) {
			if err := c.call(ctx, http.MethodPost, path, nil, nil); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, c.call(ctx, http.MethodGet, path, nil, nil)
		})
		if !IsStatus(err, http.StatusTooManyRequests) || writes != 1 || reads != 3 {
			t.Fatalf("writes = %d, reads = %d, error = %v", writes, reads, err)
		}
	})
}
