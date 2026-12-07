package sources

import (
	"net/url"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestResolvePullRequestURL_RejectsMalformedURLs(t *testing.T) {
	for _, raw := range []string{"", "ftp://github.com/acme/app/pull/1", "github.com/acme/app/pull/1", "https:///acme/app/pull/1", "://bad"} {
		if _, err := ResolvePullRequestURL(raw, nil, fakeSecrets{}); err == nil || !strings.Contains(err.Error(), "http(s) URL") {
			t.Errorf("%q: got %v", raw, err)
		}
	}
}

func TestMatchGitHubPR(t *testing.T) {
	github := func(cfg map[string]string) *models.SourceDefinition {
		full := map[string]string{"Provider": "github", "GitHubOwner": "acme", "GitHubRepo": "app"}
		for k, v := range cfg {
			full[k] = v
		}
		return &models.SourceDefinition{ID: "gh", Config: full}
	}
	cases := []struct {
		name     string
		cfg      map[string]string
		url      string
		wantOK   bool
		wantRank int
	}{
		{"same repository", nil, "https://github.com/acme/app/pull/3", true, 3},
		{"same owner", nil, "https://github.com/acme/lib/pull/3", true, 2},
		{"same server", nil, "https://github.com/other/lib/pull/3", true, 1},
		{"other server", nil, "https://git.corp/acme/app/pull/3", false, 0},
		{"invalid server", map[string]string{"GitHubUrl": "ftp://x"}, "https://github.com/acme/app/pull/3", false, 0},
		{"server under a path", map[string]string{"GitHubUrl": "https://git.corp/gh"}, "https://git.corp/gh/acme/app/pull/3", true, 3},
		{"outside the server's path", map[string]string{"GitHubUrl": "https://git.corp/gh"}, "https://git.corp/acme/app/pull/3", false, 0},
		{"not a pull request", nil, "https://github.com/acme/app/issues/3", false, 0},
		{"too short", nil, "https://github.com/acme/app", false, 0},
		{"non-numeric id", nil, "https://github.com/acme/app/pull/abc", false, 0},
		{"zero id", nil, "https://github.com/acme/app/pull/0", false, 0},
	}
	for _, c := range cases {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		ref, rank, ok := matchGitHubPR(github(c.cfg), u)
		if ok != c.wantOK || rank != c.wantRank || (ok && ref.id != 3) {
			t.Errorf("%s: ok=%v rank=%d ref=%+v, want ok=%v rank=%d", c.name, ok, rank, ref, c.wantOK, c.wantRank)
		}
	}
}

func TestMatchAdoPR(t *testing.T) {
	cases := []struct {
		name     string
		org      string
		url      string
		wantOK   bool
		wantRank int
	}{
		{"same repository", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Shop/_git/web/pullrequest/9", true, 3},
		{"same project", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Shop/_git/other/pullrequest/9", true, 2},
		{"same organization", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Else/_git/other/pullrequest/9", true, 1},
		{"repository named like its project", "https://dev.azure.com/acme", "https://dev.azure.com/acme/_git/Shop/pullrequest/9", true, 2},
		{"other organization", "https://dev.azure.com/acme", "https://dev.azure.com/corp/Shop/_git/web/pullrequest/9", false, 0},
		{"other host", "https://dev.azure.com/acme", "https://tfs.corp/acme/Shop/_git/web/pullrequest/9", false, 0},
		{"collection-less server", "https://tfs.corp", "https://tfs.corp/Shop/_git/web/pullrequest/9", true, 3},
		{"not a pull request", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Shop/_git/web/commit/9", false, 0},
		{"too short", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Shop/_git/web", false, 0},
		{"non-numeric id", "https://dev.azure.com/acme", "https://dev.azure.com/acme/Shop/_git/web/pullrequest/x", false, 0},
	}
	for _, c := range cases {
		s := adoSrc("ado", false, map[string]string{"AdoOrg": c.org, "AdoProject": "Shop", "AdoRepo": "web"})
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		ref, rank, ok := matchAdoPR(&s, u)
		if ok != c.wantOK || rank != c.wantRank || (ok && ref.id != 9) {
			t.Errorf("%s: ok=%v rank=%d ref=%+v, want ok=%v rank=%d", c.name, ok, rank, ref, c.wantOK, c.wantRank)
		}
	}
	// A source that names no organization matches nothing.
	if _, _, ok := matchAdoPR(&models.SourceDefinition{Config: map[string]string{}}, &url.URL{Host: "x"}); ok {
		t.Error("a source without an organization matched")
	}
}

func TestPullRequestProviderFor_Providers(t *testing.T) {
	gh := &models.SourceDefinition{Name: "GH", Config: map[string]string{"Provider": "github", "GitHubOwner": "acme", "GitHubRepo": "app"}}
	p, err := PullRequestProviderFor(gh, fakeSecrets{})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.WebURL(4); got != "https://github.com/acme/app/pull/4" {
		t.Errorf("WebURL = %s", got)
	}
	if _, err := PullRequestProviderFor(&models.SourceDefinition{Config: map[string]string{"Provider": "github"}}, fakeSecrets{}); err == nil {
		t.Error("a GitHub source without a repository should fail")
	}
	if _, err := PullRequestProviderFor(&models.SourceDefinition{Name: "X", Config: map[string]string{"Provider": "gitlab"}}, fakeSecrets{}); err == nil ||
		!strings.Contains(err.Error(), "has no pull requests") {
		t.Errorf("unknown provider: %v", err)
	}
}

func TestPageOfAndCheckRange(t *testing.T) {
	all := make([]int, PRPageSize+3)
	if got, more := PageOf(all, 0); len(got) != PRPageSize || !more {
		t.Errorf("page 0: %d items, more=%v", len(got), more)
	}
	if got, more := PageOf(all, 2); len(got) != 3 || more {
		t.Errorf("page 2: %d items, more=%v", len(got), more)
	}
	if got, more := PageOf(all, 9); got == nil || len(got) != 0 || more {
		t.Errorf("page past the end: %v, more=%v", got, more)
	}
	if _, err := checkRange(PRRange{}, 0); err == nil || !strings.Contains(err.Error(), "no iterations") {
		t.Errorf("no iterations: %v", err)
	}
	if r, err := checkRange(PRRange{From: 1}, 3); err != nil || r.To != 3 {
		t.Errorf("open range: %+v %v", r, err)
	}
	for _, r := range []PRRange{{From: -1, To: 2}, {From: 0, To: 4}, {From: 2, To: 2}} {
		if _, err := checkRange(r, 3); err == nil {
			t.Errorf("range %+v should be invalid", r)
		}
	}
}
