package bitbucket

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type Webhook struct {
	UUID        string   `json:"uuid"`
	URL         string   `json:"url"`
	Description string   `json:"description"`
	Active      bool     `json:"active"`
	Events      []string `json:"events"`
	SecretSet   bool     `json:"secret_set"`
	CreatedAt   string   `json:"created_at,omitempty"`
}

type WebhookSettings struct {
	URL         *string   `json:"url,omitempty"`
	Description *string   `json:"description,omitempty"`
	Active      *bool     `json:"active,omitempty"`
	Events      *[]string `json:"events,omitempty"`
}

type WebhookWrite struct {
	WebhookSettings
	Secret       *string `json:"secret,omitempty"`
	RemoveSecret bool    `json:"-"`
}

func (w WebhookWrite) MarshalJSON() ([]byte, error) {
	if w.RemoveSecret {
		return json.Marshal(struct {
			WebhookSettings
			Secret *string `json:"secret"`
		}{WebhookSettings: w.WebhookSettings})
	}
	type payload WebhookWrite
	return json.Marshal(payload(w))
}

// PublicWebhookURL hides user info, query and fragment, and optionally the path.
func PublicWebhookURL(raw string, includePath bool) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ""
	}
	origin := url.URL{Scheme: u.Scheme, Host: u.Host}
	if includePath {
		origin.Path, origin.RawPath = u.Path, u.RawPath
	}
	return origin.String()
}

func isWebhookAPIPath(path string) bool {
	path = strings.TrimPrefix(path, "/2.0/")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	return len(parts) >= 4 && parts[0] == "repositories" && parts[3] == "hooks" ||
		len(parts) >= 3 && parts[0] == "workspaces" && parts[2] == "hooks"
}

func (c *Client) ListWebhooks(ctx context.Context, repo string, page, limit int, before *Repository) (Page[Webhook], error) {
	target, err := c.repositoryReadURL(ctx, repo, before, "hooks")
	if err != nil {
		return Page[Webhook]{}, err
	}
	q := url.Values{"page": {strconv.Itoa(page)}, "pagelen": {strconv.Itoa(limit)}}
	result, err := readPageUnchecked[Webhook](ctx, c, target+"?"+q.Encode(), limit)
	return Page[Webhook]{Values: result.Values, More: result.Next != "", Total: result.Size}, err
}

func (c *Client) Webhook(ctx context.Context, repo, id string, before *Repository) (Webhook, error) {
	target, err := c.repositoryReadURL(ctx, repo, before, "hooks", id)
	if err != nil {
		return Webhook{}, err
	}
	var hook Webhook
	err = c.sendUnchecked(ctx, http.MethodGet, target, c.basicAuth, nil, &hook)
	return hook, err
}

// CreateWebhook writes to a resolved repository UUID. Recheck the slug and
// project before writing when repository policy can change after batch preflight.
func (c *Client) CreateWebhook(ctx context.Context, repo string, before Repository, write WebhookWrite, recheck bool) (Webhook, error) {
	checkCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	if err := c.checkWebhookRepositorySlug(repo); err != nil {
		return Webhook{}, err
	}
	if err := c.checkWebhookRepository(repo, before); err != nil {
		return Webhook{}, err
	}
	if recheck {
		current, err := c.webhookRepository(checkCtx, repo)
		if err != nil {
			return Webhook{}, err
		}
		if current.UUID != before.UUID || current.Project.Key != before.Project.Key || current.Project.UUID != before.Project.UUID {
			return Webhook{}, errors.New("repository identity or project changed; call the tool again")
		}
	}
	if err := checkCtx.Err(); err != nil {
		return Webhook{}, err
	}
	var hook Webhook
	err := c.sendUnchecked(ctx, http.MethodPost, APIURL+c.repoPath(before.UUID, "hooks"), c.basicAuth, write, &hook)
	return hook, err
}

func (c *Client) WriteWebhook(ctx context.Context, repo string, before Repository, id string, write *WebhookWrite) (Webhook, error) {
	checkCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	if err := c.checkRepositoryIdentity(checkCtx, repo, before); err != nil {
		return Webhook{}, err
	}
	path := c.repoPath(before.UUID, "hooks", id)
	if write == nil {
		return Webhook{}, c.sendUnchecked(ctx, http.MethodDelete, APIURL+path, c.basicAuth, nil, nil)
	}
	var hook Webhook
	err := c.sendUnchecked(ctx, http.MethodPut, APIURL+path, c.basicAuth, *write, &hook)
	return hook, err
}
