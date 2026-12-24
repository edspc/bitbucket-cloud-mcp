package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/edspc/bitbucket-cloud-mcp/internal/tools"
)

const version = "0.11.0"

type serverOptions struct {
	transportOptions
	readOnly            bool
	webhookURLRedaction string
	requestIntervalMS   string
}

// Informational commands exit before loading credentials or starting the server.
func commandLine(args []string, out io.Writer) (serverOptions, bool, error) {
	var options serverOptions
	if len(args) != 1 || args[0] != "--version" && args[0] != "--help" && args[0] != "-h" {
		flags := flag.NewFlagSet(binaryName, flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		transportFlags(flags, &options.transportOptions)
		flags.BoolVar(&options.readOnly, "read-only", false, "")
		flags.Func("request-interval-ms", "", func(value string) error {
			if _, err := parseRequestInterval(value); err != nil {
				return err
			}
			options.requestIntervalMS = value
			return nil
		})
		flags.Func("webhook-url-redaction", "", func(mode string) error {
			if !tools.ValidWebhookRedaction(mode) {
				return errors.New("must be query or path+query")
			}
			options.webhookURLRedaction = mode
			return nil
		})
		if err := flags.Parse(args); err != nil {
			return options, true, fmt.Errorf("unknown argument or invalid flag value: %w", err)
		}
		if flags.NArg() != 0 {
			return options, true, fmt.Errorf("unknown argument %q; use --help", flags.Arg(0))
		}
		return options, false, nil
	}
	var err error
	switch args[0] {
	case "--version":
		_, err = fmt.Fprintf(out, "%s %s\n", binaryName, version)
	case "--help", "-h":
		_, err = io.WriteString(out, `Usage: `+binaryName+transportArgs+` [--read-only] [--webhook-url-redaction MODE] [--request-interval-ms MS]
       `+binaryName+` configure | --help | --version

`+transportHelp+`

configure edits one saved setting or runs full setup, saving to macOS Keychain.
The API token is hidden; configure requires a terminal.
Environment variables override saved Keychain parameters.

Required configuration parameters for MCP mode:
  BITBUCKET_WORKSPACE   Workspace slug

Bitbucket credentials for shared access (set both for OAuth):
  BITBUCKET_OAUTH_CLIENT_ID       OAuth consumer key
  BITBUCKET_OAUTH_CLIENT_SECRET   OAuth consumer secret

Alternatively, omit both OAuth variables for Basic authentication:
  BITBUCKET_EMAIL       Atlassian account email
  BITBUCKET_API_TOKEN   Bitbucket API token; supply through a secret manager

Optional access limits (JSON arrays; unset allows all):
  BITBUCKET_ALLOWED_REPOS      Exact repository slugs; [] denies all
  BITBUCKET_ALLOWED_PROJECTS   Exact project keys or UUIDs; [] denies all
  BITBUCKET_ALLOWED_TOOLS      tool, !tool, tool@repo, !tool@repo; * matches all tools
  BITBUCKET_ALLOWED_REFS       branch:<name> or tag:<name>; [] denies all
  With both repository and project lists, either list allows a repository.
  Tool denials win. With only denials, other calls are allowed; [] allows all.
  Repository-specific tool rules require an explicit repository in the call.

Optional browser confirmation (JSON array; unset or [] confirms every write):
  BITBUCKET_CONFIRM_TOOLS      Exact tool names; ["*"] confirms every tool
  Secret entry always requires the browser page.

Optional local browser (disabled by default):
  BITBUCKET_LOCAL_BROWSER   Set true to open approval pages in the system browser
  Use with local desktop clients that cannot open MCP URL elicitation.

Optional read-only mode:
  --read-only or BITBUCKET_READ_ONLY=true registers only read-only tools.

Optional webhook URL redaction:
  --webhook-url-redaction or BITBUCKET_WEBHOOK_URL_REDACTION
  query (default) keeps the path, path+query shows only the origin.

Optional request throttling:
  --request-interval-ms or BITBUCKET_REQUEST_INTERVAL_MS
  Minimum milliseconds between Bitbucket request starts across this server.
  Defaults to 50 ms. The valid range is 0 to 60000. Use 0 to disable it.

Optional API proxy (disabled by default):
  BITBUCKET_ENABLE_API_PROXY   Set true to register api_request
  Proxy requests require unrestricted repository/project/ref policy and no
  repository-specific tool rules.

--help and --version do not require environment configuration.
Documentation: https://github.com/edspc/bitbucket-cloud-mcp#readme
`)
	}
	return options, true, err
}
