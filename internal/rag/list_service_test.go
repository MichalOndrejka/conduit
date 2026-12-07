package rag

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

// funcStore serves h as Qdrant and returns a store pointed at it.
func funcStore(t *testing.T, h http.HandlerFunc) *VectorStore {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = srv.URL
	return NewVectorStore(cfg)
}

type errLister struct{}

func (errLister) ListAll() ([]models.SourceDefinition, error) { return nil, fmt.Errorf("db down") }

func TestAsOfMapsEachResultSourceToItsLastSync(t *testing.T) {
	synced := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	svc := NewSearchService(nil, nil, fakeSourceLister{
		{ID: "a", LastSyncedAt: &synced},
		{ID: "b"},
		{ID: "unused", LastSyncedAt: &synced},
	})
	results := []models.SearchResult{
		{Tags: map[string]string{"source_id": "a"}},
		{Tags: map[string]string{"source_id": "b"}},
		{Tags: map[string]string{"source_id": "a"}},
		{Tags: map[string]string{}},
	}
	got := svc.AsOf(results)
	if len(got) != 2 || got["a"] != "2026-03-04T05:06:07Z" || got["b"] != "never" {
		t.Errorf("AsOf = %v", got)
	}
}

func TestAsOfIsEmptyWithoutSourcesOrOnListError(t *testing.T) {
	results := []models.SearchResult{{Tags: map[string]string{"source_id": "a"}}}
	cases := map[string]*SearchService{
		"nil service":    nil,
		"nil lister":     NewSearchService(nil, nil, nil),
		"lister failing": NewSearchService(nil, nil, errLister{}),
	}
	for name, svc := range cases {
		if got := svc.AsOf(results); got == nil || len(got) != 0 {
			t.Errorf("%s: AsOf = %v, want empty map", name, got)
		}
	}
	svc := NewSearchService(nil, nil, fakeSourceLister{{ID: "a"}})
	if got := svc.AsOf(nil); len(got) != 0 {
		t.Errorf("no results: AsOf = %v", got)
	}
}

func TestIdentitiesAreDedupedAndSkipDisabledSources(t *testing.T) {
	svc := NewSearchService(nil, nil, fakeSourceLister{
		{ID: "a", Identity: []string{"alice", "", "alice@x.com"}},
		{ID: "b", Identity: []string{"alice", "bob"}},
		{ID: "c", Disabled: true, Identity: []string{"carol"}},
	})
	got := strings.Join(svc.Identities(), ",")
	if got != "alice,alice@x.com,bob" {
		t.Errorf("Identities = %q", got)
	}
	if ids := (*SearchService)(nil).Identities(); ids != nil {
		t.Errorf("nil service: %v", ids)
	}
	if ids := NewSearchService(nil, nil, nil).Identities(); ids != nil {
		t.Errorf("nil lister: %v", ids)
	}
	if ids := NewSearchService(nil, nil, errLister{}).Identities(); ids != nil {
		t.Errorf("failing lister: %v", ids)
	}
}

// pagedScroll serves 30 one-chunk documents, at most 15 per scroll response,
// paging with a numeric next_page_offset.
func pagedScroll(t *testing.T, calls *[]int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Limit  int    `json:"limit"`
			Offset *int   `json:"offset"`
			Filter Filter `json:"filter"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		hasChunk0 := false
		for _, c := range body.Filter.Must {
			if c.Key == models.PayloadChunkIndex && c.Match.Value == "0" {
				hasChunk0 = true
			}
		}
		if !hasChunk0 {
			t.Errorf("scroll filter lacks the chunk 0 condition: %+v", body.Filter)
		}
		start := 0
		if body.Offset != nil {
			start = *body.Offset
		}
		n := min(body.Limit, 15, 30-start)
		*calls = append(*calls, n)
		points := []any{}
		for i := start; i < start+n; i++ {
			points = append(points, map[string]any{"id": strconv.Itoa(i), "payload": map[string]any{
				models.PayloadSourceDocID: "doc-" + strconv.Itoa(i), models.PayloadChunkIndex: "0"}})
		}
		var next any
		if start+n < 30 {
			next = start + n
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": points, "next_page_offset": next}})
	}
}

func TestListWithoutOrderPagesThroughScrollBatches(t *testing.T) {
	var calls []int
	svc := NewSearchService(funcStore(t, pagedScroll(t, &calls)), nil, nil)
	ctx := context.Background()

	results, hasMore, err := svc.List(ctx, "c", nil, OrderBy{}, 0) // page 0 reads as 1
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != ListPageSize || !hasMore || results[0].SourceDocID != "doc-0" {
		t.Errorf("page 1: %d results, hasMore %v, first %q", len(results), hasMore, results[0].SourceDocID)
	}
	if len(calls) != 2 || calls[0] != 15 || calls[1] != 6 {
		t.Errorf("scroll batch sizes = %v, want [15 6]", calls)
	}

	results, hasMore, err = svc.List(ctx, "c", nil, OrderBy{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 10 || hasMore || results[0].SourceDocID != "doc-20" {
		t.Errorf("page 2: %d results, hasMore %v", len(results), hasMore)
	}

	results, hasMore, err = svc.List(ctx, "c", nil, OrderBy{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if results == nil || len(results) != 0 || hasMore {
		t.Errorf("page past the end: %v, hasMore %v", results, hasMore)
	}
}

func TestListRejectsPagesBeyondTheDeepestListable(t *testing.T) {
	svc := NewSearchService(funcStore(t, func(http.ResponseWriter, *http.Request) {
		t.Error("Qdrant must not be called")
	}), nil, nil)
	_, _, err := svc.List(context.Background(), "c", nil, OrderBy{}, MaxListPage+1)
	if err == nil || !strings.Contains(err.Error(), "deepest listable page") {
		t.Errorf("err = %v", err)
	}
}

func TestListReportsScrollFailure(t *testing.T) {
	svc := NewSearchService(funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}), nil, nil)
	if _, _, err := svc.List(context.Background(), "c", nil, OrderBy{}, 1); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("unordered: err = %v", err)
	}
	if _, _, err := svc.List(context.Background(), "c_ordered_fail", nil, OrderBy{Key: "k"}, 1); err == nil {
		t.Error("ordered: want the index creation failure")
	}
}

func TestListOrderedIgnoresMissingCollection(t *testing.T) {
	svc := NewSearchService(funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no such collection", http.StatusNotFound)
	}), nil, nil)
	results, hasMore, err := svc.List(context.Background(), "c_missing_list", nil, OrderBy{Key: "k", Schema: "integer"}, 1)
	if err != nil || len(results) != 0 || hasMore {
		t.Errorf("results %v, hasMore %v, err %v", results, hasMore, err)
	}
}

func TestListOrderedReportsNonIndexScrollError(t *testing.T) {
	svc := NewSearchService(funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/index") {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
			return
		}
		http.Error(w, "overloaded", http.StatusServiceUnavailable)
	}), nil, nil)
	_, _, err := svc.List(context.Background(), "c_nonindex_err", nil, OrderBy{Key: "k"}, 1)
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Errorf("err = %v", err)
	}
}

func TestEnsureSourceIndexesSkipsMissingCollectionsAndJoinsOtherErrors(t *testing.T) {
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/c_gone/"):
			http.Error(w, "gone", http.StatusNotFound)
		case strings.Contains(r.URL.Path, "/c_bad/"):
			http.Error(w, "bad", http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		}
	})
	ctx := context.Background()
	if err := store.EnsureSourceIndexes(ctx, []string{"c_ok1", "c_gone"}); err != nil {
		t.Errorf("a missing collection is not an error: %v", err)
	}
	err := store.EnsureSourceIndexes(ctx, []string{"c_bad", "c_ok2"})
	if err == nil || !strings.Contains(err.Error(), "c_bad") || strings.Contains(err.Error(), "c_ok2") {
		t.Errorf("err = %v", err)
	}
	err = store.EnsureListIndexes(ctx, map[string][]OrderBy{"c_bad": {{Key: "k"}}, "c_gone": {{Key: "k"}}})
	if err == nil || !strings.Contains(err.Error(), "c_bad.k") || strings.Contains(err.Error(), "c_gone") {
		t.Errorf("EnsureListIndexes err = %v", err)
	}
}

func TestScrollOrderedSendsOrderAndFilterAndToleratesMissingCollection(t *testing.T) {
	var got map[string]any
	status := http.StatusOK
	store := funcStore(t, func(w http.ResponseWriter, r *http.Request) {
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		if status != http.StatusOK {
			http.Error(w, "x", status)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"points": []any{map[string]any{"id": 1}}}})
	})
	ctx := context.Background()
	filter := &Filter{Must: []FieldCondition{{Key: "k", Match: Match{Value: "v"}}}}
	pts, err := store.ScrollOrdered(ctx, "c", filter, 7, OrderBy{Key: "s_finished", Desc: true})
	if err != nil || len(pts) != 1 {
		t.Fatalf("points %v, err %v", pts, err)
	}
	ob := got["order_by"].(map[string]any)
	if ob["key"] != "s_finished" || ob["direction"] != "desc" || got["limit"] != float64(7) || got["filter"] == nil {
		t.Errorf("request = %v", got)
	}
	if _, err := store.ScrollOrdered(ctx, "c", nil, 7, OrderBy{Key: "k"}); err != nil || got["filter"] != nil || got["order_by"].(map[string]any)["direction"] != "asc" {
		t.Errorf("asc without filter: err %v, request %v", err, got)
	}
	status = http.StatusNotFound
	if pts, err := store.ScrollOrdered(ctx, "c", nil, 7, OrderBy{Key: "k"}); pts != nil || err != nil {
		t.Errorf("missing collection: %v, %v", pts, err)
	}
	status = http.StatusInternalServerError
	if _, err := store.ScrollOrdered(ctx, "c", nil, 7, OrderBy{Key: "k"}); err == nil {
		t.Error("want the server error")
	}
}
