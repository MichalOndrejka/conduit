package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag/ragtest"
)

// keywordEmbedder embeds text as how often it says "sql" and "git", plus a
// constant, so similarity follows those words.
func keywordEmbedder(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		lower := strings.ToLower(body.Input)
		vec := []float32{float32(strings.Count(lower, "sql")), float32(strings.Count(lower, "git")), 0.1}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"embedding": vec}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newFakeService(t *testing.T) (*Service, *ragtest.Qdrant) {
	t.Helper()
	qd := ragtest.New()
	qdSrv := httptest.NewServer(qd.Handler())
	t.Cleanup(qdSrv.Close)
	return NewService(newVectorStore(t, qdSrv), newEmbeddingService(t, keywordEmbedder(t))), qd
}

// storeAt adds n entries s00…, entry i stored at millisecond i, under random
// IDs, as Remember makes them: ID order says nothing about age.
func storeAt(qd *ragtest.Qdrant, n int) {
	qd.Mutate(func(cols map[string]map[string]*ragtest.Point) {
		if cols[Collection] == nil {
			cols[Collection] = map[string]*ragtest.Point{}
		}
		for i := range n {
			cols[Collection][uuid.NewString()] = &ragtest.Point{
				Vector: []float32{0, 0, 1},
				Payload: map[string]any{
					models.PayloadText:           fmt.Sprintf("s%02d", i),
					models.PropKey("guidance"):   "g",
					models.PayloadIndexedAtMs:    float64(i),
					models.PropKey("created_at"): fmt.Sprintf("2026-01-%02dT10:00:00Z", 1+i%28),
				},
			}
		}
	})
}

func situations(entries []Entry) string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Situation)
	}
	return strings.Join(out, ",")
}

func TestRecentIsNewestFirstAcrossPages(t *testing.T) {
	svc, qd := newFakeService(t)
	storeAt(qd, 45)
	ctx := context.Background()

	want := func(from, to int) string {
		var out []string
		for i := from; i >= to; i-- {
			out = append(out, fmt.Sprintf("s%02d", i))
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		page     int
		want     string
		wantMore bool
	}{
		{1, want(44, 25), true},
		{2, want(24, 5), true},
		{3, want(4, 0), false},
		{4, "", false},
	} {
		entries, more, err := svc.Recent(ctx, c.page)
		if err != nil {
			t.Fatalf("page %d: %v", c.page, err)
		}
		if got := situations(entries); got != c.want || more != c.wantMore {
			t.Errorf("page %d = %s (more %v), want %s (more %v)", c.page, got, more, c.want, c.wantMore)
		}
	}
	if entries, _, _ := svc.Recent(ctx, 0); situations(entries) != want(44, 25) {
		t.Error("page 0 isn't read as page 1")
	}
	if entries, _, _ := svc.Recent(ctx, 1); entries[0].ID == "" || entries[0].Guidance != "g" || entries[0].Date() == "" {
		t.Errorf("entry not filled in: %+v", entries[0])
	}
}

func TestRecentStopsAtTheDeepestPage(t *testing.T) {
	svc, _ := newFakeService(t)
	if _, _, err := svc.Recent(context.Background(), MaxRecentPage+1); !errors.Is(err, ErrPageTooDeep) {
		t.Errorf("err = %v, want ErrPageTooDeep", err)
	}
}

func TestRecentWithoutCollectionIsEmpty(t *testing.T) {
	svc, _ := newFakeService(t)
	entries, more, err := svc.Recent(context.Background(), 1)
	if err != nil || len(entries) != 0 || more {
		t.Errorf("Recent = %v, %v, %v; want empty", entries, more, err)
	}
}

func TestSearchRanksByMeaningAndPages(t *testing.T) {
	svc, _ := newFakeService(t)
	ctx := context.Background()
	if _, err := svc.Remember(ctx, "rewriting git history", "never force-push main"); err != nil {
		t.Fatal(err)
	}
	for i := range PageSize + 5 {
		if _, err := svc.Remember(ctx, fmt.Sprintf("writing an sql migration %d", i), "add a down migration"); err != nil {
			t.Fatal(err)
		}
	}

	first, more, err := svc.Search(ctx, "a git rebase", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != PageSize || !more {
		t.Fatalf("page 1: %d entries (more %v), want %d and more", len(first), more, PageSize)
	}
	top := first[0]
	if top.Situation != "rewriting git history" || top.Guidance != "never force-push main" || top.Date() == "" {
		t.Errorf("best match = %+v, want the git entry", top)
	}
	if top.Score <= first[1].Score {
		t.Errorf("scores not best first: %v then %v", top.Score, first[1].Score)
	}

	second, more, err := svc.Search(ctx, "a git rebase", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 6 || more {
		t.Errorf("page 2: %d entries (more %v), want 6 and no more", len(second), more)
	}
	seen := map[string]bool{}
	for _, e := range append(first, second...) {
		if seen[e.ID] {
			t.Errorf("entry %s on both pages", e.ID)
		}
		seen[e.ID] = true
	}
}

func TestSearchReportsEmbeddingFailure(t *testing.T) {
	qd := httptest.NewServer(ragtest.New().Handler())
	defer qd.Close()
	embed := embeddingServer(t, nil, true)
	defer embed.Close()
	svc := NewService(newVectorStore(t, qd), newEmbeddingService(t, embed))
	if _, _, err := svc.Search(context.Background(), "anything", 1); err == nil {
		t.Error("want the embedding error")
	}
}

func TestEntryDate(t *testing.T) {
	for raw, want := range map[string]string{
		"2026-12-09T19:30:27.5654335Z": "2026-12-09",
		"not a time":                   "",
		"":                             "",
	} {
		if got := (Entry{CreatedAt: raw}).Date(); got != want {
			t.Errorf("Date(%q) = %q, want %q", raw, got, want)
		}
	}
}

// Before anything is remembered, a search (page 0 read as 1) finds nothing
// rather than failing.
func TestSearchBeforeAnythingIsRemembered(t *testing.T) {
	svc, _ := newFakeService(t)
	entries, more, err := svc.Search(context.Background(), "anything", 0)
	if err != nil || len(entries) != 0 || more {
		t.Errorf("Search = %v, %v, %v; want empty", entries, more, err)
	}
}

func TestSearchReportsVectorStoreFailure(t *testing.T) {
	qd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer qd.Close()
	svc := NewService(newVectorStore(t, qd), newEmbeddingService(t, keywordEmbedder(t)))
	if _, _, err := svc.Search(context.Background(), "anything", 1); err == nil {
		t.Error("Search with Qdrant failing: no error")
	}
}
