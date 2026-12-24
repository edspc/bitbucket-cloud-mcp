# bitbucket-cloud-mcp

[MCP](https://modelcontextprotocol.io) server for Bitbucket Cloud. It connects
clients over stdio or Streamable HTTP to repository search, pull requests, Pipelines and
repository settings.

## Install the stdio server with Homebrew

```sh
brew install edspc/extended/bitbucket-cloud-mcp
```

To update an existing installation, run the following commands.

```sh
brew update
brew upgrade edspc/extended/bitbucket-cloud-mcp
```

## Download the latest binary

Download and install the latest executable from GitHub Releases for macOS or
Linux on ARM64 or x86-64. Set `binary=bitbucket-cloud-mcp-http` for HTTP.

```sh
binary=bitbucket-cloud-mcp
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
curl -fL -o "$binary" "https://github.com/edspc/bitbucket-cloud-mcp/releases/latest/download/${binary}-${os}-${arch}" &&
  mkdir -p "$HOME/.local/bin" &&
  install -m 0755 "$binary" "$HOME/.local/bin/$binary"
```

## Build from source

With the Go version in [`go.mod`](go.mod), run `make install` from the
checkout to install both binaries. The default destination is `~/.local/bin`. Set `BINDIR` to choose
another directory.

## Connect an MCP client

Add the install directory to `PATH` or use the executable's absolute path.
Check the installed version with `bitbucket-cloud-mcp --version` or
`bitbucket-cloud-mcp-http --version`.

Set the workspace and choose [an API token or OAuth client credentials](docs/configuration.md).
Register `bitbucket-cloud-mcp` with a stdio client or start
[Streamable HTTP](docs/http.md) with `bitbucket-cloud-mcp-http`. For Bifrost per-user OAuth, see [gateway setup](docs/http.md#bifrost-per-user-oauth).
On macOS, `bitbucket-cloud-mcp configure` can save API token settings in Keychain.

## Documentation

- [CLI](docs/cli.md)
- [Configuration and access limits](docs/configuration.md)
- [Setup in Codex](docs/codex.md)
- [Setup in Claude Code](docs/claude-code.md)
- [Setup in Claude Desktop](docs/claude-desktop.md)
- [Tools](docs/tools.md)
- [Status subscriptions and rate limits](docs/subscriptions.md)
- [Security and secret entry](docs/security.md)
- [Development and checks](docs/development.md)
- [Releases](docs/releases.md)

[MIT License](LICENSE)
