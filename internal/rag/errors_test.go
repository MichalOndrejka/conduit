package rag

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestTruncateCapsWithAnEllipsis(t *testing.T) {
	if got := Truncate("abcdef", 3); got != "abc…" {
		t.Errorf("Truncate = %q", got)
	}
	if got := Truncate("ažb", 2); got != "a…" { // "ž" is two bytes: never cut in half
		t.Errorf("Truncate = %q", got)
	}
	if got := Truncate("abc", 3); got != "abc" {
		t.Errorf("Truncate at the limit = %q", got)
	}
}

func TestPointReadsTreatAMissingCollectionAsEmptyAndReportOtherFailures(t *testing.T) {
	status := http.StatusNotFound
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", status) })
	ctx := context.Background()
	reads := map[string]func() (int, error){
		"Search": func() (int, error) {
			p, err := store.Search(ctx, "c", []float32{1}, 5, 0, nil, nil)
			return len(p), err
		},
		"Retrieve": func() (int, error) {
			p, err := store.Retrieve(ctx, "c", []string{"a"})
			return len(p), err
		},
		"RetrieveWithVectors": func() (int, error) {
			p, err := store.RetrieveWithVectors(ctx, "c", []string{"a"})
			return len(p), err
		},
		"Scroll": func() (int, error) {
			p, next, err := store.Scroll(ctx, "c", nil, 5, nil, true)
			if next != nil {
				t.Errorf("Scroll next = %s", next)
			}
			return len(p), err
		},
	}
	for name, read := range reads {
		if n, err := read(); n != 0 || err != nil {
			t.Errorf("%s on a missing collection: %d points, err %v", name, n, err)
		}
	}
	status = http.StatusInternalServerError
	for name, read := range reads {
		if _, err := read(); err == nil || errors.Is(err, ErrCollectionNotFound) {
			t.Errorf("%s on a server error: err = %v", name, err)
		}
	}
}

func TestRetrieveWithVectorsAsksForVectors(t *testing.T) {
	var got map[string]any
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{
			map[string]any{"id": "p", "payload": map[string]any{"a": "b"}, "vector": []float32{1, 2}},
		}})
	})
	pts, err := store.RetrieveWithVectors(context.Background(), "c", []string{"p"})
	if err != nil || len(pts) != 1 || string(pts[0].Vector) != "[1,2]" {
		t.Fatalf("points %+v, err %v", pts, err)
	}
	if got["with_vector"] != true || got["with_payload"] != true {
		t.Errorf("request = %v", got)
	}
}

func TestSearchSendsOffsetOnlyPastTheFirstPage(t *testing.T) {
	var got map[string]any
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": []any{}}})
	})
	ctx := context.Background()
	if _, err := store.Search(ctx, "c", []float32{1}, 6, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["offset"]; ok {
		t.Errorf("offset sent on the first page: %v", got)
	}
	if _, err := store.Search(ctx, "c", []float32{1}, 6, 5, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got["offset"] != float64(5) {
		t.Errorf("offset = %v", got["offset"])
	}
}

func TestSearchServiceReportsEmbeddingAndStoreFailures(t *testing.T) {
	embedStatus := http.StatusInternalServerError
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if embedStatus != http.StatusOK {
			http.Error(w, "no", embedStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"embedding": []float32{1}}}})
	}))
	defer embedSrv.Close()
	qdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer qdSrv.Close()
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = qdSrv.URL
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 100
	svc := NewSearchService(NewVectorStore(cfg), NewEmbeddingService(cfg), nil)

	if _, _, err := svc.Search(context.Background(), "c", "q", -3, nil); err == nil || !strings.Contains(err.Error(), "embedding API") {
		t.Errorf("embedding failure: err = %v", err)
	}
	embedStatus = http.StatusOK
	if _, _, err := svc.Search(context.Background(), "c", "q", 1, nil); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("store failure: err = %v", err)
	}
}

func TestSearchPagesReportHasMoreAndDropTheExtraProbe(t *testing.T) {
	var gotLimit float64
	var gotOffset any
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotLimit, gotOffset = body["limit"].(float64), body["offset"]
		pts := []any{}
		for i := 0; i < pageSize+1; i++ {
			pts = append(pts, map[string]any{"id": i, "score": 1.0, "payload": map[string]any{"text": "t"}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": pts}})
	})
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"embedding": []float32{1}}}})
	}))
	defer embedSrv.Close()
	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 100
	svc := NewSearchService(store, NewEmbeddingService(cfg), nil)

	results, hasMore, err := svc.Search(context.Background(), "c", "q", 3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != pageSize || !hasMore || gotLimit != pageSize+1 || gotOffset != float64(2*pageSize) {
		t.Errorf("%d results, hasMore %v, limit %v, offset %v", len(results), hasMore, gotLimit, gotOffset)
	}
}

func TestGetChunkReportsStoreFailuresAndNegativeIndexes(t *testing.T) {
	var calls int
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": []any{}})
			return
		}
		http.Error(w, "down", http.StatusInternalServerError)
	})
	svc := NewSearchService(store, nil, nil)
	ctx := context.Background()
	if _, found, err := svc.GetChunk(ctx, "c", "d", -1); found || err != nil || calls != 0 {
		t.Errorf("negative index: found %v, err %v, calls %d", found, err, calls)
	}
	// Chunk 0 not found by its chunk ID: the plain-ID fallback fails.
	if _, _, err := svc.GetChunk(ctx, "c", "d", 0); err == nil {
		t.Error("want the fallback lookup's failure")
	}
	// The first lookup itself fails.
	if _, _, err := svc.GetChunk(ctx, "c", "d", 2); err == nil {
		t.Error("want the lookup failure")
	}
}

func TestStoreCallsFailOnUnreachableOrBrokenServers(t *testing.T) {
	ctx := context.Background()
	cases := map[string]string{}

	closed := httptest.NewServer(http.NotFoundHandler())
	cases["connection refused"] = closed.URL
	closed.Close()

	cases["bad url"] = "http://bad host"

	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("x"))
	}))
	defer short.Close()
	cases["truncated body"] = short.URL

	garbage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) }))
	defer garbage.Close()
	cases["garbage body"] = garbage.URL

	for name, url := range cases {
		cfg := &config.AppConfig{}
		cfg.Qdrant.URL = url
		store := NewVectorStore(cfg)
		if _, err := store.ListCollections(ctx); err == nil {
			t.Errorf("%s: ListCollections succeeded", name)
		}
		if store.CollectionExists(ctx, "c") {
			t.Errorf("%s: CollectionExists = true", name)
		}
		if err := store.HealthCheck(ctx); err == nil {
			t.Errorf("%s: HealthCheck succeeded", name)
		}
		if n := store.PointsCount(ctx, "c"); n != 0 {
			t.Errorf("%s: PointsCount = %d", name, n)
		}
		if _, err := store.CountExact(ctx, "c", nil); err == nil {
			t.Errorf("%s: CountExact succeeded", name)
		}
		if n := store.Count(ctx, "c", nil); n != 0 {
			t.Errorf("%s: Count = %d", name, n)
		}
		if _, err := store.VectorSize(ctx, "c"); err == nil {
			t.Errorf("%s: VectorSize succeeded", name)
		}
	}
}

func TestDoRejectsAnUnserializableBody(t *testing.T) {
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) { t.Error("must not send") })
	err := store.SetPayload(context.Background(), "c", map[string]any{"bad": make(chan int)}, nil)
	if err == nil {
		t.Error("want a marshal error")
	}
}

func TestCreateCollectionToleratesALostRaceButNotOtherFailures(t *testing.T) {
	var body string
	var status int
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	ctx := context.Background()
	status, body = http.StatusConflict, `{"status":{"error":"Wrong input: Collection already exists!"}}`
	if err := store.CreateCollection(ctx, "c_race", 3); err != nil {
		t.Errorf("lost race: %v", err)
	}
	status, body = http.StatusInternalServerError, "disk full"
	if err := store.CreateCollection(ctx, "c_race", 3); err == nil {
		t.Error("want the server error")
	}
}

func TestEnsureCollectionsCreatesOnlyMissingOnesAndReportsFailures(t *testing.T) {
	var mu sync.Mutex
	var created []string
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"collections": []any{map[string]any{"name": "have"}}}})
		case strings.HasSuffix(r.URL.Path, "/fails"):
			http.Error(w, "no", http.StatusInternalServerError)
		default:
			created = append(created, strings.TrimPrefix(r.URL.Path, "/collections/"))
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		}
	})
	err := store.EnsureCollections(context.Background(), []string{"have", "new", "fails"}, 3)
	if err == nil || !strings.Contains(err.Error(), "fails") {
		t.Errorf("err = %v", err)
	}
	if len(created) != 1 || created[0] != "new" {
		t.Errorf("created = %v, want only new", created)
	}
	down := funcStore(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	if err := down.EnsureCollections(context.Background(), []string{"a"}, 3); err == nil {
		t.Error("want the listing failure")
	}
}

func TestPurgeSourceClearsEveryCollectionButKeepAndExperience(t *testing.T) {
	var mu sync.Mutex
	deleted := map[string]string{}
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Filter Filter `json:"filter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		coll := strings.Split(r.URL.Path, "/")[2]
		deleted[coll], _ = body.Filter.Must[0].Match.Value.(string)
		mu.Unlock()
		if coll == models.CollectionCommits {
			http.Error(w, "gone", http.StatusNotFound) // missing collections are fine
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
	})
	d := &DocumentIndexer{store: store}
	if err := d.PurgeSource(context.Background(), "src-1", models.CollectionBacklog); err != nil {
		t.Fatal(err)
	}
	if _, ok := deleted[models.CollectionBacklog]; ok {
		t.Error("the kept collection was purged")
	}
	if _, ok := deleted[models.CollectionExperience]; ok {
		t.Error("the experience collection was purged")
	}
	if len(deleted) != len(models.AllCollections)-2 {
		t.Errorf("purged %v", deleted)
	}
	for c, id := range deleted {
		if id != "src-1" {
			t.Errorf("%s purged source %q", c, id)
		}
	}

	failing := funcStore(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", 500) })
	err := (&DocumentIndexer{store: failing}).PurgeSource(context.Background(), "src-1", "")
	if err == nil || !strings.Contains(err.Error(), "removing the source's points") {
		t.Errorf("err = %v", err)
	}
}

func TestDeleteIDsBatchesAndStopsOnFailure(t *testing.T) {
	var sizes []int
	fail := false
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Points []string `json:"points"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sizes = append(sizes, len(body.Points))
		if fail {
			http.Error(w, "x", 500)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
	})
	d := &DocumentIndexer{store: store}
	ids := make([]string, 1100)
	if err := d.deleteIDs(context.Background(), "c", ids); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 3 || sizes[0] != 500 || sizes[1] != 500 || sizes[2] != 100 {
		t.Errorf("batches = %v", sizes)
	}
	sizes, fail = nil, true
	if err := d.deleteIDs(context.Background(), "c", ids); err == nil || len(sizes) != 1 {
		t.Errorf("err %v after %v", err, sizes)
	}
	sizes = nil
	if err := d.deleteIDs(context.Background(), "c", nil); err != nil || len(sizes) != 0 {
		t.Errorf("no ids: err %v, calls %v", err, sizes)
	}
}

func TestPreprocessorFingerprintChangesWithItsSettings(t *testing.T) {
	mk := func(model, prompt string) string {
		cfg := &config.AppConfig{}
		cfg.Preprocessing.Model = model
		cfg.Preprocessing.SystemPrompt = prompt
		cfg.Chunking.MaxChunkSize = 2000
		cfg.Chunking.Overlap = 200
		return NewDocumentPreprocessor(cfg).Fingerprint()
	}
	base := mk("m1", "")
	if base != mk("m1", "  ") {
		t.Error("a blank prompt must mean the default prompt")
	}
	if base == mk("m2", "") || base == mk("m1", "summarize differently") {
		t.Error("fingerprint ignores the model or prompt")
	}
}
