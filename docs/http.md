# Streamable HTTP

Start `bitbucket-cloud-mcp-http` to serve MCP at `http://127.0.0.1:8080/mcp`.
Use `--http-addr 127.0.0.1:9090` to change the listener. For stdio, run
`bitbucket-cloud-mcp`. Both transports support the same tool policies and
`--read-only`.

The listener serves plain HTTP. Keep it on loopback or a private network
behind an authenticated TLS proxy. Never expose a plaintext bearer endpoint
to the internet. Forward the Authorization and MCP headers, allow streaming
responses, and preserve session affinity. When proxying to a loopback listener,
send a loopback Host header for the SDK's DNS rebinding check. Browser requests
with an Origin header are refused. Idle sessions expire after 15 minutes.

## Shared credentials

Configure [Bitbucket credentials](configuration.md) on the server. Also supply
a separate random `BITBUCKET_MCP_HTTP_TOKEN` through a secret manager.
Clients send `Authorization: Bearer <MCP token>` on every request.
Anyone with this token can use the configured Bitbucket account within
the server's access limits. Keep it separate from Bitbucket credentials.

```sh
bitbucket-cloud-mcp-http --read-only
```

## Bifrost per-user OAuth

Use this mode behind a trusted gateway that handles the Bitbucket authorization
code flow. The gateway holds the consumer credentials and manages user login,
refresh and consent. Configure `BITBUCKET_WORKSPACE` on the MCP server and
disable `BITBUCKET_LOCAL_BROWSER`. Supply the same independent random
`BITBUCKET_MCP_HTTP_TOKEN` to the gateway and the server via a secret manager.
Shared Bitbucket credentials are ignored in this mode.

Bifrost must send both headers on every request, including discovery.

- `X-MCP-Gateway-Token` authenticates the gateway to this MCP listener.
  Configure it as a static header. Prevent callers from overriding it.
- `Authorization: Bearer <Bitbucket access token>` supplies the user's delegated
  credential for calls to Bitbucket. The server checks the gateway first.
  A valid Bitbucket token alone cannot access the listener.

This is a private gateway integration. It does not implement a public MCP
OAuth authorization server or advertise OAuth discovery. Limit access to the
gateway and protect both headers from logs, plugins and intermediaries.

```sh
bitbucket-cloud-mcp-http --per-user-oauth --read-only
```

1. Register a Bitbucket OAuth consumer with Bifrost's public callback URL,
   typically `https://<bifrost-host>/api/oauth/callback` including any base
   path. Enable Account Read (`account`) for identity verification and
   the OAuth scopes for your tools.
2. Configure [Per-User OAuth in Bifrost](https://github.com/maximhq/bifrost/blob/main/docs/mcp/auth/per-user-oauth.mdx)
   with connection type `http`. The example assumes both processes share
   the same loopback interface and uses read access to repositories.
   Resolve the environment references in Bifrost.
3. Run **Verify** in the gateway UI and complete the initial sign-in.
   Configure a distinct authenticated identity for each caller. Test
   `get_uuid` with `{"user":"me"}` from two accounts and check each UUID.

```json
{
  "mcp": {
    "client_configs": [
      {
        "name": "bitbucket",
        "connection_type": "http",
        "connection_string": "http://127.0.0.1:8080/mcp",
        "auth_type": "per_user_oauth",
        "headers": {
          "X-MCP-Gateway-Token": "env.BITBUCKET_MCP_HTTP_TOKEN"
        },
        "oauth_config": {
          "client_id": "env.BITBUCKET_OAUTH_CLIENT_ID",
          "client_secret": "env.BITBUCKET_OAUTH_CLIENT_SECRET",
          "authorize_url": "https://bitbucket.org/site/oauth2/authorize",
          "token_url": "https://bitbucket.org/site/oauth2/access_token",
          "scopes": ["account", "repository"]
        },
        "tools_to_execute": ["*"]
      }
    ]
  }
}
```

## Session and request limits

The server checks delegated credentials with `GET /2.0/user`. Concurrent requests
for the same token share one check. Successful checks are cached for up to
30 seconds, with a maximum of 64 entries. A Bitbucket 401 invalidates the
cached credential. Failed checks are never cached. A 429 preserves the
retry delay when available. Tool requests still use the caller's own token.

- Stateful sessions bind to the original credential. Open a new session after
  rotation. Closing the last subscribing session stops the poller. References
  from `store_secret` expire when that session closes. Bifrost may open a
  separate session for each call.
- Stateless HTTP (MCP 2026-07-28) binds single-use confirmations and secret
  references to the authenticated credential. Follow-up requests must reach
  the same process with the same credential. Approval requires identical tool
  arguments and lasts at most 10 minutes. A secret reference lasts 15 minutes.
  Switching credentials requires fresh approval and new references. All clients
  using shared mode represent one identity. Use per-user mode for isolation.
- Polling slots, approval pages, retained listeners and secret storage limits
  apply across users of one server process. Restarting clears all stored state.

Browser confirmations and secret entry use a temporary loopback page on the
MCP host. A remote browser needs access to that loopback address and the client
must support URL elicitation. Start with read-only tools for remote deployments.
