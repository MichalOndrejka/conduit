package rag

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// clusters is groups×size vectors in dim dimensions: each group around its
// own direction, with noise. The label of vector i is labels[i].
func clusters(groups, size, dim int, noise float64) (vectors [][]float32, labels []int) {
	rng := rand.New(rand.NewPCG(1, 2))
	for g := range groups {
		for range size {
			v := make([]float32, dim)
			v[g] = 1
			for d := range v {
				v[d] += float32(rng.NormFloat64() * noise)
			}
			vectors = append(vectors, v)
			labels = append(labels, g)
		}
	}
	return vectors, labels
}

// purity is the share of each point's k nearest 2D neighbours that carry
// its label: 1 when every group sits apart from the others.
func purity(coords [][2]float64, labels []int, k int) float64 {
	same := 0
	for i, p := range coords {
		type near struct {
			j int
			d float64
		}
		var all []near
		for j, q := range coords {
			if j != i {
				all = append(all, near{j, math.Hypot(p[0]-q[0], p[1]-q[1])})
			}
		}
		slices.SortFunc(all, func(a, b near) int { return cmpFloat(a.d, b.d) })
		for _, nb := range all[:k] {
			if labels[nb.j] == labels[i] {
				same++
			}
		}
	}
	return float64(same) / float64(len(coords)*k)
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Six separate groups: two linear axes can't keep them apart, UMAP can.
func TestUMAP2DKeepsClustersApartWherePCAMixesThem(t *testing.T) {
	vectors, labels := clusters(6, 40, 64, 0.15)
	coords, err := UMAP2D(context.Background(), vectors, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(coords) != len(vectors) {
		t.Fatalf("%d coordinates for %d vectors", len(coords), len(vectors))
	}
	for i, c := range coords {
		if math.IsNaN(c[0]) || math.IsNaN(c[1]) || math.IsInf(c[0], 0) || math.IsInf(c[1], 0) {
			t.Fatalf("point %d at %v", i, c)
		}
	}
	umap, pca := purity(coords, labels, 10), purity(PCA2D(vectors), labels, 10)
	if umap < 0.95 {
		t.Errorf("UMAP neighbour purity %.2f, want at least 0.95", umap)
	}
	if umap <= pca {
		t.Errorf("UMAP purity %.2f not above PCA's %.2f", umap, pca)
	}
}

// Above umapManyPoints the layout runs fewer epochs: clusters stay apart.
func TestUMAP2DKeepsClustersApartWithManyPoints(t *testing.T) {
	if testing.Short() {
		t.Skip("a few seconds")
	}
	vectors, labels := clusters(8, umapManyPoints/8+50, 128, 0.2)
	coords, err := UMAP2D(context.Background(), vectors, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := purity(coords, labels, 10); got < 0.9 {
		t.Errorf("neighbour purity %.2f, want at least 0.9", got)
	}
}

func TestUMAP2DIsDeterministic(t *testing.T) {
	vectors, _ := clusters(3, 20, 16, 0.2)
	a, err := UMAP2D(context.Background(), vectors, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := UMAP2D(context.Background(), vectors, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a, b) {
		t.Error("the same vectors gave two layouts")
	}
}

func TestUMAP2DStopsWhenCancelled(t *testing.T) {
	vectors, _ := clusters(3, 30, 16, 0.2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := UMAP2D(ctx, vectors, 2, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// The layout itself stops between epochs too.
func TestUMAPLayoutStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	edges := []edge{{0, 1, 1}, {1, 0, 1}}
	if _, err := layout(ctx, edges, make([][2]float64, 2), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// Progress counts every vector and ends on positions for all of them, and
// following it doesn't change the result.
func TestUMAP2DReportsProgress(t *testing.T) {
	vectors, _ := clusters(3, 20, 16, 0.2)
	var progress UMAPProgress
	if progress.Found() != 0 || progress.Coords() != nil {
		t.Fatal("progress before the start")
	}
	followed, err := UMAP2D(context.Background(), vectors, 2, &progress)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Found() != len(vectors) || len(progress.Coords()) != len(vectors) {
		t.Errorf("found %d, %d positions; want %d of each", progress.Found(), len(progress.Coords()), len(vectors))
	}
	plain, err := UMAP2D(context.Background(), vectors, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(followed, plain) {
		t.Error("following the progress changed the layout")
	}
}

func TestUMAP2DSmallAndDegenerateInput(t *testing.T) {
	for _, vectors := range [][][]float32{nil, {{1, 0}}, {{1, 0}, {0, 1}, {1, 1}}} {
		coords, err := UMAP2D(context.Background(), vectors, 2, nil)
		if err != nil || len(coords) != len(vectors) {
			t.Errorf("%d vectors: %d coordinates, %v", len(vectors), len(coords), err)
		}
	}
	// Identical and zero vectors: no NaN from zero distances.
	same := [][]float32{{1, 1}, {1, 1}, {1, 1}, {1, 1}, {0, 0}, {0, 0}}
	coords, err := UMAP2D(context.Background(), same, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range coords {
		if math.IsNaN(c[0]) || math.IsNaN(c[1]) {
			t.Errorf("point %d at %v", i, c)
		}
	}
}

func BenchmarkUMAP2D(b *testing.B) {
	vectors, _ := clusters(20, 200, 768, 0.3) // a 20-source map
	b.ResetTimer()
	for range b.N {
		if _, err := UMAP2D(context.Background(), vectors, 8, nil); err != nil {
			b.Fatal(err)
		}
	}
}
