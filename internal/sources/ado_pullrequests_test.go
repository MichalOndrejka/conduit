package sources

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

// failingTransport answers every request whose URL contains sub with a 404.
type failingTransport struct {
	base http.RoundTripper
	sub  string
}

func (f failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.String(), f.sub) {
		return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Header: http.Header{},
			Body: io.NopCloser(strings.NewReader("nope")), Request: r}, nil
	}
	return f.base.RoundTrip(r)
}

func failRequests(c *http.Client, sub string) {
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = failingTransport{base, sub}
}

// A failing endpoint fails the reads that depend on it; the pull request's
// work items, statuses and policies are enrichments, so Get reports them in
// its notes instead.
func TestAdoPR_EndpointFailures(t *testing.T) {
	const (
		get = iota
		changes
		changesSince
		iterations
		diff
		threads
		commits
		list
		reads
	)
	names := [reads]string{"Get", "Changes", "Changes(from 1)", "Iterations", "Diff", "Threads", "Commits", "List"}
	cases := []struct {
		fail  string
		want  [reads]bool
		notes bool // Get succeeds but notes the failure
	}{
		{"/pullRequests/7?", [reads]bool{get: true}, false},
		{"/workitems", [reads]bool{}, true},
		{"/statuses", [reads]bool{}, true},
		{"policy/evaluations", [reads]bool{}, true},
		{"/iterations?", [reads]bool{changes: true, changesSince: true, iterations: true}, false},
		{"/iterations/2/changes", [reads]bool{changes: true, changesSince: true}, false},
		{"/blobs/", [reads]bool{diff: true}, false},
		{"/items", [reads]bool{diff: true}, false},
		{"/threads", [reads]bool{threads: true}, false},
		{"/pullRequests/7/commits", [reads]bool{commits: true}, false},
		{"/commits/c2", [reads]bool{commits: true}, false},
		{"connectionData", [reads]bool{list: true}, false},
		{"/pullrequests?", [reads]bool{list: true}, false},
	}
	for _, c := range cases {
		t.Run(c.fail, func(t *testing.T) {
			ctx := context.Background()
			_, healthy := fakeAdoPR(t)
			// The file list is read from a healthy server, so Diff is the call under test.
			okChanges, err := healthy.Changes(ctx, 7, PRRange{})
			if err != nil {
				t.Fatal(err)
			}
			_, cl2 := fakeAdoPR(t)
			failRequests(cl2.client, c.fail)

			var got [reads]error
			var pr *PullRequest
			pr, got[get] = cl2.Get(ctx, 7)
			_, got[changes] = cl2.Changes(ctx, 7, PRRange{})
			_, got[changesSince] = cl2.Changes(ctx, 7, PRRange{From: 1})
			_, got[iterations] = cl2.Iterations(ctx, 7)
			_, got[diff] = cl2.Diff(ctx, okChanges.Files, true)
			_, _, got[threads] = cl2.Threads(ctx, 7)
			_, _, got[commits] = cl2.Commits(ctx, 7)
			_, _, got[list] = cl2.List(ctx, PRListFilter{Reviewer: "me", TargetBranch: "main", Page: 2})
			for i := range got {
				if (got[i] != nil) != c.want[i] {
					t.Errorf("failing %q: %s error = %v, want an error: %v", c.fail, names[i], got[i], c.want[i])
				}
			}
			if c.notes && (pr == nil || len(pr.Notes) == 0) {
				t.Errorf("failing %q: Get should note the failure", c.fail)
			}
		})
	}
}
