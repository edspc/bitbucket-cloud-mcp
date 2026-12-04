package bitbucket

import (
	"context"
	"sync"
	"time"
)

type requestPacerKey struct{}

const MaxRequestIntervalMS = 60_000

// RequestPacer spaces request starts within a client or a tool call.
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

func waitForRequestSlot(ctx context.Context, global, local *RequestPacer) error {
	var pacers []*RequestPacer
	if global != nil {
		pacers = append(pacers, global)
	}
	if local != nil && local != global {
		pacers = append(pacers, local)
	}
	for {
		// Reserve both slots together, so waiting for the global slot cannot
		// consume part of the interval between two requests from the same call.
		for _, p := range pacers {
			p.mu.Lock()
		}
		now := time.Now()
		var delay time.Duration
		for _, p := range pacers {
			delay = max(delay, p.next.Sub(now))
		}
		err := ctx.Err()
		for _, p := range pacers {
			if err == nil && delay == 0 {
				p.next = now.Add(p.interval)
			}
			p.mu.Unlock()
		}
		if err != nil || delay == 0 {
			return err
		}
		if err = waitForRequest(ctx, delay); err != nil {
			return err
		}
	}
}

func waitForRequest(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
