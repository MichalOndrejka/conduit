package rag

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/rag/ragtest"
)

func TestSampleReturnsMatchingPointsWithVectors(t *testing.T) {
	qd := ragtest.New()
	qd.Mutate(func(cols map[string]map[string]*ragtest.Point) {
		col := map[string]*ragtest.Point{}
		for i := range 50 {
			src := "a"
			if i%2 == 1 {
				src = "b"
			}
			col[fmt.Sprintf("p%02d", i)] = &ragtest.Point{Vector: []float32{float32(i), 1}, Payload: map[string]any{"source_id": src}}
		}
		cols["c"] = col
	})
	srv := httptest.NewServer(qd.Handler())
	defer srv.Close()
	cfg := &config.AppConfig{}
	cfg.Qdrant.URL = srv.URL
	store := NewVectorStore(cfg)

	filter := &Filter{Must: []FieldCondition{{Key: "source_id", Match: Match{Value: "a"}}}}
	points, err := store.Sample(context.Background(), "c", filter, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 10 {
		t.Fatalf("%d points, want 10", len(points))
	}
	for _, p := range points {
		if p.Payload["source_id"] != "a" || len(p.Vector) == 0 {
			t.Errorf("point %s: payload %v, vector %s", IDString(p.ID), p.Payload, p.Vector)
		}
	}

	if points, err := store.Sample(context.Background(), "missing", nil, 10); err != nil || len(points) != 0 {
		t.Errorf("missing collection: %v, %v; want nothing", points, err)
	}
}
