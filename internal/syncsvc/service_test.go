// End-to-end sync pipeline test: a fake source API, a fake embedding
// endpoint, and a minimal in-memory fake Qdrant — exercising fetch → embed →
// upsert, status persistence, replace-on-resync, and failure handling.
package syncsvc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/rag/ragtest"
	"github.com/MichalOndrejka/conduit/internal/store"
	"github.com/MichalOndrejka/conduit/internal/syncctl"
)

type fakeSecrets struct{}

func (fakeSecrets) GetValue(string) string { return "" }

// fakeQdrant is the shared in-memory Qdrant fake.
type fakeQdrant struct{ *ragtest.Qdrant }

func newFakeQdrant() *fakeQdrant { return &fakeQdrant{ragtest.New()} }

func (f *fakeQdrant) handler() http.Handler { return f.Handler() }

func (f *fakeQdrant) count(collection string) int { return f.Count(collection, "", nil) }

func setupPipeline(t *testing.T, sourceURL string) (*Service, *store.SourceConfigStore, *fakeQdrant, *models.SourceDefinition) {
	t.Helper()
	return setupPipelineWithEmbed(t, sourceURL, defaultEmbedHandler)
}

// defaultEmbedHandler is a well-behaved fake embedding endpoint, shared by
// tests that don't care about the embedding response itself.
func defaultEmbedHandler(w http.ResponseWriter, _ *http.Request) {
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": []map[string]any{{"embedding": []float32{0.1, 0.2, 0.3}}},
	})
}

// setupPipelineWithEmbed is setupPipeline with a caller-supplied embedding
// endpoint, so failure-path tests can make it return errors.
func setupPipelineWithEmbed(t *testing.T, sourceURL string, embedHandler http.HandlerFunc) (*Service, *store.SourceConfigStore, *fakeQdrant, *models.SourceDefinition) {
	t.Helper()

	embedSrv := httptest.NewServer(http.HandlerFunc(embedHandler))
	t.Cleanup(embedSrv.Close)

	qd := newFakeQdrant()
	qdSrv := httptest.NewServer(qd.handler())
	t.Cleanup(qdSrv.Close)

	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = qdSrv.URL
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 8192
	cfg.Chunking.MaxChunkSize = 2000
	cfg.Chunking.Overlap = 200

	st := store.NewSourceConfigStore(filepath.Join(t.TempDir(), "sources.json"))
	src := models.SourceDefinition{
		ID: "test-src", Name: "Fake API", Type: models.SourceBacklog,
		SyncStatus: "idle",
		Config: map[string]string{
			"Provider": "api", "Url": sourceURL, "ItemsPath": "value", "IdField": "id",
		},
	}
	if err := st.Save(src); err != nil {
		t.Fatal(err)
	}

	vectors := rag.NewVectorStore(cfg)
	embedding := rag.NewEmbeddingService(cfg)
	indexer := rag.NewDocumentIndexer(vectors, embedding, rag.NewTextChunker(cfg))
	svc := New(cfg, st, fakeSecrets{}, indexer, syncctl.NewProgressStore(), syncctl.NewControlStore())
	return svc, st, qd, &src
}

func TestSyncEndToEnd(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{
				{"id": 1, "title": "First item", "detail": "alpha"},
				{"id": 2, "title": "Second item", "detail": "beta"},
			},
		})
	}))
	defer apiSrv.Close()

	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	svc.Sync(context.Background(), src.ID)

	saved, err := st.Get(src.ID)
	if err != nil || saved == nil {
		t.Fatal("source missing after sync")
	}
	if saved.SyncStatus != "completed" {
		t.Fatalf("status = %q (error: %v)", saved.SyncStatus, saved.SyncError)
	}
	if saved.LastSyncedAt == nil {
		t.Error("last_synced_at not set")
	}
	if got := qd.count(models.CollectionBacklog); got != 2 {
		t.Errorf("qdrant points = %d, want 2", got)
	}

	// Re-sync must replace, not duplicate.
	svc.Sync(context.Background(), src.ID)
	if got := qd.count(models.CollectionBacklog); got != 2 {
		t.Errorf("after resync points = %d, want 2 (replace semantics)", got)
	}
}

func TestSyncFetchFailureRecorded(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer apiSrv.Close()

	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	svc.Sync(context.Background(), src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "failed" {
		t.Fatalf("status = %q, want failed", saved.SyncStatus)
	}
	if saved.SyncErrorPhase == nil || *saved.SyncErrorPhase != "fetch" {
		t.Errorf("error phase = %v, want fetch", saved.SyncErrorPhase)
	}
	if saved.SyncError == nil || !strings.Contains(*saved.SyncError, "500") {
		t.Errorf("sync error = %v", saved.SyncError)
	}
	if qd.count(models.CollectionBacklog) != 0 {
		t.Error("failed fetch should write nothing")
	}
}

func TestConcurrentSyncDeduplicated(t *testing.T) {
	var fetchCount int32
	release := make(chan struct{})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		<-release // hold the first sync mid-fetch so the second overlaps it
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{{"id": 1, "title": "x"}},
		})
	}))
	defer apiSrv.Close()

	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); svc.Sync(context.Background(), src.ID) }()
	time.Sleep(100 * time.Millisecond) // let the first sync claim the in-flight slot
	go func() { defer wg.Done(); svc.Sync(context.Background(), src.ID) }()
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := atomic.LoadInt32(&fetchCount); got != 1 {
		t.Errorf("fetch ran %d times, want 1 (duplicate sync must be a no-op)", got)
	}
	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "completed" {
		t.Errorf("status = %q (error: %v)", saved.SyncStatus, saved.SyncError)
	}
	if got := qd.count(models.CollectionBacklog); got != 1 {
		t.Errorf("qdrant points = %d, want 1", got)
	}
}

func TestSyncCancelBeforeIndexLeavesIdle(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{{"id": 1, "title": "x"}},
		})
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	// Cancelling before Sync registers is lost (Register resets state), so
	// simulate a cancel arriving right after fetch by pre-cancelling via the
	// control store after Register: easiest deterministic hook is to cancel
	// the context instead.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.Sync(ctx, src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus == "completed" {
		t.Error("cancelled sync must not complete")
	}
}

func TestSyncUnknownSourceIsNoop(t *testing.T) {
	svc, _, _, _ := setupPipeline(t, "http://unused.invalid")
	// Must return quietly (log only) rather than panic on a missing source.
	svc.Sync(context.Background(), "does-not-exist")
}

func TestSyncDisabledSourceSkipsFetch(t *testing.T) {
	var fetchCount int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{}})
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	src.Disabled = true
	if err := st.Save(*src); err != nil {
		t.Fatal(err)
	}

	svc.Sync(context.Background(), src.ID)

	if got := atomic.LoadInt32(&fetchCount); got != 0 {
		t.Errorf("fetch called %d times, want 0 for a disabled source", got)
	}
	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "idle" {
		t.Errorf("status = %q, want idle (unchanged)", saved.SyncStatus)
	}
}

func TestSyncUnknownProviderFailsAtFetchPhase(t *testing.T) {
	svc, st, _, src := setupPipeline(t, "http://unused.invalid")
	src.Config["Provider"] = "sharepoint"
	if err := st.Save(*src); err != nil {
		t.Fatal(err)
	}

	svc.Sync(context.Background(), src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "failed" {
		t.Fatalf("status = %q, want failed", saved.SyncStatus)
	}
	if saved.SyncErrorPhase == nil || *saved.SyncErrorPhase != "fetch" {
		t.Errorf("error phase = %v, want fetch", saved.SyncErrorPhase)
	}
	if saved.SyncError == nil || !strings.Contains(*saved.SyncError, "unknown provider") {
		t.Errorf("sync error = %v", saved.SyncError)
	}
}

func TestSyncEmbedFailureRecordedAsEmbedPhase(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{{"id": 1, "title": "First item"}},
		})
	}))
	defer apiSrv.Close()

	failingEmbed := func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "embedding unavailable", http.StatusServiceUnavailable)
	}

	svc, st, qd, src := setupPipelineWithEmbed(t, apiSrv.URL, failingEmbed)
	svc.Sync(context.Background(), src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "failed" {
		t.Fatalf("status = %q, want failed", saved.SyncStatus)
	}
	if saved.SyncErrorPhase == nil || *saved.SyncErrorPhase != "embed" {
		t.Errorf("error phase = %v, want embed", saved.SyncErrorPhase)
	}
	if qd.count(models.CollectionBacklog) != 0 {
		t.Error("failed embed should write nothing")
	}
}

func TestSyncCancelledBetweenFetchAndIndexLeavesIdle(t *testing.T) {
	const sourceID = "test-src"
	var svc *Service
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Cancel via the control store (not the context) once the fetch is
		// underway — Register has already run by this point, so the cancel
		// flag will be observed at the checkpoint just before indexing.
		svc.Control().RequestCancel(sourceID)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{{"id": 1, "title": "x"}},
		})
	}))
	defer apiSrv.Close()

	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	if src.ID != sourceID {
		t.Fatalf("setupPipeline source id changed to %q — update this test", src.ID)
	}

	svc.Sync(context.Background(), src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "idle" {
		t.Errorf("status = %q, want idle (cancelled)", saved.SyncStatus)
	}
	if saved.SyncError != nil {
		t.Errorf("sync error = %v, want nil after cancellation", saved.SyncError)
	}
	if got := qd.count(models.CollectionBacklog); got != 0 {
		t.Errorf("cancelled sync should not write points, got %d", got)
	}
}

func TestSyncPreprocessingRunsBeforeIndexing(t *testing.T) {
	longDetail := strings.Repeat("word ", 60) // > minPreprocessLength so it's actually summarized
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{
				{"id": 1, "title": "First item", "detail": longDetail},
			},
		})
	}))
	defer apiSrv.Close()

	var preprocessCalls int32
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&preprocessCalls, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "a concise summary"}}},
		})
	}))
	defer chatSrv.Close()

	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	svc.cfg.Preprocessing.Enabled = true
	svc.cfg.Preprocessing.BaseURL = chatSrv.URL

	svc.Sync(context.Background(), src.ID)

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "completed" {
		t.Fatalf("status = %q (error: %v)", saved.SyncStatus, saved.SyncError)
	}
	if atomic.LoadInt32(&preprocessCalls) == 0 {
		t.Error("expected preprocessing to call the chat endpoint for the long document")
	}
	if got := qd.count(models.CollectionBacklog); got != 1 {
		t.Errorf("qdrant points = %d, want 1", got)
	}
}

func TestSyncSelectedRunsAllSourcesAndSkipsUnknownIDs(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []map[string]any{{"id": 1, "title": "x"}},
		})
	}))
	defer apiSrv.Close()

	svc, st, qd, src1 := setupPipeline(t, apiSrv.URL)

	src2 := *src1
	src2.ID = "test-src-2"
	src2.SyncStatus = "idle"
	if err := st.Save(src2); err != nil {
		t.Fatal(err)
	}

	svc.SyncSelected(context.Background(), []string{src1.ID, src2.ID, "does-not-exist"})

	for _, id := range []string{src1.ID, src2.ID} {
		saved, _ := st.Get(id)
		if saved.SyncStatus != "completed" {
			t.Errorf("source %s status = %q, want completed", id, saved.SyncStatus)
		}
	}
	if got := qd.count(models.CollectionBacklog); got != 2 {
		t.Errorf("qdrant points = %d, want 2", got)
	}
}

// TestSyncCancelDuringFetchAbortsImmediately guards against a cancelled
// sync sitting on its concurrency slot until a slow in-flight fetch happens
// to finish on its own: RequestCancel must abort the fetch's HTTP call right
// away (via the source's own cancellable ctx) rather than only taking effect
// at the next checkpoint, which — for a large source — can be minutes later.
func TestSyncCancelDuringFetchAbortsImmediately(t *testing.T) {
	reached := make(chan struct{}, 1)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-r.Context().Done() // hangs until the client aborts the request
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)

	done := make(chan struct{})
	go func() {
		svc.Sync(context.Background(), src.ID)
		close(done)
	}()

	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch never reached the fake API server")
	}

	svc.Control().RequestCancel(src.ID)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Sync did not return promptly after cancel — fetch's ctx was not aborted")
	}

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "idle" {
		t.Errorf("status = %q, want idle", saved.SyncStatus)
	}
}

func TestProgressAndControlAccessors(t *testing.T) {
	svc, _, _, src := setupPipeline(t, "http://unused.invalid")

	if svc.Progress() == nil {
		t.Fatal("Progress() returned nil")
	}
	if svc.Control() == nil {
		t.Fatal("Control() returned nil")
	}

	svc.Progress().Set(src.ID, models.SyncProgress{Phase: "testing"})
	got, ok := svc.Progress().Get(src.ID)
	if !ok || got.Phase != "testing" {
		t.Errorf("progress = %+v, ok=%v, want Phase=testing", got, ok)
	}

	svc.Control().Register(src.ID)
	if err := svc.Control().Checkpoint(context.Background(), src.ID); err != nil {
		t.Errorf("checkpoint on a freshly registered source should pass: %v", err)
	}
}

// TestSyncLiveSourcesNeverFetch: pipeline-run and pull-request sources are
// read live by their tools, so a sync neither calls the provider nor
// touches the source's status.
func TestSyncLiveSourcesNeverFetch(t *testing.T) {
	var fetchCount int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
	}))
	defer apiSrv.Close()

	for _, typ := range []string{models.SourcePipelineRun, models.SourcePullRequest} {
		svc, st, _, src := setupPipeline(t, apiSrv.URL)
		src.Type = typ
		src.Config = map[string]string{
			"Provider": "api", "Platform": "ado", "AdoOrg": apiSrv.URL, "AdoProject": "proj",
			"AdoRepo": "web", "DefinitionId": "12",
		}
		if err := st.Save(*src); err != nil {
			t.Fatal(err)
		}
		svc.Sync(context.Background(), src.ID)
		if got := atomic.LoadInt32(&fetchCount); got != 0 {
			t.Errorf("%s: provider called %d times, want 0", typ, got)
		}
		if saved, _ := st.Get(src.ID); saved.SyncStatus != "idle" || saved.LastSyncedAt != nil {
			t.Errorf("%s: status = %q, last synced %v; want idle, never", typ, saved.SyncStatus, saved.LastSyncedAt)
		}
	}
}

func TestShutdownCancelsRunningSyncAndLeavesIdle(t *testing.T) {
	started := make(chan struct{})
	var once sync.Once
	apiSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-r.Context().Done() // hang until the sync's ctx aborts the fetch
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Sync(context.Background(), src.ID)
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	<-done

	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "idle" {
		t.Errorf("status after shutdown = %q, want idle", saved.SyncStatus)
	}
}

func TestSyncAfterShutdownIsRefused(t *testing.T) {
	var fetchCount int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&fetchCount, 1)
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{}})
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	svc.Sync(context.Background(), src.ID)

	if n := atomic.LoadInt32(&fetchCount); n != 0 {
		t.Errorf("fetches after shutdown = %d, want 0", n)
	}
	saved, _ := st.Get(src.ID)
	if saved.SyncStatus != "idle" {
		t.Errorf("status = %q, want idle", saved.SyncStatus)
	}
}

func TestSyncSelectedShowsQueuedThenClearsForSkippedSource(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{}})
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	src.Disabled = true
	if err := st.Save(*src); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var phases []string
	svc.Progress().OnChange(func(id string) {
		p, ok := svc.Progress().Get(id)
		mu.Lock()
		defer mu.Unlock()
		if ok {
			phases = append(phases, p.Phase)
		} else {
			phases = append(phases, "cleared")
		}
	})

	svc.SyncSelected(context.Background(), []string{src.ID})

	mu.Lock()
	defer mu.Unlock()
	if len(phases) != 2 || phases[0] != PhaseQueued || phases[1] != "cleared" {
		t.Errorf("progress changes = %v, want [queued cleared] for a skipped (disabled) source", phases)
	}
	if _, ok := svc.Progress().Get(src.ID); ok {
		t.Error("a skipped source keeps a progress entry; the Sources page would show it queued forever")
	}
}

func TestSyncReplacesQueuedWithFetchingBeforeStatus(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{}})
	}))
	defer apiSrv.Close()

	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	var mu sync.Mutex
	var phaseAtSyncing string
	st.OnChange(func(id string) {
		// Runs under the store's lock: read progress only.
		p, _ := svc.Progress().Get(id)
		mu.Lock()
		defer mu.Unlock()
		if phaseAtSyncing == "" {
			phaseAtSyncing = p.Phase
		}
	})

	svc.SyncSelected(context.Background(), []string{src.ID})

	mu.Lock()
	defer mu.Unlock()
	if phaseAtSyncing != "fetching" {
		t.Errorf("phase when the status became syncing = %q, want fetching (not the stale queued)", phaseAtSyncing)
	}
}

// A resync embeds only what changed: nothing when nothing did, the edited
// item when one is edited, and drops an item the source no longer has.
func TestSyncIsIncremental(t *testing.T) {
	var mu sync.Mutex
	items := []map[string]any{{"id": 1, "title": "one"}, {"id": 2, "title": "two"}, {"id": 3, "title": "three"}}
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"value": items})
	}))
	defer apiSrv.Close()
	var embeds atomic.Int32
	svc, st, qd, src := setupPipelineWithEmbed(t, apiSrv.URL, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Input != "" && body.Input != "dimension probe" {
			embeds.Add(1)
		}
		defaultEmbedHandler(w, r)
	})
	resync := func() {
		t.Helper()
		svc.Sync(context.Background(), src.ID)
		if saved, _ := st.Get(src.ID); saved.SyncStatus != "completed" {
			t.Fatalf("status = %q (error: %v)", saved.SyncStatus, *saved.SyncError)
		}
	}
	texts := func() []string {
		var out []string
		for _, p := range qd.Payloads(models.CollectionBacklog) {
			out = append(out, p[models.PayloadText].(string))
		}
		sort.Strings(out)
		return out
	}

	resync()
	if embeds.Load() != 3 || qd.count(models.CollectionBacklog) != 3 {
		t.Fatalf("first sync: %d embeds, %d points", embeds.Load(), qd.count(models.CollectionBacklog))
	}
	resync()
	if embeds.Load() != 3 {
		t.Errorf("unchanged resync embedded %d chunks, want 0", embeds.Load()-3)
	}

	mu.Lock()
	items = []map[string]any{{"id": 1, "title": "one"}, {"id": 2, "title": "two edited"}}
	mu.Unlock()
	resync()
	if embeds.Load() != 4 {
		t.Errorf("edit resync embedded %d chunks, want 1", embeds.Load()-3)
	}
	got := strings.Join(texts(), "|")
	if !strings.Contains(got, "two edited") || strings.Contains(got, "three") || qd.count(models.CollectionBacklog) != 2 {
		t.Errorf("indexed = %q", got)
	}
}

// A source deleted while it synced stays deleted, and nothing the sync
// indexed is left behind.
func TestSyncOfDeletedSourceLeavesNothing(t *testing.T) {
	reached, release := make(chan struct{}), make(chan struct{})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(reached)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{{"id": 1, "title": "x"}}})
	}))
	defer apiSrv.Close()
	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	done := make(chan struct{})
	go func() { svc.Sync(context.Background(), src.ID); close(done) }()
	<-reached                                 // the sync is fetching
	if err := st.Delete(src.ID); err != nil { // as the delete handler does, mid-fetch
		t.Fatal(err)
	}
	close(release)
	<-done
	if got, _ := st.Get(src.ID); got != nil {
		t.Errorf("deleted source came back: %+v", got)
	}
	if n := qd.count(models.CollectionBacklog); n != 0 {
		t.Errorf("%d points left for the deleted source", n)
	}
}

// Points of the source in another collection (left by a type change whose
// cleanup failed) are removed by its next sync.
func TestSyncRemovesPointsFromOtherCollections(t *testing.T) {
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{{"id": 1, "title": "x"}}})
	}))
	defer apiSrv.Close()
	svc, st, qd, src := setupPipeline(t, apiSrv.URL)
	qd.Mutate(func(cols map[string]map[string]*ragtest.Point) {
		cols[models.CollectionDocumentation] = map[string]*ragtest.Point{
			"p1": {Vector: []float32{1, 2, 3}, Payload: map[string]any{models.TagKey("source_id"): src.ID}},
			"p2": {Vector: []float32{1, 2, 3}, Payload: map[string]any{models.TagKey("source_id"): "someone-else"}},
		}
	})
	svc.Sync(context.Background(), src.ID)
	if saved, _ := st.Get(src.ID); saved.SyncStatus != "completed" {
		t.Fatalf("status = %q", saved.SyncStatus)
	}
	if n := qd.Count(models.CollectionDocumentation, "", nil); n != 1 {
		t.Errorf("documentation points = %d, want only the other source's", n)
	}
}

// An edit made while the source synced is kept, and the sync, built from
// the settings before it, doesn't count as a completed sync of the source.
func TestSyncKeepsEditMadeMeanwhile(t *testing.T) {
	reached, release := make(chan struct{}), make(chan struct{})
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(reached)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{{"id": 1, "title": "x"}}})
	}))
	defer apiSrv.Close()
	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	done := make(chan struct{})
	go func() { svc.Sync(context.Background(), src.ID); close(done) }()
	<-reached
	edited, _ := st.Get(src.ID)
	edited.Name = "Renamed"
	if err := st.Save(*edited); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	got, _ := st.Get(src.ID)
	if got.Name != "Renamed" || got.SyncStatus != "needs-reindex" {
		t.Errorf("after the sync: name %q, status %q; want the edit kept and needs-reindex", got.Name, got.SyncStatus)
	}
}

// blockingAPI is a fake source API whose fetches hang until release is
// closed (or the request is aborted), counting how many hang at once.
type blockingAPI struct {
	release           chan struct{}
	mu                sync.Mutex
	inFlight, maxSeen int
}

func newBlockingAPI(t *testing.T) (*blockingAPI, *httptest.Server) {
	t.Helper()
	b := &blockingAPI{release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.inFlight++
		b.maxSeen = max(b.maxSeen, b.inFlight)
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			b.inFlight--
			b.mu.Unlock()
		}()
		select {
		case <-b.release:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []map[string]any{{"id": 1, "title": "x"}}})
	}))
	t.Cleanup(srv.Close)
	return b, srv
}

func (b *blockingAPI) waitInFlight(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		got := b.inFlight
		b.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d fetches in flight, want %d", got, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// addSources saves n more copies of src, returning their IDs.
func addSources(t *testing.T, st *store.SourceConfigStore, src *models.SourceDefinition, n int) []string {
	t.Helper()
	var ids []string
	for i := range n {
		c := *src
		c.ID = src.ID + "-" + string(rune('a'+i))
		if err := st.Save(c); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	return ids
}

// A sync already running (a single source's Sync, the sync after saving a
// source) takes one of the service's slots: a batch started meanwhile runs
// at most config.DefaultSyncParallel in total, the rest queued.
func TestSyncCapIsSharedAcrossBatches(t *testing.T) {
	api, apiSrv := newBlockingAPI(t)
	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	ids := addSources(t, st, src, config.DefaultSyncParallel+1)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); svc.Sync(context.Background(), src.ID) }()
	api.waitInFlight(t, 1)
	go func() { defer wg.Done(); svc.SyncSelected(context.Background(), ids) }()
	api.waitInFlight(t, config.DefaultSyncParallel)
	time.Sleep(50 * time.Millisecond) // a fetch over the cap would show up now

	queued := 0
	for _, id := range ids {
		if p, ok := svc.Progress().Get(id); ok && p.Phase == PhaseQueued {
			queued++
		}
	}
	if want := len(ids) + 1 - config.DefaultSyncParallel; queued != want {
		t.Errorf("%d sources queued, want %d", queued, want)
	}
	close(api.release)
	wg.Wait()

	if api.maxSeen != config.DefaultSyncParallel {
		t.Errorf("at most %d syncs ran at once, want %d", api.maxSeen, config.DefaultSyncParallel)
	}
	for _, id := range append(ids, src.ID) {
		if saved, _ := st.Get(id); saved.SyncStatus != "completed" {
			t.Errorf("source %s status = %q, want completed", id, saved.SyncStatus)
		}
	}
}

// A sync waiting for a slot when the service shuts down never starts and
// drops its queued mark.
func TestShutdownDropsQueuedSyncs(t *testing.T) {
	api, apiSrv := newBlockingAPI(t)
	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	ids := addSources(t, st, src, config.DefaultSyncParallel+1)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); svc.SyncSelected(context.Background(), ids) }()
	api.waitInFlight(t, config.DefaultSyncParallel)
	go func() { defer wg.Done(); svc.Sync(context.Background(), src.ID) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if p, ok := svc.Progress().Get(src.ID); ok && p.Phase == PhaseQueued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the extra sync never showed as queued")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for _, id := range append(ids, src.ID) {
		if p, ok := svc.Progress().Get(id); ok {
			t.Errorf("source %s still shows progress %q", id, p.Phase)
		}
		if saved, _ := st.Get(id); saved.SyncStatus == "syncing" || saved.SyncStatus == "completed" {
			t.Errorf("source %s status = %q after shutdown", id, saved.SyncStatus)
		}
	}
}

// Raising the limit while a batch waits starts its queued syncs at once.
func TestSetParallelStartsQueuedSyncs(t *testing.T) {
	api, apiSrv := newBlockingAPI(t)
	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	svc.SetParallel(2)
	ids := addSources(t, st, src, 4)

	done := make(chan struct{})
	go func() { svc.SyncSelected(context.Background(), ids); close(done) }()
	api.waitInFlight(t, 2)
	svc.SetParallel(3)
	api.waitInFlight(t, 3)
	if svc.Parallel() != 3 {
		t.Errorf("Parallel = %d, want 3", svc.Parallel())
	}
	close(api.release)
	<-done
	if api.maxSeen != 3 {
		t.Errorf("at most %d ran at once, want 3", api.maxSeen)
	}

	svc.SetParallel(99)
	if svc.Parallel() != config.MaxSyncParallel {
		t.Errorf("Parallel after 99 = %d, want %d", svc.Parallel(), config.MaxSyncParallel)
	}
}

// Sync All leaves a source that is already syncing to its running sync:
// it is fetched once, not twice, and takes one slot.
func TestSyncSelectedSkipsASourceAlreadySyncing(t *testing.T) {
	api, apiSrv := newBlockingAPI(t)
	svc, st, _, src := setupPipeline(t, apiSrv.URL)
	ids := addSources(t, st, src, 1)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); svc.Sync(context.Background(), src.ID) }()
	api.waitInFlight(t, 1)
	go func() { defer wg.Done(); svc.SyncSelected(context.Background(), append([]string{src.ID}, ids...)) }()
	api.waitInFlight(t, 2)
	time.Sleep(50 * time.Millisecond) // a second fetch of src would show up now
	close(api.release)
	wg.Wait()

	if api.maxSeen != 2 {
		t.Errorf("%d fetches ran at once, want 2 (src once, the other once)", api.maxSeen)
	}
	for _, id := range append(ids, src.ID) {
		if saved, _ := st.Get(id); saved.SyncStatus != "completed" {
			t.Errorf("source %s status = %q, want completed", id, saved.SyncStatus)
		}
	}
}
