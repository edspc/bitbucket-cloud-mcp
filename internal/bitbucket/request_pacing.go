package bitbucket

import (
	"context"
	"net/http"
	"sync"
	"time"
)

type requestPacerKey struct{}

// RequestPacer spaces request starts within one tool call.
type RequestPacer struct {
	interval time.Duration
	mu       sync.Mutex
	next     time.Time
}

func NewRequestPacer(interval time.Duration) *RequestPacer {
	return &RequestPacer{interval: interval}
}

func RequestPacerFrom(ctx context.Context) *RequestPacer {
	pacer, _ := ctx.Value(requestPacerKey{}).(*RequestPacer)
	return pacer
}

func (p *RequestPacer) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestPacerKey{}, p)
}

func (p *RequestPacer) wait(ctx context.Context) error {
	for {
		p.mu.Lock()
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return err
		}
		now := time.Now()
		delay := p.next.Sub(now)
		if delay <= 0 {
			p.next = now.Add(p.interval)
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if pacer := RequestPacerFrom(ctx); pacer != nil {
		// Expiration blocks a write still waiting to start. An in-flight write
		// retains its original context because cancellation cannot undo it.
		waitCtx, cancel := repositoryCheckContext(ctx)
		defer cancel()
		if err := pacer.wait(waitCtx); err != nil {
			return nil, err
		}
	}
	return c.http.Do(req)
}
