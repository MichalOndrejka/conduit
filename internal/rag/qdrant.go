// Qdrant REST client — Go port of app/rag/vector_store.py.
//
// Deliberately uses Qdrant's HTTP API (same port 6333 / HTTPS 443 the Python
// qdrant-client targets) instead of the official gRPC client, so the existing
// container deployment (QDRANT_URL/QDRANT_API_KEY) works unchanged.
// Only the handful of operations Conduit needs are implemented.
package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

// VectorStore reads its connection details from *config.AppConfig on every
// call, so Qdrant URL/API-key/dimensions changes made via the Settings page
// take effect on the next request without requiring a restart.
type VectorStore struct {
	cfg        *config.AppConfig
	httpClient *http.Client
	maxUpsert  int // maxUpsertBytes; lower in tests
}

// ErrCollectionNotFound wraps a 404 from Qdrant — the collection hasn't been
// created yet, meaning nothing has been synced/embedded for it. Callers
// querying for results treat this as "no data" rather than a failure.
var ErrCollectionNotFound = errors.New("qdrant collection not found")

func NewVectorStore(cfg *config.AppConfig) *VectorStore {
	return &VectorStore{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		maxUpsert:  maxUpsertBytes,
	}
}

// ── Wire types ──────────────────────────────────────────────────────────────

// Filter is a minimal Qdrant filter: {"must": [...], "must_not": [...]}.
// must_not excludes a record if it matches ANY of the listed conditions —
// used to OR together multiple disabled source_id exclusions.
type Filter struct {
	Must    []FieldCondition `json:"must,omitempty"`
	MustNot []FieldCondition `json:"must_not,omitempty"`
}

// FieldCondition is one Qdrant field condition: a Match (exact value, or any
// of several values) or a numeric Range — exactly one of the two is set.
type FieldCondition struct {
	Key   string `json:"key"`
	Match Match  `json:"match,omitzero"`
	Range *Range `json:"range,omitempty"`
}

type Match struct {
	Value any      `json:"value,omitempty"`
	Any   []string `json:"any,omitempty"`
}

// Range bounds a numeric payload field (inclusive); nil bounds are open.
type Range struct {
	Gte *float64 `json:"gte,omitempty"`
	Lte *float64 `json:"lte,omitempty"`
}

// TagFilter mirrors _build_filter in app/rag/vector_store.py.
func TagFilter(tags map[string]string) *Filter {
	if len(tags) == 0 {
		return nil
	}
	f := &Filter{}
	for k, v := range tags {
		f.Must = append(f.Must, FieldCondition{Key: models.TagKey(k), Match: Match{Value: v}})
	}
	return f
}

type Point struct {
	ID      string         `json:"id"`
	Vector  []float32      `json:"vector,omitempty"`
	Payload map[string]any `json:"payload,omitempty"`
}

// ScoredPoint is a search hit; ScrolledPoint a scroll record.
type ScoredPoint struct {
	ID      json.RawMessage `json:"id"`
	Score   float64         `json:"score"`
	Payload map[string]any  `json:"payload"`
}

type ScrolledPoint struct {
	ID      json.RawMessage `json:"id"`
	Payload map[string]any  `json:"payload"`
	Vector  json.RawMessage `json:"vector"`
}

// IDString renders a Qdrant point ID (string or integer JSON) as a string.
// Shared by every package that decodes points — keep the one copy here.
func IDString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

// ── HTTP plumbing ───────────────────────────────────────────────────────────

func (v *VectorStore) do(ctx context.Context, method, path string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(data)
	}
	// One snapshot, so a key is never sent to a URL it wasn't saved with.
	qc := v.cfg.Snapshot().Qdrant
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(qc.URL, "/")+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if qc.APIKey != "" {
		req.Header.Set("api-key", qc.APIKey)
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := fmt.Errorf("qdrant %s %s: HTTP %d: %s", method, path, resp.StatusCode, Truncate(string(data), 300))
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %w", ErrCollectionNotFound, err)
		}
		return err
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// Truncate caps a string at n bytes with an ellipsis (for error snippets),
// backing off to a rune boundary so the result stays valid UTF-8.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// ── Collections ─────────────────────────────────────────────────────────────

func (v *VectorStore) ListCollections(ctx context.Context) ([]string, error) {
	var resp struct {
		Result struct {
			Collections []struct {
				Name string `json:"name"`
			} `json:"collections"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodGet, "/collections", nil, &resp); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(resp.Result.Collections))
	for _, c := range resp.Result.Collections {
		names = append(names, c.Name)
	}
	return names, nil
}

func (v *VectorStore) CollectionExists(ctx context.Context, name string) bool {
	names, err := v.ListCollections(ctx)
	if err != nil {
		return false
	}
	for _, n := range names {
		if n == name {
			return true
		}
	}
	return false
}

// EnsureCollections creates whichever of names don't exist yet, so tools and
// memory writes never hit a missing collection. Existing collections are left
// alone, even if sized for another model: the indexer recreates those on the
// next sync.
func (v *VectorStore) EnsureCollections(ctx context.Context, names []string, dimensions int) error {
	existing, err := v.ListCollections(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		if !slices.Contains(existing, name) {
			errs = append(errs, v.CreateCollection(ctx, name, dimensions))
		}
	}
	return errors.Join(errs...)
}

// CreateCollection creates a cosine-distance collection; dimensions <= 0 uses
// the configured embedding dimensions.
func (v *VectorStore) CreateCollection(ctx context.Context, name string, dimensions int) error {
	size := dimensions
	if size <= 0 {
		size = v.cfg.Snapshot().Embedding.Dimensions
	}
	body := map[string]any{
		"vectors": map[string]any{"size": size, "distance": "Cosine"},
	}
	err := v.do(ctx, http.MethodPut, "/collections/"+name, body, nil)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		// Another concurrent sync (same collection, different source) won the
		// race to create it — fine, since both compute the same target size.
		return nil
	}
	if err != nil {
		return err
	}
	// A new collection has none of the payload indexes this process may have
	// created on an earlier one of the same name.
	forgetFieldIndexes(name)
	return nil
}

func (v *VectorStore) DeleteCollection(ctx context.Context, name string) error {
	forgetFieldIndexes(name)
	return v.do(ctx, http.MethodDelete, "/collections/"+name, nil, nil)
}

// PointsCount returns the stored points count for a collection (0 on error),
// mirroring MemoryService.count in app/memory/service.py.
func (v *VectorStore) PointsCount(ctx context.Context, name string) int {
	var resp struct {
		Result struct {
			PointsCount int `json:"points_count"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodGet, "/collections/"+name, nil, &resp); err != nil {
		return 0
	}
	return resp.Result.PointsCount
}

// VectorSize returns a collection's configured vector dimension.
func (v *VectorStore) VectorSize(ctx context.Context, name string) (int, error) {
	var resp struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors struct {
						Size int `json:"size"`
					} `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodGet, "/collections/"+name, nil, &resp); err != nil {
		return 0, err
	}
	return resp.Result.Config.Params.Vectors.Size, nil
}

// ── Points ──────────────────────────────────────────────────────────────────

// maxUpsertBytes bounds the body of one upsert request. Qdrant rejects a
// request over 32 MB by default (service.max_request_size_mb); a quarter of
// that also keeps each request well within the client's timeout.
const maxUpsertBytes = 8 << 20

// Upsert writes points, in as many requests of up to maxUpsertBytes as it
// takes.
func (v *VectorStore) Upsert(ctx context.Context, collection string, points []Point) error {
	return v.UpsertGroups(ctx, collection, points, nil, nil)
}

// UpsertGroups writes points in order, split into requests by size: each
// holds as many points as fit in maxUpsertBytes, whatever their number. A
// point larger than that on its own is sent alone.
//
// groupOf, parallel to points, says which group each point belongs to (nil:
// every point is its own), a group's points being consecutive. A request
// ends at a group boundary where it can, so only a group that doesn't fit in
// one request is spread over several. written, when set, is called after a
// request with the range points[from:to] of the groups it completed; its
// error stops the write.
func (v *VectorStore) UpsertGroups(
	ctx context.Context, collection string, points []Point, groupOf []int, written func(from, to int) error,
) error {
	const envelope = len(`{"points":[]}`)
	var (
		pending  []json.RawMessage // encoded, not yet sent: points[sent:sent+len(pending)]
		size     = envelope
		sent     int // points sent
		reported int // points passed to written
		boundary int // end of the last complete group encoded
	)
	// flush sends the pending points before end.
	flush := func(end int) error {
		n := end - sent
		if err := v.do(ctx, http.MethodPut, "/collections/"+collection+"/points?wait=true",
			map[string]any{"points": pending[:n]}, nil); err != nil {
			return err
		}
		for _, p := range pending[:n] {
			size -= len(p) + 1
		}
		pending = slices.Clone(pending[n:]) // lets the sent ones be freed
		sent = end
		if boundary > reported {
			from := reported
			reported = boundary
			if written != nil {
				return written(from, boundary)
			}
		}
		return nil
	}
	for i := range points {
		data, err := json.Marshal(points[i])
		if err != nil {
			return err
		}
		if i > 0 && (groupOf == nil || groupOf[i] != groupOf[i-1]) {
			boundary = i
		}
		for len(pending) > 0 && size+len(data)+1 > v.maxUpsert {
			end := i
			if boundary > sent {
				end = boundary
			}
			if err := flush(end); err != nil {
				return err
			}
		}
		pending = append(pending, data)
		size += len(data) + 1 // and its comma
	}
	if len(pending) == 0 {
		return nil
	}
	boundary = len(points)
	return flush(len(points))
}

// buildFilter combines the caller's must conditions with a must_not exclusion
// on source_id — excludeSourceIDs, if non-empty, excludes points tagged with
// any of those source IDs, used to keep disabled sources out of results
// without deleting their vectors (they reappear immediately if the source is
// re-enabled, no re-sync needed). Shared by VectorStore.Search and
// SearchService.PatternSearch.
func buildFilter(must []FieldCondition, excludeSourceIDs []string) *Filter {
	var f *Filter
	if len(must) > 0 {
		f = &Filter{Must: must}
	}
	if len(excludeSourceIDs) > 0 {
		if f == nil {
			f = &Filter{}
		}
		for _, id := range excludeSourceIDs {
			f.MustNot = append(f.MustNot, FieldCondition{Key: models.TagKey("source_id"), Match: Match{Value: id}})
		}
	}
	return f
}

func (v *VectorStore) Search(
	ctx context.Context, collection string, vector []float32, limit, offset int, must []FieldCondition, excludeSourceIDs []string,
) ([]ScoredPoint, error) {
	body := map[string]any{
		"query":        vector,
		"limit":        limit,
		"with_payload": true,
	}
	if offset > 0 {
		body["offset"] = offset
	}
	if f := buildFilter(must, excludeSourceIDs); f != nil {
		body["filter"] = f
	}
	var resp struct {
		Result struct {
			Points []ScoredPoint `json:"points"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/query", body, &resp); err != nil {
		if errors.Is(err, ErrCollectionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return resp.Result.Points, nil
}

// Retrieve fetches points by exact ID — a direct lookup, not a vector search.
// Missing IDs are simply absent from the returned slice (Qdrant does not
// error on unknown IDs), which is what lets callers treat an out-of-range
// chunk index as "not found" rather than a failure.
func (v *VectorStore) Retrieve(ctx context.Context, collection string, ids []string) ([]ScrolledPoint, error) {
	body := map[string]any{"ids": ids, "with_payload": true}
	var resp struct {
		Result []ScrolledPoint `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points", body, &resp); err != nil {
		if errors.Is(err, ErrCollectionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return resp.Result, nil
}

// RetrieveWithVectors is Retrieve returning each point's vector too.
func (v *VectorStore) RetrieveWithVectors(ctx context.Context, collection string, ids []string) ([]ScrolledPoint, error) {
	body := map[string]any{"ids": ids, "with_payload": true, "with_vector": true}
	var resp struct {
		Result []ScrolledPoint `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points", body, &resp); err != nil {
		if errors.Is(err, ErrCollectionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return resp.Result, nil
}

// SetPayload merges payload into every point matching filter, keeping their
// other payload keys and vectors.
func (v *VectorStore) SetPayload(ctx context.Context, collection string, payload map[string]any, filter *Filter) error {
	body := map[string]any{"payload": payload, "filter": filter}
	return v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/payload?wait=true", body, nil)
}

// ScrollFields is Scroll returning only the named payload fields (no
// vectors) — far less to transfer when scanning a large collection.
func (v *VectorStore) ScrollFields(
	ctx context.Context, collection string, filter *Filter, limit int, offset json.RawMessage, fields []string,
) ([]ScrolledPoint, json.RawMessage, error) {
	return v.scroll(ctx, collection, filter, limit, offset, map[string]any{"include": fields}, false)
}

// Scroll pages through a collection. offset may be nil for the first page;
// the returned next offset is nil when exhausted.
func (v *VectorStore) Scroll(
	ctx context.Context, collection string, filter *Filter, limit int, offset json.RawMessage, withVectors bool,
) ([]ScrolledPoint, json.RawMessage, error) {
	return v.scroll(ctx, collection, filter, limit, offset, true, withVectors)
}

// Sample returns up to limit points of collection matching filter, picked at
// random, with payloads and vectors: a fair sample of a large collection,
// where Scroll's first page is whatever the IDs sort first. Needs Qdrant
// 1.11 or later. A missing collection has no points.
func (v *VectorStore) Sample(ctx context.Context, collection string, filter *Filter, limit int) ([]ScrolledPoint, error) {
	body := map[string]any{
		"query":        map[string]any{"sample": "random"},
		"limit":        limit,
		"with_payload": true,
		"with_vector":  true,
	}
	if filter != nil {
		body["filter"] = filter
	}
	var resp struct {
		Result struct {
			Points []ScrolledPoint `json:"points"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/query", body, &resp); err != nil {
		if errors.Is(err, ErrCollectionNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return resp.Result.Points, nil
}

// scroll is Scroll with Qdrant's with_payload selector (true, or an
// {"include": [...]} field list).
func (v *VectorStore) scroll(
	ctx context.Context, collection string, filter *Filter, limit int, offset json.RawMessage, withPayload any, withVectors bool,
) ([]ScrolledPoint, json.RawMessage, error) {
	body := map[string]any{
		"limit":        limit,
		"with_payload": withPayload,
		"with_vector":  withVectors,
	}
	if filter != nil {
		body["filter"] = filter
	}
	if len(offset) > 0 {
		body["offset"] = offset
	}
	var resp struct {
		Result struct {
			Points         []ScrolledPoint `json:"points"`
			NextPageOffset json.RawMessage `json:"next_page_offset"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/scroll", body, &resp); err != nil {
		if errors.Is(err, ErrCollectionNotFound) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	next := resp.Result.NextPageOffset
	if string(next) == "null" {
		next = nil
	}
	return resp.Result.Points, next, nil
}

func (v *VectorStore) DeleteByFilter(ctx context.Context, collection string, filter *Filter) error {
	body := map[string]any{"filter": filter}
	return v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/delete?wait=true", body, nil)
}

func (v *VectorStore) DeleteByIDs(ctx context.Context, collection string, ids []string) error {
	body := map[string]any{"points": ids}
	return v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/delete?wait=true", body, nil)
}

// Count is CountExact answering 0 when Qdrant can't be read.
func (v *VectorStore) Count(ctx context.Context, collection string, filter *Filter) int {
	n, _ := v.CountExact(ctx, collection, filter)
	return n
}

// CountExact counts the points matching filter, reporting a failed request
// instead of answering 0, so a caller can tell "no points" from "no answer".
func (v *VectorStore) CountExact(ctx context.Context, collection string, filter *Filter) (int, error) {
	// exact: true — Qdrant's approximate count of a filtered query is 0
	// unless every filtered key is indexed, which would make sources look
	// empty. With the source_id index (EnsureSourceIndex) the exact count of
	// one source reads only that source's points.
	body := map[string]any{"exact": true}
	if filter != nil {
		body["filter"] = filter
	}
	var resp struct {
		Result struct {
			Count int `json:"count"`
		} `json:"result"`
	}
	if err := v.do(ctx, http.MethodPost, "/collections/"+collection+"/points/count", body, &resp); err != nil {
		return 0, err
	}
	return resp.Result.Count, nil
}

// HealthCheck errors if Qdrant is unreachable.
func (v *VectorStore) HealthCheck(ctx context.Context) error {
	_, err := v.ListCollections(ctx)
	return err
}

// ── Conversion ──────────────────────────────────────────────────────────────

// PointToSearchResult mirrors point_to_search_result in app/rag/vector_store.py.
func PointToSearchResult(p ScoredPoint) models.SearchResult {
	payload := p.Payload
	text, _ := payload[models.PayloadText].(string)
	sourceDocID, _ := payload[models.PayloadSourceDocID].(string)
	tags := map[string]string{}
	props := map[string]string{}
	for k, val := range payload {
		sv := fmt.Sprintf("%v", val)
		if strings.HasPrefix(k, models.TagPrefix) {
			tags[k[len(models.TagPrefix):]] = sv
		} else if strings.HasPrefix(k, models.PropPrefix) {
			props[k[len(models.PropPrefix):]] = sv
		}
	}

	// chunk_index/total_chunks are stored as strings (strconv.Itoa in
	// indexer.go); default to a single, standalone chunk when absent or
	// unparsable (e.g. non-chunked points such as experience-memory entries).
	chunkIndex := 0
	if s, ok := payload[models.PayloadChunkIndex].(string); ok {
		if n, err := strconv.Atoi(s); err == nil {
			chunkIndex = n
		}
	}
	totalChunks := 1
	if s, ok := payload[models.PayloadTotalChunks].(string); ok {
		if n, err := strconv.Atoi(s); err == nil {
			totalChunks = n
		}
	}

	return models.SearchResult{
		ID:          IDString(p.ID),
		Score:       p.Score,
		Text:        text,
		Tags:        tags,
		Properties:  props,
		SourceDocID: sourceDocID,
		ChunkIndex:  chunkIndex,
		TotalChunks: totalChunks,
		HasPrevious: chunkIndex > 0,
		HasNext:     chunkIndex < totalChunks-1,
	}
}
