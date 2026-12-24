//go:build httpserver

package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/edspc/bitbucket-cloud-mcp/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type transportOptions struct {
	httpAddr     string
	perUserOAuth bool
}

const binaryName = "bitbucket-cloud-mcp-http"
const transportArgs = " [--http-addr HOST:PORT] [--per-user-oauth]"
const transportHelp = `Serves Streamable HTTP at /mcp on 127.0.0.1:8080 by default.
Use TLS termination for remote connections.
Shared access requires BITBUCKET_MCP_HTTP_TOKEN as the Bearer token.
--per-user-oauth requires the gateway to send BITBUCKET_MCP_HTTP_TOKEN
as X-MCP-Gateway-Token and a delegated Bitbucket Bearer token with account scope.`

func transportFlags(flags *flag.FlagSet, options *transportOptions) {
	flags.StringVar(&options.httpAddr, "http-addr", "127.0.0.1:8080", "")
	flags.BoolVar(&options.perUserOAuth, "per-user-oauth", false, "")
}

func serve(ctx context.Context, options serverOptions, impl *mcp.Implementation, bb *bitbucket.Client, log *slog.Logger, policy tools.Policy) error {
	if options.httpAddr == "" {
		return errors.New("--http-addr cannot be empty")
	}
	secret := os.Getenv("BITBUCKET_MCP_HTTP_TOKEN")
	if secret == "" || strings.ContainsAny(secret, " \t\r\n") {
		return errors.New("HTTP requires a separate BITBUCKET_MCP_HTTP_TOKEN without whitespace")
	}
	if options.perUserOAuth && policy.LocalBrowser {
		return errors.New("disable BITBUCKET_LOCAL_BROWSER for per-user OAuth")
	}
	server := &http.Server{
		Addr: options.httpAddr, Handler: httpHandler(ctx, impl, bb, log, policy, secret, options.perUserOAuth),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
	}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	log.Info("serving Streamable MCP over HTTP", "address", options.httpAddr, "path", "/mcp", "workspace", bb.Workspace(), "per_user_oauth", options.perUserOAuth)
	err := server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func httpHandler(ctx context.Context, impl *mcp.Implementation, bb *bitbucket.Client, log *slog.Logger, policy tools.Policy, secret string, perUser bool) http.Handler {
	rt := tools.NewRuntime()
	newCaller := func(id string, client *bitbucket.Client) *httpCaller {
		return &httpCaller{id: id, bb: client,
			stateful:  sync.OnceValue(func() *mcp.Server { return rt.Server(ctx, impl, client, log, policy, "") }),
			stateless: sync.OnceValue(func() *mcp.Server { return rt.Server(ctx, impl, client, log, policy, id) }),
		}
	}
	gateway := newGateway(secret, perUser, bb, newCaller)
	getServer := func(r *http.Request) *mcp.Server {
		caller := r.Context().Value(httpCallerKey{}).(*httpCaller)
		if statelessRequest(r) {
			return caller.stateless()
		}
		return caller.stateful()
	}
	opts := mcp.StreamableHTTPOptions{SessionTimeout: 15 * time.Minute, MaxRequestBodyBytes: 4 << 20, Logger: log}
	stateful := mcp.NewStreamableHTTPHandler(getServer, &opts)
	stateless := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: opts.MaxRequestBodyBytes, Logger: log})
	mux := http.NewServeMux()
	mux.Handle("/mcp", gateway.protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if statelessRequest(r) {
			if r.Header.Get("Mcp-Session-Id") != "" {
				http.Error(w, "session IDs are not supported by this protocol version", http.StatusBadRequest)
				return
			}
			stateless.ServeHTTP(w, r)
			return
		}
		stateful.ServeHTTP(w, r)
	})))
	return mux
}

func statelessRequest(r *http.Request) bool {
	return r.Header.Get("Mcp-Protocol-Version") >= "2026-07-28"
}
