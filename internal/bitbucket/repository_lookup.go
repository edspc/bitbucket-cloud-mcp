package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

func (c *Client) checkRepositoryLookup(repo string, target Repository) error {
	if !strings.EqualFold(target.Slug, repo) || !ValidRepositoryUUID(target.UUID) ||
		target.FullName != "" && !strings.EqualFold(target.FullName, c.cfg.Workspace+"/"+repo) {
		return errors.New("bitbucket returned no matching repository identity")
	}
	if !c.allowsRepositoryProject(repo, target.Project.Key, target.Project.UUID) {
		return errors.New("repository project is not allowed by the server policy")
	}
	return nil
}

func (c *Client) RepositoryIdentity(ctx context.Context, repo string) (Repository, error) {
	target, err := c.lookupRepository(ctx, repo, "uuid,slug,project.key,project.uuid")
	if err != nil {
		return Repository{}, err
	}
	if err := c.checkRepositoryLookup(repo, target); err != nil {
		return Repository{}, err
	}
	return target, nil
}

// LookupRepositories resolves and authorizes every requested repository.
// The boolean reports whether the last API lookup covered the first target.
func (c *Client) LookupRepositories(ctx context.Context, repos []string) ([]Repository, bool, error) {
	targets := make([]Repository, len(repos))
	for _, repo := range repos {
		if err := c.checkRepositoryLookupSlug(repo); err != nil {
			return nil, false, fmt.Errorf("repository %q: %w", repo, err)
		}
	}
	firstCheckedLast := len(repos) == 1
	// Bound the query URL even for 100 targets. Valid Bitbucket slugs use at most
	// 62 characters, but the single-repository API also handles unusual input.
	for start := 0; start < len(repos); start += 50 {
		end := min(start+50, len(repos))
		chunk := repos[start:end]
		if len(chunk) > 1 && !slices.ContainsFunc(chunk, func(repo string) bool { return len(repo) > 62 }) {
			onePage, err := c.listRequestedRepositories(ctx, chunk, targets[start:end])
			if err == nil {
				firstCheckedLast = onePage && len(chunk) == len(repos)
				continue
			}
			// Some credentials can read an individual repository but cannot list
			// the workspace. A rate limit never triggers an unfiltered fallback.
			if !IsStatus(err, http.StatusBadRequest) && !IsStatus(err, http.StatusForbidden) &&
				!IsStatus(err, http.StatusNotFound) && !IsStatus(err, http.StatusRequestURITooLong) {
				return nil, false, err
			}
		}
		for i, repo := range chunk {
			target, err := c.RepositoryIdentity(ctx, repo)
			if err != nil {
				return nil, false, fmt.Errorf("repository %q: %w", repo, err)
			}
			targets[start+i] = target
		}
	}
	return targets, firstCheckedLast, nil
}

func (c *Client) listRequestedRepositories(ctx context.Context, repos []string, targets []Repository) (bool, error) {
	requested := make(map[string]int, len(repos))
	slugs := make([]string, len(repos))
	for i, repo := range repos {
		slugs[i] = strings.ToLower(repo)
		requested[slugs[i]] = i
	}
	filter, _ := (RepositoryFilter{Slugs: slugs}).query()
	query := url.Values{
		"q": {filter}, "sort": {"slug"}, "pagelen": {strconv.Itoa(len(slugs))},
		"fields": {"next,values.uuid,values.slug,values.full_name,values.project.key,values.project.uuid"},
	}
	remaining := len(repos)
	for page := 1; page <= maxCollectionPages; page++ {
		query.Set("page", strconv.Itoa(page))
		raw := APIURL + escapedPath("repositories", c.cfg.Workspace) + "?" + query.Encode()
		result, err := readPageUnchecked[Repository](ctx, c, raw, len(slugs))
		if err != nil {
			return false, err
		}
		for _, target := range result.Values {
			i, ok := requested[strings.ToLower(target.Slug)]
			if !ok || targets[i].UUID != "" {
				return false, errors.New("bitbucket returned an unexpected or duplicate repository in the lookup")
			}
			if err := c.checkRepositoryLookup(repos[i], target); err != nil {
				return false, fmt.Errorf("repository %q: %w", repos[i], err)
			}
			targets[i] = target
			remaining--
		}
		if remaining == 0 {
			return page == 1, nil
		}
		if result.Next == "" {
			break
		}
	}
	for i, target := range targets {
		if target.UUID == "" {
			return false, fmt.Errorf("repository %q was not returned by the Bitbucket lookup", repos[i])
		}
	}
	return false, errors.New("bitbucket returned an incomplete repository lookup")
}
