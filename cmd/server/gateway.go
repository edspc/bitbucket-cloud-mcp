//go:build httpserver

package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/edspc/bitbucket-cloud-mcp/internal/bitbucket"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const gatewayHeader = "X-MCP-Gateway-Token"

type httpCallerKey struct{}
type httpCaller struct {
	id                  string
	bb                  *bitbucket.Client
	stateful, stateless func() *mcp.Server
}

type gateway struct {
	key       [32]byte
	shared    *httpCaller
	bb        *bitbucket.Client
	newCaller func(string, *bitbucket.Client) *httpCaller
	mu        sync.Mutex
	users     map[string]*userCheck
}

type userCheck struct {
	ready  chan struct{}
	timer  *time.Timer
	caller *httpCaller
	until  time.Time
	err    error
}

func newGateway(secret string, perUser bool, bb *bitbucket.Client, newCaller func(string, *bitbucket.Client) *httpCaller) *gateway {
	g := &gateway{key: sha256.Sum256([]byte(secret)), bb: bb, newCaller: newCaller, users: make(map[string]*userCheck)}
	if !perUser {
		g.shared = newCaller("shared", bb)
	}
	return g
}

// Coalesce concurrent checks for the same credential. Never cache failed checks.
func (g *gateway) user(ctx context.Context, token string) (*httpCaller, error) {
	const maxUsers = 64
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	g.mu.Lock()
	if check := g.users[id]; check != nil && (check.caller == nil || time.Now().Before(check.until) && check.caller.bb.AccessTokenValid()) {
		g.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-check.ready:
			return check.caller, check.err
		}
	}
	if stale := g.users[id]; stale != nil {
		stale.timer.Stop()
		delete(g.users, id)
	}
	if len(g.users) >= maxUsers {
		// Bound memory even if all entries are currently in use.
		for key, entry := range g.users {
			if entry.caller != nil {
				entry.timer.Stop()
				delete(g.users, key)
				break
			}
		}
		if len(g.users) >= maxUsers {
			g.mu.Unlock()
			return nil, &bitbucket.APIError{Status: http.StatusTooManyRequests, RetryAfter: time.Second}
		}
	}
	check := &userCheck{ready: make(chan struct{})}
	g.users[id] = check
	g.mu.Unlock()
	// Existing SDK sessions can outlive this cache entry. A rejection on any
	// of them must also invalidate the current check for this credential.
	client := g.bb.WithAccessToken(token, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if current := g.users[id]; current != nil {
			if current.timer != nil {
				current.timer.Stop()
			}
			delete(g.users, id)
		}
	})
	_, err := client.UserUUID(ctx, "me")
	g.mu.Lock()
	defer g.mu.Unlock()
	defer close(check.ready)
	if g.users[id] != check {
		if err == nil {
			err = auth.ErrInvalidToken
		}
	} else if err != nil {
		delete(g.users, id)
	}
	if err != nil {
		check.err = err
		return nil, err
	}
	const ttl = 30 * time.Second
	check.caller = g.newCaller(id, client)
	check.until = time.Now().Add(ttl)
	check.timer = time.AfterFunc(ttl, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.users[id] == check {
			delete(g.users, id)
		}
	})
	return check.caller, nil
}

func (g *gateway) authorize(r *http.Request) (*httpCaller, error) {
	fields := strings.Fields(r.Header.Get("Authorization"))
	if len(r.Header.Values("Authorization")) != 1 || len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return nil, auth.ErrInvalidToken
	}
	key := fields[1]
	if g.shared == nil {
		if len(r.Header.Values(gatewayHeader)) != 1 {
			return nil, auth.ErrInvalidToken
		}
		key = r.Header.Get(gatewayHeader)
	}
	digest := sha256.Sum256([]byte(key))
	if key == "" || subtle.ConstantTimeCompare(digest[:], g.key[:]) != 1 {
		return nil, auth.ErrInvalidToken
	}
	if g.shared != nil {
		return g.shared, nil
	}
	// Only the independently authenticated gateway may supply a delegated credential.
	if key == fields[1] {
		return nil, auth.ErrInvalidToken
	}
	return g.user(r.Context(), fields[1])
}

func (g *gateway) protect(next http.Handler) http.Handler {
	// Bind the SDK's session checks to the verified caller. Strip credentials
	// before the SDK copies request headers into tool requests.
	bind := func(ctx context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
		r.Header.Del("Authorization")
		r.Header.Del(gatewayHeader)
		return &auth.TokenInfo{UserID: ctx.Value(httpCallerKey{}).(*httpCaller).id}, nil
	}
	protected := auth.RequireBearerToken(bind, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Origin")) != 0 || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			http.Error(w, "browser origins are not allowed", http.StatusForbidden)
			return
		}
		caller, err := g.authorize(r)
		if err != nil {
			writeAuthError(w, err)
			return
		}
		if g.shared == nil {
			// Bifrost reserves Authorization for the delegated token. Only the
			// independent gateway key is the credential for the MCP transport.
			r.Header.Set("Authorization", "Bearer "+r.Header.Get(gatewayHeader))
		}
		protected.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), httpCallerKey{}, caller)))
	})
}

func writeAuthError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var api *bitbucket.APIError
	if errors.Is(err, auth.ErrInvalidToken) {
		status = http.StatusUnauthorized
	} else if errors.As(err, &api) && api.Status >= 400 && api.Status < 600 {
		status = api.Status
		if api.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.FormatInt(int64((api.RetryAfter-1)/time.Second)+1, 10))
		}
	}
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if status == http.StatusForbidden {
		http.Error(w, "Bitbucket account scope required", status)
		return
	}
	http.Error(w, http.StatusText(status), status)
}
