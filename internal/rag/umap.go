package rag

import (
	"cmp"
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
)

// UMAP layout parameters, as umap-learn's defaults: 15 neighbours, and the
// curve a and b fit for min_dist 0.1 and spread 1.
const (
	umapNeighbors = 15
	umapA         = 1.577
	umapB         = 0.8951
	umapNegatives = 5 // negative samples per positive one
	umapClip      = 4.0
	umapSeed      = 42 // the same input always gives the same picture
	// umapManyPoints is where the layout switches to fewer epochs.
	umapManyPoints = 2000
	// umapSnapshotEvery is how many epochs pass between the positions a
	// UMAPProgress is given.
	umapSnapshotEvery = 4
)

// UMAPProgress follows a UMAP2D call from other goroutines while it runs.
// The zero value is ready to use.
type UMAPProgress struct {
	found  atomic.Int64
	coords atomic.Pointer[[][2]float64]
}

// Found is how many vectors have had their nearest neighbours found.
func (p *UMAPProgress) Found() int { return int(p.found.Load()) }

// Coords is the layout's latest positions, nil until the layout starts.
// The caller must not change them.
func (p *UMAPProgress) Coords() [][2]float64 {
	if c := p.coords.Load(); c != nil {
		return *c
	}
	return nil
}

func (p *UMAPProgress) addFound() {
	if p != nil {
		p.found.Add(1)
	}
}

func (p *UMAPProgress) snapshot(pos [][2]float64) {
	if p != nil {
		c := slices.Clone(pos)
		p.coords.Store(&c)
	}
}

// UMAP2D projects vectors to 2D with UMAP (McInnes et al.): it links each
// vector to its nearest neighbours by cosine similarity, then lays that
// graph out so neighbours sit together. Unlike PCA2D it keeps clusters
// apart, at the cost of a few seconds for thousands of vectors.
//
// The neighbour search runs on workers goroutines; the layout on one, from
// a PCA start and a fixed seed, so the result is deterministic. It returns
// ctx's error as soon as ctx ends. Fewer than four vectors have no
// neighbourhood to keep: they get PCA2D. progress, if not nil, is kept up
// to date as it runs.
func UMAP2D(ctx context.Context, vectors [][]float32, workers int, progress *UMAPProgress) ([][2]float64, error) {
	n := len(vectors)
	if n < 4 {
		return PCA2D(vectors), nil
	}
	k := min(umapNeighbors, n-1)
	knn, err := nearestNeighbors(ctx, unitRows(vectors), k, max(workers, 1), progress)
	if err != nil {
		return nil, err
	}
	edges := fuzzyGraph(knn, k)
	return layout(ctx, edges, PCA2D(vectors), progress)
}

// unitRows returns the vectors scaled to length 1, so that a dot product
// is their cosine similarity. A zero vector stays zero.
func unitRows(vectors [][]float32) [][]float32 {
	out := make([][]float32, len(vectors))
	for i, v := range vectors {
		var norm float64
		for _, x := range v {
			norm += float64(x) * float64(x)
		}
		row := make([]float32, len(v))
		if norm > 0 {
			inv := float32(1 / math.Sqrt(norm))
			for j, x := range v {
				row[j] = x * inv
			}
		}
		out[i] = row
	}
	return out
}

// neighbor is one of a vector's nearest neighbours and its cosine distance.
type neighbor struct {
	index int
	dist  float64
}

// nearestNeighbors finds each row's k nearest other rows by cosine
// distance, nearest first, comparing every pair: exact, and quick enough
// for the few thousand vectors a map shows.
func nearestNeighbors(ctx context.Context, rows [][]float32, k, workers int, progress *UMAPProgress) ([][]neighbor, error) {
	n := len(rows)
	out := make([][]neighbor, n)
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(workers, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				out[i] = rowNeighbors(rows, i, k)
				progress.addFound()
			}
		}()
	}
	var err error
	for i := range n {
		if err = ctx.Err(); err != nil {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return out, err
}

// rowNeighbors is row i's k nearest other rows, nearest first.
func rowNeighbors(rows [][]float32, i, k int) []neighbor {
	best := make([]neighbor, 0, k+1)
	ri := rows[i]
	for j, rj := range rows {
		if j == i {
			continue
		}
		var sim float32
		for d, x := range ri {
			sim += x * rj[d]
		}
		dist := max(0, 1-float64(sim))
		if len(best) == k && dist >= best[k-1].dist {
			continue
		}
		// Insert in order; k is small, so a shift beats a heap.
		pos := len(best)
		for pos > 0 && best[pos-1].dist > dist {
			pos--
		}
		best = append(best, neighbor{})
		copy(best[pos+1:], best[pos:])
		best[pos] = neighbor{j, dist}
		if len(best) > k {
			best = best[:k]
		}
	}
	return best
}

// edge is a directed graph edge and its weight, 0 to 1.
type edge struct {
	from, to int
	weight   float64
}

// fuzzyGraph turns each vector's neighbours into UMAP's weighted graph: a
// neighbour's weight falls off with its distance beyond the nearest one, at
// a rate fitted so each vector's weights sum to log2(k); the two directions
// of a pair then combine as a fuzzy union, a + b − ab. Both directions are
// returned, as the layout moves each end of an edge in turn.
func fuzzyGraph(knn [][]neighbor, k int) []edge {
	target := math.Log2(float64(k))
	type pair struct{ a, b int }
	union := map[pair]float64{}
	for i, nbrs := range knn {
		if len(nbrs) == 0 {
			continue
		}
		rho := 0.0 // the nearest neighbour at a positive distance
		var mean float64
		for _, nb := range nbrs {
			mean += nb.dist
			if rho == 0 && nb.dist > 0 {
				rho = nb.dist
			}
		}
		mean /= float64(len(nbrs))
		sigma := smoothingScale(nbrs, rho, target)
		sigma = max(sigma, 1e-3*mean)
		for _, nb := range nbrs {
			w := 1.0
			if sigma > 0 {
				w = math.Exp(-max(0, nb.dist-rho) / sigma)
			}
			p := pair{min(i, nb.index), max(i, nb.index)}
			if old, ok := union[p]; ok {
				union[p] = old + w - old*w
			} else {
				union[p] = w
			}
		}
	}
	edges := make([]edge, 0, 2*len(union))
	for p, w := range union {
		edges = append(edges, edge{p.a, p.b, w}, edge{p.b, p.a, w})
	}
	// Map iteration order is random: sort for a deterministic layout.
	sortEdges(edges)
	return edges
}

// smoothingScale finds by bisection the sigma for which the neighbours'
// weights exp(−(d−rho)/sigma) sum to target.
func smoothingScale(nbrs []neighbor, rho, target float64) float64 {
	lo, hi, mid := 0.0, math.Inf(1), 1.0
	for range 64 {
		var sum float64
		for _, nb := range nbrs {
			sum += math.Exp(-max(0, nb.dist-rho) / mid)
		}
		if math.Abs(sum-target) < 1e-5 {
			break
		}
		if sum > target {
			hi = mid
			mid = (lo + hi) / 2
		} else {
			lo = mid
			if math.IsInf(hi, 1) {
				mid *= 2
			} else {
				mid = (lo + hi) / 2
			}
		}
	}
	return mid
}

// powB is d2^umapB for d2 > 0: exp and log, which is quicker than
// math.Pow's general case and is most of the layout's work.
func powB(d2 float64) float64 { return math.Exp(umapB * math.Log(d2)) }

func sortEdges(edges []edge) {
	slices.SortFunc(edges, func(x, y edge) int {
		if c := cmp.Compare(x.from, y.from); c != 0 {
			return c
		}
		return cmp.Compare(x.to, y.to)
	})
}

// layout places the graph in 2D by UMAP's stochastic gradient descent:
// each edge pulls its ends together as often as its weight says, and each
// pull comes with a few pushes away from random points. It starts from the
// PCA projection scaled to ±10, as umap-learn starts from its spectral one.
func layout(ctx context.Context, edges []edge, init [][2]float64, progress *UMAPProgress) ([][2]float64, error) {
	n := len(init)
	rng := rand.New(rand.NewPCG(umapSeed, umapSeed))
	pos := make([][2]float64, n)
	var extent float64
	for _, p := range init {
		extent = max(extent, math.Abs(p[0]), math.Abs(p[1]))
	}
	scale := 10.0
	if extent > 0 {
		scale = 10 / extent
	}
	for i, p := range init {
		pos[i] = [2]float64{p[0]*scale + rng.NormFloat64()*1e-4, p[1]*scale + rng.NormFloat64()*1e-4}
	}

	// umap-learn runs 500 epochs on small data and 200 on large; large here
	// starts lower, as a map is drawn while someone waits.
	epochs := 500
	if n > umapManyPoints {
		epochs = 200
	}
	maxWeight := 0.0
	for _, e := range edges {
		maxWeight = max(maxWeight, e.weight)
	}
	if maxWeight == 0 {
		return pos, nil
	}
	// Edges too weak to be sampled even once are dropped.
	kept := edges[:0:0]
	for _, e := range edges {
		if e.weight >= maxWeight/float64(epochs) {
			kept = append(kept, e)
		}
	}
	every := make([]float64, len(kept)) // epochs between an edge's samples
	nextPull := make([]float64, len(kept))
	everyPush := make([]float64, len(kept))
	nextPush := make([]float64, len(kept))
	for i, e := range kept {
		every[i] = maxWeight / e.weight
		nextPull[i] = every[i]
		everyPush[i] = every[i] / umapNegatives
		nextPush[i] = everyPush[i]
	}

	clip := func(g float64) float64 { return max(-umapClip, min(umapClip, g)) }
	for epoch := range epochs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if epoch%umapSnapshotEvery == 0 {
			progress.snapshot(pos)
		}
		alpha := 1 - float64(epoch)/float64(epochs)
		for i, e := range kept {
			if nextPull[i] > float64(epoch) {
				continue
			}
			a, b := &pos[e.from], &pos[e.to]
			dx, dy := a[0]-b[0], a[1]-b[1]
			if d2 := dx*dx + dy*dy; d2 > 0 {
				p := powB(d2) // d2^(b−1) is p/d2
				coeff := -2 * umapA * umapB * (p / d2) / (umapA*p + 1)
				gx, gy := clip(coeff*dx)*alpha, clip(coeff*dy)*alpha
				a[0] += gx
				a[1] += gy
				b[0] -= gx
				b[1] -= gy
			}
			nextPull[i] += every[i]

			pushes := int((float64(epoch) - nextPush[i]) / everyPush[i])
			for range pushes {
				o := rng.IntN(n)
				if o == e.from {
					continue
				}
				c := &pos[o]
				dx, dy := a[0]-c[0], a[1]-c[1]
				d2 := dx*dx + dy*dy
				if d2 > 0 {
					coeff := 2 * umapB / ((0.001 + d2) * (umapA*powB(d2) + 1))
					a[0] += clip(coeff*dx) * alpha
					a[1] += clip(coeff*dy) * alpha
				} else {
					a[0] += umapClip * alpha
					a[1] += umapClip * alpha
				}
			}
			nextPush[i] += float64(pushes) * everyPush[i]
		}
	}
	return pos, nil
}
