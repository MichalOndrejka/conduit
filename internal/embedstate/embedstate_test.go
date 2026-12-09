package embedstate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/store"
)

// fakeQdrant tracks collection names and their vector size.
type fakeQdrant struct {
	mu    sync.Mutex
	sizes map[string]int
	down  bool
}

// size returns a collection's vector size and whether it exists, under the
// lock the handlers write with.
func (f *fakeQdrant) size(name string) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.sizes[name]
	return n, ok
}

func (f *fakeQdrant) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /collections", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var cols []map[string]string
		for name := range f.sizes {
			cols = append(cols, map[string]string{"name": name})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"collections": cols}})
	})
	mux.HandleFunc("PUT /collections/{name}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Vectors struct {
				Size int `json:"size"`
			} `json:"vectors"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.sizes[r.PathValue("name")] = body.Vectors.Size
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"result":true}`))
	})
	mux.HandleFunc("DELETE /collections/{name}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		delete(f.sizes, r.PathValue("name"))
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"result":true}`))
	})
	return mux
}

func setup(t *testing.T) (dataDir string, qd *fakeQdrant, vectors *rag.VectorStore, st *store.SourceConfigStore) {
	t.Helper()
	qd = &fakeQdrant{sizes: map[string]int{models.CollectionBacklog: 768, models.CollectionExperience: 768}}
	srv := httptest.NewServer(qd.handler())
	t.Cleanup(srv.Close)
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = srv.URL
	dataDir = t.TempDir()
	st = store.NewSourceConfigStore(filepath.Join(dataDir, "sources.json"))
	if err := st.Save(models.SourceDefinition{ID: "s1", Name: "S", Type: models.SourceBacklog, SyncStatus: "completed"}); err != nil {
		t.Fatal(err)
	}
	return dataDir, qd, rag.NewVectorStore(cfg), st
}

func ec(model string, dims int) config.EmbeddingConfig {
	return config.EmbeddingConfig{Model: model, Dimensions: dims, BaseURL: "http://ollama:11434/v1"}
}

func status(t *testing.T, st *store.SourceConfigStore) string {
	t.Helper()
	src, err := st.Get("s1")
	if err != nil || src == nil {
		t.Fatalf("Get: %v", err)
	}
	return src.SyncStatus
}

func TestReconcileFirstRunRecordsWithoutDropping(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	changed, _, err := Reconcile(context.Background(), dataDir, ec("a", 768), vectors, st)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v, want no change", changed, err)
	}
	if _, ok := qd.size(models.CollectionBacklog); !ok {
		t.Error("first run must not drop collections")
	}
	if got, ok, _ := Load(dataDir); !ok || got != (State{Model: "a", Dimensions: 768}) {
		t.Errorf("recorded state = %+v (ok=%v)", got, ok)
	}
}

func TestReconcileUnchangedAndURLOnlyChangeKeepData(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := Save(dataDir, ec("a", 768)); err != nil {
		t.Fatal(err)
	}
	moved := ec("a", 768)
	moved.BaseURL = "http://elsewhere:11434/v1"
	changed, _, err := Reconcile(context.Background(), dataDir, moved, vectors, st)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v, want no change", changed, err)
	}
	if _, ok := qd.size(models.CollectionBacklog); !ok || status(t, st) != "completed" {
		t.Error("a base-URL-only change must keep vectors and sync status")
	}
}

func TestReconcileModelChangeDropsAndFlags(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := Save(dataDir, ec("a", 768)); err != nil {
		t.Fatal(err)
	}
	changed, prev, err := Reconcile(context.Background(), dataDir, ec("b", 1024), vectors, st)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v, want change", changed, err)
	}
	if prev.Model != "a" {
		t.Errorf("prev = %+v", prev)
	}
	// Dropped and recreated empty at the new size, so no tool sees one missing.
	for _, col := range models.AllCollections {
		if n, _ := qd.size(col); n != 1024 {
			t.Errorf("%s recreated with size %d, want 1024", col, n)
		}
	}
	if s := status(t, st); s != "needs-reindex" {
		t.Errorf("status = %q, want needs-reindex", s)
	}
	if got, _, _ := Load(dataDir); got.Model != "b" {
		t.Errorf("new state not recorded: %+v", got)
	}
}

func TestReconcileDropFailureKeepsOldStateForRetry(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := Save(dataDir, ec("a", 768)); err != nil {
		t.Fatal(err)
	}
	qd.mu.Lock()
	qd.down = true
	qd.mu.Unlock()
	changed, _, err := Reconcile(context.Background(), dataDir, ec("b", 768), vectors, st)
	if !changed || err == nil {
		t.Fatalf("changed=%v err=%v, want change with error", changed, err)
	}
	if got, _, _ := Load(dataDir); got.Model != "a" {
		t.Errorf("state = %+v, want old state kept so the next start retries", got)
	}
	if s := status(t, st); s != "needs-reindex" {
		t.Errorf("status = %q, want needs-reindex even when the drop failed", s)
	}
}

func TestLoadReportsUnreadableAndCorruptState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(dir); err == nil || ok || !strings.Contains(err.Error(), fileName) {
		t.Errorf("corrupt file: ok=%v err=%v", ok, err)
	}
	// A directory in place of the file fails with something other than "not exist".
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, fileName), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(dir2); err == nil || ok {
		t.Errorf("directory in place of file: ok=%v err=%v", ok, err)
	}
}

func TestSaveFailsWhenDataDirIsMissing(t *testing.T) {
	if err := Save(filepath.Join(t.TempDir(), "missing"), ec("a", 768)); err == nil {
		t.Error("expected an error saving into a missing folder")
	}
}

func TestSaveThenLoadIgnoresBaseURL(t *testing.T) {
	dir := t.TempDir()
	if err := Save(dir, ec("a", 768)); err != nil {
		t.Fatal(err)
	}
	got, ok, err := Load(dir)
	if err != nil || !ok || got != (State{Model: "a", Dimensions: 768}) {
		t.Errorf("Load = %+v, %v, %v", got, ok, err)
	}
}

func TestReconcileFailsOnCorruptRecordedStateWithoutDropping(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := os.WriteFile(filepath.Join(dataDir, fileName), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, _, err := Reconcile(context.Background(), dataDir, ec("a", 768), vectors, st)
	if err == nil || changed {
		t.Fatalf("changed=%v err=%v, want an error and no drop", changed, err)
	}
	if _, ok := qd.size(models.CollectionBacklog); !ok {
		t.Error("collections were dropped on an unreadable state file")
	}
	if s := status(t, st); s != "completed" {
		t.Errorf("status = %q, want untouched", s)
	}
}

func TestReconcileFirstRunReportsSaveFailure(t *testing.T) {
	_, _, vectors, st := setup(t)
	changed, _, err := Reconcile(context.Background(), filepath.Join(t.TempDir(), "missing"), ec("a", 768), vectors, st)
	if err == nil || changed {
		t.Errorf("changed=%v err=%v", changed, err)
	}
}

func TestReconcileDimensionChangeRecreatesCollectionsAtNewSize(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := Save(dataDir, ec("a", 768)); err != nil {
		t.Fatal(err)
	}
	changed, prev, err := Reconcile(context.Background(), dataDir, ec("a", 1024), vectors, st)
	if err != nil || !changed || prev.Dimensions != 768 {
		t.Fatalf("changed=%v prev=%+v err=%v", changed, prev, err)
	}
	if n, ok := qd.size(models.CollectionBacklog); !ok || n != 1024 {
		t.Errorf("backlog size = %d (exists %v), want 1024", n, ok)
	}
}

func withTokens(e config.EmbeddingConfig, tokens int) config.EmbeddingConfig {
	e.MaxInputTokens = tokens
	return e
}

func TestReconcileMaxInputTokensChangeDropsAndFlags(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := Save(dataDir, withTokens(ec("a", 768), 8192)); err != nil {
		t.Fatal(err)
	}
	changed, prev, err := Reconcile(context.Background(), dataDir, withTokens(ec("a", 768), 512), vectors, st)
	if err != nil || !changed || prev.MaxInputTokens != 8192 {
		t.Fatalf("changed=%v prev=%+v err=%v, want a drop", changed, prev, err)
	}
	// Every collection is recreated empty, experience memories included.
	for _, col := range models.AllCollections {
		if n, ok := qd.size(col); !ok || n != 768 {
			t.Errorf("%s: size %d (exists %v), want recreated at 768", col, n, ok)
		}
	}
	if s := status(t, st); s != "needs-reindex" {
		t.Errorf("status = %q, want needs-reindex", s)
	}
	if got, _, _ := Load(dataDir); got.MaxInputTokens != 512 {
		t.Errorf("new state not recorded: %+v", got)
	}
}

func TestReconcileLegacyStateWithoutTokensRecordsThemWithoutDropping(t *testing.T) {
	dataDir, qd, vectors, st := setup(t)
	if err := os.WriteFile(filepath.Join(dataDir, fileName), []byte(`{"model":"a","dimensions":768}`), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, _, err := Reconcile(context.Background(), dataDir, withTokens(ec("a", 768), 512), vectors, st)
	if err != nil || changed {
		t.Fatalf("changed=%v err=%v, want no drop for a state recorded before tokens were tracked", changed, err)
	}
	if _, ok := qd.size(models.CollectionBacklog); !ok || status(t, st) != "completed" {
		t.Error("a legacy state must keep vectors and sync status")
	}
	if got, _, _ := Load(dataDir); got != (State{Model: "a", Dimensions: 768, MaxInputTokens: 512}) {
		t.Errorf("recorded state = %+v, want the tokens added", got)
	}
	// From now on a tokens change is caught.
	changed, _, err = Reconcile(context.Background(), dataDir, withTokens(ec("a", 768), 1024), vectors, st)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v, want a drop once tokens are recorded", changed, err)
	}
}

func TestReconcileLegacyStateStillDropsOnModelChange(t *testing.T) {
	dataDir, _, vectors, st := setup(t)
	if err := os.WriteFile(filepath.Join(dataDir, fileName), []byte(`{"model":"a","dimensions":768}`), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, _, err := Reconcile(context.Background(), dataDir, withTokens(ec("b", 768), 512), vectors, st)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v, want a drop", changed, err)
	}
}

func TestStateDiffers(t *testing.T) {
	base := withTokens(ec("a", 768), 512)
	cases := []struct {
		name string
		st   State
		want bool
	}{
		{"same", State{"a", 768, 512}, false},
		{"model", State{"b", 768, 512}, true},
		{"dimensions", State{"a", 1024, 512}, true},
		{"tokens", State{"a", 768, 8192}, true},
		{"legacy, same model", State{"a", 768, 0}, false},
		{"legacy, other model", State{"b", 768, 0}, true},
	}
	for _, c := range cases {
		if got := c.st.Differs(base); got != c.want {
			t.Errorf("%s: Differs = %v, want %v", c.name, got, c.want)
		}
	}
	moved := base
	moved.BaseURL = "http://elsewhere/v1"
	if (State{"a", 768, 512}).Differs(moved) {
		t.Error("a base URL change alone must not count")
	}
}

func TestDropAllFlagsSourcesWhenQdrantIsDown(t *testing.T) {
	_, qd, vectors, st := setup(t)
	qd.mu.Lock()
	qd.down = true
	qd.mu.Unlock()
	if err := DropAll(context.Background(), vectors, st, 768); err == nil {
		t.Fatal("expected an error with Qdrant down")
	}
	if s := status(t, st); s != "needs-reindex" {
		t.Errorf("status = %q, want needs-reindex even when nothing could be dropped", s)
	}
}
