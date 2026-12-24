package tools

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The SDK skips typed output on errors. Keep partial results available to
// both structured clients and clients that only read text.
func failedBatch(out any) *mcp.CallToolResult {
	data, err := json.Marshal(out)
	if err != nil {
		result := new(mcp.CallToolResult)
		result.SetError(fmt.Errorf("encoding failed batch result: %w", err))
		return result
	}
	return &mcp.CallToolResult{
		IsError:           true,
		StructuredContent: json.RawMessage(data),
		Content:           []mcp.Content{&mcp.TextContent{Text: string(data)}},
	}
}
