package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"time"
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
	SecretRef string `json:"secret_ref" jsonschema:"opaque reference for this session or, on stateless HTTP, the same credential for 15 minutes"`
}

type secretOwner struct {
	session  *mcp.ServerSession
	identity string
}

func (t *tools) owner(session *mcp.ServerSession) secretOwner {
	if t.statelessID != "" {
		return secretOwner{identity: t.statelessID}
	}
	return secretOwner{session: session}
}

type storedSecret struct {
	expires     time.Time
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
	secret, ok := t.sessionSecrets[t.owner(session)][ref]
	return secret, ok && (secret.expires.IsZero() || time.Now().Before(secret.expires))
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
		outcome := "The server keeps the value in memory until this MCP session closes. The client receives an opaque reference for later API requests."
		if t.statelessID != "" {
			outcome = "This reference works with the same HTTP credential for 15 minutes. Each use requires approval."
		}
		details, err := json.MarshalIndent(in, "", "  ")
		if err != nil {
			return nil, out, err
		}
		res, err := t.askSecrets(ctx, req, in, secretPageInfo{
			Title:     "Store a secret for this MCP session",
			Need:      "Enter the value and confirm its description.",
			Outcome:   outcome,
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
	owner := t.owner(req.Session)
	secrets := t.sessionSecrets[owner]
	if secrets == nil {
		if len(t.sessionSecrets) >= maxSecretSessions {
			return nil, out, errors.New("too many MCP sessions have stored secrets")
		}
		secrets = make(map[string]storedSecret)
		t.sessionSecrets[owner] = secrets
		if owner.session != nil {
			go func() {
				_ = owner.session.Wait()
				t.mu.Lock()
				defer t.mu.Unlock()
				delete(t.sessionSecrets, owner)
			}()
		}
	}
	if len(secrets) >= maxStoredSecrets {
		return nil, out, errors.New("an MCP session can store at most 32 secrets")
	}
	out.SecretRef = "sec_" + rand.Text()
	secret := storedSecret{value: values["secret"], description: in.Description}
	if owner.session == nil {
		const ttl = 15 * time.Minute
		secret.expires = time.Now().Add(ttl)
		ref, rt := out.SecretRef, t.Runtime
		time.AfterFunc(ttl, func() {
			rt.mu.Lock()
			defer rt.mu.Unlock()
			delete(secrets, ref)
			if len(secrets) == 0 {
				delete(rt.sessionSecrets, owner)
			}
		})
	}
	secrets[out.SecretRef] = secret
	return nil, out, nil
}
