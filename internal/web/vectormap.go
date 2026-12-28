package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"net/http"
	"runtime"
	"sync"

	"github.com/MichalOndrejka/conduit/internal/memory"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/sources"
)

// The vector map's two views: Linear (PCA, instant) and Clusters (UMAP,
// seconds, computed in the background).
const (
	mapLinear   = "pca"
	mapClusters = "umap"
)

// Vectors sampled at random for a map: per synced source, or of the
// experience collection.
const (
	mapSamplesPerSource = 200
	mapExperienceSample = 500
)

type mapPoint struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Source string  `json:"source"`
	Title  string  `json:"title"`
}

// mapSample is the random sample a map is drawn from, kept while the data
// it came from is unchanged (version), so both views and every reload show
// the same points.
type mapSample struct {
	version string
	points  []mapPoint // without coordinates
	vectors [][]float32

	linearOnce sync.Once
	linear     [][2]float64
}

// clustersJob computes a sample's Clusters view in the background.
type clustersJob struct {
	sample   *mapSample
	cancel   context.CancelFunc
	progress rag.UMAPProgress // while it computes
	done     chan struct{}    // closed when coords or err is set
	coords   [][2]float64
	err      error
}

// vectorMaps holds, per map kind (sources or experience), the current
// sample and its Clusters job. A job outlives the request that started it:
// the page asks again until it is done, and a later visit finds it done.
type vectorMaps struct {
	mu      sync.Mutex
	samples map[string]*mapSample
	jobs    map[string]*clustersJob
	// slot lets one Clusters job compute at a time, so maps can't take
	// every core from syncs and searches.
	slot    chan struct{}
	workers int
}

func newVectorMaps() *vectorMaps {
	return &vectorMaps{
		samples: map[string]*mapSample{},
		jobs:    map[string]*clustersJob{},
		slot:    make(chan struct{}, 1),
		workers: max(1, runtime.NumCPU()/2),
	}
}

// handleMapData serves a map's points: ?kind=experience for the experience
// collection, else every synced source; ?method=umap for the Clusters view,
// else Linear. Until its background job is done, Clusters answers
// {"status":"computing"} with how far it is, and the page asks again:
// "found" points have their neighbours, and "coords" has every point's
// position so far, in the order of Linear's points, once they move.
// "sample" identifies the sample, so the page can tell when it changed.
func (s *Server) handleMapData(w http.ResponseWriter, r *http.Request) {
	if qdrant := s.health.Qdrant(); qdrant.Status != "ready" {
		msg := "unreachable"
		if qdrant.Message != "" {
			msg = qdrant.Message
		}
		writeJSON(w, map[string]any{"points": []mapPoint{}, "qdrant_error": msg})
		return
	}
	kind := "sources"
	if r.URL.Query().Get("kind") == "experience" {
		kind = "experience"
	}
	method := mapLinear
	if r.URL.Query().Get("method") == mapClusters {
		method = mapClusters
	}

	sample, err := s.mapSampleFor(r.Context(), kind)
	if err != nil {
		httpError(w, err)
		return
	}
	if method == mapLinear {
		sample.linearOnce.Do(func() { sample.linear = rag.PCA2D(sample.vectors) })
		writeJSON(w, map[string]any{"points": placed(sample.points, sample.linear), "method": mapLinear, "sample": sample.version})
		return
	}

	job := s.maps.clustersJob(kind, sample)
	select {
	case <-job.done:
	default:
		writeJSON(w, map[string]any{
			"status": "computing", "method": mapClusters, "sample": sample.version,
			"found": job.progress.Found(), "coords": rounded(job.progress.Coords()),
		})
		return
	}
	if job.err != nil {
		s.maps.forget(kind, job) // the next visit tries again
		writeJSON(w, map[string]any{"error": job.err.Error(), "method": mapClusters})
		return
	}
	writeJSON(w, map[string]any{"points": placed(sample.points, job.coords), "method": mapClusters, "sample": sample.version})
}

// rounded is coords to three decimals, plenty for a frame of the animation
// and a third of the bytes.
func rounded(coords [][2]float64) [][2]float64 {
	out := make([][2]float64, len(coords))
	for i, c := range coords {
		out[i] = [2]float64{math.Round(c[0]*1000) / 1000, math.Round(c[1]*1000) / 1000}
	}
	return out
}

// placed is points at coords.
func placed(points []mapPoint, coords [][2]float64) []mapPoint {
	out := make([]mapPoint, len(points))
	for i, p := range points {
		p.X, p.Y = coords[i][0], coords[i][1]
		out[i] = p
	}
	return out
}

// mapSampleFor returns kind's current sample, taking a new one when the
// data changed since the last. When the version can't be read, the sample
// is fresh and kept for nobody.
func (s *Server) mapSampleFor(ctx context.Context, kind string) (*mapSample, error) {
	version, err := s.mapVersion(ctx, kind)
	if err == nil {
		s.maps.mu.Lock()
		cached := s.maps.samples[kind]
		s.maps.mu.Unlock()
		if cached != nil && cached.version == version {
			return cached, nil
		}
	} else {
		log.Printf("warning: vector map: reading the %s version: %v", kind, err)
	}
	sample, sampleErr := s.takeMapSample(ctx, kind)
	if sampleErr != nil {
		return nil, sampleErr
	}
	if err == nil {
		sample.version = version
		s.maps.mu.Lock()
		s.maps.samples[kind] = sample
		s.maps.mu.Unlock()
	}
	return sample, nil
}

// mapVersion identifies the data kind's map is drawn from: for sources,
// each synced source and when it last synced; for experience, how many
// entries there are and the newest. It changes whenever a sync, an edit, a
// deletion or a new experience changes what the map would sample.
func (s *Server) mapVersion(ctx context.Context, kind string) (string, error) {
	h := sha256.New()
	if kind == "experience" {
		n, err := s.vectors.CountExact(ctx, memory.Collection, nil)
		if err != nil {
			return "", err
		}
		newest, _, err := s.memory.Recent(ctx, 1)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d", n)
		if len(newest) > 0 {
			fmt.Fprintf(h, "|%s", newest[0].ID)
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	srcs, err := s.sources.ListAll()
	if err != nil {
		return "", err
	}
	for i := range srcs {
		src := &srcs[i]
		if !mapped(src) {
			continue
		}
		synced := ""
		if src.LastSyncedAt != nil {
			synced = src.LastSyncedAt.UTC().String()
		}
		fmt.Fprintf(h, "%s|%s|%s|%s\n", src.ID, src.Name, src.Type, synced)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// mapped reports whether src's vectors go on the sources map.
func mapped(src *models.SourceDefinition) bool {
	return src.SyncStatus == "completed" && !models.IsLiveType(src.Type)
}

// takeMapSample samples kind's vectors at random.
func (s *Server) takeMapSample(ctx context.Context, kind string) (*mapSample, error) {
	sample := &mapSample{}
	add := func(p rag.ScrolledPoint, source, title string) {
		if vec := decodeVector(p.Vector); vec != nil {
			sample.vectors = append(sample.vectors, vec)
			sample.points = append(sample.points, mapPoint{Source: source, Title: title})
		}
	}
	if kind == "experience" {
		points, err := s.sampleVectors(ctx, memory.Collection, nil, mapExperienceSample)
		if err != nil {
			return nil, err
		}
		for _, p := range points {
			situation, _ := p.Payload[models.PayloadText].(string)
			add(p, "Experience", firstLine(situation, 80))
		}
		return sample, nil
	}
	srcs, err := s.sources.ListAll()
	if err != nil {
		return nil, err
	}
	for i := range srcs {
		src := &srcs[i]
		if !mapped(src) {
			continue
		}
		filter := &rag.Filter{Must: []rag.FieldCondition{{
			Key: models.TagKey("source_id"), Match: rag.Match{Value: src.ID},
		}}}
		points, err := s.sampleVectors(ctx, sources.CollectionFor(src), filter, mapSamplesPerSource)
		if err != nil {
			continue // one unreadable source leaves the others on the map
		}
		for _, p := range points {
			title, _ := p.Payload[models.PropKey("title")].(string)
			if title == "" {
				if text, ok := p.Payload[models.PayloadText].(string); ok {
					title = firstLine(text, 80)
				}
			}
			add(p, src.Name, title)
		}
	}
	return sample, nil
}

// sampleVectors is up to limit random points of collection with their
// vectors. A Qdrant older than 1.11 can't sample: it gets the first page.
func (s *Server) sampleVectors(ctx context.Context, collection string, filter *rag.Filter, limit int) ([]rag.ScrolledPoint, error) {
	points, err := s.vectors.Sample(ctx, collection, filter, limit)
	if err == nil {
		return points, nil
	}
	points, _, scrollErr := s.vectors.Scroll(ctx, collection, filter, limit, nil, true)
	if scrollErr != nil {
		return nil, err
	}
	return points, nil
}

// clustersJob returns the Clusters job for sample, starting it if none
// runs for it; a job for an older sample is cancelled.
func (m *vectorMaps) clustersJob(kind string, sample *mapSample) *clustersJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	if job := m.jobs[kind]; job != nil {
		if job.sample == sample {
			return job
		}
		job.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &clustersJob{sample: sample, cancel: cancel, done: make(chan struct{})}
	m.jobs[kind] = job
	go m.run(ctx, job)
	return job
}

func (m *vectorMaps) run(ctx context.Context, job *clustersJob) {
	defer close(job.done)
	defer job.cancel()
	select {
	case m.slot <- struct{}{}:
		defer func() { <-m.slot }()
	case <-ctx.Done():
		job.err = ctx.Err()
		return
	}
	job.coords, job.err = rag.UMAP2D(ctx, job.sample.vectors, m.workers, &job.progress)
}

// forget drops kind's job if it is still job.
func (m *vectorMaps) forget(kind string, job *clustersJob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.jobs[kind] == job {
		delete(m.jobs, kind)
	}
}
