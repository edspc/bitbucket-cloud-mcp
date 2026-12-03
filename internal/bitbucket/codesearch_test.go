package bitbucket

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCodeSearchRejectsUnsafeFilters(t *testing.T) {
	for _, filter := range []*CodeFilter{
		nil,
		{Attribute: "namespace", Eq: "other"},
		{Or: []CodeFilter{{Attribute: "repository", Eq: "repo-a"}, {Attribute: "repository", Eq: "other"}}},
		{Attribute: "repository", Eq: "other"},
		{Attribute: "repository", Wildcard: "*"},
		{And: []CodeFilter{{Attribute: "repository", Eq: "repo-a"}, {Attribute: "namespace", Eq: "other"}}},
		{And: []CodeFilter{{And: []CodeFilter{{Attribute: "repository", Eq: "repo-a"}}}}},
	} {
		c := newTestClient(func(http.ResponseWriter, *http.Request) {
			t.Error("unsafe filters reached API")
		})
		in := CodeSearchRequest{Query: CodeQuery{SearchTerm: "x", Filters: filter}}
		in.Config.MaxResults = 1
		if _, err := c.SearchCode(t.Context(), "repo-a", in); err == nil {
			t.Fatalf("accepted filters: %+v", filter)
		}
	}
}

func TestWorkspaceCodeSearchRechecksResultProjectsInOneLookup(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("projectChanged=%t", changed), func(t *testing.T) {
			requests := 0
			c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
				requests++
				enc := json.NewEncoder(w)
				switch requests {
				case 1, 3:
					if r.Method != http.MethodGet || r.URL.Path != "/2.0/repositories/ws" {
						t.Errorf("expected repository listing, got %s %s", r.Method, r.URL.Path)
					}
					q := r.URL.Query().Get("q")
					var repos []Repository
					for i := range 10 {
						slug := fmt.Sprintf("repo-%d", i)
						repo := Repository{UUID: fmt.Sprintf("{00000000-0000-4000-8000-%012x}", i), Slug: slug, FullName: "ws/" + slug}
						repo.Project.Key = "APP"
						if requests == 3 && changed && i == 9 {
							repo.Project.Key = "OPS"
						}
						if requests == 3 && !strings.Contains(q, fmt.Sprintf("slug = %q", slug)) {
							t.Errorf("missing result repository %q in lookup", slug)
						}
						repos = append(repos, repo)
					}
					_ = enc.Encode(apiPage[Repository]{Values: repos})
				case 2:
					if r.Method != http.MethodPost || r.URL.Path != "/2.0/workspaces/ws/codesearch" {
						t.Errorf("expected code search, got %s %s", r.Method, r.URL.Path)
					}
					var files []CodeFile
					for i := range 10 {
						files = append(files, CodeFile{URL: fmt.Sprintf("https://bitbucket.org/ws/repo-%d/src/abc/file.go", i)})
					}
					_ = enc.Encode(CodeSearchResult{MatchedFiles: files})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}).WithAllowedProjects([]string{"APP"}, nil)
			in := CodeSearchRequest{Query: CodeQuery{SearchTerm: "test"}}
			in.Config.MaxResults = 10
			out, err := c.SearchCode(t.Context(), "", in)
			if requests != 3 {
				t.Fatalf("requests = %d, want 3", requests)
			}
			if changed {
				if len(out.MatchedFiles) != 0 || err == nil || !strings.Contains(err.Error(), "project is not allowed") {
					t.Fatalf("returned results after project changed: %+v, %v", out, err)
				}
			} else if err != nil || len(out.MatchedFiles) != 10 {
				t.Fatalf("search result = %+v, %v", out, err)
			}
		})
	}
}

func TestCodeSearchRepositoryExceptionAndEmptyPolicy(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			calls := 0
			c := newTestClient(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost {
					t.Error("explicit repository exception should not need project metadata")
				}
				_, _ = fmt.Fprint(w, `{"matched_files":[]}`)
			})
			repos := []string{}
			if allowed {
				repos = append(repos, "repo-a")
			}
			c = c.WithAllowedProjects([]string{}, repos)
			in := CodeSearchRequest{Query: CodeQuery{SearchTerm: "x", Filters: &CodeFilter{Attribute: "repository", Eq: "repo-a"}}}
			in.Config.MaxResults = 1
			_, err := c.SearchCode(context.Background(), "repo-a", in)
			if (err == nil) != allowed || calls != len(repos) {
				t.Fatalf("allowed=%v, calls=%d, err=%v", allowed, calls, err)
			}
		})
	}
}
