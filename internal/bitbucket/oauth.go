package bitbucket

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

const oauthTokenPath = "/site/oauth2/access_token"

// Project-restricted clients share the cache. A caller waiting for a refresh
// can still time out or lose its write approval.
type oauthCache struct {
	onUnauthorized func()
	token          atomic.Pointer[oauth2.Token]
	refresh        chan struct{}
}

// WithAccessToken isolates the gateway session while retaining global request pacing.
// Only the gateway can renew a delegated token.
func (c *Client) WithAccessToken(token string, onUnauthorized func()) *Client {
	user := *c
	user.cfg = Config{Workspace: c.cfg.Workspace, RequestInterval: c.cfg.RequestInterval}
	user.oauth = &oauthCache{onUnauthorized: onUnauthorized}
	user.oauth.token.Store(&oauth2.Token{AccessToken: token})
	return &user
}

// AccessTokenValid reports whether the cached credential is still usable.
func (c *Client) AccessTokenValid() bool { return c.oauth != nil && c.oauth.token.Load().Valid() }

func (c *Client) oauthToken(ctx context.Context) (*oauth2.Token, error) {
	if token := c.oauth.token.Load(); token.Valid() {
		return token, nil
	}
	if c.oauth.refresh == nil {
		return nil, errors.New("invalid delegated OAuth token; reconnect to the MCP server")
	}
	select {
	case c.oauth.refresh <- struct{}{}:
		defer func() { <-c.oauth.refresh }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if token := c.oauth.token.Load(); token.Valid() {
		return token, nil
	}
	if err := waitForRequestSlot(ctx, c.pacer, RequestPacerFrom(ctx)); err != nil {
		return nil, err
	}
	credentials := clientcredentials.Config{
		ClientID: c.cfg.OAuthClientID, ClientSecret: c.cfg.OAuthClientSecret,
		TokenURL: WebURL + oauthTokenPath, AuthStyle: oauth2.AuthStyleInHeader,
	}
	token, err := credentials.Token(context.WithValue(ctx, oauth2.HTTPClient, c.http))
	if err != nil {
		// RetrieveError includes the untrusted token endpoint response.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var failure *oauth2.RetrieveError
		if errors.As(err, &failure) && failure.Response != nil {
			status := apiStatus(http.MethodPost, oauthTokenPath, failure.Response)
			status.rateLimitResource = ""
			return nil, status
		}
		return nil, errors.New("bitbucket OAuth token request failed")
	}
	if !strings.EqualFold(token.Type(), "Bearer") || !token.Valid() || token.Expiry.IsZero() {
		return nil, errors.New("bitbucket OAuth returned no usable expiring bearer token")
	}
	c.oauth.token.Store(token)
	return token, nil
}

// Explicit repository-token probes and signed storage URLs keep their own authentication.
func (c *Client) dispatch(waitCtx context.Context, req *http.Request) (*http.Response, error) {
	var token *oauth2.Token
	for {
		if c.oauth != nil && req.Header.Get("Authorization") == "" && inAPI(req.URL.String()) {
			var err error
			token, err = c.oauthToken(waitCtx)
			if err != nil {
				return nil, err
			}
		}
		if err := waitForRequestSlot(waitCtx, c.pacer, RequestPacerFrom(waitCtx)); err != nil {
			return nil, err
		}
		if token == nil {
			return c.http.Do(req)
		}
		// The token may have expired or been rejected while waiting for a slot.
		if token.Valid() && c.oauth.token.Load() == token {
			break
		}
	}
	sent := req.Clone(req.Context())
	sent.Header.Set("Authorization", "Bearer "+token.AccessToken)
	resp, err := c.http.Do(sent)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		return nil, errors.New("bitbucket OAuth API transport failed")
	}
	if resp.Request == nil {
		resp.Request = sent
	}
	// A 401 invalidates only this token. Never replay a possibly applied write.
	if resp.StatusCode == http.StatusUnauthorized {
		c.oauth.token.CompareAndSwap(token, nil)
		if c.oauth.onUnauthorized != nil {
			c.oauth.onUnauthorized()
		}
	}
	return resp, nil
}
