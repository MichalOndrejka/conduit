// Package memory is the Go port of app/memory/service.py: stores and
// retrieves LLM experience entries in Qdrant.
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
)

const Collection = models.CollectionExperience

type Service struct {
	store     *rag.VectorStore
	embedding *rag.EmbeddingService
}

func NewService(store *rag.VectorStore, embedding *rag.EmbeddingService) *Service {
	return &Service{store: store, embedding: embedding}
}

// ── Write ──────────────────────────────────────────────────────────────────

// rollbackTimeout bounds removing an entry whose write failed.
const rollbackTimeout = 10 * time.Second

// Remember embeds situation and stores situation+guidance. Returns the entry UUID.
func (s *Service) Remember(ctx context.Context, situation, guidance string) (string, error) {
	entryID := uuid.NewString()
	vector, err := s.embedding.Embed(ctx, situation)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()

	point := rag.Point{
		ID:     entryID,
		Vector: vector,
		Payload: map[string]any{
			models.PayloadText:           situation,
			models.PropKey("guidance"):   guidance,
			models.PayloadIndexedAtMs:    now.UnixMilli(),
			models.PropKey("created_at"): now.Format(time.RFC3339Nano),
		},
	}
	err = s.store.Upsert(ctx, Collection, []rag.Point{point})
	if errors.Is(err, rag.ErrCollectionNotFound) {
		// Startup and the Qdrant health probe create every collection; this
		// covers one wiped since the last probe. Size it from the vector, as
		// the indexer does for sources.
		if err = s.store.CreateCollection(ctx, Collection, len(vector)); err == nil {
			err = s.store.Upsert(ctx, Collection, []rag.Point{point})
		}
	}
	if err != nil {
		log.Printf("warning: upsert failed for experience %s — rolling back", entryID)
		// Not under ctx: the write may have failed because ctx was cancelled.
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if rbErr := s.store.DeleteByIDs(rbCtx, Collection, []string{entryID}); rbErr != nil {
			log.Printf("error: rolling back experience %s also failed, so it may be stored: %v", entryID, rbErr)
		}
		return "", err
	}
	return entryID, nil
}

// ── Read ───────────────────────────────────────────────────────────────────

type ExperienceHit struct {
	Situation string  `json:"situation"`
	Guidance  string  `json:"guidance"`
	Score     float64 `json:"score"`
}

// Retrieve does semantic search over situations; returns matching guidance entries.
func (s *Service) Retrieve(ctx context.Context, query string, topK int) ([]ExperienceHit, error) {
	vector, err := s.embedding.Embed(ctx, query)
	if err != nil {
		return nil, err
	}
	points, err := s.store.Search(ctx, Collection, vector, topK, 0, nil, nil)
	if err != nil {
		return nil, err
	}
	results := make([]ExperienceHit, 0, len(points))
	for _, p := range points {
		results = append(results, ExperienceHit{
			Situation: payloadString(p.Payload, models.PayloadText),
			Guidance:  payloadString(p.Payload, models.PropKey("guidance")),
			Score:     round3(p.Score),
		})
	}
	return results, nil
}

type Entry struct {
	ID        string `json:"id"`
	Situation string `json:"situation"`
	Guidance  string `json:"guidance"`
	CreatedAt string `json:"created_at"`
	// Score is the similarity to the query, in a Search result only.
	Score float64 `json:"score,omitempty"`
}

// GetAllPaginated returns a page of experience entries for the UI, newest first.
func (s *Service) GetAllPaginated(
	ctx context.Context, limit int, offset json.RawMessage,
) ([]Entry, json.RawMessage, error) {
	points, next, err := s.store.Scroll(ctx, Collection, nil, limit, offset, false)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]Entry, 0, len(points))
	for _, p := range points {
		entries = append(entries, Entry{
			ID:        rag.IDString(p.ID),
			Situation: payloadString(p.Payload, models.PayloadText),
			Guidance:  payloadString(p.Payload, models.PropKey("guidance")),
			CreatedAt: payloadString(p.Payload, models.PropKey("created_at")),
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].CreatedAt > entries[j].CreatedAt })
	return entries, next, nil
}

// PageSize is how many entries Recent and Search return per page.
const PageSize = 20

// MaxRecentPage caps how deep Recent pages: Qdrant can't combine order_by
// with an offset, so page n re-reads n pages' worth of entries. Search
// reaches any entry.
const MaxRecentPage = 50

// ErrPageTooDeep reports a Recent page past MaxRecentPage.
var ErrPageTooDeep = fmt.Errorf("only the newest %d experiences can be browsed — search to find older ones", PageSize*MaxRecentPage)

// Recent returns page (1-based) of the entries, newest first across every
// page; hasMore reports whether a further page exists.
func (s *Service) Recent(ctx context.Context, page int) (entries []Entry, hasMore bool, err error) {
	if page < 1 {
		page = 1
	}
	if page > MaxRecentPage {
		return nil, false, ErrPageTooDeep
	}
	order := rag.OrderBy{Key: models.PayloadIndexedAtMs, Desc: true, Schema: "integer"}
	points, err := s.store.ScrollSorted(ctx, Collection, nil, page*PageSize+1, order)
	if err != nil {
		return nil, false, err
	}
	start := (page - 1) * PageSize
	if start >= len(points) {
		return []Entry{}, false, nil
	}
	end := min(page*PageSize, len(points))
	entries = make([]Entry, 0, end-start)
	for _, p := range points[start:end] {
		entries = append(entries, entryOf(rag.IDString(p.ID), p.Payload))
	}
	return entries, len(points) > end, nil
}

// Search returns page (1-based) of the entries whose situation is closest
// in meaning to query, best match first, each with its similarity score.
func (s *Service) Search(ctx context.Context, query string, page int) (entries []Entry, hasMore bool, err error) {
	if page < 1 {
		page = 1
	}
	vector, err := s.embedding.Embed(ctx, query)
	if err != nil {
		return nil, false, err
	}
	points, err := s.store.Search(ctx, Collection, vector, PageSize+1, (page-1)*PageSize, nil, nil)
	if err != nil {
		return nil, false, err
	}
	hasMore = len(points) > PageSize
	if hasMore {
		points = points[:PageSize]
	}
	entries = make([]Entry, 0, len(points))
	for _, p := range points {
		e := entryOf(rag.IDString(p.ID), p.Payload)
		e.Score = round3(p.Score)
		entries = append(entries, e)
	}
	return entries, hasMore, nil
}

// Date is the day the entry was stored (YYYY-MM-DD), or "" if unknown.
func (e Entry) Date() string {
	t, err := time.Parse(time.RFC3339Nano, e.CreatedAt)
	if err != nil {
		return ""
	}
	return t.Format(time.DateOnly)
}

func entryOf(id string, payload map[string]any) Entry {
	return Entry{
		ID:        id,
		Situation: payloadString(payload, models.PayloadText),
		Guidance:  payloadString(payload, models.PropKey("guidance")),
		CreatedAt: payloadString(payload, models.PropKey("created_at")),
	}
}

// ── Delete / count ──────────────────────────────────────────────────────────

func (s *Service) Delete(ctx context.Context, entryID string) error {
	return s.store.DeleteByIDs(ctx, Collection, []string{entryID})
}

func (s *Service) Count(ctx context.Context) int {
	return s.store.PointsCount(ctx, Collection)
}

// ── helpers ─────────────────────────────────────────────────────────────────

func payloadString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	if v, ok := payload[key].(string); ok {
		return v
	}
	if v, ok := payload[key]; ok && v != nil {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

func round3(f float64) float64 {
	return float64(int(f*1000+0.5)) / 1000
}
