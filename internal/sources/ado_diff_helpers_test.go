package sources

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdoURLHelpersAppendToExistingQueries(t *testing.T) {
	if got := withAdoCommitsPaging("https://x/commits", 100, 200); got != "https://x/commits?searchCriteria.$top=100&searchCriteria.$skip=200" {
		t.Errorf("paging = %s", got)
	}
	if got := withAdoCommitsPaging("https://x/commits?api-version=7.1", 5, 0); !strings.HasPrefix(got, "https://x/commits?api-version=7.1&searchCriteria.$top=5") {
		t.Errorf("paging with query = %s", got)
	}
	if got := withAdoRefFilter("https://x/commits", gitRef{Name: "v1 beta", Tag: true}); got !=
		"https://x/commits?searchCriteria.itemVersion.version=v1+beta&searchCriteria.itemVersion.versionType=tag" {
		t.Errorf("tag filter = %s", got)
	}
	if got := withAdoRefFilter("https://x/commits?a=1", gitRef{Name: "main"}); !strings.HasSuffix(got, "&searchCriteria.itemVersion.versionType=branch") {
		t.Errorf("branch filter = %s", got)
	}
}

func TestAdoURLRefReadsTheVersionAnItemsURLNames(t *testing.T) {
	cases := []struct {
		in   string
		want gitRef
		ok   bool
	}{
		{"https://x/items?versionDescriptor.version=v1&versionDescriptor.versionType=tag", gitRef{Name: "v1", Tag: true}, true},
		{"https://x/items?versionDescriptor.version=dev", gitRef{Name: "dev"}, true},
		{"https://x/items?recursionLevel=full", gitRef{}, false},
		{"://bad", gitRef{}, false},
	}
	for _, c := range cases {
		got, ok := adoURLRef(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("adoURLRef(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	if got := withAdoItemsRef("https://x/items?versionDescriptor.version=keep", gitRef{Name: "other"}); !strings.Contains(got, "version=keep") {
		t.Errorf("a named version must be kept: %s", got)
	}
	if got := withAdoItemsRef("://bad", gitRef{Name: "x"}); got != "://bad" {
		t.Errorf("unparseable URL changed: %s", got)
	}
}

func TestAdoDefaultBranch(t *testing.T) {
	defer func(d time.Duration) { retryBaseDelay = d }(retryBaseDelay)
	retryBaseDelay = time.Millisecond
	body := `{"defaultBranch":"refs/heads/trunk"}`
	var gotVersion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotVersion = r.URL.Query().Get("api-version")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	a := &APISource{src: src(nil)}
	ctx := context.Background()

	if b, err := a.adoDefaultBranch(ctx, a.httpClient(), srv.URL, "https://x/commits?api-version=6.0"); err != nil || b != "trunk" || gotVersion != "6.0" {
		t.Errorf("branch %q version %q err %v", b, gotVersion, err)
	}
	if _, err := a.adoDefaultBranch(ctx, a.httpClient(), srv.URL, ""); err != nil || gotVersion != "7.1" {
		t.Errorf("default version %q err %v", gotVersion, err)
	}
	body = `{}`
	if _, err := a.adoDefaultBranch(ctx, a.httpClient(), srv.URL, ""); err == nil || !strings.Contains(err.Error(), "no default branch") {
		t.Errorf("empty repository: %v", err)
	}
	body = `nope`
	if _, err := a.adoDefaultBranch(ctx, a.httpClient(), srv.URL, ""); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("bad JSON: %v", err)
	}
	srv.Close()
	if _, err := a.adoDefaultBranch(ctx, a.httpClient(), srv.URL, ""); err == nil {
		t.Error("unreachable server: want an error")
	}
}

func TestAdoCommitCommentAndBlobText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/commits/ok"):
			_, _ = w.Write([]byte(`{"comment":"full message"}`))
		case strings.HasSuffix(r.URL.Path, "/commits/bad"):
			_, _ = w.Write([]byte(`<html>`))
		case strings.HasSuffix(r.URL.Path, "/blobs/sha1"):
			_, _ = w.Write([]byte("blob text"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := &APISource{src: src(nil)}
	ctx, c := context.Background(), a.httpClient()

	if got, err := a.fetchCommitComment(ctx, c, srv.URL, "ok"); err != nil || got != "full message" {
		t.Errorf("comment %q %v", got, err)
	}
	if _, err := a.fetchCommitComment(ctx, c, srv.URL, "bad"); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("bad JSON: %v", err)
	}
	if _, err := a.fetchCommitComment(ctx, c, srv.URL, "missing"); err == nil {
		t.Error("missing commit: want an error")
	}
	if got, err := a.blobText(ctx, c, srv.URL, "sha1"); err != nil || got != "blob text" {
		t.Errorf("blob %q %v", got, err)
	}
	if got, err := a.blobText(ctx, c, srv.URL, ""); err != nil || got != "" {
		t.Errorf("empty sha: %q %v", got, err)
	}
	if _, err := a.blobText(ctx, c, srv.URL, "nope"); err == nil {
		t.Error("missing blob: want an error")
	}
}

func TestStreamWithRetry(t *testing.T) {
	defer func(d time.Duration) { retryBaseDelay = d }(retryBaseDelay)
	retryBaseDelay = time.Millisecond
	ctx, client := context.Background(), http.DefaultClient

	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/flaky":
			if calls < 3 {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte("streamed"))
		case "/cut":
			// Promise more than is sent: the body ends early on the first tries.
			if calls < 3 {
				w.Header().Set("Content-Length", "100")
				_, _ = w.Write([]byte("part"))
				return
			}
			_, _ = w.Write([]byte("whole"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var got string
	read := func(r io.Reader) error {
		b, err := io.ReadAll(r)
		got = string(b)
		return err
	}
	prepared := false
	if err := streamWithRetry(ctx, client, srv.URL+"/flaky", func(*http.Request) { prepared = true }, read); err != nil || got != "streamed" || calls != 3 || !prepared {
		t.Errorf("flaky: %q after %d calls, err %v, prepared %v", got, calls, err, prepared)
	}
	calls = 0
	if err := streamWithRetry(ctx, client, srv.URL+"/cut", nil, read); err != nil || got != "whole" {
		t.Errorf("cut short: %q, err %v", got, err)
	}
	if err := streamWithRetry(ctx, client, srv.URL+"/missing", nil, read); err == nil || errors.Is(err, errRetryable) {
		t.Errorf("404: err %v", err)
	}
	boom := errors.New("boom")
	calls = 0
	if err := streamWithRetry(ctx, client, srv.URL+"/flaky", nil, func(io.Reader) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("consume error: %v", err)
	}

	// A request that cannot be built, and a cancelled context, fail at once.
	if err := streamWithRetry(ctx, client, "://bad", nil, read); err == nil {
		t.Error("bad URL: want an error")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := streamWithRetry(cancelled, client, srv.URL+"/flaky", nil, read); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	// A POST body is sent again on every attempt.
	var bodies []string
	post := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+":"+string(b))
		if len(bodies) == 1 {
			http.Error(w, "busy", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("done"))
	}))
	defer post.Close()
	if err := streamRequestWithRetry(ctx, client, http.MethodPost, post.URL, []byte("payload"), nil, read); err != nil || got != "done" ||
		fmt.Sprint(bodies) != "[POST:payload POST:payload]" {
		t.Errorf("post: %q %v %v", got, err, bodies)
	}
}

func TestWithRetryStopsWhenContextEndsDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := withRetry(ctx, func() (time.Duration, error) {
		attempts++
		cancel() // the wait before the next attempt is interrupted
		return time.Hour, fmt.Errorf("%w: down", errRetryable)
	})
	if !errors.Is(err, errRetryable) && !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if attempts != 1 {
		t.Errorf("attempts = %d, want 1", attempts)
	}
}

func TestStatusErrorRefusesToWaitLongerThanTheLimit(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"3600"}}}
	_, err := statusError(resp, "https://x", nil)
	var se *httpStatusError
	if !errors.As(err, &se) || errors.Is(err, errRetryable) || !strings.Contains(err.Error(), "rate limited") {
		t.Errorf("err %v", err)
	}
	// An exhausted primary limit without Retry-After is read from its reset time.
	reset := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	resp = &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}}
	if _, err := statusError(resp, "https://x", nil); !errors.As(err, &se) || !strings.Contains(err.Error(), "not retrying sooner") {
		t.Errorf("reset: %v", err)
	}
}
