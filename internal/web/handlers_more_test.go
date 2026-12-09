package web

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/memory"
	"github.com/MichalOndrejka/conduit/internal/models"
)

// ── Static ───────────────────────────────────────────────────────────────────

func TestHandleFaviconSVG(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/favicon.svg")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("Content-Type = %q, want image/svg+xml", ct)
	}
	if body := bodyString(t, resp); !strings.Contains(body, "<svg") {
		t.Error("favicon body does not look like SVG")
	}
}

// ── Source items page ────────────────────────────────────────────────────────

func TestHandleSourceItemsRedirectsWhenMissing(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/sources/does-not-exist/items")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
}

func TestHandleSourceItemsRendersPage(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Items Source", Type: "backlog"})

	h.qd.mu.Lock()
	h.qd.scroll[models.CollectionBacklog] = []map[string]any{
		{"id": "p1", "payload": map[string]any{
			"text":          "chunk text",
			"source_doc_id": "doc-1",
			"prop_title":    "My Document",
			"total_chunks":  "1",
		}},
	}
	h.qd.count[models.CollectionBacklog] = 1
	h.qd.mu.Unlock()

	resp := h.get("/sources/s1/items")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body := bodyString(t, resp)
	if !strings.Contains(body, "chunk text") {
		t.Error("items page does not show the chunk text")
	}
	if !strings.Contains(body, "My Document") {
		t.Error("items page does not show the document title in the structure panel")
	}
}

// A repository source's folder tree starts collapsed: only the top-level
// folders show until one is opened.
func TestSourceItemsFolderTreeStartsCollapsed(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Repo", Type: models.SourceCodeRepo})
	h.qd.mu.Lock()
	h.qd.scroll[models.CollectionSourceCode] = []map[string]any{
		{"id": "p1", "payload": map[string]any{"text": "a", "source_doc_id": "d1", "prop_title": "AppA/source/main.cs", "total_chunks": "1"}},
		{"id": "p2", "payload": map[string]any{"text": "b", "source_doc_id": "d2", "prop_title": "AppB/source/index.ts", "total_chunks": "1"}},
	}
	h.qd.count[models.CollectionSourceCode] = 2
	h.qd.mu.Unlock()

	body := bodyString(t, h.get("/sources/s1/items"))
	if !strings.Contains(body, "<details>") || !strings.Contains(body, "AppB") {
		t.Fatal("the items page shows no folder tree")
	}
	if strings.Contains(body, "<details open") {
		t.Error("folders are expanded; they should start collapsed")
	}
}

// ── Experience page ──────────────────────────────────────────────────────────

func TestHandleExperiencePageRenders(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/experience")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func experiencePoint(id, situation string, score float64) map[string]any {
	return map[string]any{"id": id, "score": score, "payload": map[string]any{
		models.PayloadText:           situation,
		models.PropKey("guidance"):   "guidance for " + situation,
		models.PropKey("created_at"): "2026-12-09T10:00:00Z",
	}}
}

func TestHandleExperienceBrowsesNewestFirstWithPages(t *testing.T) {
	h := newHarness(t)
	var points []map[string]any
	for i := range memory.PageSize + 1 {
		points = append(points, experiencePoint(fmt.Sprintf("id-%02d", i), fmt.Sprintf("situation %02d", i), 0))
	}
	h.qd.mu.Lock()
	h.qd.scroll[models.CollectionExperience] = points
	h.qd.mu.Unlock()

	body := bodyString(t, h.get("/experience"))
	if !strings.Contains(body, "situation 00") || !strings.Contains(body, "situation 19") || strings.Contains(body, "situation 20") {
		t.Error("page 1 doesn't hold exactly the first 20 entries")
	}
	if !strings.Contains(body, `href="/experience?page=2"`) || strings.Contains(body, "Previous") {
		t.Error("page 1 should link to page 2 and to no previous page")
	}
	if !strings.Contains(body, "2026-12-09") {
		t.Error("entry date missing")
	}

	body = bodyString(t, h.get("/experience?page=2"))
	if !strings.Contains(body, "situation 20") || !strings.Contains(body, `href="/experience?page=1"`) || strings.Contains(body, "Next") {
		t.Errorf("page 2 should hold the 21st entry, link back and not on")
	}
}

func TestHandleExperienceSearchShowsMatchesAndKeepsQuery(t *testing.T) {
	h := newHarness(t)
	var points []map[string]any
	for i := range memory.PageSize + 1 {
		points = append(points, experiencePoint(fmt.Sprintf("id-%02d", i), fmt.Sprintf("git case %02d", i), 0.9-float64(i)/100))
	}
	h.qd.mu.Lock()
	h.qd.query[models.CollectionExperience] = points
	h.qd.mu.Unlock()

	body := bodyString(t, h.get("/experience?q=git+%26+rebase"))
	if !strings.Contains(body, "git case 00") {
		t.Error("search results missing")
	}
	if strings.Contains(body, "Score") || strings.Contains(body, "0.900") {
		t.Error("a match shows its score; only its date should show")
	}
	if !strings.Contains(body, `value="git &amp; rebase"`) {
		t.Error("the search box doesn't keep the query")
	}
	if !strings.Contains(body, `href="/experience?q=git%20%26%20rebase&amp;page=2"`) {
		t.Errorf("next page link doesn't keep the query")
	}

	h.qd.mu.Lock()
	h.qd.query[models.CollectionExperience] = nil
	h.qd.mu.Unlock()
	if body := bodyString(t, h.get("/experience?q=nothing")); !strings.Contains(body, "No experiences match this search.") {
		t.Error("no-match message missing")
	}
}

func TestHandleExperienceShowsReadErrors(t *testing.T) {
	h := newHarness(t)
	h.qd.mu.Lock()
	h.qd.failScroll = true
	h.qd.mu.Unlock()
	body := bodyString(t, h.get("/experience"))
	if strings.Contains(body, "No experience entries stored yet.") || !strings.Contains(body, "bg-red-950/40") {
		t.Error("a failed read must show an error, not an empty list")
	}

	body = bodyString(t, h.get(fmt.Sprintf("/experience?page=%d", memory.MaxRecentPage+1)))
	if !strings.Contains(body, "search to find older ones") || !strings.Contains(body, fmt.Sprintf("page=%d", memory.MaxRecentPage)) {
		t.Error("a page past the deepest should say so and link back")
	}
}

func TestHandleExperienceCreateGetShowsForm(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/experience/create")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandleExperienceDeleteRedirects(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/experience/some-id/delete", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/experience" {
		t.Errorf("Location = %q, want /experience", loc)
	}
}

// ── Credentials page ─────────────────────────────────────────────────────────

func TestHandleCredentialsPageListsCreatedAndMissing(t *testing.T) {
	h := newHarness(t)
	if err := h.secrets.Create("stored-cred", "value"); err != nil {
		t.Fatal(err)
	}
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Uses missing cred", Config: map[string]string{
		"Provider": "api", "Password": "missing-cred",
	}})

	resp := h.get("/credentials")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body := bodyString(t, resp)
	if !strings.Contains(body, "stored-cred") {
		t.Error("credentials page does not list the stored credential")
	}
	if !strings.Contains(body, "missing-cred") {
		t.Error("credentials page does not flag the missing credential reference")
	}
}

// A stored credential shows how many sources use it; the names are in its
// tooltip, so a big import doesn't turn the card into a long list.
func TestHandleCredentialsPageCountsSourcesUsingCredential(t *testing.T) {
	h := newHarness(t)
	if err := h.secrets.Create("shared-pat", "value"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2", "s3"} {
		mustSave(t, h, models.SourceDefinition{ID: id, Name: "Repo " + id, Config: map[string]string{
			"Provider": "api", "Password": "shared-pat",
		}})
	}

	body := bodyString(t, h.get("/credentials"))
	if !strings.Contains(body, "Used by 3 sources") {
		t.Error("credential card does not show the source count")
	}
	if !strings.Contains(body, `data-tip="Used by: Repo s1, Repo s2, Repo s3"`) {
		t.Error("credential card tooltip does not list the sources")
	}
}

func TestHandleCredentialsPageGroupsMissingByName(t *testing.T) {
	h := newHarness(t)
	for _, id := range []string{"s1", "s2", "s3"} {
		mustSave(t, h, models.SourceDefinition{ID: id, Name: "Source " + id, Config: map[string]string{
			"Provider": "api", "Password": "shared-pat",
		}})
	}
	mustSave(t, h, models.SourceDefinition{ID: "s4", Name: "Other", Config: map[string]string{
		"Provider": "api", "Password": "other-pat",
	}})

	body := bodyString(t, h.get("/credentials"))
	if n := strings.Count(body, `href="/credentials/create?name=shared-pat"`); n != 1 {
		t.Errorf("Create links for shared-pat = %d, want 1 (one warning per credential)", n)
	}
	if !strings.Contains(body, `href="/credentials/create?name=other-pat"`) {
		t.Error("no Create link for other-pat")
	}
	if !strings.Contains(body, "3 sources can't sync") {
		t.Error("shared-pat warning does not count its 3 sources")
	}
}

func TestHandleCredentialCreateGetPrefillsName(t *testing.T) {
	h := newHarness(t)
	body := bodyString(t, h.get("/credentials/create?name=shared-pat"))
	if !strings.Contains(body, `value="shared-pat"`) {
		t.Error("create form does not prefill the name from ?name=")
	}
}

func TestHandleCredentialCreateGetShowsForm(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/credentials/create")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// ── Sync (no-op with no source IDs) ─────────────────────────────────────────

func TestHandleSyncSelectedRedirects(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/sources/sync-selected", url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
}

// ── Settings danger zone: experience embeddings ─────────────────────────────

func TestHandleCleanExperienceEmbeddingsRecreatesCollection(t *testing.T) {
	h := newHarness(t)
	resp := h.postForm("/settings/clean-experience-embeddings", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	h.qd.mu.Lock()
	defer h.qd.mu.Unlock()
	if len(h.qd.createCalls) == 0 {
		t.Error("expected the experience collection to be recreated")
	}
}

// ── Map page, experience kind ────────────────────────────────────────────────

func TestHandleMapPageRendersExperienceKind(t *testing.T) {
	h := newHarness(t)
	resp := h.get("/map?kind=experience")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandleMapDataExperienceKindDecodesNamedVectors(t *testing.T) {
	h := newHarness(t)
	h.qd.mu.Lock()
	h.qd.query[models.CollectionExperience] = []map[string]any{
		{"id": "e1", "vector": map[string]any{"default": []float32{0.1, 0.2, 0.3}}, "payload": map[string]any{"text": "a situation"}},
	}
	h.qd.mu.Unlock()

	resp := h.get("/api/map-data?kind=experience")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if body := bodyString(t, resp); !strings.Contains(body, "Experience") {
		t.Errorf("expected an Experience point in the response, got %s", body)
	}
}

func TestSyncParallelPickerSavesAndApplies(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "One", Type: "documentation"})
	body := bodyString(t, h.get("/sources"))
	if !strings.Contains(body, `id="sync-parallel"`) || !strings.Contains(body, `<option value="4" selected>4 at a time</option>`) {
		t.Error("the picker beside Sync All should show the default of 4 selected")
	}

	resp := h.postForm("/sources/sync-parallel", url.Values{"parallel": {"6"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if h.server.sync.Parallel() != 6 || h.cfg.Sync.Parallel != 6 {
		t.Errorf("service %d, config %d; want 6", h.server.sync.Parallel(), h.cfg.Sync.Parallel)
	}
	saved, err := config.Load()
	if err != nil || saved.Sync.Parallel != 6 {
		t.Errorf("saved config parallel = %v (%v), want 6", saved, err)
	}
	if body := bodyString(t, h.get("/sources")); !strings.Contains(body, `<option value="6" selected>`) {
		t.Error("the page doesn't show the saved choice")
	}

	for _, bad := range []string{"0", "9", "x", ""} {
		if resp := h.postForm("/sources/sync-parallel", url.Values{"parallel": {bad}}); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("parallel %q: status %d, want 400", bad, resp.StatusCode)
		}
	}
	if h.server.sync.Parallel() != 6 {
		t.Error("a rejected value changed the limit")
	}

	// A config that can't be written: the error shows, the limit stays.
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "missing", "config.json"))
	if resp := h.postForm("/sources/sync-parallel", url.Values{"parallel": {"2"}}); resp.StatusCode < 500 {
		t.Errorf("unwritable config: status %d, want a server error", resp.StatusCode)
	}
	if h.server.sync.Parallel() != 6 {
		t.Errorf("an unsaved choice changed the limit to %d", h.server.sync.Parallel())
	}
}

// With no sync service there is no sync activity to time.
func TestSyncElapsedWithoutSyncService(t *testing.T) {
	if got := (&Server{}).syncElapsed(); got.ElapsedMs != nil {
		t.Errorf("syncElapsed = %d, want none", *got.ElapsedMs)
	}
}
