package bitbucket

import (
	"context"
	"errors"
	"net/http"
	"time"
)

const (
	batchRateLimitRetries = 2
	maxBatchRetryWait     = time.Minute
)

type batchRetriesKey struct{}
type batchWriteRetryKey struct{}
type readRetryCheckKey struct{}

// WithBatchRateLimitRetries lets batch reads retry a refused HTTP request.
func WithBatchRateLimitRetries(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchRetriesKey{}, true)
}

func withReadRetryCheck(ctx context.Context, check func(context.Context) error) context.Context {
	if ctx.Value(batchRetriesKey{}) != true {
		return ctx
	}
	return context.WithValue(ctx, readRetryCheckKey{}, check)
}

func (c *Client) projectReadRetryContext(ctx context.Context, rawURL string) context.Context {
	if c.allowedProjects == nil {
		return ctx
	}
	return withReadRetryCheck(ctx, func(ctx context.Context) error {
		return c.checkProjectURL(ctx, rawURL)
	})
}

func (c *Client) repositoryReadRetryContext(ctx context.Context, repo string, before *Repository) context.Context {
	if before == nil && !c.needsProjectLookup(repo) {
		return ctx
	}
	return withReadRetryCheck(ctx, func(ctx context.Context) error {
		if before != nil {
			return c.checkRepositoryIdentity(ctx, repo, *before)
		}
		return c.CheckRepositoryProject(ctx, repo)
	})
}

func batchRetryDelay(ctx context.Context, hint time.Duration, attempt int) time.Duration {
	if attempt >= batchRateLimitRetries || hint > maxBatchRetryWait {
		return 0
	}
	delay := max(hint, time.Second<<attempt)
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
		return 0
	}
	return delay
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	// Approval expiry limits waits before dispatch. The original context still
	// controls the in-flight request because cancelling it cannot undo a write.
	waitCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	retryRead := ctx.Value(batchRetriesKey{}) == true && req.Method == http.MethodGet &&
		req.Body == nil && inAPI(req.URL.String())
	for attempt := 0; ; attempt++ {
		resp, err := c.dispatch(waitCtx, req)
		if err != nil || !retryRead || resp.StatusCode != http.StatusTooManyRequests {
			return resp, err
		}
		hint, _ := rateLimitWait(resp.Header, time.Now())
		delay := batchRetryDelay(waitCtx, hint, attempt)
		if delay == 0 {
			return resp, nil
		}
		_ = resp.Body.Close()
		if err := waitForRequest(waitCtx, delay); err != nil {
			return nil, err
		}
		if check, _ := ctx.Value(readRetryCheckKey{}).(func(context.Context) error); check != nil {
			// Authorization lookups can retry themselves and must not inherit the check.
			checkCtx := context.WithValue(waitCtx, readRetryCheckKey{}, (func(context.Context) error)(nil))
			if err := check(checkCtx); err != nil {
				return nil, err
			}
		}
	}
}

// RetryBatchWrite retries a single batch action only when Bitbucket refused its write.
// Applying the action again rechecks its approved target and live state.
func RetryBatchWrite[T any](ctx context.Context, apply func(context.Context) (T, error)) (T, error) {
	waitCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	for attempt := 0; ; attempt++ {
		result, err := apply(ctx)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
			return result, err
		}
		// An OAuth refresh can fail during verification after a successful write.
		if apiErr.Path == oauthTokenPath {
			return result, err
		}
		switch apiErr.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			return result, err
		}
		delay := batchRetryDelay(waitCtx, apiErr.RetryAfter, attempt)
		if delay == 0 {
			return result, err
		}
		if err = waitForRequest(waitCtx, delay); err != nil {
			return result, err
		}
		if attempt == 0 {
			ctx = context.WithValue(ctx, batchWriteRetryKey{}, true)
		}
	}
}
