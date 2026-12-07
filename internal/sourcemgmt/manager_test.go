package sourcemgmt

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/secrets"
	"github.com/MichalOndrejka/conduit/internal/store"
)

type qdrantCall struct{ path, body string }

// fakeQdrant answers every request with status (200 with a count of 7 for
// count calls) and records the calls it received.
type fakeQdrant struct {
	mu     sync.Mutex
	calls  []qdrantCall
	status func(path string) int
}

func (f *fakeQdrant) snapshot() []qdrantCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]qdrantCall(nil), f.calls...)
}

func newManager(t *testing.T, f *fakeQdrant) (*Manager, *store.SourceConfigStore) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, qdrantCall{r.URL.Path, string(b)})
		f.mu.Unlock()
		code := http.StatusOK
		if f.status != nil {
			code = f.status(r.URL.Path)
		}
		w.WriteHeader(code)
		if strings.HasSuffix(r.URL.Path, "/count") {
			_, _ = w.Write([]byte(`{"result":{"count":7}}`))
		} else {
			_, _ = w.Write([]byte(`{"result":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = srv.URL
	dir := t.TempDir()
	ss := store.NewSourceConfigStore(filepath.Join(dir, "sources.json"))
	sec, err := secrets.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := sec.Create("b-cred", "v"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Create("a-cred", "v"); err != nil {
		t.Fatal(err)
	}
	return New(ss, rag.NewVectorStore(cfg), sec), ss
}

func TestLabelFallsBackToTypeWhenUnknown(t *testing.T) {
	if got := Label(models.SourceBacklog); got != "Backlog" {
		t.Errorf("Label(backlog) = %q", got)
	}
	if got := Label("mystery"); got != "mystery" {
		t.Errorf("Label(mystery) = %q, want the type itself", got)
	}
}

func TestManagerGetListAndCredentialNames(t *testing.T) {
	m, _ := newManager(t, &fakeQdrant{})
	src := &models.SourceDefinition{ID: "s1", Type: models.SourceBacklog, Name: "n"}
	if err := m.Save(context.Background(), "", src); err != nil {
		t.Fatal(err)
	}
	all, err := m.ListAll()
	if err != nil || len(all) != 1 || all[0].ID != "s1" {
		t.Fatalf("ListAll = %v, %v", all, err)
	}
	got, err := m.Get("s1")
	if err != nil || got == nil || got.Name != "n" {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if got, _ := m.Get("nope"); got != nil {
		t.Errorf("Get(nope) = %v, want nil", got)
	}
	names := m.CredentialNames()
	if len(names) != 2 {
		t.Fatalf("CredentialNames = %v", names)
	}
	seen := map[string]bool{names[0]: true, names[1]: true}
	if !seen["a-cred"] || !seen["b-cred"] {
		t.Errorf("CredentialNames = %v", names)
	}
}

func TestSaveLiveSourceResetsSyncState(t *testing.T) {
	m, ss := newManager(t, &fakeQdrant{})
	now := time.Now()
	msg := "boom"
	src := &models.SourceDefinition{
		ID: "p1", Type: models.SourcePullRequest, SyncStatus: "failed",
		LastSyncedAt: &now, SyncError: &msg, SyncErrorPhase: &msg,
	}
	if err := m.Save(context.Background(), "", src); err != nil {
		t.Fatal(err)
	}
	got, _ := ss.Get("p1")
	if got.SyncStatus != "idle" || got.LastSyncedAt != nil || got.SyncError != nil || got.SyncErrorPhase != nil {
		t.Errorf("live source kept sync state: %+v", got)
	}
}

func TestSaveCollectionChangeCleansOldVectorsAndResetsStatus(t *testing.T) {
	f := &fakeQdrant{}
	m, ss := newManager(t, f)
	now := time.Now()
	src := &models.SourceDefinition{ID: "s1", Type: models.SourceCodeRepo, SyncStatus: "completed", LastSyncedAt: &now}
	if err := m.Save(context.Background(), models.CollectionBacklog, src); err != nil {
		t.Fatal(err)
	}
	calls := f.snapshot()
	if len(calls) != 1 || calls[0].path != "/collections/"+models.CollectionBacklog+"/points/delete" {
		t.Fatalf("calls = %+v", calls)
	}
	var body struct {
		Filter rag.Filter `json:"filter"`
	}
	if err := json.Unmarshal([]byte(calls[0].body), &body); err != nil || len(body.Filter.Must) != 1 || body.Filter.Must[0].Match.Value != "s1" {
		t.Errorf("delete filter = %s (%v)", calls[0].body, err)
	}
	got, _ := ss.Get("s1")
	if got.SyncStatus != "idle" || got.LastSyncedAt != nil {
		t.Errorf("status not reset: %+v", got)
	}
}

func TestSaveSameCollectionKeepsVectorsAndStatus(t *testing.T) {
	f := &fakeQdrant{}
	m, ss := newManager(t, f)
	src := &models.SourceDefinition{ID: "s1", Type: models.SourceBacklog, SyncStatus: "completed"}
	if err := m.Save(context.Background(), models.CollectionBacklog, src); err != nil {
		t.Fatal(err)
	}
	if n := len(f.snapshot()); n != 0 {
		t.Errorf("made %d qdrant calls, want none", n)
	}
	if got, _ := ss.Get("s1"); got.SyncStatus != "completed" {
		t.Errorf("status = %q", got.SyncStatus)
	}
}

func TestSaveStillSavesWhenOldVectorCleanupFails(t *testing.T) {
	f := &fakeQdrant{status: func(string) int { return http.StatusInternalServerError }}
	m, ss := newManager(t, f)
	src := &models.SourceDefinition{ID: "s1", Type: models.SourceCodeRepo, SyncStatus: "completed"}
	if err := m.Save(context.Background(), models.CollectionBacklog, src); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got, _ := ss.Get("s1"); got == nil || got.SyncStatus != "idle" {
		t.Errorf("stored = %+v", got)
	}
}

func TestDeleteRemovesVectorsFromEverySourceCollectionThenSource(t *testing.T) {
	f := &fakeQdrant{status: func(p string) int {
		if strings.Contains(p, models.CollectionDocumentation) {
			return http.StatusNotFound // a never-synced collection is fine
		}
		return http.StatusOK
	}}
	m, ss := newManager(t, f)
	_ = ss.Save(models.SourceDefinition{ID: "s1", Type: models.SourceBacklog})
	if err := m.Delete(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	calls := f.snapshot()
	if len(calls) != len(models.AllCollections)-1 {
		t.Errorf("calls = %d, want %d (experience skipped)", len(calls), len(models.AllCollections)-1)
	}
	for _, c := range calls {
		if strings.Contains(c.path, models.CollectionExperience) {
			t.Errorf("touched the experience collection: %s", c.path)
		}
	}
	if got, _ := ss.Get("s1"); got != nil {
		t.Error("source still stored")
	}
}

func TestDeleteKeepsSourceWhenVectorRemovalFails(t *testing.T) {
	f := &fakeQdrant{status: func(string) int { return http.StatusInternalServerError }}
	m, ss := newManager(t, f)
	_ = ss.Save(models.SourceDefinition{ID: "s1", Type: models.SourceBacklog})
	err := m.Delete(context.Background(), "s1")
	if err == nil || !strings.Contains(err.Error(), "source was kept") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := ss.Get("s1"); got == nil {
		t.Error("source was removed despite the failure")
	}
}

func TestDeleteMissingSourceIsNotAnError(t *testing.T) {
	f := &fakeQdrant{}
	m, _ := newManager(t, f)
	if err := m.Delete(context.Background(), "ghost"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.snapshot()); n != 0 {
		t.Errorf("made %d qdrant calls", n)
	}
}

func TestDeleteAndGetReportStoreReadErrors(t *testing.T) {
	m, ss := newManager(t, &fakeQdrant{})
	_ = ss
	// A directory where the sources file should be makes reading fail.
	m.sources = store.NewSourceConfigStore(t.TempDir())
	if err := m.Delete(context.Background(), "x"); err == nil {
		t.Error("Delete: expected the read error")
	}
	if _, err := m.Get("x"); err == nil {
		t.Error("Get: expected the read error")
	}
}

func TestIndexedChunksCountsPerSourceAndIsZeroForLive(t *testing.T) {
	f := &fakeQdrant{}
	m, _ := newManager(t, f)
	if n := m.IndexedChunks(context.Background(), &models.SourceDefinition{ID: "s1", Type: models.SourceBacklog}); n != 7 {
		t.Errorf("IndexedChunks = %d, want 7", n)
	}
	calls := f.snapshot()
	if len(calls) != 1 || !strings.Contains(calls[0].path, models.CollectionBacklog) || !strings.Contains(calls[0].body, `"s1"`) {
		t.Errorf("calls = %+v", calls)
	}
	if n := m.IndexedChunks(context.Background(), &models.SourceDefinition{ID: "p", Type: models.SourcePipelineRun}); n != 0 {
		t.Errorf("live IndexedChunks = %d, want 0", n)
	}
	if len(f.snapshot()) != 1 {
		t.Error("live source queried qdrant")
	}
}

func TestValidateGitHub(t *testing.T) {
	ok := map[string]string{"Provider": "github", "GitHubOwner": "o", "GitHubRepo": "r"}
	with := func(kv ...string) map[string]string {
		c := map[string]string{}
		for k, v := range ok {
			c[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			c[kv[i]] = kv[i+1]
		}
		return c
	}
	tests := []struct {
		name    string
		typ     string
		cfg     map[string]string
		wantSub string
	}{
		{"valid", models.SourceCodeRepo, ok, ""},
		{"bad server url", models.SourceCodeRepo, with("GitHubUrl", "ftp://x"), "server URL"},
		{"no owner", models.SourceCodeRepo, with("GitHubOwner", " "), "Owner"},
		{"no repo", models.SourceCodeRepo, with("GitHubRepo", ""), "Repository"},
		{"bad top", models.SourceCodeRepo, with("Top", "abc"), "Max items"},
		{"zero top", models.SourceCodeRepo, with("Top", "0"), "Max items"},
		{"good top", models.SourceCodeRepo, with("Top", "5"), ""},
		{"pipeline needs workflow", models.SourcePipelineRun, ok, "Workflow is required"},
		{"pipeline ok", models.SourcePipelineRun, with("Workflow", "ci.yml"), ""},
		{"pipeline bad runs", models.SourcePipelineRun, with("Workflow", "ci.yml", "Runs", "x"), "Runs must be"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Validate(tc.typ, tc.cfg)
			if tc.wantSub == "" && got != "" || !strings.Contains(got, tc.wantSub) {
				t.Errorf("Validate = %q, want containing %q", got, tc.wantSub)
			}
		})
	}
}

func TestValidateAPIProviderRules(t *testing.T) {
	base := func(kv ...string) map[string]string {
		c := map[string]string{"Provider": "api", "Url": "https://dev.azure.com/o/p/_apis/wit/wiql"}
		for i := 0; i < len(kv); i += 2 {
			c[kv[i]] = kv[i+1]
		}
		return c
	}
	tests := []struct {
		name    string
		typ     string
		cfg     map[string]string
		wantSub string
	}{
		{"ado needs project", models.SourceBacklog, base("Platform", "ado"), "Project is required"},
		{"bad auth", models.SourceBacklog, base("AuthType", "kerberos"), "Auth type"},
		{"auth case insensitive", models.SourceBacklog, base("AuthType", "Bearer"), ""},
		{"bad url", models.SourceBacklog, base("Url", "not a url"), "URL must be"},
		{"empty host", models.SourceBacklog, base("Url", "https://"), "URL must be"},
		{"bad top", models.SourceBacklog, base("Top", "-1"), "Max items"},
		{"bad body", models.SourceBacklog, base("Body", "{"), "valid JSON"},
		{"good body", models.SourceBacklog, base("Body", `{"a":1}`), ""},
		{"bad header", models.SourceBacklog, base("Headers", "X-A: 1\n\nnocolon"), "Headers must be"},
		{"good header", models.SourceBacklog, base("Headers", "X-A: 1\n"), ""},
		{"unknown provider", models.SourceBacklog, map[string]string{"Provider": "gitlab"}, "Provider must be one of"},
		{"legacy unchecked", models.SourceBacklog, map[string]string{"Provider": "custom"}, ""},
		{"pipeline non-ado", models.SourcePipelineRun, base(), "require the Azure DevOps"},
		{"pipeline neither", models.SourcePipelineRun, base("Platform", "ado", "AdoProject", "p"), "is required"},
		{"pipeline both", models.SourcePipelineRun, base("Platform", "ado", "AdoProject", "p", "DefinitionId", "1", "PipelineFolder", "\\f"), "not both"},
		{"pipeline bad ids", models.SourcePipelineRun, base("Platform", "ado", "AdoProject", "p", "DefinitionId", "x"), "positive numbers"},
		{"pipeline folder", models.SourcePipelineRun, base("Platform", "ado", "AdoProject", "p", "PipelineFolder", "\\f"), ""},
		{"pipeline bad runs", models.SourcePipelineRun, base("Platform", "ado", "AdoProject", "p", "DefinitionId", "1", "Runs", "0"), "Runs must be"},
		{"pr non-ado", models.SourcePullRequest, base(), "require the Azure DevOps"},
		{"pr no repo", models.SourcePullRequest, base("Platform", "ado", "AdoProject", "p"), "Repository is required"},
		{"pr ok", models.SourcePullRequest, base("Platform", "ado", "AdoProject", "p", "AdoRepo", "r"), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Validate(tc.typ, tc.cfg)
			if tc.wantSub == "" && got != "" || !strings.Contains(got, tc.wantSub) {
				t.Errorf("Validate = %q, want containing %q", got, tc.wantSub)
			}
		})
	}
}

func TestConfigKeysByProvider(t *testing.T) {
	gh := ConfigKeys("github")
	if len(gh) != len(GitHubConfigKeys) {
		t.Errorf("github keys = %v", gh)
	}
	api := ConfigKeys("api")
	if len(api) != len(APIConfigKeys)+len(PresetConfigKeys) {
		t.Errorf("api keys = %d", len(api))
	}
	// Must be a copy: appending must not corrupt the shared slice.
	api[0] = "changed"
	if APIConfigKeys[0] == "changed" {
		t.Error("ConfigKeys aliases APIConfigKeys")
	}
}
