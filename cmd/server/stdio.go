//go:build !httpserver

package main

import (
	"context"
	"flag"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/edspc/bitbucket-cloud-mcp/internal/tools"
)

type transportOptions struct{ perUserOAuth bool }

const binaryName = "bitbucket-cloud-mcp"
const transportArgs = ""
const transportHelp = "Serves MCP over stdio."

func transportFlags(*flag.FlagSet, *transportOptions) {}

func serve(ctx context.Context, _ serverOptions, impl *mcp.Implementation, bb *bitbucket.Client, log *slog.Logger, policy tools.Policy) error {
	s := tools.NewServer(ctx, impl, bb, log, policy)
	log.Info("serving MCP over stdio", "workspace", bb.Workspace())
	return s.Run(ctx, &mcp.StdioTransport{})
}
