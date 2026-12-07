package sources

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestGitHubPR_CommitsAndWebURL(t *testing.T) {
	f := newFakeGitHub(t)
	f.handleJSON("/pulls/7/commits", []any{
		map[string]any{"sha": "h1", "html_url": "https://x/h1", "commit": map[string]any{"message": "first", "author": map[string]any{"name": "Ann", "email": "ann@corp", "date": "2026-01-01"}}},
		map[string]any{"sha": "h2", "commit": map[string]any{"message": "second", "author": map[string]any{"name": "Bob"}}},
	})
	p := githubPR7(t, f)
	commits, incomplete, err := p.Commits(context.Background(), 7)
	if err != nil || len(incomplete) != 0 || len(commits) != 2 {
		t.Fatalf("commits %+v %v %v", commits, incomplete, err)
	}
	if commits[0].Author != "Ann <ann@corp>" || commits[1].Author != "Bob" || commits[0].WebURL != "https://x/h1" || commits[0].Date != "2026-01-01" {
		t.Errorf("commit fields %+v", commits)
	}
	if got, want := p.WebURL(7), f.srv.URL+"/acme/app/pull/7"; got != want {
		t.Errorf("WebURL = %q, want %q", got, want)
	}
}

func TestGitHubPR_ErrorsWhenTheAPIFails(t *testing.T) {
	ctx := context.Background()
	empty := func(t *testing.T) PullRequestProvider { return githubPR7(t, newFakeGitHub(t)) }

	t.Run("nothing served", func(t *testing.T) {
		p := empty(t)
		if _, err := p.Get(ctx, 7); err == nil {
			t.Error("Get: want an error")
		}
		if _, _, err := p.List(ctx, PRListFilter{}); err == nil {
			t.Error("List: want an error")
		}
		if _, _, err := p.Commits(ctx, 7); err == nil {
			t.Error("Commits: want an error")
		}
		if _, err := p.Iterations(ctx, 7); err == nil {
			t.Error("Iterations: want an error")
		}
		if _, _, err := p.Threads(ctx, 7); err == nil || !strings.Contains(err.Error(), "review comments") {
			t.Errorf("Threads: got %v", err)
		}
		if _, err := p.Changes(ctx, 7, PRRange{}); err == nil {
			t.Error("Changes: want an error")
		}
	})

	t.Run("get without reviews", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.handleJSON("/pulls/7", map[string]any{"number": 7})
		if _, err := githubPR7(t, f).Get(ctx, 7); err == nil || !strings.Contains(err.Error(), "reading reviews") {
			t.Errorf("got %v", err)
		}
	})

	t.Run("get notes unreadable checks", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.handleJSON("/pulls/7", map[string]any{"number": 7, "head": map[string]any{"sha": "h"}})
		f.handleJSON("/pulls/7/reviews", []any{
			map[string]any{"user": map[string]any{"login": "bob"}, "state": "PENDING"},
		})
		pr, err := githubPR7(t, f).Get(ctx, 7)
		if err != nil {
			t.Fatal(err)
		}
		if len(pr.Reviewers) != 0 || len(pr.Notes) != 2 || !strings.Contains(pr.Notes[0], "checks could not be read") {
			t.Errorf("reviewers %+v notes %v", pr.Reviewers, pr.Notes)
		}
	})

	t.Run("threads without reviews or comments", func(t *testing.T) {
		f := newFakeGitHub(t)
		f.handleJSON("/pulls/7/comments", []any{})
		if _, _, err := githubPR7(t, f).Threads(ctx, 7); err == nil || !strings.Contains(err.Error(), "reading reviews") {
			t.Errorf("reviews: got %v", err)
		}
		f.handleJSON("/pulls/7/reviews", []any{})
		if _, _, err := githubPR7(t, f).Threads(ctx, 7); err == nil || !strings.Contains(err.Error(), "reading comments") {
			t.Errorf("issue comments: got %v", err)
		}
		f.handleJSON("/issues/7/comments", []any{})
		threads, _, err := githubPR7(t, f).Threads(ctx, 7)
		if err != nil || threads == nil || len(threads) != 0 {
			t.Errorf("empty threads %v %v", threads, err)
		}
	})

	t.Run("malformed pages", func(t *testing.T) {
		f := newFakeGitHub(t)
		bad := func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }
		for _, p := range []string{"/pulls/7", "/pulls/7/comments", "/pulls/7/reviews", "/pulls/7/commits", "/pulls/7/files", "/issues/7/comments"} {
			f.HandleFunc("/api/v3/repos/acme/app"+p, bad)
		}
		p := githubPR7(t, f)
		if _, err := p.Get(ctx, 7); err == nil {
			t.Error("Get: want an error")
		}
		if _, _, err := p.Threads(ctx, 7); err == nil {
			t.Error("Threads: want an error")
		}
		if _, _, err := p.Commits(ctx, 7); err == nil {
			t.Error("Commits: want an error")
		}
		if _, err := p.Changes(ctx, 7, PRRange{}); err == nil {
			t.Error("Changes: want an error")
		}
	})
}

func TestGitHubPR_ChangesRangeErrorsAndLimits(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub(t)
	f.handleJSON("/pulls/7", map[string]any{"number": 7, "head": map[string]any{"sha": "h2"}, "base": map[string]any{"sha": "b1"}})
	p := githubPR7(t, f)

	// The commit listing is missing.
	if _, err := p.Changes(ctx, 7, PRRange{From: 0, To: 1}); err == nil {
		t.Error("want an error when the commits cannot be read")
	}

	f.handleJSON("/pulls/7/commits", []any{
		map[string]any{"sha": "h1", "commit": map[string]any{"message": "one"}},
		map[string]any{"sha": "h2", "commit": map[string]any{"message": "two"}},
	})
	if _, err := p.Changes(ctx, 7, PRRange{From: 2, To: 1}); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Errorf("bad range: got %v", err)
	}
	// The comparison fails.
	if _, err := p.Changes(ctx, 7, PRRange{From: 0, To: 1}); err == nil {
		t.Error("want an error when the comparison is missing")
	}

	// A comparison at GitHub's file limit is reported as incomplete.
	files := make([]any, githubMaxCompareFiles)
	for i := range files {
		files[i] = map[string]any{"filename": "f" + strings.Repeat("x", i%7) + string(rune('a'+i%26)), "status": "added"}
	}
	f.handleJSON("/compare/b1...h1", map[string]any{"files": files})
	got, err := p.Changes(ctx, 7, PRRange{From: 0, To: 1})
	if err != nil || len(got.Incomplete) != 1 || !strings.Contains(got.Incomplete[0], "compares at most") {
		t.Fatalf("limit: %+v %v", got.Incomplete, err)
	}
	// The same range again is served from the cache even if the server is gone.
	f.srv.Close()
	if again, err := p.Changes(ctx, 7, PRRange{From: 0, To: 1}); err != nil || len(again.Files) != len(got.Files) {
		t.Errorf("cached comparison: %v", err)
	}
}

func TestGitHubPR_DiffReportsContentReadFailure(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub(t)
	f.handleJSON("/pulls/7", map[string]any{"number": 7, "head": map[string]any{"sha": "h2"}})
	f.handleJSON("/pulls/7/files", []any{
		map[string]any{"filename": "gone.go", "status": "removed", "patch": "@@ -1 +0,0 @@\n-a"},
		map[string]any{"filename": "bin.dat", "status": "added", "patch": "@@ -0,0 +1 @@\n+x"},
		map[string]any{"filename": "missing.go", "status": "added", "patch": "@@ -0,0 +1 @@\n+x"},
	})
	f.HandleFunc("/api/v3/repos/acme/app/contents/bin.dat", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("a\x00b"))
	})
	p := githubPR7(t, f)
	changes, err := p.Changes(ctx, 7, PRRange{})
	if err != nil {
		t.Fatal(err)
	}
	// A removed file has no content to read, and a binary one is left out.
	files, err := p.Diff(ctx, changes.Files[:2], true)
	if err != nil {
		t.Fatal(err)
	}
	if files[0].Content != nil || files[1].Content != nil {
		t.Errorf("content should be absent: %+v", files)
	}
	if _, err := p.Diff(ctx, changes.Files[2:], true); err == nil || !strings.Contains(err.Error(), "reading missing.go") {
		t.Errorf("got %v", err)
	}
}

func TestGitHubPR_ListStatusesAndErrors(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub(t)
	var queries []string
	f.HandleFunc("/api/v3/search/issues", func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query().Get("q"))
		_, _ = w.Write([]byte(`{"total_count":1,"items":[{"number":9,"title":"T","state":"closed","draft":true,"pull_request":{"merged_at":"2026-01-01"}}]}`))
	})
	p := githubPR7(t, f)
	prs, more, err := p.List(ctx, PRListFilter{Status: PRStatusCompleted, Reviewer: "me", TargetBranch: "refs/heads/dev", Page: 0})
	if err != nil || more || len(prs) != 1 || prs[0].Status != PRStatusCompleted || !prs[0].IsDraft {
		t.Fatalf("list %+v %v %v", prs, more, err)
	}
	if _, _, err := p.List(ctx, PRListFilter{}); err != nil {
		t.Fatal(err)
	}
	if queries[0] != "repo:acme/app is:pr is:merged review-requested:@me base:dev" || queries[1] != "repo:acme/app is:pr is:open" {
		t.Errorf("queries %q", queries)
	}
	if _, _, err := p.List(ctx, PRListFilter{Reviewer: "a@b"}); err == nil {
		t.Error("want an error for an email reviewer")
	}
}
