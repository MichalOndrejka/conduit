package stats

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestRecorderKeepsEventsInMemory(t *testing.T) {
	r := New()
	r.RecordTool(&ToolCall{Name: "search_backlog", Mode: "semantic_search", Query: "q", Counted: true})
	r.RecordSync(&SyncRun{SourceID: "s1", Status: "completed", Documents: 3})
	events := r.Events()
	if len(events) != 2 || events[0].Tool.Query != "q" || events[1].Sync.Documents != 3 {
		t.Fatalf("events = %+v", events)
	}
	for _, e := range events {
		if e.Time.IsZero() {
			t.Errorf("event %+v lacks a time", e)
		}
	}
	// Events returns a copy: later records don't change it.
	r.RecordTool(&ToolCall{Name: "t"})
	if len(events) != 2 || len(r.Events()) != 3 {
		t.Error("Events must return a snapshot")
	}
}

func TestToolMiddlewareRecordsCallsAndHandlerDetails(t *testing.T) {
	r := New()
	handler := r.ToolMiddleware(func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if tc := ToolCallFrom(ctx); tc != nil {
			tc.Query, tc.Results, tc.Counted = "reset link", 2, true
		}
		if req.Params.Name == "search_broken" {
			return mcp.NewToolResultError("qdrant down"), nil
		}
		return mcp.NewToolResultText("ok"), nil
	})
	call := func(name string, args map[string]any) {
		req := mcp.CallToolRequest{}
		req.Params.Name = name
		req.Params.Arguments = args
		if _, err := handler(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	search := map[string]any{"request": map[string]any{"mode": "semantic_search", "query": "x", "page": 1}}
	call("search_backlog", search)
	call("search_backlog", search)
	call("search_broken", map[string]any{"request": map[string]any{"mode": "pattern_search"}})
	call("source_sync", map[string]any{"request": map[string]any{"mode": "status"}})

	events := r.Events()
	var tools []*ToolCall
	for _, e := range events {
		if e.Tool != nil {
			tools = append(tools, e.Tool)
		}
	}
	if len(tools) != 4 {
		t.Fatalf("tool events = %d", len(tools))
	}
	if tools[0].Mode != "semantic_search" || tools[0].Query != "reset link" || tools[0].Results != 2 || !tools[0].Counted {
		t.Errorf("first call = %+v", tools[0])
	}
	if !tools[0].Cold || tools[1].Cold {
		t.Error("only the process's first embedding call is cold")
	}
	if tools[2].Error != "qdrant down" || tools[3].Mode != "status" {
		t.Errorf("calls = %+v, %+v", tools[2], tools[3])
	}
}

func TestNilRecorderIsANoOp(t *testing.T) {
	var r *Recorder
	r.RecordTool(&ToolCall{})
	r.RecordSync(&SyncRun{})
	if r.Events() != nil {
		t.Error("nil recorder should load nothing")
	}
	next := func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if ToolCallFrom(ctx) != nil {
			t.Error("no call record without a recorder")
		}
		return nil, nil
	}
	r.ToolMiddleware(next)(context.Background(), mcp.CallToolRequest{})
}

func TestCountingTransportCountsRequestsAndRateLimits(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
		case 3:
			w.WriteHeader(http.StatusForbidden) // permission problem, not a rate limit
		default:
			w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	client := &http.Client{Transport: CountingTransport(nil)}
	ctx, counter := WithRequestCounter(context.Background())
	for range 4 {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	// Outside a counted context nothing is counted.
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if counter.Requests() != 4 || counter.RateLimited() != 2 {
		t.Errorf("requests = %d, rate limited = %d; want 4 and 2", counter.Requests(), counter.RateLimited())
	}
}

func ev(at int, tool *ToolCall, sync *SyncRun) Event {
	return Event{Time: time.Date(2026, 11, 4, 10, at, 0, 0, time.UTC), Type: map[bool]string{true: "tool", false: "sync"}[tool != nil], Tool: tool, Sync: sync}
}

func search(tool, query string, page, results int, ms int64, filters map[string][]string) *ToolCall {
	return &ToolCall{Name: tool, Mode: "semantic_search", Query: query, Page: page, Results: results, Counted: true, LatencyMs: ms, Filters: filters}
}

func TestSummarize(t *testing.T) {
	events := []Event{
		ev(1, &ToolCall{Name: "search_backlog", Mode: "semantic_search", Query: "cold", Page: 1, Results: 2, Counted: true, LatencyMs: 9000, Cold: true}, nil),
		ev(2, search("search_backlog", "reqs", 1, 0, 200, map[string][]string{"work_item_type": {"Requirement"}}), nil),
		ev(3, search("search_backlog", "reqs", 2, 1, 300, nil), nil),
		ev(4, &ToolCall{Name: "search_backlog", Mode: "retrieve_chunk", Counted: true, Results: 1}, nil),
		ev(5, &ToolCall{Name: "experience_retrieve", Query: "x", Counted: true, Results: 1, Hits: []string{"Deploy rules"}}, nil),
		ev(6, &ToolCall{Name: "experience_retrieve", Query: "y", Counted: true, Results: 0}, nil),
		ev(7, nil, &SyncRun{SourceID: "gh", SourceName: "App", Provider: "github", Status: "failed", DurationMs: 1000, Requests: 10}),
		ev(8, nil, &SyncRun{SourceID: "gh", SourceName: "App", Provider: "github", Status: "completed", DurationMs: 5000, Requests: 2, Documents: 900}),
		ev(9, nil, &SyncRun{SourceID: "wi", SourceName: "Work items", Provider: "azure-devops", Status: "completed", Requests: 40, RateLimited: 3}),
		ev(10, nil, &SyncRun{SourceID: "gh2", SourceName: "Docs", Provider: "github", Status: "completed", Requests: 5, RateLimited: 1}),
	}
	d := Summarize(events)
	s := d.Search
	// Two first-page searches (the cold one included), one of them empty;
	// one further page.
	if s.FirstPages != 2 || s.Empty != 1 || s.NextPages != 1 || s.RetrieveChunk != 1 {
		t.Errorf("search stats = %+v", s)
	}
	if s.P95Ms == 9000 || s.P50Ms == 0 {
		t.Errorf("latency %d/%d must leave out the cold call", s.P50Ms, s.P95Ms)
	}
	if d.ToolCalls != 6 || len(d.Tools) != 2 || d.Tools[0].Name != "search_backlog" {
		t.Errorf("tools = %d, %+v", d.ToolCalls, d.Tools)
	}
	// The latest sync of the source counts, not the failed attempt before it.
	if d.Sync.Sources != 3 || d.Sync.Failed != 0 || d.Sync.Requests != 47 {
		t.Errorf("sync totals = %+v", d.Sync)
	}
	if len(d.Sources) != 3 || d.Sources[0].Latest.SourceName != "App" || d.Sources[0].Runs != 2 || d.Sources[0].Latest.Status != "completed" {
		t.Errorf("sources = %+v", d.Sources)
	}
	// Provider load counts every run, the failed attempt included.
	want := []ProviderRow{{Provider: "azure-devops", Syncs: 1, Requests: 40, RateLimited: 3}, {Provider: "github", Syncs: 3, Requests: 17, RateLimited: 1}}
	if len(d.Providers) != 2 || d.Providers[0] != want[0] || d.Providers[1] != want[1] {
		t.Errorf("providers = %+v", d.Providers)
	}
	if len(d.EmptySearches) != 1 || d.EmptySearches[0].Query != "reqs" {
		t.Errorf("empty searches = %+v", d.EmptySearches)
	}
	if len(d.Filters) != 1 || d.Filters[0].Value != "Requirement" || d.Filters[0].Empty != 1 {
		t.Errorf("filters = %+v", d.Filters)
	}
	if d.Experience.Retrieves != 2 || d.Experience.EmptyRetrieves != 1 || len(d.Experience.Top) != 1 || !d.RetrievedSituations["Deploy rules"] {
		t.Errorf("experience = %+v", d.Experience)
	}
	if e := Summarize(nil); e.ToolCalls != 0 || len(e.Sources) != 0 {
		t.Error("no events, empty dashboard")
	}
}

func TestIsRateLimitedRetryAfter(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Retry-After": {"60"}}}
	if !IsRateLimited(resp) {
		t.Error("403 with Retry-After is GitHub's secondary rate limit")
	}
	if IsRateLimited(&http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}}) {
		t.Error("404 is not a rate limit")
	}
}

func TestToolMiddlewareCountsAPIRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	client := &http.Client{Transport: CountingTransport(nil)}
	r := New()
	handler := r.ToolMiddleware(func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		ToolCallFrom(ctx).SourceID = "prs"
		for range 3 {
			hreq, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			resp, err := client.Do(hreq)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
		return mcp.NewToolResultText("ok"), nil
	})
	req := mcp.CallToolRequest{}
	req.Params.Name = "search_pull_request"
	if _, err := handler(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if tc := r.Events()[0].Tool; tc.Requests != 3 || tc.SourceID != "prs" {
		t.Errorf("tool call = %+v, want 3 requests to prs", tc)
	}
}

func TestSummarizeAPIRequestsByToolAndSource(t *testing.T) {
	events := []Event{
		ev(1, nil, &SyncRun{SourceID: "code", SourceName: "Code", Provider: "github", Status: "completed", Requests: 30, RateLimited: 2}),
		ev(2, &ToolCall{Name: "search_pull_request", SourceID: "code", SourceName: "Code", Provider: "github", Requests: 4}, nil),
		ev(3, &ToolCall{Name: "search_pull_request", SourceID: "prs", SourceName: "PRs", Provider: "azure-devops", Requests: 50, RateLimited: 1}, nil),
		ev(4, &ToolCall{Name: "search_pipeline_run", SourceID: "ci", SourceName: "CI", Provider: "azure-devops", Requests: 6}, nil),
		ev(5, &ToolCall{Name: "search_backlog", Mode: "semantic_search", Counted: true}, nil),
		ev(6, nil, &SyncRun{SourceID: "idle", SourceName: "Idle", Provider: "github", Status: "completed"}),
	}
	d := Summarize(events)
	reqs := map[string]int{}
	for _, t := range d.Tools {
		reqs[t.Name] = t.Requests
	}
	if reqs["search_pull_request"] != 54 || reqs["search_pipeline_run"] != 6 || reqs["search_backlog"] != 0 {
		t.Errorf("requests by tool = %v", reqs)
	}
	want := []SourceRequestRow{
		{SourceID: "prs", SourceName: "PRs", Provider: "azure-devops", ToolRequests: 50, RateLimited: 1},
		{SourceID: "code", SourceName: "Code", Provider: "github", SyncRequests: 30, ToolRequests: 4, RateLimited: 2},
		{SourceID: "ci", SourceName: "CI", Provider: "azure-devops", ToolRequests: 6},
	}
	if !slices.Equal(d.SourceRequests, want) {
		t.Errorf("source requests = %+v", d.SourceRequests)
	}
	// Provider load includes the live calls.
	if d.Providers[0].Provider != "azure-devops" || d.Providers[0].Requests != 56 || d.Providers[1].Requests != 34 {
		t.Errorf("providers = %+v", d.Providers)
	}
}

func TestOpenPersistsEventsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	r, err := Open(path, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r.RecordTool(&ToolCall{Name: "search_backlog", Query: "q", Requests: 2, SourceID: "s"})
	r.RecordSync(&SyncRun{SourceID: "s1", Status: "completed", Documents: 3})
	r.Close()

	r2, err := Open(path, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	events := r2.Events()
	if len(events) != 2 || events[0].Tool.Query != "q" || events[0].Tool.Requests != 2 || events[1].Sync.Documents != 3 {
		t.Fatalf("reloaded events = %+v", events)
	}
	if !r2.Started().Equal(events[0].Time) {
		t.Errorf("started = %v, want the oldest event %v", r2.Started(), events[0].Time)
	}
	// New events append after the reloaded ones.
	r2.RecordTool(&ToolCall{Name: "t"})
	r2.Close()
	r3, _ := Open(path, 7*24*time.Hour)
	defer r3.Close()
	if n := len(r3.Events()); n != 3 {
		t.Errorf("events after a second restart = %d, want 3", n)
	}
}

func TestOpenDropsExpiredAndUnreadableLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	old, _ := json.Marshal(Event{Time: time.Now().Add(-8 * 24 * time.Hour), Type: "tool", Tool: &ToolCall{Name: "old"}})
	fresh, _ := json.Marshal(Event{Time: time.Now().Add(-time.Hour), Type: "tool", Tool: &ToolCall{Name: "fresh"}})
	os.WriteFile(path, []byte(string(old)+"\nnot json\n"+string(fresh)+"\n"), 0o644)

	r, err := Open(path, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if ev := r.Events(); len(ev) != 1 || ev[0].Tool.Name != "fresh" {
		t.Fatalf("events = %+v, want only the fresh one", ev)
	}
	// The file itself is rewritten without them.
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), `"old"`) || strings.Contains(string(data), "not json") {
		t.Errorf("stats file still holds dropped lines:\n%s", data)
	}
}

func TestResetClearsMemoryAndFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	r, _ := Open(path, 7*24*time.Hour)
	r.RecordTool(&ToolCall{Name: "t"})
	if err := r.Reset(); err != nil {
		t.Fatal(err)
	}
	r.RecordTool(&ToolCall{Name: "after"})
	r.Close()
	r2, _ := Open(path, 7*24*time.Hour)
	defer r2.Close()
	if ev := r2.Events(); len(ev) != 1 || ev[0].Tool.Name != "after" {
		t.Errorf("events after reset = %+v", ev)
	}
}

func TestSearchRatesDivideByFirstPages(t *testing.T) {
	s := SearchStats{FirstPages: 4, Empty: 1, NextPages: 6, RetrieveChunk: 2}
	if s.EmptyRate() != 0.25 || s.NextPageRate() != 1.5 || s.RetrieveChunkRate() != 0.5 {
		t.Errorf("rates = %v %v %v", s.EmptyRate(), s.NextPageRate(), s.RetrieveChunkRate())
	}
	var none SearchStats
	if none.EmptyRate() != 0 || none.NextPageRate() != 0 || none.RetrieveChunkRate() != 0 {
		t.Error("rates with no first pages must be 0, not NaN or Inf")
	}
}

func TestResultTextPicksFirstTextAndTruncates(t *testing.T) {
	if got := resultText(&mcp.CallToolResult{}); got != "error" {
		t.Errorf("no content = %q, want \"error\"", got)
	}
	if got := resultText(&mcp.CallToolResult{Content: []mcp.Content{mcp.TextContent{Type: "text", Text: "bad input"}}}); got != "bad input" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("x", 800)
	if got := resultText(&mcp.CallToolResult{Content: []mcp.Content{mcp.TextContent{Type: "text", Text: long}}}); len(got) != 500 {
		t.Errorf("long text length = %d, want 500", len(got))
	}
	img := mcp.ImageContent{Type: "image", Data: "d", MIMEType: "image/png"}
	if got := resultText(&mcp.CallToolResult{Content: []mcp.Content{img, mcp.TextContent{Type: "text", Text: "after image"}}}); got != "after image" {
		t.Errorf("got %q, want the first text content", got)
	}
}

func TestNilRecorderLifecycleCallsAreNoOps(t *testing.T) {
	var r *Recorder
	if err := r.Close(); err != nil {
		t.Error(err)
	}
	if err := r.Reset(); err != nil {
		t.Error(err)
	}
	if !r.Started().IsZero() {
		t.Error("nil recorder has a start time")
	}
	if r.Events() != nil {
		t.Error("nil recorder has events")
	}
	if r.firstEmbedding() {
		t.Error("nil recorder reported a first embedding")
	}
}

func TestInMemoryRecorderResetAndClose(t *testing.T) {
	r := New()
	r.RecordTool(&ToolCall{Name: "t"})
	before := r.Started()
	if err := r.Reset(); err != nil {
		t.Fatal(err)
	}
	if len(r.Events()) != 0 {
		t.Error("events survived Reset")
	}
	if r.Started().Before(before) {
		t.Error("Reset moved the start backwards")
	}
	if err := r.Close(); err != nil {
		t.Errorf("Close of an in-memory recorder: %v", err)
	}
}

func TestFirstEmbeddingIsTrueOnlyOnce(t *testing.T) {
	r := New()
	if !r.firstEmbedding() || r.firstEmbedding() {
		t.Error("want true then false")
	}
}

func TestOpenFailsWhenPathIsUnreadable(t *testing.T) {
	// A directory where the file should be: reading fails with something
	// other than "not exist".
	if _, err := Open(t.TempDir(), time.Hour); err == nil {
		t.Error("expected an error opening a directory as the stats file")
	}
	// A missing parent folder: the rewrite can't create the file.
	if _, err := Open(filepath.Join(t.TempDir(), "no", "such", FileName), time.Hour); err == nil {
		t.Error("expected an error when the stats file can't be created")
	}
}

func TestOpenSkipsEventsWithoutToolOrSyncAndSortsByTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	now := time.Now().UTC()
	later, _ := json.Marshal(Event{Time: now.Add(-time.Minute), Type: "tool", Tool: &ToolCall{Name: "later"}})
	earlier, _ := json.Marshal(Event{Time: now.Add(-time.Hour), Type: "sync", Sync: &SyncRun{SourceID: "s"}})
	empty, _ := json.Marshal(Event{Time: now, Type: "tool"})
	os.WriteFile(path, []byte(string(later)+"\n\n"+string(empty)+"\n"+string(earlier)+"\n"), 0o644)
	r, err := Open(path, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	evs := r.Events()
	if len(evs) != 2 || evs[0].Sync == nil || evs[1].Tool == nil || evs[1].Tool.Name != "later" {
		t.Fatalf("events = %+v", evs)
	}
	if !r.Started().Equal(evs[0].Time) {
		t.Errorf("started = %v, want %v", r.Started(), evs[0].Time)
	}
}

func TestRecordingAfterCloseKeepsEventsInMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	r, err := Open(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	r.RecordTool(&ToolCall{Name: "a"})
	r.RecordTool(&ToolCall{Name: "b"}) // the failure is logged once, then the flag is set
	if n := len(r.Events()); n != 2 {
		t.Errorf("events = %d, want 2 kept in memory", n)
	}
	if !r.writeErr {
		t.Error("write failure not remembered")
	}
	// A successful write clears the flag again.
	r.logWrite(nil)
	if r.writeErr {
		t.Error("flag not cleared by a successful write")
	}
	data, _ := os.ReadFile(path)
	if len(data) != 0 {
		t.Errorf("file written after Close: %s", data)
	}
}

func TestAddPrunesExpiredEventsAboutOncePerHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	r, err := Open(path, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.add(Event{Time: time.Now().UTC().Add(-3 * time.Hour), Type: "tool", Tool: &ToolCall{Name: "stale"}})
	r.pruned = time.Now().Add(-2 * time.Hour) // as if the last prune was long ago
	r.add(Event{Type: "tool", Tool: &ToolCall{Name: "fresh"}})
	evs := r.Events()
	if len(evs) != 1 || evs[0].Tool.Name != "fresh" {
		t.Fatalf("events = %+v, want only fresh", evs)
	}
	if !r.Started().Equal(evs[0].Time) {
		t.Error("started not moved to the oldest kept event")
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "stale") || !strings.Contains(string(data), "fresh") {
		t.Errorf("file after prune:\n%s", data)
	}
}

func TestAddWithinTheHourDoesNotPrune(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), FileName), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.add(Event{Time: time.Now().UTC().Add(-3 * time.Hour), Type: "tool", Tool: &ToolCall{Name: "stale"}})
	r.add(Event{Type: "tool", Tool: &ToolCall{Name: "fresh"}})
	if n := len(r.Events()); n != 2 {
		t.Errorf("events = %d, want 2 (pruning is hourly)", n)
	}
}

func TestSummarizeExperienceRemembersAndTopHits(t *testing.T) {
	var events []Event
	events = append(events, ev(1, &ToolCall{Name: "experience_remember"}, nil))
	events = append(events, ev(2, &ToolCall{Name: "experience_remember", Error: "boom"}, nil))
	events = append(events, ev(3, &ToolCall{Name: "experience_retrieve", Counted: true, Results: 0, Error: "x"}, nil))
	// 17 situations, "b" hit more often than the rest, ties sorted by name.
	for i := 0; i < 17; i++ {
		events = append(events, ev(10, &ToolCall{Name: "experience_retrieve", Counted: true, Results: 1, Hits: []string{string(rune('c' + i))}}, nil))
	}
	events = append(events, ev(11, &ToolCall{Name: "experience_retrieve", Counted: true, Results: 2, Hits: []string{"b", "a"}}, nil))
	events = append(events, ev(12, &ToolCall{Name: "experience_retrieve", Counted: true, Results: 1, Hits: []string{"b"}}, nil))
	d := Summarize(events)
	if d.Experience.Remembers != 1 {
		t.Errorf("remembers = %d, want only the successful one", d.Experience.Remembers)
	}
	if d.Experience.EmptyRetrieves != 0 {
		t.Errorf("empty retrieves = %d; an errored retrieve is not empty", d.Experience.EmptyRetrieves)
	}
	top := d.Experience.Top
	if len(top) != 15 {
		t.Fatalf("top = %d entries, want capped at 15", len(top))
	}
	if top[0].Situation != "b" || top[0].Count != 2 || top[1].Situation != "a" || top[2].Situation != "c" {
		t.Errorf("top = %+v", top[:3])
	}
}

func TestSummarizeCapsEmptySearchesNewestFirstAndRanksFilters(t *testing.T) {
	var events []Event
	for i := 0; i < maxEmptySearches+5; i++ {
		e := ev(0, search("search_code", "q"+strings.Repeat("x", i), 1, 0, 10, nil), nil)
		e.Time = e.Time.Add(time.Duration(i) * time.Second)
		events = append(events, e)
	}
	d := Summarize(events)
	if len(d.EmptySearches) != maxEmptySearches {
		t.Fatalf("empty searches = %d, want %d", len(d.EmptySearches), maxEmptySearches)
	}
	if !d.EmptySearches[0].Time.After(d.EmptySearches[1].Time) {
		t.Error("empty searches not newest first")
	}

	f := func(tool, field, v string, results int) Event {
		return ev(1, search(tool, "q", 1, results, 5, map[string][]string{field: {v}}), nil)
	}
	d = Summarize([]Event{
		f("search_code", "lang", "go", 1),
		f("search_code", "lang", "go", 1),
		f("search_code", "lang", "go", 1),
		f("search_code", "lang", "py", 0), // 100% empty: ranks first
		f("search_backlog", "state", "open", 1),
		f("search_backlog", "state", "open", 1),
		f("search_backlog", "state", "closed", 1), // same rate and fewer uses than "open", sorts after it
		f("search_backlog", "area", "closed", 1),  // same uses as state=closed: name order decides
		// Errored searches are not counted as empty.
		ev(2, &ToolCall{Name: "search_code", Mode: "semantic_search", Counted: true, Page: 1, Error: "e", Filters: map[string][]string{"lang": {"rs"}}}, nil),
	})
	var order []string
	for _, r := range d.Filters {
		order = append(order, r.Field+"="+r.Value)
	}
	want := []string{"lang=py", "lang=go", "state=open", "area=closed", "state=closed", "lang=rs"}
	// Tied rows (0 empty) are ordered by uses, then by tool+field+value.
	got := strings.Join(order, ",")
	if order[0] != want[0] {
		t.Fatalf("filters = %s, want the all-empty row first", got)
	}
	if d.Filters[len(d.Filters)-1].Empty != 0 {
		t.Errorf("filters = %s", got)
	}
	for _, r := range d.Filters {
		if r.Value == "rs" && r.Empty != 0 {
			t.Error("errored search counted as empty")
		}
	}
	var open, closedArea, closedState = -1, -1, -1
	for i, r := range d.Filters {
		switch r.Field + "=" + r.Value {
		case "state=open":
			open = i
		case "area=closed":
			closedArea = i
		case "state=closed":
			closedState = i
		}
	}
	if !(open < closedArea && closedArea < closedState) {
		t.Errorf("filters = %s: want uses desc, then tool/field/value", got)
	}
}
