package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type requestPacingInput struct {
	RequestIntervalMS int `json:"request_interval_ms,omitempty" jsonschema:"minimum interval between Bitbucket API request starts within this call, including access checks; 0 (default) to 60000 milliseconds"`
}

func (in requestPacingInput) requestIntervalMS() int { return in.RequestIntervalMS }

func (t *tools) paceRequests(ctx context.Context, req *mcp.CallToolRequest, in any) (context.Context, error) {
	input, ok := in.(interface{ requestIntervalMS() int })
	if !ok {
		return ctx, nil
	}
	interval := input.requestIntervalMS()
	if interval < 0 || interval > bitbucket.MaxRequestIntervalMS {
		return ctx, fmt.Errorf("request_interval_ms must be between 0 and %d", bitbucket.MaxRequestIntervalMS)
	}
	if interval == 0 {
		return ctx, nil
	}
	var pacer *bitbucket.RequestPacer
	if _, retry := req.Params.InputResponses[secretsInputID]; retry {
		t.mu.Lock()
		if pending := t.pending[req.Params.RequestState]; pending != nil && pending.tool == req.Params.Name && pending.owner == t.owner(req.Session) {
			pacer = pending.requestPacer
		}
		t.mu.Unlock()
	}
	if pacer == nil {
		pacer = bitbucket.NewRequestPacer(time.Duration(interval) * time.Millisecond)
	}
	return pacer.WithContext(ctx), nil
}
