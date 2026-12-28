package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

// upsertRecorder is a store whose upsert requests are recorded: the point
// IDs of each and its body size.
func upsertRecorder(t *testing.T, maxUpsert int) (v *VectorStore, requests *[][]string, sizes *[]int) {
	t.Helper()
	requests, sizes = &[][]string{}, &[]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body struct {
			Points []Point `json:"points"`
		}
		if err := json.Unmarshal(data, &body); err != nil {
			t.Errorf("upsert body: %v", err)
		}
		var ids []string
		for _, p := range body.Points {
			ids = append(ids, p.ID)
		}
		*requests = append(*requests, ids)
		*sizes = append(*sizes, len(data))
		_, _ = w.Write([]byte(`{"result":true}`))
	}))
	t.Cleanup(srv.Close)
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = srv.URL
	v = NewVectorStore(cfg)
	v.maxUpsert = maxUpsert
	return v, requests, sizes
}

// sizedPoint is a point whose JSON is about n bytes.
func sizedPoint(id string, n int) Point {
	return Point{ID: id, Vector: []float32{1}, Payload: map[string]any{"text": strings.Repeat("x", n)}}
}

func TestUpsertGroupsSplitsBySize(t *testing.T) {
	// 1000 bytes hold two 400-byte points, not three.
	for _, tc := range []struct {
		name     string
		sizes    []int
		groups   []int
		requests [][]string
		written  [][2]int
	}{
		{"nothing", nil, nil, [][]string{}, nil},
		{"by size alone", []int{400, 400, 400}, nil,
			[][]string{{"0", "1"}, {"2"}}, [][2]int{{0, 2}, {2, 3}}},
		{"ends at a group boundary", []int{400, 200, 200, 200}, []int{0, 1, 1, 1},
			[][]string{{"0"}, {"1", "2", "3"}}, [][2]int{{0, 1}, {1, 4}}},
		{"group over several requests", []int{400, 400, 400, 400, 100}, []int{0, 0, 0, 0, 1},
			[][]string{{"0", "1"}, {"2", "3"}, {"4"}}, [][2]int{{0, 4}, {4, 5}}},
		{"oversized point goes alone", []int{100, 3000, 100}, nil,
			[][]string{{"0"}, {"1"}, {"2"}}, [][2]int{{0, 1}, {1, 2}, {2, 3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, requests, sizes := upsertRecorder(t, 1000)
			var points []Point
			for i, n := range tc.sizes {
				points = append(points, sizedPoint(fmt.Sprint(i), n))
			}
			var written [][2]int
			err := v.UpsertGroups(context.Background(), "c", points, tc.groups, func(from, to int) error {
				written = append(written, [2]int{from, to})
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*requests, tc.requests) {
				t.Errorf("requests = %v, want %v", *requests, tc.requests)
			}
			if !reflect.DeepEqual(written, tc.written) {
				t.Errorf("written = %v, want %v", written, tc.written)
			}
			for i, n := range *sizes {
				if n > 1000 && len((*requests)[i]) > 1 {
					t.Errorf("request %d is %d bytes, over the limit", i, n)
				}
			}
		})
	}
}

// The number of points alone never splits a request.
func TestUpsertHasNoPointCountLimit(t *testing.T) {
	v, requests, _ := upsertRecorder(t, maxUpsertBytes)
	points := make([]Point, 1000)
	for i := range points {
		points[i] = sizedPoint(fmt.Sprint(i), 10)
	}
	if err := v.Upsert(context.Background(), "c", points); err != nil {
		t.Fatal(err)
	}
	if len(*requests) != 1 || len((*requests)[0]) != 1000 {
		t.Errorf("sent %d requests, want one of 1000 points", len(*requests))
	}
}

func TestUpsertGroupsStopsOnError(t *testing.T) {
	v, requests, _ := upsertRecorder(t, 1000)
	points := []Point{sizedPoint("0", 800), sizedPoint("1", 800)}
	boom := errors.New("boom")
	err := v.UpsertGroups(context.Background(), "c", points, nil, func(int, int) error { return boom })
	if !errors.Is(err, boom) || len(*requests) != 1 {
		t.Errorf("err = %v after %d requests, want the callback's error after 1", err, len(*requests))
	}
	points[0].Payload["bad"] = make(chan int)
	if err := v.Upsert(context.Background(), "c", points); err == nil {
		t.Error("want an error for a point that can't be encoded")
	}
}

// A commit touching very many files carries all their paths on every chunk:
// both embedding it and rewriting its metadata stay within the limit.
func TestIncrementalLargePayloadsStayUnderRequestLimit(t *testing.T) {
	h := newIncHarness(t)
	const limit = 64 << 10
	h.indexer.store.maxUpsert = limit
	h.qd.MaxUpsertBytes = limit
	doc := func(version string) models.SourceDocument {
		d := incDoc("commit", strings.Repeat("A changed line. ", 1000))
		for i := range 200 {
			d.Filters.Add(models.FilterPath, fmt.Sprintf("src/module%d/file%d.go", i%10, i))
		}
		d.Filters.Add(models.FilterVersion, version)
		return d
	}
	_, res := h.mustSync([]models.SourceDocument{doc("main"), incDoc("small", "text")})
	if res.Chunks <= 100 {
		t.Fatalf("only %d chunks: the test needs more than one page", res.Chunks)
	}
	plan, res2 := h.mustSync([]models.SourceDocument{doc("v2"), incDoc("small", "text")})
	if counts(plan) != [5]int{0, 0, 1, 1, 0} || res2.Chunks != res.Chunks {
		t.Fatalf("second sync = %v with %d chunks, want a metadata rewrite of %d", counts(plan), res2.Chunks, res.Chunks)
	}
	for _, p := range h.qd.Payloads(incColl) {
		if p[models.PayloadSourceDocID] == "commit" && fmt.Sprint(p[models.FilterKey(models.FilterVersion)]) != "[v2]" {
			t.Fatalf("chunk kept version %v", p[models.FilterKey(models.FilterVersion)])
		}
	}
}
