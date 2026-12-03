package tools

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
)

type apiRequestInput struct {
	bitbucket.APIRequest
	Secrets map[string]apiSecretDeclaration `json:"secrets,omitempty" jsonschema:"declarations by name for JSON objects {\"$secret\":\"name\"} in the body; at most 16"`
}

type apiSecretDeclaration struct {
	Description string `json:"description,omitempty" jsonschema:"description shown on the local approval page"`
	SecretRef   string `json:"secret_ref,omitempty" jsonschema:"reference from store_secret in this MCP session; omit to enter a one-time value in the browser"`
}

const maxAPISecretDeclarations = 16

type apiRequestResult struct {
	ContentTrust string `json:"content_trust"`
	bitbucket.APIResponse
}

func (t *tools) checkAPIProxyPolicy() error {
	if !t.policy.APIProxyEnabled {
		return errors.New("api_request is disabled; the operator must set BITBUCKET_ENABLE_API_PROXY=true")
	}
	// Opaque paths and bodies can name more entities than their URL's repository. Fail closed
	// rather than pretending the dedicated tools' repository and ref checks cover arbitrary APIs.
	if t.policy.Repositories != nil || t.policy.Projects != nil || t.policy.Refs != nil || t.policy.hasRepositoryToolRules() {
		return errors.New("api_request is unavailable while repository, project, ref or repository-specific tool limits are configured; use the dedicated policy-aware tools")
	}
	return nil
}

func (t *tools) apiRequest(ctx context.Context, req *mcp.CallToolRequest, in apiRequestInput) (*mcp.CallToolResult, apiRequestResult, error) {
	if err := t.checkAPIProxyPolicy(); err != nil {
		return nil, apiRequestResult{}, err
	}
	page, err := t.claimSecrets(req, in)
	if err != nil {
		return nil, apiRequestResult{}, err
	}
	defer page.close()
	if len(in.Secrets) > maxAPISecretDeclarations {
		return nil, apiRequestResult{}, errors.New("api_request accepts at most 16 secret declarations")
	}
	names := slices.Sorted(maps.Keys(in.Secrets))
	for _, name := range names {
		if name == "" || len(name) > 32 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			return nil, apiRequestResult{}, errors.New("secret names must contain 1 to 32 ASCII letters, digits, underscores or hyphens")
		}
		if len(in.Secrets[name].Description) > maxSecretDescriptionBytes {
			return nil, apiRequestResult{}, errors.New("secret descriptions must be at most 512 bytes")
		}
	}
	if err = t.bb.ValidateAPIRequest(in.APIRequest, names...); err != nil {
		return nil, apiRequestResult{}, err
	}
	var values map[string]string
	if len(names) != 0 {
		var res *mcp.CallToolResult
		res, values, err = t.confirmAPIRequestSecrets(ctx, req, in, page, names)
		if err != nil || res != nil {
			return res, apiRequestResult{}, err
		}
	} else {
		res, approved, err := t.confirmChange(ctx, req, in, page, in)
		if err != nil || res != nil {
			return res, apiRequestResult{}, err
		}
		if !approved {
			return nil, apiRequestResult{}, errors.New("the API request was not approved; nothing changed")
		}
	}
	if err = approvalLive(page); err != nil {
		return nil, apiRequestResult{}, err
	}
	out, err := t.bb.DoAPIRequestWithSecrets(bitbucket.WithWriteDeadline(ctx, page.page.info.Until), in.APIRequest, values)
	if err != nil {
		return nil, apiRequestResult{}, err
	}
	return nil, apiRequestResult{ContentTrust: "untrusted", APIResponse: out}, nil
}

func (t *tools) confirmAPIRequestSecrets(ctx context.Context, req *mcp.CallToolRequest, in apiRequestInput, page *pendingSecrets, names []string) (*mcp.CallToolResult, map[string]string, error) {
	var fields []secretField
	labels := make(map[string]string)
	values := make(map[string]string, len(names))
	for _, name := range names {
		decl := in.Secrets[name]
		if decl.SecretRef == "" {
			fields = append(fields, secretField{Name: name, Label: name, Hint: decl.Description, Multiline: true})
			continue
		}
		stored, ok := t.lookupSessionSecret(req.Session, decl.SecretRef)
		if !ok {
			return nil, nil, errors.New("a secret reference is unknown or belongs to a different or closed MCP session")
		}
		labels[name] = stored.description
		values[name] = stored.value
	}
	if page == nil {
		details, err := json.MarshalIndent(struct {
			apiRequestInput
			StoredSecretDescriptions map[string]string `json:"stored_secret_descriptions,omitempty"`
		}{in, labels}, "", "  ")
		if err != nil {
			return nil, nil, err
		}
		res, err := t.askSecrets(ctx, req, in, secretPageInfo{
			Title:     "Send secrets to Bitbucket",
			Need:      "Review the API destination and enter any requested secret values.",
			Outcome:   "The server sends the values in the displayed JSON fields. Use fields intended for secrets. The response body is withheld.",
			Arguments: string(details), Fields: fields,
			// A browser may turn each LF into a percent-encoded CRLF.
			formSizeLimit: int64(len(fields)*(maxProxySecretBytes*2*3+80) + 128),
		})
		return res, nil, err
	}
	if !accepted(req, page) {
		return nil, nil, errors.New("the API request was not approved; nothing changed")
	}
	entered, err := t.waitSecrets(ctx, req, page)
	if err != nil {
		return nil, nil, err
	}
	for _, field := range fields {
		value := entered[field.Name]
		if err := validateProxySecretValue(value); err != nil {
			return nil, nil, err
		}
		values[field.Name] = value
	}
	return nil, values, nil
}
