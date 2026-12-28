package sources

import (
	"net/url"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestMatchGitHubRun(t *testing.T) {
	cases := []struct {
		name   string
		server string
		url    string
		wantOK bool
	}{
		{"same repository", "", "https://github.com/acme/app/actions/runs/7/job/1", true},
		{"same owner", "", "https://github.com/acme/lib/actions/runs/7", false},
		{"same server", "", "https://github.com/other/lib/actions/runs/7", false},
		{"other server", "", "https://git.corp/acme/app/actions/runs/7", false},
		{"invalid server", "ftp://x", "https://github.com/acme/app/actions/runs/7", false},
		{"server under a path", "https://git.corp/gh", "https://git.corp/gh/acme/app/actions/runs/7", true},
		{"outside the server's path", "https://git.corp/gh", "https://git.corp/acme/app/actions/runs/7", false},
		{"not a run", "", "https://github.com/acme/app/actions/workflows/ci.yml", false},
		{"non-numeric id", "", "https://github.com/acme/app/actions/runs/x", false},
		{"zero id", "", "https://github.com/acme/app/actions/runs/0", false},
	}
	for _, c := range cases {
		src := &models.SourceDefinition{Config: map[string]string{"Provider": "github", "GitHubUrl": c.server, "GitHubOwner": "acme", "GitHubRepo": "app"}}
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		id, ok := matchGitHubRun(src, u)
		if ok != c.wantOK || (ok && id != 7) {
			t.Errorf("%s: ok=%v id=%d, want ok=%v", c.name, ok, id, c.wantOK)
		}
	}
}

func TestMatchAdoRun(t *testing.T) {
	cases := []struct {
		name   string
		org    string
		url    string
		wantOK bool
	}{
		{"same project", "https://ado.example/org", "https://ado.example/org/proj/_build/results?buildId=5", true},
		{"same organization", "https://ado.example/org", "https://ado.example/org/Other%20One/_build/results?buildId=5", false},
		{"organization path differs", "https://ado.example/org", "https://ado.example/elsewhere/proj/_build/results?buildId=5", false},
		{"other host", "https://ado.example/org", "https://other.example/org/proj/_build/results?buildId=5", false},
		{"no organization path", "https://tfs.corp", "https://tfs.corp/proj/_build/results?buildId=5", true},
		{"not a build page", "https://ado.example/org", "https://ado.example/org/proj/_git/repo?buildId=5", false},
		{"too short", "https://ado.example/org", "https://ado.example/org/proj?buildId=5", false},
		{"no build id", "https://ado.example/org", "https://ado.example/org/proj/_build/results?buildId=abc", false},
	}
	for _, c := range cases {
		src := &models.SourceDefinition{Config: map[string]string{"Provider": "api", "AdoOrg": c.org, "AdoProject": "proj"}}
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		id, ok := matchAdoRun(src, u)
		if ok != c.wantOK || (ok && id != 5) {
			t.Errorf("%s: ok=%v id=%d, want ok=%v", c.name, ok, id, c.wantOK)
		}
	}
	if _, ok := matchAdoRun(&models.SourceDefinition{Config: map[string]string{}}, &url.URL{Host: "x"}); ok {
		t.Error("a source without an organization matched")
	}
}

func TestPipelineProviderFor_Providers(t *testing.T) {
	if _, err := PipelineProviderFor(&models.SourceDefinition{Name: "X", Type: models.SourcePipelineRun, Config: map[string]string{"Provider": "gitlab"}}, fakeSecrets{}); err == nil ||
		!strings.Contains(err.Error(), "has no pipelines") {
		t.Errorf("unknown provider: %v", err)
	}
	if _, err := PipelineProviderFor(&models.SourceDefinition{Name: "X", Type: models.SourcePipelineRun, Config: map[string]string{"Provider": "github"}}, fakeSecrets{}); err == nil {
		t.Error("a GitHub source without a repository should fail")
	}
	if _, err := PipelineProviderFor(&models.SourceDefinition{Name: "X", Type: models.SourcePipelineRun, Config: map[string]string{"Provider": "api"}}, fakeSecrets{}); err == nil ||
		!strings.Contains(err.Error(), "organization and project") {
		t.Errorf("ADO source without a project: %v", err)
	}
}

func TestArtifactLinkRendersEveryKind(t *testing.T) {
	cases := []struct{ name, raw, want string }{
		{"", "https://elsewhere/x", "Artifact: https://elsewhere/x"},
		{"Docs", "https://elsewhere/x", "Docs: https://elsewhere/x"},
		{"", "vstfs:///Git/Commit", "Artifact: vstfs:///Git/Commit"},
		{"", "vstfs:///Git/PullRequestId/pid%2Frepo%2F42", "Pull Request: !42"},
		{"", "vstfs:///Git/Commit/pid%2Frepo%2Fabc123", "Commit: abc123"},
		{"", "vstfs:///Build/Build/77", "Build: build 77"},
		{"", "vstfs:///Git/Ref/pid%2Frepo%2FGBfeature%2Fcart", "Branch: feature/cart"},
		{"", "vstfs:///Git/Ref/pid%2Frepo%2FGTv1.0", "Tag: v1.0"},
		{"", "vstfs:///Git/Ref/pid%2Frepo%2FXYZ", "Ref: XYZ"},
		{"", "vstfs:///Git/Ref/GBmain", "Branch: main"},
		{"Release", "vstfs:///ReleaseManagement/Release/9", "Release: 9"},
		{"", "vstfs:///Wiki/WikiPage/1", "Wiki WikiPage: 1"},
		{"", "vstfs:///Wiki/WikiPage/100%zz", "Wiki WikiPage: 100%zz"},
	}
	for _, c := range cases {
		if got := artifactLink(c.name, c.raw); got != c.want {
			t.Errorf("artifactLink(%q, %q) = %q, want %q", c.name, c.raw, got, c.want)
		}
	}
}

func TestWorkItemCommentCountAndCommentsVersion(t *testing.T) {
	for _, c := range []struct {
		v    any
		want int
	}{{float64(3), 3}, {"4", 4}, {"x", 0}, {nil, 0}, {true, 0}} {
		item := workItemBatchItem{Fields: map[string]any{"System.CommentCount": c.v}}
		if got := workItemCommentCount(item); got != c.want {
			t.Errorf("count of %v = %d, want %d", c.v, got, c.want)
		}
	}
	if got := commentsAPIVersion("7.1"); got != "7.1-preview" {
		t.Errorf("got %s", got)
	}
	if got := commentsAPIVersion("7.1-preview.4"); got != "7.1-preview.4" {
		t.Errorf("got %s", got)
	}
}
