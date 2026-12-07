package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func decodeJSON(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(bodyString(t, resp)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// ── Source edit / toggle ─────────────────────────────────────────────────────

func TestSourceEditPostRedirectsWhenMissing(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/sources/nope/edit", url.Values{"name": {"x"}, "type": {"backlog"}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
}

func TestSourceEditPostRequiresName(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Keep", Type: "backlog", Config: map[string]string{"Provider": "api"}})
	resp := h.postForm("/sources/s1/edit", url.Values{"name": {"  "}, "type": {"backlog"}, "provider": {"api"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if body := bodyString(t, resp); !strings.Contains(body, "Name is required.") {
		t.Error("form does not show the name error")
	}
}

func TestSourceEditPostRejectsInvalidConfig(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Keep", Type: "backlog", Config: map[string]string{"Provider": "api"}})
	resp := h.postForm("/sources/s1/edit", url.Values{
		"name": {"Keep"}, "type": {"backlog"}, "provider": {"github"}, "GitHubOwner": {"acme"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (form re-rendered)", resp.StatusCode)
	}
	got, _ := h.sources.Get("s1")
	if got.Config["Provider"] != "api" {
		t.Errorf("an invalid edit must not be saved; Provider = %q", got.Config["Provider"])
	}
}

func TestSourceToggleRedirectsWhenMissing(t *testing.T) {
	h := newHarness(t)
	if resp := h.postForm("/sources/nope/toggle", nil); resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
}

func TestSourceEditFormBackfillsLegacyRepoAndListsMissingCredential(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Legacy", Type: "code", Config: map[string]string{
		"Provider": "api", "AdoResource": "git/repositories/My%20Repo/items", "Pat": "ghost-cred",
	}})
	body := bodyString(t, h.get("/sources/s1/edit"))
	if !strings.Contains(body, "My Repo") {
		t.Error("legacy AdoResource repo name was not back-filled into the form")
	}
	if !strings.Contains(body, "ghost-cred") {
		t.Error("credential referenced by the source but not stored is missing from the form")
	}
	got, _ := h.sources.Get("s1")
	if got.Config["AdoRepo"] != "" {
		t.Error("back-fill must be display-only and never persisted")
	}
}

// ── Discovery endpoints ──────────────────────────────────────────────────────

func TestAdoRefsEndpointListsBranchesAndTags(t *testing.T) {
	h := newHarness(t)
	ado := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/refs"):
			if r.URL.Query().Get("filter") == "tags/" {
				_, _ = w.Write([]byte(`{"value":[{"name":"refs/tags/v1"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"value":[{"name":"refs/heads/main"},{"name":"refs/heads/dev"}]}`))
		case strings.HasSuffix(r.URL.Path, "/repositories/Repo"):
			_, _ = w.Write([]byte(`{"defaultBranch":"refs/heads/main"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ado.Close()

	out := decodeJSON(t, h.postForm("/sources/ado/refs", url.Values{
		"type": {"code"}, "provider": {"api"}, "AdoOrg": {ado.URL}, "AdoProject": {"Proj"}, "AdoRepo": {"Repo"},
	}))
	if out["ok"] != true || out["default"] != "main" {
		t.Fatalf("response = %v", out)
	}
	if b, _ := json.Marshal(out["branches"]); string(b) != `["main","dev"]` {
		t.Errorf("branches = %s", b)
	}
	if b, _ := json.Marshal(out["tags"]); string(b) != `["v1"]` {
		t.Errorf("tags = %s", b)
	}
}

func TestAdoRefsEndpointReportsMissingFields(t *testing.T) {
	h := newHarness(t)
	out := decodeJSON(t, h.postForm("/sources/ado/refs", url.Values{"type": {"code"}, "AdoOrg": {"https://dev.example"}}))
	if out["ok"] != false || !strings.Contains(out["error"].(string), "required") {
		t.Errorf("response = %v", out)
	}
}

func TestGitHubRefsEndpointListsBranchesAndTags(t *testing.T) {
	h := newHarness(t)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/acme/app":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case "/api/v3/repos/acme/app/branches":
			_, _ = w.Write([]byte(`[{"name":"main"},{"name":"dev"}]`))
		case "/api/v3/repos/acme/app/tags":
			_, _ = w.Write([]byte(`[{"name":"v2"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()

	out := decodeJSON(t, h.postForm("/sources/github/refs", url.Values{
		"type": {"code"}, "provider": {"github"}, "GitHubUrl": {gh.URL}, "GitHubOwner": {"acme"}, "GitHubRepo": {"app"},
	}))
	if out["ok"] != true || out["default"] != "main" {
		t.Fatalf("response = %v", out)
	}
	if b, _ := json.Marshal(out["branches"]); string(b) != `["main","dev"]` {
		t.Errorf("branches = %s", b)
	}
	if b, _ := json.Marshal(out["tags"]); string(b) != `["v2"]` {
		t.Errorf("tags = %s", b)
	}
}

func TestGitHubRefsEndpointReportsMissingRepo(t *testing.T) {
	h := newHarness(t)
	out := decodeJSON(t, h.postForm("/sources/github/refs", url.Values{"type": {"code"}, "provider": {"github"}, "GitHubOwner": {"acme"}}))
	if out["ok"] != false || out["error"] == "" {
		t.Errorf("response = %v", out)
	}
}

func TestIssueAndWorkItemTypeEndpointsReportErrors(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	out := decodeJSON(t, h.postForm("/sources/ado/workitemtypes", url.Values{
		"type": {"backlog"}, "AdoOrg": {srv.URL}, "AdoProject": {"P"},
	}))
	if out["ok"] != false {
		t.Errorf("ado: response = %v", out)
	}
	out = decodeJSON(t, h.postForm("/sources/github/issuetypes", url.Values{
		"type": {"backlog"}, "provider": {"github"}, "GitHubUrl": {srv.URL}, "GitHubOwner": {"acme"}, "GitHubRepo": {"app"},
	}))
	if out["ok"] != false {
		t.Errorf("github: response = %v", out)
	}
}

// ── Credentials ──────────────────────────────────────────────────────────────

func TestHandleCredentialEditRejectsInvalidName(t *testing.T) {
	h := newHarness(t)
	if err := h.secrets.Create("keep", "secret"); err != nil {
		t.Fatal(err)
	}
	resp := h.postForm("/credentials/keep/edit", url.Values{"name": {""}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (credentials page with error)", resp.StatusCode)
	}
	if !h.secrets.Has("keep") {
		t.Error("credential must be untouched after a rejected edit")
	}
}

func TestHandleCredentialEditRejectsDuplicateName(t *testing.T) {
	h := newHarness(t)
	_ = h.secrets.Create("a", "1")
	_ = h.secrets.Create("b", "2")
	resp := h.postForm("/credentials/a/edit", url.Values{"name": {"b"}})
	if body := bodyString(t, resp); !strings.Contains(body, "already exists") {
		t.Error("expected the duplicate-name error on the credentials page")
	}
}

func TestHandleCredentialEditKeepingNameDoesNotTouchSources(t *testing.T) {
	h := newHarness(t)
	_ = h.secrets.Create("same", "old")
	resp := h.postForm("/credentials/same/edit", url.Values{"name": {"same"}, "value": {"new"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
}

// ── Experience with Qdrant down ──────────────────────────────────────────────

func TestExperienceAddShowsErrorWhenQdrantDown(t *testing.T) {
	h := newHarnessNoHealthWait(t)
	resp := h.postForm("/experience/create", url.Values{"situation": {"s"}, "guidance": {"g"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 with form", resp.StatusCode)
	}
	body := bodyString(t, resp)
	if !strings.Contains(body, "Failed to save experience") {
		t.Error("expected save failure message")
	}
}

func TestExperiencePageRendersEmptyWhenQdrantDown(t *testing.T) {
	h := newHarnessNoHealthWait(t)
	if resp := h.get("/experience"); resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestExperienceDeleteRedirectsEvenWhenQdrantDown(t *testing.T) {
	h := newHarnessNoHealthWait(t)
	if resp := h.postForm("/experience/abc/delete", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
}

// ── Settings ─────────────────────────────────────────────────────────────────

func TestHandleSettingsSearchValidatesAndSaves(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/settings/search", url.Values{"pattern_scan_limit": {"abc"}})
	if loc := resp.Header.Get("Location"); loc != "/settings?notice=search_invalid" {
		t.Errorf("invalid: Location = %q", loc)
	}
	resp = h.postForm("/settings/search", url.Values{"pattern_scan_limit": {"0"}})
	if loc := resp.Header.Get("Location"); loc != "/settings?notice=search_invalid" {
		t.Errorf("zero: Location = %q", loc)
	}
	resp = h.postForm("/settings/search", url.Values{"pattern_scan_limit": {"123"}})
	if loc := resp.Header.Get("Location"); loc != "/settings?notice=search_saved" {
		t.Errorf("valid: Location = %q", loc)
	}
	if h.cfg.Search.PatternScanLimit != 123 {
		t.Errorf("PatternScanLimit = %d, want 123", h.cfg.Search.PatternScanLimit)
	}
}

func TestHandleDeleteAllSourcesKeepsSourcesWhoseVectorsCannotBeRemoved(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Stuck", Type: "backlog", SyncStatus: "completed",
		Config: map[string]string{"Provider": "api"}})
	h.qd.mu.Lock()
	h.qd.failDeletes = true
	h.qd.mu.Unlock()

	resp := h.postForm("/settings/delete-all-sources", nil)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if got, _ := h.sources.Get("s1"); got == nil {
		t.Error("source must be kept when its vectors could not be removed")
	}
}

func TestUnreadableSourcesFileSurfacesAsServerError(t *testing.T) {
	h := newHarness(t)
	// A directory where the file should be makes the first read fail with
	// something other than "not exist".
	if err := os.Mkdir(h.cfg.SourcesFilePath, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/export", "/sources", "/api/map-data", "/status", "/sources/s1/edit", "/sources/s1/items"} {
		if resp := h.get(path); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("GET %s: status = %d, want 500", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/settings/delete-all-sources", "/sources/s1/toggle", "/sources/s1/delete"} {
		if resp := h.postForm(path, nil); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("POST %s: status = %d, want 500", path, resp.StatusCode)
		}
	}
	edit := url.Values{"name": {"n"}, "type": {"backlog"}, "provider": {"api"}, "Url": {"https://a.example/x"}}
	if resp := h.postForm("/sources/s1/edit", edit); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("edit: status = %d, want 500", resp.StatusCode)
	}
	if resp := h.postForm("/sources/create", edit); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("create: status = %d, want 500", resp.StatusCode)
	}
	if body := bodyString(t, uploadImport(t, h, `[]`)); body == "" {
		t.Error("import of an unreadable store rendered nothing")
	}
}

// ── Pure helpers ─────────────────────────────────────────────────────────────

func TestFirstLineTruncatesAndCutsAtNewline(t *testing.T) {
	cases := []struct {
		in   string
		max  int
		want string
	}{
		{"one\ntwo", 80, "one"},
		{"abcdef", 3, "abc…"},
		{"abc", 3, "abc"},
		{"", 5, ""},
	}
	for _, c := range cases {
		if got := firstLine(c.in, c.max); got != c.want {
			t.Errorf("firstLine(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestDecodeVectorHandlesBothEncodings(t *testing.T) {
	if v := decodeVector(nil); v != nil {
		t.Errorf("empty = %v, want nil", v)
	}
	if v := decodeVector(json.RawMessage(`[1,2]`)); len(v) != 2 {
		t.Errorf("array = %v", v)
	}
	if v := decodeVector(json.RawMessage(`{"dense":[3,4,5]}`)); len(v) != 3 {
		t.Errorf("named = %v", v)
	}
	if v := decodeVector(json.RawMessage(`"junk"`)); v != nil {
		t.Errorf("junk = %v, want nil", v)
	}
	if v := decodeVector(json.RawMessage(`{}`)); v != nil {
		t.Errorf("empty object = %v, want nil", v)
	}
}

func TestProviderLabel(t *testing.T) {
	for in, want := range map[string]string{
		"github": "GitHub", "azure-devops": "Azure DevOps", "": "Other", "gitlab": "gitlab",
	} {
		if got := providerLabel(in); got != want {
			t.Errorf("providerLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFmtDurationPicksUnit(t *testing.T) {
	cases := map[time.Duration]string{
		250 * time.Millisecond:      "250 ms",
		1500 * time.Millisecond:     "1.5 s",
		125 * time.Second:           "2 min 05 s",
		3*time.Hour + 7*time.Minute: "3 h 07 min",
	}
	for d, want := range cases {
		if got := fmtDuration(d); got != want {
			t.Errorf("fmtDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestAtoiOrFallsBackOnBadInput(t *testing.T) {
	if got := atoiOr(" 7 ", 1); got != 7 {
		t.Errorf("got %d, want 7", got)
	}
	if got := atoiOr("x", 9); got != 9 {
		t.Errorf("got %d, want 9", got)
	}
}

func TestParseScrollOffsetAndOffsetParamRoundTrip(t *testing.T) {
	if parseScrollOffset("") != nil {
		t.Error("empty offset must be nil")
	}
	if got := string(parseScrollOffset("42")); got != "42" {
		t.Errorf("integer = %q", got)
	}
	raw := parseScrollOffset("abc-def")
	if string(raw) != `"abc-def"` {
		t.Errorf("string ID = %q", raw)
	}
	if offsetParam(raw) != "abc-def" || offsetParam(json.RawMessage("42")) != "42" || offsetParam(nil) != "" {
		t.Error("offsetParam does not round-trip")
	}
}

func TestSettingsSearchAndPreprocessingSaveFailureReturns500(t *testing.T) {
	h := newHarness(t)
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "no-such-dir", "config.json"))
	for path, form := range map[string]url.Values{
		"/settings/search":        {"pattern_scan_limit": {"10"}},
		"/settings/preprocessing": {},
	} {
		if resp := h.postForm(path, form); resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("POST %s: status = %d, want 500", path, resp.StatusCode)
		}
	}
}

func TestStatsResetRedirectsToDashboard(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/stats/reset", nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" {
		t.Errorf("status = %d, Location = %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
