// Package mcptools is the Go port of app/mcp_tools/tools.py: registers the
// seven collection search tools and the two experience-memory tools on an MCP
// server (mark3labs/mcp-go, streamable HTTP transport).
package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/MichalOndrejka/conduit/internal/memory"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/stats"
)

// chunkQuery is one mode of the "request" oneOf parameter every search tool
// accepts. resolve runs the query and builds the full JSON-able response
// payload itself, so the tool handler never branches on which mode was
// requested — that's decided once, when parseChunkQuery picks the concrete
// type.
type chunkQuery interface {
	resolve(ctx context.Context, search *rag.SearchService, collection string) (map[string]any, error)
}

// semanticSearchRequest is request.mode == "semantic_search": today's ranked
// vector search, returning up to a page's worth of the most relevant matches
// per call (see rag.PageSize).
type semanticSearchRequest struct {
	Query   string
	Page    int
	Filters []rag.FieldCondition
}

func (q semanticSearchRequest) resolve(ctx context.Context, search *rag.SearchService, collection string) (map[string]any, error) {
	results, hasMore, err := search.Search(ctx, collection, q.Query, q.Page, q.Filters)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"results": results, "page": q.Page, "has_more": hasMore}
	if len(results) == 0 {
		payload["results"] = []any{}
		if q.Page == 1 {
			payload["note"] = "No data embedded for this query — the source may not be synced yet, or nothing matched."
		} else {
			payload["note"] = fmt.Sprintf("No further matches beyond page %d — this was the last page.", q.Page-1)
		}
	}
	return payload, nil
}

// retrieveChunkRequest is request.mode == "retrieve_chunk": a deterministic
// fetch of one exact chunk by source_doc_id + chunk_index — no embedding
// call, so it can reliably walk to the chunk before/after a search hit that
// got cut off.
type retrieveChunkRequest struct {
	SourceDocID string
	ChunkIndex  int
}

func (q retrieveChunkRequest) resolve(ctx context.Context, search *rag.SearchService, collection string) (map[string]any, error) {
	result, found, err := search.GetChunk(ctx, collection, q.SourceDocID, q.ChunkIndex)
	if err != nil {
		return nil, err
	}
	if !found {
		return map[string]any{
			"results": []any{},
			"note": fmt.Sprintf(
				"No chunk at index %d for source_doc_id %q — check has_previous/has_next on the original result, "+
					"or this document may not be indexed under this collection.",
				q.ChunkIndex, q.SourceDocID),
		}, nil
	}
	return map[string]any{"results": []models.SearchResult{result}}, nil
}

// patternSearchRequest is request.mode == "pattern_search": a deterministic
// literal-substring or regex scan of chunk text — no embedding call, for
// exact matches semantic search can't guarantee (e.g. finding every usage of
// a method or identifier). Returns up to a page's worth of matches per call,
// same as semantic_search. Matcher is built once by parseChunkQuery so
// resolve doesn't need to know whether Pattern is literal or regex.
type patternSearchRequest struct {
	Pattern string
	Filters []rag.FieldCondition
	Page    int
	Matcher func(string) bool
}

func (q patternSearchRequest) resolve(ctx context.Context, search *rag.SearchService, collection string) (map[string]any, error) {
	results, hasMore, truncated, err := search.PatternSearch(ctx, collection, q.Matcher, q.Page, q.Filters)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"results": results, "page": q.Page, "has_more": hasMore}
	if truncated {
		// Said even when this page has results: matches past the scanned
		// chunks weren't seen, so has_more=false doesn't mean "that's all".
		payload["truncated"] = true
	}
	if len(results) == 0 {
		payload["results"] = []any{}
	}
	switch {
	case truncated && len(results) > 0:
		payload["note"] = fmt.Sprintf("The scan stopped after %d chunks, so further matches may exist beyond them — "+
			"narrow with filters (repository, path, …) to cover everything.", search.PatternScanLimit())
	case truncated:
		payload["note"] = fmt.Sprintf("No match for page %d within the first %d chunks scanned — the collection is "+
			"larger than one call scans. Narrow with filters (repository, path, …) and search again.", q.Page, search.PatternScanLimit())
	case len(results) == 0:
		switch {
		case q.Page == 1:
			payload["note"] = "No matches found for this pattern."
		default:
			payload["note"] = fmt.Sprintf("No further matches beyond page %d — this was the last page.", q.Page-1)
		}
	}
	return payload, nil
}

// parseChunkQuery decodes the required "request" argument into the concrete
// chunkQuery its "mode" field selects; fields are the filters the calling
// tool's collection supports.
func parseChunkQuery(args map[string]any, collection string, fields []filterField, sorts []sortField, me []string) (chunkQuery, error) {
	raw, ok := args["request"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf(`missing required "request" object argument`)
	}
	mode, _ := raw["mode"].(string)
	switch mode {
	case "semantic_search":
		query, ok := raw["query"].(string)
		if !ok || query == "" {
			return nil, fmt.Errorf(`request.query is required when mode is "semantic_search"`)
		}
		pageF, ok := raw["page"].(float64)
		if !ok {
			return nil, fmt.Errorf(`request.page is required when mode is "semantic_search"`)
		}
		page := int(pageF)
		if page < 1 {
			page = 1
		}
		filters, err := parseFiltersFor(raw["filters"], fields, me)
		if err != nil {
			return nil, err
		}
		return semanticSearchRequest{Query: query, Page: page, Filters: filters}, nil
	case "retrieve_chunk":
		docID, ok := raw["source_doc_id"].(string)
		if !ok || docID == "" {
			return nil, fmt.Errorf(`request.source_doc_id is required when mode is "retrieve_chunk"`)
		}
		idxF, ok := raw["chunk_index"].(float64)
		if !ok {
			return nil, fmt.Errorf(`request.chunk_index is required when mode is "retrieve_chunk"`)
		}
		return retrieveChunkRequest{SourceDocID: docID, ChunkIndex: int(idxF)}, nil
	case "pattern_search":
		pattern, ok := raw["pattern"].(string)
		if !ok || pattern == "" {
			return nil, fmt.Errorf(`request.pattern is required when mode is "pattern_search"`)
		}
		pageF, ok := raw["page"].(float64)
		if !ok {
			return nil, fmt.Errorf(`request.page is required when mode is "pattern_search"`)
		}
		page := int(pageF)
		if page < 1 {
			page = 1
		}
		filters, err := parseFiltersFor(raw["filters"], fields, me)
		if err != nil {
			return nil, err
		}
		useRegex, _ := raw["regex"].(bool)
		var matcher func(string) bool
		if useRegex {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("request.pattern is not a valid regular expression: %w", err)
			}
			matcher = re.MatchString
		} else {
			matcher = func(text string) bool { return strings.Contains(text, pattern) }
		}
		return patternSearchRequest{Pattern: pattern, Filters: filters, Page: page, Matcher: matcher}, nil
	case "list":
		return parseListRequest(raw, fields, sorts, me, collection)
	default:
		return nil, fmt.Errorf(`request.mode must be "semantic_search", "pattern_search", "list" or "retrieve_chunk", got %q`, mode)
	}
}

// requestParamSchema is a discriminated union (JSON Schema oneOf) of the
// three chunkQuery shapes above, keyed by a "mode" field; fields are the
// filters the tool's collection supports.
func requestParamSchema(fields []filterField, sorts []sortField, withList bool) map[string]any {
	schema := map[string]any{
		"description": `A ranked semantic search, an exact text/regex search, a sorted listing of documents, or a deterministic fetch of one exact chunk by ID.`,
		"oneOf": []any{
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":  map[string]any{"const": "semantic_search"},
					"query": map[string]any{"type": "string", "description": "Natural-language search query"},
					"page": map[string]any{"type": "number", "description": "Which page of ranked results to return, starting at 1 (the most relevant matches). " +
						"Call again with a higher page number to see the next batch of matches if these aren't sufficient. Start with 1."},
					"filters": filtersSchema(fields),
				},
				"required": []string{"mode", "query", "page"},
			},
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":          map[string]any{"const": "retrieve_chunk"},
					"source_doc_id": map[string]any{"type": "string", "description": "The source_doc_id field from a previous result returned by this tool"},
					"chunk_index": map[string]any{"type": "number", "description": "The chunk_index to fetch. Use the previous result's " +
						"chunk_index - 1 (or + 1) to walk to the previous (or next) chunk when has_previous/has_next is true."},
				},
				"required": []string{"mode", "source_doc_id", "chunk_index"},
			},
			map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode":    map[string]any{"const": "pattern_search"},
					"pattern": map[string]any{"type": "string", "description": "Literal text to find, or a regular expression when regex is true"},
					"regex": map[string]any{"type": "boolean", "description": "If true, interpret pattern as a Go RE2 regular expression instead " +
						"of a literal substring. Defaults to false."},
					"filters": filtersSchema(fields),
					"page": map[string]any{"type": "number", "description": "Which page of matches to return, starting at 1 (the first matches found, in " +
						"index order — not ranked). Call again with a higher page number to see the next batch of matches if these aren't sufficient. Start with 1."},
				},
				"required": []string{"mode", "pattern", "page"},
			},
		},
	}
	if withList {
		schema["oneOf"] = append(schema["oneOf"].([]any), listModeSchema(fields, sorts))
	}
	return schema
}

func withRequestParam(fields []filterField, sorts []sortField) mcp.ToolOption {
	return func(t *mcp.Tool) {
		t.InputSchema.Properties["request"] = requestParamSchema(fields, sorts, true)
		t.InputSchema.Required = append(t.InputSchema.Required, "request")
	}
}

// RegisterTools registers all MCP tools. Called once at startup.
func RegisterTools(s *server.MCPServer, search *rag.SearchService, mem *memory.Service) {

	// ── Knowledge search tools ─────────────────────────────────────────────
	// request.mode="semantic_search" returns a page's worth of the most
	// relevant matches — the rest of the ranked list is reachable by paging,
	// never dumped in one response. request.mode="retrieve_chunk" fetches one
	// exact chunk of a document by ID (see chunk_index/has_previous/has_next on any
	// result) — deterministic, no embedding call, for walking to a chunk that
	// got cut off by the chunker. request.mode="pattern_search" is a
	// deterministic literal/regex text scan — no embedding call, no ranking —
	// for exact matches semantic search can't guarantee, such as finding
	// every usage of a method or identifier.
	const requestModeNote = ` Pass request={"mode":"semantic_search","query":...,"page":1} for a ranked search — each ` +
		`call returns a page of the top matches; call again with a higher page number for the next batch. ` +
		`Each result includes chunk_index/total_chunks and has_previous/has_next; if a match looks cut off, pass ` +
		`request={"mode":"retrieve_chunk","source_doc_id":...,"chunk_index":...} (from the result, chunk_index ± 1) ` +
		`to fetch the exact adjacent chunk. For an exact/deterministic text or regex match — e.g. finding all usages ` +
		`of a method or identifier — pass request={"mode":"pattern_search","pattern":...,"page":1} ` +
		`(add "regex":true to treat pattern as a Go RE2 regular expression); page through further matches the ` +
		`same way as semantic_search. Both search modes accept an optional "filters" object to narrow results by ` +
		`source-system fields — e.g. "filters":{"project":"Payments","repository":"api"} — see the schema for ` +
		`the fields this tool supports; result properties (project, repository, state, …) show the values ` +
		`available. When a result refers to another item by its id — a work item #1234, a commit SHA — open it ` +
		`with the matching tool's id or commit filter rather than a semantic search, which may not surface it; ` +
		`pull requests (!45) and pipeline runs (build ids) are read live with search_pull_request and ` +
		`search_pipeline_run. When a result has properties.web_url, it is the browser link to the ` +
		`source item (work item, file, commit, wiki page) — cite it as a markdown link, e.g. [title](web_url), ` +
		`whenever you reference that result in an answer.`
	makeSearchTool := func(collection, name, description string) {
		fields, sorts := collectionFilters[collection], collectionSorts[collection]
		tool := mcp.NewTool(name,
			mcp.WithDescription(description+requestModeNote+listModeNote(sorts)),
			withRequestParam(fields, sorts),
		)
		s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			query, err := parseChunkQuery(req.GetArguments(), collection, fields, sorts, search.Identities())
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			payload, err := query.resolve(ctx, search, collection)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			addAsOf(payload, search)
			recordSearch(ctx, collection, req.GetArguments(), query, payload)
			data, err := json.Marshal(payload)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(string(data)), nil
		})
	}

	makeSearchTool(models.CollectionBacklog, "search_backlog",
		"Semantic search over the backlog: bugs, tasks, defects and other tracked work (Azure DevOps work items, GitHub "+
			"issues) — requirements, user stories and test cases are in search_requirement. Each holds every field, a Links section (parent, "+
			"children, related items as #id; pull requests as !id; commits by SHA; builds by id) and the whole discussion. "+
			"Filter by id, project, type, state, iteration path, assignee or tags.")
	makeSearchTool(models.CollectionRequirements, "search_requirement",
		"Semantic search over requirements (features, user stories, epics, specifications) and test cases "+
			"with their steps. Narrow by work_item_type (e.g. Test Case) or by path for those kept as files.")
	makeSearchTool(models.CollectionSourceCode, "search_source_code",
		"Semantic search over production source code (classes, methods, functions). "+
			"Does not include test files — use search_test_code for tests.")
	makeSearchTool(models.CollectionTestCode, "search_test_code",
		"Semantic search over test code — unit tests, integration tests and specs. "+
			"Use this to find test coverage, test patterns, or examples of how code is tested.")
	makeSearchTool(models.CollectionDocumentation, "search_documentation",
		"Semantic search over wiki pages, repo documentation and uploaded documents.")
	makeSearchTool(models.CollectionCommits, "search_commit",
		"Semantic search over git commit history — each commit's message, author and complete code diff. "+
			"Filter by commit SHA, project, repository, author, changed path or author date.")

	// ── Experience tools ───────────────────────────────────────────────────

	retrieveTool := mcp.NewTool("experience_retrieve",
		mcp.WithDescription(
			"ALWAYS call this tool at the START of every new task, conversation, or user request. "+
				"It recalls relevant past experience: guidance on how to handle similar situations, "+
				"known mistakes and their fixes, user preferences, and decisions from previous sessions. "+
				"Returns guidance strings that should be followed for the current task. "+
				"Pass a query describing the current situation or task and page=1. Each call returns a page of the "+
				"most relevant entries; call again with a higher page number for the next batch. "+
				"Every time the user corrects you during the task, save the correction with experience_remember."),
		mcp.WithString("query", mcp.Required(),
			mcp.Description("Description of the current situation or task")),
		mcp.WithNumber("page", mcp.Required(),
			mcp.Description("Which page of ranked entries to return, starting at 1 (the most relevant entries). "+
				"Call again with a higher page number to see the next batch of entries if these aren't sufficient. Start with 1.")),
	)
	s.AddTool(retrieveTool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		query, err := req.RequireString("query")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		pageF, ok := req.GetArguments()["page"].(float64)
		if !ok {
			return mcp.NewToolResultError(`page is required`), nil
		}
		page := max(int(pageF), 1)
		results, hasMore, err := mem.Retrieve(ctx, query, page)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		if tc := stats.ToolCallFrom(ctx); tc != nil {
			tc.Query, tc.Page, tc.Results, tc.HasMore, tc.Counted = query, page, len(results), hasMore, true
			for _, r := range results {
				tc.Hits = append(tc.Hits, rag.Truncate(r.Situation, 200))
			}
		}
		payload := map[string]any{"experience": results, "page": page, "has_more": hasMore}
		if len(results) == 0 {
			payload["experience"] = []any{}
			if page == 1 {
				payload["note"] = "No relevant experience found."
			} else {
				payload["note"] = fmt.Sprintf("No further entries beyond page %d — this was the last page.", page-1)
			}
		}
		// Read with every task start, so the reminder is in context when a
		// correction comes — the description alone is many turns back by then.
		payload["remember"] = rememberReminder
		data, err := json.Marshal(payload)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return mcp.NewToolResultText(string(data)), nil
	})

	rememberTool := mcp.NewTool("experience_remember",
		mcp.WithDescription(
			"ALWAYS call this tool EVERY TIME the user corrects you — right away, in the same turn, before continuing "+
				"the task. A correction is anything that tells you that you got it wrong or should do it differently: "+
				"\"no, …\", \"that's wrong\", \"don't …\", \"use X instead\", \"I said …\", a rejected or reverted change, "+
				"a fixed answer, or a correction of a fact, name, preference or convention. Never let a correction go "+
				"unsaved, even a small one: the user should never have to correct the same thing twice in any future "+
				"session. Also call it when the user states a rule or preference (\"we always…\", \"never…\", "+
				"\"from now on…\", \"remember…\"). One lesson per call. "+
				"situation: when the lesson applies, in the words a future request would use "+
				"(e.g. \"writing a SQL migration for the billing database\"). "+
				"guidance: what to do instead, imperative and specific, including what was wrong "+
				"(e.g. \"Add a down migration; never drop a column in the same release that stops using it\"). "+
				"Store it here even if you also keep your own notes: experience_retrieve surfaces it for every agent "+
				"and session using Conduit."),
		mcp.WithString("situation", mcp.Required(),
			mcp.Description("When the lesson applies: the kind of task, request or context, in the words a future request would use")),
		mcp.WithString("guidance", mcp.Required(),
			mcp.Description("What to do instead next time — the user's correction as a specific, imperative instruction")),
	)
	s.AddTool(rememberTool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		situation, err := req.RequireString("situation")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		guidance, err := req.RequireString("guidance")
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		entryID, err := mem.Remember(ctx, situation, guidance)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		data, _ := json.Marshal(map[string]string{"status": "stored", "entry_id": entryID})
		return mcp.NewToolResultText(string(data)), nil
	})
}

// recordSearch adds a search call's details to the stats record, when stats
// are on: what was asked, with which filters, and how many results came back.
func recordSearch(ctx context.Context, collection string, args map[string]any, query chunkQuery, payload map[string]any) {
	tc := stats.ToolCallFrom(ctx)
	if tc == nil {
		return
	}
	tc.Collection, tc.Counted = collection, true
	switch q := query.(type) {
	case semanticSearchRequest:
		tc.Query, tc.Page = q.Query, q.Page
	case patternSearchRequest:
		tc.Query, tc.Page = q.Pattern, q.Page
	case retrieveChunkRequest:
		tc.Query = fmt.Sprintf("%s #%d", q.SourceDocID, q.ChunkIndex)
	}
	if raw, ok := args["request"].(map[string]any); ok {
		if f, ok := raw["filters"].(map[string]any); ok {
			tc.Filters = map[string][]string{}
			for field, v := range f {
				switch t := v.(type) {
				case string:
					tc.Filters[field] = []string{t}
				case []any:
					for _, x := range t {
						if s, ok := x.(string); ok {
							tc.Filters[field] = append(tc.Filters[field], s)
						}
					}
				}
			}
		}
	}
	switch r := payload["results"].(type) {
	case []models.SearchResult:
		tc.Results = len(r)
	case []any:
		tc.Results = len(r)
	}
	tc.HasMore, _ = payload["has_more"].(bool)
}

// rememberReminder rides on every experience_retrieve response.
const rememberReminder = "Every time the user corrects you during this task, call experience_remember right away " +
	"with the correction, so it is never needed twice."
