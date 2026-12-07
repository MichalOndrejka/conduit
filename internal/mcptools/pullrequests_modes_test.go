package mcptools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"

	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/stats"
)

// fakeGitHubPRModes serves pull request acme/app#7 with two commits and
// two review comments; every listing it doesn't know is empty.
func fakeGitHubPRModes(t *testing.T) (*httptest.Server, fakeSources) {
	t.Helper()
	write := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const api = "/api/v3/repos/acme/app/"
		if r.URL.Path == "/api/v3/search/issues" {
			write(w, map[string]any{"total_count": 0, "items": []any{}})
			return
		}
		switch strings.TrimPrefix(r.URL.Path, api) {
		case "pulls/7":
			write(w, map[string]any{"number": 7, "title": "Add retry", "state": "open",
				"head": map[string]any{"sha": "h", "ref": "feature"}, "base": map[string]any{"sha": "b", "ref": "main"},
				"user": map[string]any{"login": "ann"}})
		case "pulls/7/commits":
			if r.URL.Query().Get("page") != "1" {
				write(w, []any{})
				return
			}
			write(w, []any{
				map[string]any{"sha": "c1", "commit": map[string]any{"message": "first", "author": map[string]any{"name": "Ann"}}},
				map[string]any{"sha": "c2", "commit": map[string]any{"message": "second", "author": map[string]any{"name": "Ann"}}},
			})
		case "pulls/7/comments":
			if r.URL.Query().Get("page") != "1" {
				write(w, []any{})
				return
			}
			write(w, []any{
				map[string]any{"id": 1, "path": "a.go", "line": 3, "body": "nit", "user": map[string]any{"login": "bob"}},
				map[string]any{"id": 2, "path": "b.go", "line": 4, "body": "fix", "user": map[string]any{"login": "bob"}},
			})
		case "pulls/7/files":
			write(w, []any{})
		case "commits/h/status", "commits/h/check-runs":
			write(w, map[string]any{})
		default:
			write(w, []any{})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fakeSources{{ID: "gh", Name: "App", Type: models.SourcePullRequest, Config: map[string]string{
		"Provider": "github", "GitHubUrl": srv.URL, "GitHubOwner": "acme", "GitHubRepo": "app"}}}
}

func TestPullRequest_CommitsAndThreadsArePaged(t *testing.T) {
	srv, srcs := fakeGitHubPRModes(t)
	url := srv.URL + "/acme/app/pull/7"

	out, err := handlePullRequestRequest(t.Context(), map[string]any{"request": map[string]any{"mode": "commits", "url": url}}, srcs, fakeCreds{})
	if err != nil {
		t.Fatal(err)
	}
	if out["total_commits"] != 2 || out["has_more"] != false || out["page"] != 1 {
		t.Fatalf("commits payload = %+v", out)
	}
	if _, ok := out["incomplete"]; ok {
		t.Error("nothing was left out, so no incomplete list")
	}

	out, err = handlePullRequestRequest(t.Context(), map[string]any{"request": map[string]any{"mode": "threads", "url": url}}, srcs, fakeCreds{})
	if err != nil {
		t.Fatal(err)
	}
	if out["total_threads"] != 2 {
		t.Fatalf("threads payload = %+v", out)
	}
}

func TestPullRequest_GetAndIterations(t *testing.T) {
	srv, srcs := fakeGitHubPRModes(t)
	url := srv.URL + "/acme/app/pull/7"
	for _, mode := range []string{"get", "iterations"} {
		out, err := handlePullRequestRequest(t.Context(), map[string]any{"request": map[string]any{"mode": mode, "url": url}}, srcs, fakeCreds{})
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if out["credentials_from"].(map[string]string)["source_name"] != "App" {
			t.Errorf("%s: credentials_from = %v", mode, out["credentials_from"])
		}
		if mode == "iterations" && out["iterations"] == nil {
			t.Error("iterations missing from the payload")
		}
		if mode == "get" && out["pull_request"] == nil {
			t.Error("pull_request missing from the payload")
		}
	}
}

func TestPullRequest_ListPagesAndRecordsTheSource(t *testing.T) {
	_, srcs := fakeGitHubPRModes(t)
	rec := stats.New()
	s := server.NewMCPServer("test", "0.0.0", server.WithToolHandlerMiddleware(rec.ToolMiddleware))
	RegisterPullRequestTool(s, srcs, fakeCreds{})

	res := callTool(t, s, t.Context(), "search_pull_request", map[string]any{"request": map[string]any{
		"mode": "list", "source_id": "gh", "status": "all", "page": float64(1)}})
	if res.IsError {
		t.Fatal(resultText(t, res))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(resultText(t, res)), &body); err != nil {
		t.Fatal(err)
	}
	if body["has_more"] != false || body["source"].(map[string]any)["id"] != "gh" {
		t.Fatalf("payload = %+v", body)
	}
	var tc *stats.ToolCall
	for _, e := range rec.Events() {
		if e.Tool != nil {
			tc = e.Tool
		}
	}
	if tc == nil || tc.SourceID != "gh" || tc.SourceName != "App" {
		t.Errorf("stats record = %+v", tc)
	}
}
