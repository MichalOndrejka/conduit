package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
)

type mapResponse struct {
	Points      []mapPoint   `json:"points"`
	Method      string       `json:"method"`
	Status      string       `json:"status"`
	Sample      string       `json:"sample"`
	Found       int          `json:"found"`
	Coords      [][2]float64 `json:"coords"`
	Error       string       `json:"error"`
	QdrantError string       `json:"qdrant_error"`
}

func getMap(t *testing.T, h *harness, query string) mapResponse {
	t.Helper()
	var out mapResponse
	if err := json.Unmarshal([]byte(bodyString(t, h.get("/api/map-data?"+query))), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// clustersWhenDone asks for the Clusters view until it is computed, as the
// page does.
func clustersWhenDone(t *testing.T, h *harness, query string) mapResponse {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := getMap(t, h, query+"&method=umap")
		if got.Status != "computing" {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatal("the Clusters view never finished")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// mapSource saves a synced backlog source and n points of it for Qdrant's
// random sample, in three groups.
func mapSource(t *testing.T, h *harness, synced time.Time, n int) {
	t.Helper()
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Backlog", Type: "backlog", SyncStatus: "completed", LastSyncedAt: &synced})
	var points []map[string]any
	for i := range n {
		vec := make([]float32, 8)
		vec[i%3] = 1
		vec[3+i%5] = 0.1
		points = append(points, map[string]any{"id": fmt.Sprintf("p%02d", i), "vector": vec, "payload": map[string]any{"text": fmt.Sprintf("item %02d", i)}})
	}
	h.qd.mu.Lock()
	h.qd.query[models.CollectionBacklog] = points
	h.qd.mu.Unlock()
}

func titles(points []mapPoint) []string {
	var out []string
	for _, p := range points {
		out = append(out, p.Title)
	}
	slices.Sort(out)
	return out
}

// Clusters is computed in the background: the page is told it's computing,
// then gets the same points as Linear, from one sample.
func TestMapClustersViewIsComputedInTheBackground(t *testing.T) {
	h := newHarness(t)
	mapSource(t, h, time.Now(), 30)

	linear := getMap(t, h, "")
	if linear.Method != "pca" || len(linear.Points) != 30 {
		t.Fatalf("linear: method %q, %d points", linear.Method, len(linear.Points))
	}
	clusters := clustersWhenDone(t, h, "")
	if clusters.Method != "umap" || clusters.Error != "" {
		t.Fatalf("clusters: method %q, error %q", clusters.Method, clusters.Error)
	}
	if !slices.Equal(titles(linear.Points), titles(clusters.Points)) {
		t.Error("the two views show different points")
	}
	if again := getMap(t, h, "method=umap"); again.Status == "computing" || len(again.Points) != 30 {
		t.Errorf("a second visit: status %q, %d points; want the finished view at once", again.Status, len(again.Points))
	}
	h.qd.mu.Lock()
	calls := h.qd.queryCalls
	h.qd.mu.Unlock()
	if calls != 1 {
		t.Errorf("Qdrant sampled %d times, want once for both views and every visit", calls)
	}
}

// While Clusters computes, the page gets how far it is, for the same sample
// as Linear.
func TestMapReportsClustersProgress(t *testing.T) {
	h := newHarness(t)
	mapSource(t, h, time.Now(), 12)
	linear := getMap(t, h, "")

	h.server.maps.mu.Lock()
	sample := h.server.maps.samples["sources"]
	job := &clustersJob{sample: sample, cancel: func() {}, done: make(chan struct{})}
	h.server.maps.jobs["sources"] = job
	h.server.maps.mu.Unlock()

	got := getMap(t, h, "method=umap")
	if got.Status != "computing" || got.Found != 0 || len(got.Coords) != 0 {
		t.Errorf("before the start: status %q, found %d, %d coords", got.Status, got.Found, len(got.Coords))
	}
	if _, err := rag.UMAP2D(context.Background(), sample.vectors, 1, &job.progress); err != nil {
		t.Fatal(err)
	}
	got = getMap(t, h, "method=umap")
	if got.Status != "computing" || got.Found != 12 || len(got.Coords) != 12 {
		t.Errorf("under way: status %q, found %d, %d coords; want 12 of each", got.Status, got.Found, len(got.Coords))
	}
	if got.Sample == "" || got.Sample != linear.Sample {
		t.Errorf("sample %q, want Linear's %q", got.Sample, linear.Sample)
	}
}

// A sync changes what the map samples: the next visit draws a new sample
// and computes Clusters again.
func TestMapResamplesAfterASync(t *testing.T) {
	h := newHarness(t)
	first := time.Now().Add(-time.Hour)
	mapSource(t, h, first, 12)
	clustersWhenDone(t, h, "")

	mapSource(t, h, time.Now(), 20) // re-synced, with more points
	if got := getMap(t, h, ""); len(got.Points) != 20 {
		t.Errorf("after the sync: %d points, want 20", len(got.Points))
	}
	if got := clustersWhenDone(t, h, ""); len(got.Points) != 20 {
		t.Errorf("clusters after the sync: %d points, want 20", len(got.Points))
	}
}

// A Qdrant older than 1.11 can't sample at random: the map takes the
// first page instead.
func TestMapFallsBackToScrollWithoutRandomSampling(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Backlog", Type: "backlog", SyncStatus: "completed"})
	h.qd.mu.Lock()
	h.qd.failQuery = true
	h.qd.scroll[models.CollectionBacklog] = []map[string]any{
		{"id": "p1", "vector": []float32{1, 0, 0}, "payload": map[string]any{"text": "first"}},
		{"id": "p2", "vector": []float32{0, 1, 0}, "payload": map[string]any{"text": "second"}},
	}
	h.qd.mu.Unlock()
	if got := getMap(t, h, ""); len(got.Points) != 2 {
		t.Errorf("%d points, want the 2 scrolled", len(got.Points))
	}
}

// A Clusters job that failed is reported once, then started again.
func TestMapReportsAFailedClustersJobAndRetries(t *testing.T) {
	h := newHarness(t)
	mapSource(t, h, time.Now(), 10)
	getMap(t, h, "") // takes the sample

	h.server.maps.mu.Lock()
	sample := h.server.maps.samples["sources"]
	done := make(chan struct{})
	close(done)
	h.server.maps.jobs["sources"] = &clustersJob{sample: sample, cancel: func() {}, done: done, err: errors.New("out of memory")}
	h.server.maps.mu.Unlock()

	if got := getMap(t, h, "method=umap"); got.Error != "out of memory" {
		t.Errorf("error = %q, want the job's", got.Error)
	}
	if got := clustersWhenDone(t, h, ""); got.Error != "" || len(got.Points) != 10 {
		t.Errorf("retry: error %q, %d points", got.Error, len(got.Points))
	}
}

// A job superseded by a newer sample stops and frees the slot.
func TestMapCancelsAClustersJobForAnOldSample(t *testing.T) {
	m := newVectorMaps()
	m.slot <- struct{}{} // another job computes: this one waits
	old := m.clustersJob("sources", &mapSample{})
	newer := m.clustersJob("sources", &mapSample{})
	select {
	case <-old.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the old job didn't stop")
	}
	if !errors.Is(old.err, context.Canceled) {
		t.Errorf("old job err = %v, want cancelled", old.err)
	}
	<-m.slot
	select {
	case <-newer.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the newer job never ran")
	}
	if newer.err != nil {
		t.Errorf("newer job: %v", newer.err)
	}
}

// The experience map is versioned by its entries: a new one resamples.
func TestMapExperienceResamplesOnANewEntry(t *testing.T) {
	h := newHarness(t)
	entry := func(id string) map[string]any {
		return map[string]any{"id": id, "vector": []float32{1, 0, 0}, "payload": map[string]any{"text": "situation " + id}}
	}
	h.qd.mu.Lock()
	h.qd.query[models.CollectionExperience] = []map[string]any{entry("e1")}
	h.qd.scroll[models.CollectionExperience] = []map[string]any{entry("e1")}
	h.qd.count[models.CollectionExperience] = 1
	h.qd.mu.Unlock()
	if got := getMap(t, h, "kind=experience"); len(got.Points) != 1 {
		t.Fatalf("%d points, want 1", len(got.Points))
	}

	h.qd.mu.Lock()
	h.qd.query[models.CollectionExperience] = []map[string]any{entry("e1"), entry("e2")}
	h.qd.scroll[models.CollectionExperience] = []map[string]any{entry("e2"), entry("e1")}
	h.qd.count[models.CollectionExperience] = 2
	h.qd.mu.Unlock()
	if got := getMap(t, h, "kind=experience"); len(got.Points) != 2 {
		t.Errorf("after a new entry: %d points, want 2", len(got.Points))
	}
}
