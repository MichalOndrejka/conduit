package sources

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestFetchPageSendsConfiguredRequest(t *testing.T) {
	var method, body, contentType, auth, extra, apiKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, contentType, auth, extra, apiKey = r.Method, r.Header.Get("Content-Type"), r.Header.Get("Authorization"), r.Header.Get("X-Extra"), r.Header.Get("X-Token")
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	secrets := fakeSecrets{"tok": "t0k", "pw": "p4ss", "key": "k3y"}

	cases := []struct {
		name string
		cfg  map[string]string
		want func() bool
	}{
		{"post with body and bearer", map[string]string{"HttpMethod": "post", "Body": `{"q":1}`, "AuthType": "Bearer", "Token": "tok", "Headers": "X-Extra: yes\nbroken line\n: nameless"},
			func() bool {
				return method == "POST" && body == `{"q":1}` && contentType == "application/json" && auth == "Bearer t0k" && extra == "yes"
			}},
		{"post without body", map[string]string{"HttpMethod": "POST"},
			func() bool { return method == "POST" && body == "" && contentType == "application/json" && auth == "" }},
		{"basic", map[string]string{"AuthType": "basic", "Username": "me", "Password": "pw"},
			func() bool { return method == "GET" && strings.HasPrefix(auth, "Basic ") }},
		{"api key header", map[string]string{"AuthType": "apikey", "ApiKeyHeader": "X-Token", "ApiKeyValue": "key"},
			func() bool { return apiKey == "k3y" }},
		{"api key default header", map[string]string{"AuthType": "apikey", "ApiKeyValue": "key"},
			func() bool { return apiKey == "" }}, // sent as X-Api-Key, not X-Token
	}
	for _, c := range cases {
		method, body, contentType, auth, extra, apiKey = "", "", "", "", "", ""
		a := &APISource{src: src(c.cfg), secrets: secrets}
		got, err := a.fetchPage(context.Background(), a.httpClient(), srv.URL)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if m, ok := got.(map[string]any); !ok || m["ok"] != true {
			t.Errorf("%s: parsed %v", c.name, got)
		}
		if !c.want() {
			t.Errorf("%s: method=%s body=%q ct=%q auth=%q extra=%q key=%q", c.name, method, body, contentType, auth, extra, apiKey)
		}
	}
}

func TestFetchPageReportsFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/html":
			_, _ = w.Write([]byte("<html>"))
		default:
			http.Error(w, "denied", http.StatusForbidden)
		}
	}))
	defer srv.Close()
	a := &APISource{src: src(nil)}
	ctx, c := context.Background(), a.httpClient()
	if _, err := a.fetchPage(ctx, c, srv.URL+"/x"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("status: %v", err)
	}
	if _, err := a.fetchPage(ctx, c, srv.URL+"/html"); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("body: %v", err)
	}
	if _, err := a.fetchPage(ctx, c, "://bad"); err == nil {
		t.Error("bad URL: want an error")
	}
	srv.Close()
	if _, err := a.fetchPage(ctx, c, srv.URL); err == nil {
		t.Error("closed server: want an error")
	}
}

func TestFetchDocumentsRefusesLiveAndURLlessSources(t *testing.T) {
	live := &APISource{src: &models.SourceDefinition{ID: "p", Name: "CI", Type: models.SourcePipelineRun, Config: map[string]string{"Url": "https://x"}}}
	if _, err := live.FetchDocuments(context.Background(), nil); err == nil {
		t.Error("a live source must not be fetched")
	}
	none := &APISource{src: src(map[string]string{})}
	if _, err := none.FetchDocuments(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "requires a Url") {
		t.Errorf("no url: %v", err)
	}
}

func TestSourceTypeClassification(t *testing.T) {
	cases := []struct {
		typ, mode          string
		workItems, content bool
	}{
		{models.SourceBacklog, "", true, false},
		{models.SourceRequirements, "workitems", true, false},
		{models.SourceRequirements, "", false, true},
		{models.SourceCodeRepo, "", false, true},
		{models.SourceDocumentation, "", false, true},
		{models.SourceGitCommits, "", false, false},
	}
	for _, c := range cases {
		s := &models.SourceDefinition{Type: c.typ, Config: map[string]string{"FetchMode": c.mode}}
		if isWorkItemQuery(s) != c.workItems || isFileContentType(s) != c.content {
			t.Errorf("%s/%q: workItems=%v content=%v", c.typ, c.mode, isWorkItemQuery(s), isFileContentType(s))
		}
	}
}

func TestJSONHelpers(t *testing.T) {
	data := map[string]any{"a": map[string]any{"b": []any{1.0, 2.0}, "n": nil}, "s": "x", "num": 42.0, "frac": 1.5, "flag": true}
	if got := navigate(data, ""); got == nil {
		t.Error("empty path returns the data")
	}
	if got := navigate(data, "a.b"); len(asList(got)) != 2 {
		t.Errorf("a.b = %v", got)
	}
	for _, path := range []string{"a.n", "a.missing", "s.deeper", "nope.x"} {
		if got := navigate(data, path); got != nil {
			t.Errorf("navigate(%q) = %v, want nil", path, got)
		}
	}
	if got := asList("scalar"); len(got) != 1 || got[0] != "scalar" {
		t.Errorf("asList scalar = %v", got)
	}
	if asList(nil) != nil {
		t.Error("asList(nil) should be nil")
	}
	if got := resolveItems("scalar", ""); len(got) != 1 {
		t.Errorf("a scalar response is one item: %v", got)
	}
	if got := resolveItems(map[string]any{"value": nil}, ""); len(got) != 0 {
		t.Errorf("an empty envelope has no items: %v", got)
	}
	if got := resolveItems(data, "a.b"); len(got) != 2 {
		t.Errorf("explicit path: %v", got)
	}
	for field, want := range map[string]string{"s": "x", "num": "42", "frac": "1.5", "flag": "true", "missing": ""} {
		if got := fieldString(data, field); got != want {
			t.Errorf("fieldString(%q) = %q, want %q", field, got, want)
		}
	}
	if got := fieldString("not a map", "x"); got != "" {
		t.Errorf("fieldString of a scalar = %q", got)
	}
}

func TestItemsToDocumentsHandlesScalarItems(t *testing.T) {
	a := &APISource{src: src(map[string]string{})}
	docs := a.itemsToDocuments([]any{"just text"}, "https://x")
	if len(docs) != 1 || !strings.Contains(docs[0].Text, "just text") {
		t.Errorf("docs = %+v", docs)
	}
}

// A redirect to another server must not carry the source's API key or custom
// headers with it; Go itself drops only Authorization and cookies.
func TestRedirectToAnotherHostDropsCredentials(t *testing.T) {
	var got http.Header
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{}`))
	})
	target := httptest.NewServer(record)
	defer target.Close()
	other := strings.Replace(target.URL, "127.0.0.1", "localhost", 1) // another host name

	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other, http.StatusFound) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/new", http.StatusFound) })
	mux.Handle("/new", record)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := &APISource{secrets: fakeSecrets{"key": "k3y"}, src: src(map[string]string{
		"AuthType": "apikey", "ApiKeyHeader": "X-Token", "ApiKeyValue": "key", "Headers": "X-Extra: s3cret",
	})}
	for path, want := range map[string]bool{"/away": false, "/moved": true} {
		if _, err := a.fetchPage(context.Background(), a.httpClient(), srv.URL+path); err != nil {
			t.Fatal(err)
		}
		if kept := got.Get("X-Token") != "" || got.Get("X-Extra") != ""; kept != want {
			t.Errorf("%s: credentials sent = %v, want %v", path, kept, want)
		}
	}
}

func TestRedirectLoopStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer srv.Close()
	a := &APISource{src: src(nil)}
	if _, err := a.fetchPage(context.Background(), a.httpClient(), srv.URL); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Errorf("err = %v, want the redirect limit", err)
	}
}
