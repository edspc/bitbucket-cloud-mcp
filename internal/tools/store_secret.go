package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxProxySecretBytes       = 4096
	maxSecretDescriptionBytes = 512
	maxStoredSecrets          = 32
	maxSecretSessions         = 16
)

type storeSecretInput struct {
	Description string `json:"description" jsonschema:"describe the secret so the operator can recognize it on future approval pages; up to 512 bytes"`
}

type storeSecretResult struct {
	SecretRef string `json:"secret_ref" jsonschema:"opaque reference for a later api_request in the same MCP session"`
}

type storedSecret struct {
	value       string
	description string
}

func validateProxySecretValue(value string) error {
	if value == "" || len(value) > maxProxySecretBytes || !utf8.ValidString(value) {
		return errors.New("secret values must contain 1 to 4096 bytes of UTF-8 text")
	}
	return nil
}

func (t *tools) lookupSessionSecret(session *mcp.ServerSession, ref string) (storedSecret, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	secret, ok := t.sessionSecrets[session][ref]
	return secret, ok
}

func (t *tools) storeSecret(ctx context.Context, req *mcp.CallToolRequest, in storeSecretInput) (*mcp.CallToolResult, storeSecretResult, error) {
	var out storeSecretResult
	if err := t.checkAPIProxyPolicy(); err != nil {
		return nil, out, err
	}
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, out, err
	}
	defer page.close()
	if strings.TrimSpace(in.Description) == "" || len(in.Description) > maxSecretDescriptionBytes {
		return nil, out, errors.New("description must contain 1 to 512 bytes of nonblank text")
	}
	if page == nil {
		details, err := json.MarshalIndent(in, "", "  ")
		if err != nil {
			return nil, out, err
		}
		res, err := t.askSecrets(ctx, req, in, secretPageInfo{
			Title:     "Store a secret for this MCP session",
			Need:      "Enter the value and confirm its description.",
			Outcome:   "The server keeps the value in memory until this MCP session closes. The client receives an opaque reference for later API requests.",
			Arguments: string(details), Fields: []secretField{{Name: "secret", Label: "Secret value", Multiline: true}},
		})
		return res, out, err
	}
	if !accepted(req, page) {
		return nil, out, errors.New("the secret was not approved for storage")
	}
	values, err := t.waitSecrets(ctx, req, page)
	if err != nil {
		return nil, out, err
	}
	if err = validateProxySecretValue(values["secret"]); err != nil {
		return nil, out, err
	}
	if err = approvalLive(page); err != nil {
		return nil, out, err
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	session := req.Session
	secrets := t.sessionSecrets[session]
	if secrets == nil {
		if len(t.sessionSecrets) >= maxSecretSessions {
			return nil, out, errors.New("too many MCP sessions have stored secrets")
		}
		secrets = make(map[string]storedSecret)
		t.sessionSecrets[session] = secrets
		go func() {
			_ = session.Wait()
			t.mu.Lock()
			defer t.mu.Unlock()
			delete(t.sessionSecrets, session)
		}()
	}
	if len(secrets) >= maxStoredSecrets {
		return nil, out, errors.New("an MCP session can store at most 32 secrets")
	}
	out.SecretRef = "sec_" + rand.Text()
	secrets[out.SecretRef] = storedSecret{value: values["secret"], description: in.Description}
	return nil, out, nil
}
