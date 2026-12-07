// Search service — Go port of app/rag/search.py.
package rag

import (
	"context"
	"encoding/json"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

// SourceLister is the slice of store.SourceConfigStore that SearchService
// needs to keep disabled sources out of results — kept minimal to avoid
// internal/rag depending on the rest of internal/store's surface.
type SourceLister interface {
	ListAll() ([]models.SourceDefinition, error)
}

type SearchService struct {
	store     *VectorStore
	embedding *EmbeddingService
	sources   SourceLister
	cfg       *config.AppConfig // nil: defaults
}

func NewSearchService(store *VectorStore, embedding *EmbeddingService, sources SourceLister) *SearchService {
	return &SearchService{store: store, embedding: embedding, sources: sources}
}

// SetConfig makes the service read its tunables (the pattern scan limit)
// from cfg on every call, so a Settings change applies without a restart.
func (s *SearchService) SetConfig(cfg *config.AppConfig) { s.cfg = cfg }

// PatternScanLimit is how many chunks one PatternSearch call scans (see
// config.AppConfig.PatternScanLimit; the default without a config).
func (s *SearchService) PatternScanLimit() int { return s.cfg.PatternScanLimit() }

// PageSize is the number of matches Search, PatternSearch and the
// experience_retrieve tool (memory.Service.Retrieve) return per page. 5 balances giving the caller enough of the ranked list to actually
// notice a lower-ranked match (rather than treating page 1's top hit as the
// whole answer) against the response staying a manageable size — at the
// default ~2000-char chunk size that's roughly 2500 tokens per call.
// Callers page to the next batch with a higher page number.
const PageSize = 5

// excludedSourceIDs lists the disabled sources to keep out of results,
// shared by Search and PatternSearch.
func (s *SearchService) excludedSourceIDs() []string {
	var excludeSourceIDs []string
	if s.sources != nil {
		if all, err := s.sources.ListAll(); err == nil {
			for _, src := range all {
				if src.Disabled {
					excludeSourceIDs = append(excludeSourceIDs, src.ID)
				}
			}
		}
	}
	return excludeSourceIDs
}

// Search returns up to PageSize ranked matches for page (1-based; values
// below 1 are treated as 1). hasMore reports whether a further page exists.
func (s *SearchService) Search(
	ctx context.Context, collection, query string, page int, must []FieldCondition,
) (results []models.SearchResult, hasMore bool, err error) {
	if page < 1 {
		page = 1
	}
	vector, err := s.embedding.Embed(ctx, query)
	if err != nil {
		return nil, false, err
	}
	offset := (page - 1) * PageSize
	points, err := s.store.Search(ctx, collection, vector, PageSize+1, offset, must, s.excludedSourceIDs())
	if err != nil {
		return nil, false, err
	}
	hasMore = len(points) > PageSize
	if hasMore {
		points = points[:PageSize]
	}
	results = make([]models.SearchResult, 0, len(points))
	for _, p := range points {
		results = append(results, PointToSearchResult(p))
	}
	return results, hasMore, nil
}

// GetChunk fetches one specific chunk of a document by exact point ID — a
// deterministic lookup, not a semantic search, so no embedding call is made.
// Pass the source_doc_id and chunk_index from a prior SearchResult (adjusted
// by ±1) to walk to the previous/next chunk of the same document. found is
// false when no chunk exists at that index (e.g. chunkIndex is out of range).
func (s *SearchService) GetChunk(ctx context.Context, collection, sourceDocID string, chunkIndex int) (result models.SearchResult, found bool, err error) {
	if chunkIndex < 0 {
		return models.SearchResult{}, false, nil
	}
	points, err := s.store.Retrieve(ctx, collection, []string{makeChunkID(sourceDocID, chunkIndex)})
	if err != nil {
		return models.SearchResult{}, false, err
	}
	if len(points) == 0 && chunkIndex == 0 {
		// Single-chunk documents are stored under the plain doc ID rather
		// than the "<docID>_chunk_0" form — try that shape too.
		points, err = s.store.Retrieve(ctx, collection, []string{makeID(sourceDocID)})
		if err != nil {
			return models.SearchResult{}, false, err
		}
	}
	if len(points) == 0 {
		return models.SearchResult{}, false, nil
	}
	p := points[0]
	return PointToSearchResult(ScoredPoint{ID: p.ID, Payload: p.Payload}), true, nil
}

// patternScrollBatch is the page size PatternSearch requests from Qdrant on
// each Scroll call while looking for matches.
const patternScrollBatch = 1000

// PatternSearch scans a collection's chunk text for matches against match —
// a literal-substring or regex predicate built by the caller — rather than
// running a semantic/embedding search. Like Search, it returns up to
// PageSize matches per page (1-based; values below 1 are treated as 1) and
// hasMore reports whether a further match exists.
//
// The scan reads only each chunk's text, in batches of patternScrollBatch;
// the full payload is then fetched for just the matches on the requested
// page. There's no way to ask Qdrant to jump to a given page of matches —
// the text is matched client-side — so every call re-scans from the start
// up to page+1 matches (or PatternScanLimit chunks, whichever comes first).
// truncated is true when the scan stopped at that cap: matches beyond it
// weren't seen, whether or not this page has results.
func (s *SearchService) PatternSearch(
	ctx context.Context, collection string, match func(string) bool, page int, must []FieldCondition,
) (results []models.SearchResult, hasMore, truncated bool, err error) {
	if page < 1 {
		page = 1
	}
	filter := buildFilter(must, s.excludedSourceIDs())
	need := page*PageSize + 1

	var matchIDs []string
	var offset json.RawMessage
	scanned := 0
	limit := s.PatternScanLimit()
	for len(matchIDs) < need {
		batch := min(patternScrollBatch, limit-scanned)
		points, next, err := s.store.ScrollFields(ctx, collection, filter, batch, offset, []string{models.PayloadText})
		if err != nil {
			return nil, false, false, err
		}
		for _, p := range points {
			scanned++
			text, _ := p.Payload[models.PayloadText].(string)
			if match(text) {
				matchIDs = append(matchIDs, IDString(p.ID))
				if len(matchIDs) >= need {
					break
				}
			}
		}
		if len(matchIDs) >= need || next == nil {
			break
		}
		if scanned >= limit {
			truncated = true
			break
		}
		offset = next
	}

	hasMore = len(matchIDs) > page*PageSize
	start := (page - 1) * PageSize
	if start >= len(matchIDs) {
		return []models.SearchResult{}, false, truncated, nil
	}
	pageIDs := matchIDs[start:min(page*PageSize, len(matchIDs))]
	points, err := s.store.Retrieve(ctx, collection, pageIDs)
	if err != nil {
		return nil, false, false, err
	}
	byID := make(map[string]ScrolledPoint, len(points))
	for _, p := range points {
		byID[IDString(p.ID)] = p
	}
	results = make([]models.SearchResult, 0, len(pageIDs))
	for _, id := range pageIDs {
		if p, ok := byID[id]; ok { // gone since the scan (a re-sync): skip it
			results = append(results, PointToSearchResult(ScoredPoint{ID: p.ID, Payload: p.Payload}))
		}
	}
	return results, hasMore, truncated, nil
}
