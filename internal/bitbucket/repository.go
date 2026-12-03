package bitbucket

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ValidRepositorySlug reports whether slug can safely name one repository path segment.
func ValidRepositorySlug(slug string) bool {
	return slug != "" && slug != "." && slug != ".." &&
		strings.Trim(slug, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == ""
}

// ValidRepositoryUUID checks that id can pin a request to one repository.
func ValidRepositoryUUID(id string) bool {
	matched, _ := regexp.MatchString(`^\{[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}\}$`, id)
	return matched
}

func (c *Client) RepositoryUUID(ctx context.Context, repo string) (string, error) {
	fields := "uuid"
	if c.needsProjectLookup(repo) {
		fields += ",project.key,project.uuid"
	}
	metadata, err := c.lookupRepository(ctx, repo, fields)
	if err != nil {
		return "", err
	}
	if metadata.UUID == "" {
		return "", errors.New("bitbucket returned no repository UUID")
	}
	return metadata.UUID, nil
}

type RepositoryUpdate struct {
	Name        string             `json:"name,omitempty"`
	Project     *RepositoryProject `json:"project,omitempty"`
	Description *string            `json:"description,omitempty"`
	Language    *string            `json:"language,omitempty"`
}

type RepositoryProject struct {
	Key  string `json:"key"`
	UUID string `json:"uuid,omitempty"`
}

func (c *Client) RepositorySettings(ctx context.Context, repo string) (Repository, error) {
	return c.lookupRepository(ctx, repo, "uuid,slug,name,description,language,is_private,mainbranch.name,updated_on,project.key,project.uuid,project.name")
}

func (c *Client) checkRepositoryLookupSlug(repo string) error {
	if !ValidRepositorySlug(repo) {
		return errors.New("repo must be a repository slug, without path segments")
	}
	if len(c.allowedProjects) == 0 && (c.allowedProjects != nil || c.allowedRepos != nil) && !slices.Contains(c.allowedRepos, repo) {
		return errors.New("repository is not allowed by the server policy")
	}
	return nil
}

// The repository response also supplies its live project. Withhold the
// response unless that project or the requested slug is allowed.
func (c *Client) lookupRepository(ctx context.Context, repo, fields string) (Repository, error) {
	if err := ctx.Err(); err != nil {
		return Repository{}, err
	}
	if err := c.checkRepositoryLookupSlug(repo); err != nil {
		return Repository{}, err
	}
	var out Repository
	if err := c.sendUnchecked(ctx, http.MethodGet, APIURL+c.repoPath(repo)+"?fields="+fields, c.basicAuth, nil, &out); err != nil {
		return Repository{}, err
	}
	if !c.allowsRepositoryProject(repo, out.Project.Key, out.Project.UUID) {
		return Repository{}, errors.New("repository project is not allowed by the server policy")
	}
	return out, nil
}

func (c *Client) RepositoryProject(ctx context.Context, key string) (RepositoryProject, error) {
	var out RepositoryProject
	path := escapedPath("workspaces", c.cfg.Workspace, "projects", key) + "?fields=key,uuid"
	err := c.sendUnchecked(ctx, http.MethodGet, APIURL+path, c.basicAuth, nil, &out)
	return out, err
}

// CheckedRepositorySettings returns settings only for the expected repository and project.
func (c *Client) CheckedRepositorySettings(ctx context.Context, repo string, before Repository) (Repository, error) {
	if !ValidRepositoryUUID(before.UUID) {
		return Repository{}, errors.New("bitbucket returned no usable repository UUID")
	}
	current, err := c.RepositorySettings(ctx, repo)
	if err != nil {
		return Repository{}, err
	}
	if !sameRepositoryIdentity(current, before) {
		return Repository{}, errors.New("repository identity or project changed; call the tool again")
	}
	return current, ctx.Err()
}

func (c *Client) checkRepositoryIdentity(ctx context.Context, repo string, before Repository) error {
	current, err := c.RepositoryIdentity(ctx, repo)
	if err != nil {
		return err
	}
	if !sameRepositoryIdentity(current, before) {
		return errors.New("repository identity or project changed; call the tool again")
	}
	return ctx.Err()
}

func sameRepositoryIdentity(a, b Repository) bool {
	return a.UUID == b.UUID && a.Project.Key == b.Project.Key && a.Project.UUID == b.Project.UUID
}

func (c *Client) repositoryReadURL(ctx context.Context, repo string, before *Repository, parts ...string) (string, error) {
	if before != nil {
		if err := c.checkRepositoryIdentity(ctx, repo, *before); err != nil {
			return "", err
		}
		return APIURL + c.repoPath(before.UUID, parts...), nil
	}
	target := APIURL + c.repoPath(repo, parts...)
	if err := c.checkProjectURL(ctx, target); err != nil {
		return "", err
	}
	return target, ctx.Err()
}

func repositoryCheckContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if until, ok := ctx.Value(writeDeadlineKey{}).(time.Time); ok {
		return context.WithDeadline(ctx, until)
	}
	return ctx, func() {}
}

func (c *Client) UpdateRepository(ctx context.Context, repo string, before Repository, update RepositoryUpdate, expectedProjectUUID string) (Repository, error) {
	checkCtx, cancel := repositoryCheckContext(ctx)
	defer cancel()
	if err := c.checkRepositoryIdentity(checkCtx, repo, before); err != nil {
		return Repository{}, err
	}
	if update.Project != nil && update.Project.Key != before.Project.Key && expectedProjectUUID != "" {
		project, err := c.RepositoryProject(checkCtx, update.Project.Key)
		if err != nil {
			return Repository{}, err
		}
		if project.Key != update.Project.Key || project.UUID != expectedProjectUUID {
			return Repository{}, errors.New("destination project identity changed; call the tool again")
		}
	}
	if err := checkCtx.Err(); err != nil {
		return Repository{}, err
	}
	// The UUID keeps the write on the approved repository if its slug changes.
	var out Repository
	err := c.sendUnchecked(ctx, http.MethodPut, APIURL+c.repoPath(before.UUID), c.basicAuth, update, &out)
	return out, err
}
