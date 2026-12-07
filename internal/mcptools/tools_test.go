package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/memory"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
)

// fakeQdrant is a minimal Qdrant stand-in covering the three endpoints the
// search and experience tools exercise: search (points/query), upsert, and
// delete-by-ids (the Remember rollback path).
type fakeQdrant struct {
	mu sync.Mutex

	searchPoints   []map[string]any // returned verbatim from points/query, unless searchErr
	searchErr      bool
	lastSearchBody map[string]any

	upsertErr      bool
	upsertCalls    int
	lastUpsertBody map[string]any

	deleteCalls [][]string

	retrievePoints   []map[string]any // returned verbatim from the points-retrieve endpoint
	lastRetrieveBody map[string]any

	scrollPoints        []map[string]any // returned verbatim from the points/scroll endpoint
	scrollErr           bool
	scrollNeverExhausts bool // always returns a non-nil next_page_offset, for scan-cap tests
	scrollCalls         int
	lastScrollBody      map[string]any
}

func (q *fakeQdrant) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		defer q.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points/query"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			q.lastSearchBody = body
			if q.searchErr {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("search boom"))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"points": q.searchPoints},
			})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/points"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			q.lastUpsertBody = body
			q.upsertCalls++
			if q.upsertErr {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("upsert boom"))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points/delete"):
			var body struct {
				Points []string `json:"points"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			q.deleteCalls = append(q.deleteCalls, body.Points)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points/scroll"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			q.lastScrollBody = body
			if q.scrollErr {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("scroll boom"))
				return
			}
			q.scrollCalls++
			result := map[string]any{"points": q.scrollPoints}
			if q.scrollNeverExhausts {
				// A full page of copies, as a large collection returns.
				limit, _ := body["limit"].(float64)
				page := make([]map[string]any, 0, int(limit))
				for i := 0; i < int(limit); i++ {
					idx := (q.scrollCalls-1)*int(limit) + i
					p := q.scrollPoints[idx%len(q.scrollPoints)]
					page = append(page, map[string]any{"id": fmt.Sprintf("%v-%d", p["id"], idx), "payload": p["payload"]})
				}
				result["points"] = page
				result["next_page_offset"] = strconv.Itoa(q.scrollCalls)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": result})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/points"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			q.lastRetrieveBody = body
			if q.retrievePoints == nil {
				// A pattern search fetches the matches its scan found: serve
				// them from the scroll points.
				ids, _ := body["ids"].([]any)
				var out []map[string]any
				for _, id := range ids {
					for _, p := range q.scrollPoints {
						if fmt.Sprint(p["id"]) == fmt.Sprint(id) || strings.HasPrefix(fmt.Sprint(id), fmt.Sprint(p["id"])+"-") {
							out = append(out, map[string]any{"id": id, "payload": p["payload"]})
						}
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"result": out})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": q.retrievePoints})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		}
	}
}

func fixedEmbedHandler(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"embedding": []float32{0.1, 0.2, 0.3}}},
		})
	}
}

// setup wires a real *server.MCPServer with RegisterTools against a real
// rag.SearchService/memory.Service backed by httptest fakes, matching how
// cmd/conduit/main.go wires these — the only substitution is HTTP endpoints.
func setup(t *testing.T, qd *fakeQdrant, embedHandler http.HandlerFunc) (*server.MCPServer, context.Context) {
	t.Helper()
	if embedHandler == nil {
		embedHandler = fixedEmbedHandler(0, "")
	}
	embedSrv := httptest.NewServer(embedHandler)
	t.Cleanup(embedSrv.Close)

	qdSrv := httptest.NewServer(qd.handler())
	t.Cleanup(qdSrv.Close)

	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 8192
	cfg.Qdrant.URL = qdSrv.URL

	vectors := rag.NewVectorStore(cfg)
	embedding := rag.NewEmbeddingService(cfg)
	search := rag.NewSearchService(vectors, embedding, nil)
	mem := memory.NewService(vectors, embedding)

	s := server.NewMCPServer("test", "0.0.0")
	RegisterTools(s, search, mem)
	return s, context.Background()
}

// callTool drives a registered tool through the real JSON-RPC "tools/call"
// path (server.HandleMessage), the same entry point a real MCP client uses.
func callTool(t *testing.T, s *server.MCPServer, ctx context.Context, name string, args map[string]any) mcp.CallToolResult {
	t.Helper()
	msg := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	respMsg := s.HandleMessage(ctx, raw)
	resp, ok := respMsg.(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("expected mcp.JSONRPCResponse, got %T: %+v", respMsg, respMsg)
	}
	result, ok := resp.Result.(mcp.CallToolResult)
	if !ok {
		t.Fatalf("expected mcp.CallToolResult, got %T: %+v", resp.Result, resp.Result)
	}
	return result
}

func resultText(t *testing.T, result mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	tc, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("expected mcp.TextContent, got %T", result.Content[0])
	}
	return tc.Text
}

func TestRegisterToolsListsAllTools(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	msg := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	respMsg := s.HandleMessage(ctx, raw)
	resp, ok := respMsg.(mcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("expected mcp.JSONRPCResponse, got %T", respMsg)
	}
	result, ok := resp.Result.(mcp.ListToolsResult)
	if !ok {
		t.Fatalf("expected mcp.ListToolsResult, got %T", resp.Result)
	}

	got := map[string]bool{}
	for _, tool := range result.Tools {
		got[tool.Name] = true
	}
	want := []string{
		"search_backlog", "search_requirement", "search_source_code",
		"search_test_code", "search_documentation",
		"search_commit", "experience_retrieve", "experience_remember",
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("tool %q not registered", name)
		}
	}
	if len(result.Tools) != len(want) {
		t.Errorf("got %d registered tools, want %d: %v", len(result.Tools), len(want), got)
	}
}

func TestSearchToolReturnsResults(t *testing.T) {
	qd := &fakeQdrant{searchPoints: []map[string]any{
		{"id": "p1", "score": 0.87, "payload": map[string]any{"text": "hit text"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "some bug", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"results"`
		Page    int  `json:"page"`
		HasMore bool `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 1 || payload.Results[0].ID != "p1" || payload.Results[0].Text != "hit text" {
		t.Errorf("Results = %+v, want one hit with id=p1 text=%q", payload.Results, "hit text")
	}
	if payload.Page != 1 {
		t.Errorf("Page = %d, want 1", payload.Page)
	}
	if payload.HasMore {
		t.Error("HasMore = true, want false (only one point returned by the fake)")
	}
}

func TestSearchToolClampsNonPositivePageToOne(t *testing.T) {
	qd := &fakeQdrant{searchPoints: []map[string]any{
		{"id": "p1", "score": 0.87, "payload": map[string]any{"text": "hit text"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "some bug", "page": float64(0),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Page int `json:"page"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Page != 1 {
		t.Errorf("Page = %d, want 1 (a non-positive page should be clamped)", payload.Page)
	}
}

func TestSearchToolNoResultsReturnsNote(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_documentation", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "nothing matches", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []any  `json:"results"`
		Note    string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 0 {
		t.Errorf("Results = %v, want empty", payload.Results)
	}
	wantNote := "No data embedded for this query — the source may not be synced yet, or nothing matched."
	if payload.Note != wantNote {
		t.Errorf("Note = %q, want %q", payload.Note, wantNote)
	}
}

func TestSearchToolMissingRequestArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing request argument")
	}
	if got := resultText(t, result); !strings.Contains(got, `"request"`) {
		t.Errorf("error text = %q, want it to mention the missing request argument", got)
	}
}

func TestSearchToolMissingQueryArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{
		"request": map[string]any{"mode": "semantic_search", "page": float64(1)},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing query argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "request.query") {
		t.Errorf("error text = %q, want it to mention the missing query argument", got)
	}
}

func TestSearchToolMissingPageArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{
		"request": map[string]any{"mode": "semantic_search", "query": "some bug"},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing page argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "request.page") {
		t.Errorf("error text = %q, want it to mention the missing page argument", got)
	}
}

func TestSearchToolUnknownModeErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{
		"request": map[string]any{"mode": "bogus"},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for unknown mode")
	}
	if got := resultText(t, result); !strings.Contains(got, "mode") {
		t.Errorf("error text = %q, want it to mention the invalid mode", got)
	}
}

func TestSearchToolEmbeddingFailurePropagatesAsToolError(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, fixedEmbedHandler(http.StatusInternalServerError, "embed down"))

	result := callTool(t, s, ctx, "search_commit", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "anything", "page": float64(1),
	}})
	if !result.IsError {
		t.Fatal("expected IsError=true when the embedding backend fails")
	}
	if got := resultText(t, result); !strings.Contains(got, "500") {
		t.Errorf("error text = %q, want it to surface the HTTP 500 from the embedding call", got)
	}
}

func TestSearchToolFiltersArePlumbedToQdrant(t *testing.T) {
	qd := &fakeQdrant{}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_commit", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "login flow", "page": float64(3),
		"filters": map[string]any{
			"project":    "Payments",
			"repository": []any{"API", "web"},
			"path":       `\src\Auth\`,
			"since":      "2024-01-01",
			"until":      "2024-01-31",
		},
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	qd.mu.Lock()
	body := qd.lastSearchBody
	qd.mu.Unlock()
	// page 3 with pageSize 5 → offset 10 (skip pages 1–2), limit 6 (fetch page 3's
	// 5 results plus one lookahead to know whether a further page exists).
	if got := body["limit"]; got != float64(6) {
		t.Errorf("limit = %v, want 6", got)
	}
	if got := body["offset"]; got != float64(10) {
		t.Errorf("offset = %v, want 10", got)
	}
	filter, ok := body["filter"].(map[string]any)
	if !ok {
		t.Fatalf("filter missing or wrong shape in search body: %+v", body)
	}
	must, _ := filter["must"].([]any)
	conds := map[string]map[string]any{}
	for _, c := range must {
		m := c.(map[string]any)
		conds[m["key"].(string)] = m
	}
	if len(conds) != 4 {
		t.Fatalf("filter.must = %+v, want 4 conditions (path, project, repository, date)", must)
	}
	match := func(key string) map[string]any {
		m, _ := conds[key]["match"].(map[string]any)
		return m
	}
	if got := match("f_project")["value"]; got != "payments" {
		t.Errorf("project match = %v, want lower-cased %q", got, "payments")
	}
	if got := match("f_path")["value"]; got != "src/auth" {
		t.Errorf("path match = %v, want normalized %q", got, "src/auth")
	}
	if got, _ := match("f_repository")["any"].([]any); len(got) != 2 || got[0] != "api" || got[1] != "web" {
		t.Errorf("repository match-any = %v, want [api web]", got)
	}
	rng, _ := conds["f_date"]["range"].(map[string]any)
	if rng["gte"] != float64(1704067200) || rng["lte"] != float64(1706745599) {
		t.Errorf("date range = %v, want 2024-01-01T00:00:00Z..2024-01-31T23:59:59Z", rng)
	}
}

func TestSearchToolRejectsFilterNotSupportedByCollection(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	// "state" is a work item field — source code has no such thing.
	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "x", "page": float64(1),
		"filters": map[string]any{"state": "Active"},
	}})
	if !result.IsError {
		t.Fatal("expected IsError=true for an unsupported filter")
	}
	got := resultText(t, result)
	if !strings.Contains(got, `"state"`) || !strings.Contains(got, "repository") {
		t.Errorf("error text = %q, want it to name the bad filter and list supported ones", got)
	}
}

func TestSearchToolRejectsBadFilterDate(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_commit", map[string]any{"request": map[string]any{
		"mode": "semantic_search", "query": "x", "page": float64(1),
		"filters": map[string]any{"since": "last tuesday"},
	}})
	if !result.IsError || !strings.Contains(resultText(t, result), "not a YYYY-MM-DD") {
		t.Fatalf("expected a since date error, got %s", resultText(t, result))
	}
}

// Work item sources are already scoped to their area paths, and work items
// aren't searched by date — neither is a work item filter.
func TestWorkItemSearchRejectsAreaPathAndDateFilters(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	for _, f := range []string{"area_path", "since", "until"} {
		result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
			"mode": "semantic_search", "query": "x", "page": float64(1),
			"filters": map[string]any{f: "2024-01-01"},
		}})
		if !result.IsError || !strings.Contains(resultText(t, result), "unknown filter") {
			t.Errorf("filter %q: expected an unknown filter error, got %s", f, resultText(t, result))
		}
	}
}

func TestPatternSearchFiltersArePlumbedToQdrant(t *testing.T) {
	qd := &fakeQdrant{}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "NullReference", "page": float64(1),
		"filters": map[string]any{"iteration_path": "Payments/Sprint 3", "state": "Active"},
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	qd.mu.Lock()
	body := qd.lastScrollBody
	qd.mu.Unlock()
	filter, _ := body["filter"].(map[string]any)
	must, _ := filter["must"].([]any)
	if len(must) != 2 {
		t.Fatalf("scroll filter.must = %v, want 2 conditions", must)
	}
	iter := must[0].(map[string]any)
	if iter["key"] != "f_iteration_path" || iter["match"].(map[string]any)["value"] != `payments\sprint 3` {
		t.Errorf("iteration condition = %v, want f_iteration_path = %q", iter, `payments\sprint 3`)
	}
}

func TestSearchToolSchemasExposeOnlyRelevantFilters(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)
	resp := s.HandleMessage(ctx, []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	filterProps := func(tool string) map[string]any {
		for _, tl := range list.Result.Tools {
			if tl.Name != tool {
				continue
			}
			req := tl.InputSchema["properties"].(map[string]any)["request"].(map[string]any)
			semantic := req["oneOf"].([]any)[0].(map[string]any)
			filters := semantic["properties"].(map[string]any)["filters"].(map[string]any)
			return filters["properties"].(map[string]any)
		}
		t.Fatalf("tool %s not registered", tool)
		return nil
	}

	commit := filterProps("search_commit")
	for _, f := range []string{"project", "repository", "author", "path", "since", "until"} {
		if _, ok := commit[f]; !ok {
			t.Errorf("search_commit missing filter %q", f)
		}
	}
	if _, ok := commit["state"]; ok {
		t.Error("search_commit must not offer the work item filter \"state\"")
	}
	// Branches and tags are both versions: one version filter, no branch
	// filter.
	for _, tool := range []string{"search_commit", "search_source_code", "search_test_code",
		"search_documentation", "search_requirement"} {
		if _, ok := filterProps(tool)["branch"]; ok {
			t.Errorf("%s must not offer a branch filter", tool)
		}
		if _, ok := filterProps(tool)["version"]; !ok {
			t.Errorf("%s lacks the version filter", tool)
		}
	}
	if _, ok := filterProps("search_backlog")["version"]; ok {
		t.Error("search_backlog must not offer the version filter")
	}
	// Every item another result can name by id is reachable by that id.
	for tool, field := range map[string]string{
		"search_backlog": "id", "search_requirement": "id",
		"search_commit": "commit",
	} {
		if filterProps(tool)[field] == nil {
			t.Errorf("%s lacks the %q lookup filter", tool, field)
		}
	}
	workItem := filterProps("search_backlog")
	if _, ok := workItem["repository"]; ok {
		t.Error("search_backlog must not offer the repo filter \"repository\"")
	}
	for _, tl := range list.Result.Tools {
		if strings.Contains(fmt.Sprint(tl.InputSchema), "source_name") {
			t.Errorf("tool %s still exposes source_name", tl.Name)
		}
	}
}

func TestSearchToolPagination(t *testing.T) {
	type paginationPayload struct {
		Results []any  `json:"results"`
		Page    int    `json:"page"`
		HasMore bool   `json:"has_more"`
		Note    string `json:"note"`
	}
	decode := func(t *testing.T, result mcp.CallToolResult) paginationPayload {
		t.Helper()
		var p paginationPayload
		if err := json.Unmarshal([]byte(resultText(t, result)), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("page 1 with a further match reports has_more", func(t *testing.T) {
		// pageSize+1 points lets Search see a lookahead match beyond the page.
		points := make([]map[string]any, 0, 6)
		for i := 1; i <= 6; i++ {
			points = append(points, map[string]any{
				"id": fmt.Sprintf("p%d", i), "score": 1.0 / float64(i),
				"payload": map[string]any{"text": fmt.Sprintf("match %d", i)},
			})
		}
		qd := &fakeQdrant{searchPoints: points}
		s, ctx := setup(t, qd, nil)
		p := decode(t, callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
			"mode": "semantic_search", "query": "x", "page": float64(1),
		}}))
		if len(p.Results) != 5 || p.Page != 1 || !p.HasMore {
			t.Errorf("got %+v, want 5 results, page 1, has_more true", p)
		}
	})

	t.Run("last page reports has_more false", func(t *testing.T) {
		// Fewer than pageSize points means the page is partially filled and final.
		qd := &fakeQdrant{searchPoints: []map[string]any{
			{"id": "p1", "score": 0.9, "payload": map[string]any{"text": "match 1"}},
			{"id": "p2", "score": 0.5, "payload": map[string]any{"text": "match 2"}},
		}}
		s, ctx := setup(t, qd, nil)
		p := decode(t, callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
			"mode": "semantic_search", "query": "x", "page": float64(2),
		}}))
		if len(p.Results) != 2 || p.Page != 2 || p.HasMore {
			t.Errorf("got %+v, want 2 results, page 2, has_more false", p)
		}
	})

	t.Run("paging past the last match returns the exhausted-page note", func(t *testing.T) {
		qd := &fakeQdrant{}
		s, ctx := setup(t, qd, nil)
		p := decode(t, callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
			"mode": "semantic_search", "query": "x", "page": float64(3),
		}}))
		if len(p.Results) != 0 || p.HasMore {
			t.Errorf("got %+v, want no results and has_more false", p)
		}
		want := "No further matches beyond page 2 — this was the last page."
		if p.Note != want {
			t.Errorf("Note = %q, want %q", p.Note, want)
		}
	})
}

func TestSearchToolRetrieveChunkReturnsResult(t *testing.T) {
	qd := &fakeQdrant{retrievePoints: []map[string]any{
		{"id": "chunk-2-id", "payload": map[string]any{
			"text": "chunk 2 text", "source_doc_id": "doc1", "chunk_index": "2", "total_chunks": "5",
		}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "retrieve_chunk", "source_doc_id": "doc1", "chunk_index": float64(2),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []models.SearchResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 1 {
		t.Fatalf("Results = %+v, want one chunk", payload.Results)
	}
	got := payload.Results[0]
	if got.Text != "chunk 2 text" || got.SourceDocID != "doc1" || got.ChunkIndex != 2 || got.TotalChunks != 5 {
		t.Errorf("got %+v, want text/source_doc_id/chunk_index/total_chunks to match the fetched chunk", got)
	}
	if !got.HasPrevious || !got.HasNext {
		t.Errorf("got HasPrevious=%v HasNext=%v, want both true for chunk 2 of 5", got.HasPrevious, got.HasNext)
	}
}

func TestSearchToolRetrieveChunkNotFoundReturnsNote(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "retrieve_chunk", "source_doc_id": "doc1", "chunk_index": float64(9),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []any  `json:"results"`
		Note    string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 0 {
		t.Errorf("Results = %v, want empty", payload.Results)
	}
	if !strings.Contains(payload.Note, "doc1") || !strings.Contains(payload.Note, "9") {
		t.Errorf("Note = %q, want it to mention the source_doc_id and chunk_index", payload.Note)
	}
}

func TestSearchToolRetrieveChunkDoesNotCallEmbedding(t *testing.T) {
	qd := &fakeQdrant{retrievePoints: []map[string]any{
		{"id": "chunk-0-id", "payload": map[string]any{"text": "only chunk", "source_doc_id": "doc1"}},
	}}
	s, ctx := setup(t, qd, fixedEmbedHandler(http.StatusInternalServerError, "embed down"))

	result := callTool(t, s, ctx, "search_backlog", map[string]any{"request": map[string]any{
		"mode": "retrieve_chunk", "source_doc_id": "doc1", "chunk_index": float64(0),
	}})
	if result.IsError {
		t.Fatalf("retrieve_chunk should not need the embedding backend: %s", resultText(t, result))
	}
}

func TestSearchToolRetrieveChunkBackendErrorPropagatesAsToolError(t *testing.T) {
	// setup's fakeQdrant only models a handful of endpoints and always
	// returns 200 for anything else (see its default case), so a Qdrant
	// failure on the retrieve endpoint specifically needs a raw httptest
	// server that fails every request instead.
	qdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("qdrant down"))
	}))
	defer qdSrv.Close()
	embedSrv := httptest.NewServer(fixedEmbedHandler(0, ""))
	defer embedSrv.Close()

	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 8192
	cfg.Qdrant.URL = qdSrv.URL
	vectors := rag.NewVectorStore(cfg)
	embedding := rag.NewEmbeddingService(cfg)
	search := rag.NewSearchService(vectors, embedding, nil)
	mem := memory.NewService(vectors, embedding)
	mcpServer := server.NewMCPServer("test", "0.0.0")
	RegisterTools(mcpServer, search, mem)

	result := callTool(t, mcpServer, context.Background(), "search_backlog", map[string]any{"request": map[string]any{
		"mode": "retrieve_chunk", "source_doc_id": "doc1", "chunk_index": float64(0),
	}})
	if !result.IsError {
		t.Fatal("expected IsError=true when the Qdrant backend fails")
	}
	if got := resultText(t, result); !strings.Contains(got, "500") {
		t.Errorf("error text = %q, want it to surface the HTTP 500 from Qdrant", got)
	}
}

func TestSearchToolMissingSourceDocIDArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{
		"request": map[string]any{"mode": "retrieve_chunk", "chunk_index": float64(0)},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing source_doc_id argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "source_doc_id") {
		t.Errorf("error text = %q, want it to mention the missing source_doc_id argument", got)
	}
}

func TestSearchToolMissingChunkIndexArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_backlog", map[string]any{
		"request": map[string]any{"mode": "retrieve_chunk", "source_doc_id": "doc1"},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing chunk_index argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "chunk_index") {
		t.Errorf("error text = %q, want it to mention the missing chunk_index argument", got)
	}
}

func TestSearchToolPatternSearchReturnsResult(t *testing.T) {
	qd := &fakeQdrant{scrollPoints: []map[string]any{
		{"id": "1", "payload": map[string]any{"text": "no match here"}},
		{"id": "2", "payload": map[string]any{"text": "calls FooBar() twice", "source_doc_id": "doc1", "chunk_index": "0", "total_chunks": "1"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []models.SearchResult `json:"results"`
		Page    int                   `json:"page"`
		HasMore bool                  `json:"has_more"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 1 || payload.Results[0].Text != "calls FooBar() twice" {
		t.Fatalf("Results = %+v, want the single FooBar match", payload.Results)
	}
	if payload.HasMore {
		t.Error("expected has_more=false with only one match")
	}
}

func TestSearchToolPatternSearchRegexMode(t *testing.T) {
	qd := &fakeQdrant{scrollPoints: []map[string]any{
		{"id": "1", "payload": map[string]any{"text": "fooBarBaz"}},
		{"id": "2", "payload": map[string]any{"text": "FooBar123"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": `^FooBar\d+$`, "regex": true, "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []models.SearchResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 1 || payload.Results[0].Text != "FooBar123" {
		t.Fatalf("Results = %+v, want the single regex match", payload.Results)
	}
}

func TestSearchToolPatternSearchNoMatchReturnsNote(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Results []any  `json:"results"`
		Note    string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 0 {
		t.Errorf("Results = %v, want empty", payload.Results)
	}
	if payload.Note == "" {
		t.Error("expected a note explaining why results are empty")
	}
}

func TestSearchToolPatternSearchDoesNotCallEmbedding(t *testing.T) {
	qd := &fakeQdrant{scrollPoints: []map[string]any{
		{"id": "1", "payload": map[string]any{"text": "FooBar"}},
	}}
	s, ctx := setup(t, qd, fixedEmbedHandler(http.StatusInternalServerError, "embed down"))

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("pattern_search should not need the embedding backend: %s", resultText(t, result))
	}
}

func TestSearchToolPatternSearchInvalidRegexErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "(unclosed", "regex": true, "page": float64(1),
	}})
	if !result.IsError {
		t.Fatal("expected IsError=true for an invalid regular expression")
	}
	if got := resultText(t, result); !strings.Contains(got, "regular expression") {
		t.Errorf("error text = %q, want it to mention the invalid regular expression", got)
	}
}

func TestSearchToolPatternSearchMissingPatternArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{
		"request": map[string]any{"mode": "pattern_search", "page": float64(1)},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing pattern argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "pattern") {
		t.Errorf("error text = %q, want it to mention the missing pattern argument", got)
	}
}

func TestSearchToolPatternSearchMissingPageArgErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{
		"request": map[string]any{"mode": "pattern_search", "pattern": "FooBar"},
	})
	if !result.IsError {
		t.Fatal("expected IsError=true for missing page argument")
	}
	if got := resultText(t, result); !strings.Contains(got, "page") {
		t.Errorf("error text = %q, want it to mention the missing page argument", got)
	}
}

func TestSearchToolPatternSearchClampsNonPositivePageToOne(t *testing.T) {
	qd := &fakeQdrant{scrollPoints: []map[string]any{
		{"id": "1", "payload": map[string]any{"text": "FooBar match"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(0),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}
	var payload struct {
		Page int `json:"page"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Page != 1 {
		t.Errorf("page = %d, want clamped to 1", payload.Page)
	}
}

func TestSearchToolPatternSearchLastPageReturnsNote(t *testing.T) {
	qd := &fakeQdrant{scrollPoints: []map[string]any{
		{"id": "1", "payload": map[string]any{"text": "only FooBar match"}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(2),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}
	var payload struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload.Note, "1") {
		t.Errorf("Note = %q, want it to mention page 1 was the last page", payload.Note)
	}
}

func TestSearchToolPatternSearchBackendErrorPropagatesAsToolError(t *testing.T) {
	qdSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("qdrant down"))
	}))
	defer qdSrv.Close()
	embedSrv := httptest.NewServer(fixedEmbedHandler(0, ""))
	defer embedSrv.Close()

	cfg := &config.AppConfig{}
	cfg.Embedding.BaseURL = embedSrv.URL
	cfg.Embedding.MaxInputTokens = 8192
	cfg.Qdrant.URL = qdSrv.URL
	vectors := rag.NewVectorStore(cfg)
	embedding := rag.NewEmbeddingService(cfg)
	search := rag.NewSearchService(vectors, embedding, nil)
	mem := memory.NewService(vectors, embedding)
	mcpServer := server.NewMCPServer("test", "0.0.0")
	RegisterTools(mcpServer, search, mem)

	result := callTool(t, mcpServer, context.Background(), "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	if !result.IsError {
		t.Fatal("expected IsError=true when the Qdrant backend fails")
	}
	if got := resultText(t, result); !strings.Contains(got, "500") {
		t.Errorf("error text = %q, want it to surface the HTTP 500 from Qdrant", got)
	}
}

func TestSearchToolPatternSearchTruncatedScanReturnsNote(t *testing.T) {
	qd := &fakeQdrant{
		scrollPoints:        []map[string]any{{"id": "1", "payload": map[string]any{"text": "no match"}}},
		scrollNeverExhausts: true,
	}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}
	var payload struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload.Note, "scanned") {
		t.Errorf("Note = %q, want it to mention the scan being cut short", payload.Note)
	}
}

func TestRetrieveExperienceReturnsResults(t *testing.T) {
	qd := &fakeQdrant{searchPoints: []map[string]any{
		{"id": "e1", "score": 0.9, "payload": map[string]any{
			"text": "user asked to avoid X", "prop_guidance": "always do Y instead",
		}},
	}}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "experience_retrieve", map[string]any{"query": "should I do X?", "page": float64(1)})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Experience []struct {
			Situation string `json:"situation"`
			Guidance  string `json:"guidance"`
		} `json:"experience"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Experience) != 1 ||
		payload.Experience[0].Situation != "user asked to avoid X" ||
		payload.Experience[0].Guidance != "always do Y instead" {
		t.Errorf("Experience = %+v, want one matching hit", payload.Experience)
	}
}

func TestRetrieveExperienceNoResultsReturnsNote(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	result := callTool(t, s, ctx, "experience_retrieve", map[string]any{"query": "brand new situation", "page": float64(1)})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}
	var payload struct {
		Experience []any  `json:"experience"`
		Note       string `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Note != "No relevant experience found." {
		t.Errorf("Note = %q, want %q", payload.Note, "No relevant experience found.")
	}
}

// experience_retrieve pages like the semantic_search mode of the search tools.
func TestRetrieveExperiencePaging(t *testing.T) {
	type resp struct {
		Experience []any  `json:"experience"`
		Page       int    `json:"page"`
		HasMore    bool   `json:"has_more"`
		Note       string `json:"note"`
	}
	call := func(t *testing.T, qd *fakeQdrant, args map[string]any) (resp, bool) {
		t.Helper()
		s, ctx := setup(t, qd, nil)
		result := callTool(t, s, ctx, "experience_retrieve", args)
		var p resp
		if !result.IsError {
			if err := json.Unmarshal([]byte(resultText(t, result)), &p); err != nil {
				t.Fatal(err)
			}
		}
		return p, result.IsError
	}

	t.Run("full page with a lookahead reports has_more", func(t *testing.T) {
		points := make([]map[string]any, 0, 6)
		for i := 1; i <= 6; i++ {
			points = append(points, map[string]any{
				"id": fmt.Sprintf("e%d", i), "score": 1.0 / float64(i),
				"payload": map[string]any{"text": "s", "prop_guidance": "g"},
			})
		}
		qd := &fakeQdrant{searchPoints: points}
		p, isErr := call(t, qd, map[string]any{"query": "x", "page": float64(2)})
		if isErr || len(p.Experience) != 5 || p.Page != 2 || !p.HasMore {
			t.Errorf("got %+v (error %v), want 5 entries, page 2, has_more true", p, isErr)
		}
		qd.mu.Lock()
		body := qd.lastSearchBody
		qd.mu.Unlock()
		if body["limit"] != float64(6) || body["offset"] != float64(5) {
			t.Errorf("limit=%v offset=%v, want 6 and 5", body["limit"], body["offset"])
		}
	})

	t.Run("paging past the last entry returns the exhausted-page note", func(t *testing.T) {
		p, isErr := call(t, &fakeQdrant{}, map[string]any{"query": "x", "page": float64(3)})
		want := "No further entries beyond page 2 — this was the last page."
		if isErr || len(p.Experience) != 0 || p.HasMore || p.Note != want {
			t.Errorf("got %+v (error %v), want no entries and note %q", p, isErr, want)
		}
	})

	t.Run("page below 1 is treated as 1", func(t *testing.T) {
		p, isErr := call(t, &fakeQdrant{}, map[string]any{"query": "x", "page": float64(0)})
		if isErr || p.Page != 1 || p.Note != "No relevant experience found." {
			t.Errorf("got %+v (error %v), want page 1 with the no-experience note", p, isErr)
		}
	})

	t.Run("missing page is an error", func(t *testing.T) {
		if _, isErr := call(t, &fakeQdrant{}, map[string]any{"query": "x"}); !isErr {
			t.Error("want an error result when page is missing")
		}
	})
}

func TestRememberToolStoresAndReturnsEntryID(t *testing.T) {
	qd := &fakeQdrant{}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "experience_remember", map[string]any{
		"situation": "user is debugging a flaky test",
		"guidance":  "re-run with -count=1 before assuming it's flaky",
	})
	if result.IsError {
		t.Fatalf("unexpected error result: %s", resultText(t, result))
	}

	var payload struct {
		Status  string `json:"status"`
		EntryID string `json:"entry_id"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "stored" {
		t.Errorf("Status = %q, want %q", payload.Status, "stored")
	}
	if _, err := uuid.Parse(payload.EntryID); err != nil {
		t.Errorf("EntryID = %q is not a valid UUID: %v", payload.EntryID, err)
	}

	qd.mu.Lock()
	defer qd.mu.Unlock()
	if qd.upsertCalls != 1 {
		t.Fatalf("upsertCalls = %d, want 1", qd.upsertCalls)
	}
	points, ok := qd.lastUpsertBody["points"].([]any)
	if !ok || len(points) != 1 {
		t.Fatalf("upsert body points = %+v, want one point", qd.lastUpsertBody["points"])
	}
	point := points[0].(map[string]any)
	payloadMap := point["payload"].(map[string]any)
	if payloadMap["text"] != "user is debugging a flaky test" {
		t.Errorf("stored text = %v, want the situation text", payloadMap["text"])
	}
	if payloadMap["prop_guidance"] != "re-run with -count=1 before assuming it's flaky" {
		t.Errorf("stored guidance = %v, want the guidance text", payloadMap["prop_guidance"])
	}
}

func TestRememberToolMissingArgsErrors(t *testing.T) {
	s, ctx := setup(t, &fakeQdrant{}, nil)

	cases := []map[string]any{
		{"guidance": "only guidance, no situation"},
		{"situation": "only situation, no guidance"},
		{},
	}
	for _, args := range cases {
		result := callTool(t, s, ctx, "experience_remember", args)
		if !result.IsError {
			t.Errorf("args %+v: expected IsError=true", args)
		}
	}
}

func TestRememberToolRollsBackOnUpsertFailure(t *testing.T) {
	qd := &fakeQdrant{upsertErr: true}
	s, ctx := setup(t, qd, nil)

	result := callTool(t, s, ctx, "experience_remember", map[string]any{
		"situation": "this upsert will fail",
		"guidance":  "should be rolled back",
	})
	if !result.IsError {
		t.Fatal("expected IsError=true when the upsert fails")
	}

	qd.mu.Lock()
	defer qd.mu.Unlock()
	if qd.upsertCalls != 1 {
		t.Fatalf("upsertCalls = %d, want 1", qd.upsertCalls)
	}
	points := qd.lastUpsertBody["points"].([]any)
	attemptedID := points[0].(map[string]any)["id"].(string)

	if len(qd.deleteCalls) != 1 {
		t.Fatalf("deleteCalls = %+v, want exactly one rollback delete", qd.deleteCalls)
	}
	if len(qd.deleteCalls[0]) != 1 || qd.deleteCalls[0][0] != attemptedID {
		t.Errorf("rollback deleted %v, want [%s]", qd.deleteCalls[0], attemptedID)
	}
}

// A scan that stopped at the cap says so even when it found matches, so
// has_more=false isn't read as "these are all the usages".
func TestSearchToolPatternSearchTruncatedWithResultsSaysSo(t *testing.T) {
	qd := &fakeQdrant{
		scrollPoints:        []map[string]any{{"id": "1", "payload": map[string]any{"text": "calls FooBar()"}}},
		scrollNeverExhausts: true,
	}
	s, ctx := setup(t, qd, nil)
	// Every chunk matches: page 1 fills within the first batch, no cap reached.
	result := callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	text := resultText(t, result)
	if strings.Contains(text, `"truncated"`) {
		t.Fatalf("page 1 found enough matches without reaching the cap: %s", text)
	}
	if qd.scrollCalls != 1 {
		t.Errorf("scroll calls = %d, want 1", qd.scrollCalls)
	}
	fields, _ := json.Marshal(qd.lastScrollBody["with_payload"])
	if string(fields) != `{"include":["text"]}` {
		t.Errorf("scan requested payload %s, want only the text", fields)
	}

	// One match per 10,001 chunks: the cap stops the scan after 5 matches,
	// one short of what page 1 needs to know whether more follow.
	sparse := []map[string]any{{"id": "hit", "payload": map[string]any{"text": "FooBar here"}}}
	for i := range 10000 {
		sparse = append(sparse, map[string]any{"id": fmt.Sprintf("n%d", i), "payload": map[string]any{"text": "no match"}})
	}
	qd2 := &fakeQdrant{scrollPoints: sparse, scrollNeverExhausts: true}
	s, ctx = setup(t, qd2, nil)
	result = callTool(t, s, ctx, "search_source_code", map[string]any{"request": map[string]any{
		"mode": "pattern_search", "pattern": "FooBar", "page": float64(1),
	}})
	var out struct {
		Results   []json.RawMessage `json:"results"`
		Truncated bool              `json:"truncated"`
		Note      string            `json:"note"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 5 || !out.Truncated || !strings.Contains(out.Note, "further matches may exist") {
		t.Fatalf("results %d truncated %v note %q", len(out.Results), out.Truncated, out.Note)
	}
}

// Every retrieve response reminds the agent to save corrections, with or
// without hits: it is read at each task start, when the description is far
// back in context.
func TestRetrieveExperienceRemindsToRememberCorrections(t *testing.T) {
	for name, qd := range map[string]*fakeQdrant{
		"hits":    {searchPoints: []map[string]any{{"id": "e1", "score": 0.9, "payload": map[string]any{"text": "s", "prop_guidance": "g"}}}},
		"no hits": {},
	} {
		s, ctx := setup(t, qd, nil)
		result := callTool(t, s, ctx, "experience_retrieve", map[string]any{"query": "q", "page": float64(1)})
		var payload struct {
			Remember string `json:"remember"`
		}
		if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(payload.Remember, "experience_remember") || !strings.Contains(payload.Remember, "corrects you") {
			t.Errorf("%s: remember = %q, want the correction reminder", name, payload.Remember)
		}
	}
}
