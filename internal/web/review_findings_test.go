package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
)

const savedKey = "saved-qdrant-key"

// ── Qdrant API key ──────────────────────────────────────────────────────────

// withSavedKey saves the harness's own Qdrant URL with an API key.
func withSavedKey(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	resp := h.postForm("/settings/qdrant", url.Values{"qdrant_url": {h.cfg.Qdrant.URL}, "qdrant_api_key": {savedKey}})
	if loc := resp.Header.Get("Location"); loc != "/settings?notice=qdrant_saved" {
		t.Fatalf("saving the key: Location = %q", loc)
	}
	return h
}

func TestSettingsPageNeverContainsTheSavedKey(t *testing.T) {
	h := withSavedKey(t)
	body := bodyString(t, h.get("/settings"))
	if strings.Contains(body, savedKey) {
		t.Error("the Settings page sends the saved API key to the browser")
	}
	if !strings.Contains(body, "Remove key") {
		t.Error("the Settings page doesn't offer to remove the saved key")
	}
}

func TestSettingsPageOffersNoRemovalWithoutAKey(t *testing.T) {
	h := newHarness(t)
	if strings.Contains(bodyString(t, h.get("/settings")), "Remove key") {
		t.Error("there is no saved key to remove")
	}
}

func TestSavingQdrantWithAnEmptyKey(t *testing.T) {
	h := withSavedKey(t)
	same := h.cfg.Qdrant.URL
	for _, c := range []struct{ name, url, typed, notice, wantURL, wantKey string }{
		{"same server keeps the key", same + "/", "", "qdrant_saved", same + "/", savedKey},
		{"another server needs its own key", "http://other.example:6333", "", "qdrant_key_needed", same + "/", savedKey},
		{"another scheme needs it too", "https://" + strings.TrimPrefix(same, "http://"), "", "qdrant_key_needed", same + "/", savedKey},
		{"another server with a key", "http://other.example:6333", "new-key", "qdrant_saved", "http://other.example:6333", "new-key"},
	} {
		resp := h.postForm("/settings/qdrant", url.Values{"qdrant_url": {c.url}, "qdrant_api_key": {c.typed}})
		if loc := resp.Header.Get("Location"); loc != "/settings?notice="+c.notice {
			t.Errorf("%s: Location = %q, want %s", c.name, loc, c.notice)
		}
		if got := h.cfg.Qdrant; got.URL != c.wantURL || got.APIKey != c.wantKey {
			t.Errorf("%s: saved %+v, want URL %q and key %q", c.name, got, c.wantURL, c.wantKey)
		}
	}
	if body := bodyString(t, h.get("/settings")); !strings.Contains(body, "qdrant_key_needed:") {
		t.Error("the Settings page has no message for qdrant_key_needed")
	}
}

func TestVerifyQdrantUsesTheSavedKeyOnlyForItsServer(t *testing.T) {
	h := withSavedKey(t)
	var mu sync.Mutex
	var got []string
	other := fakeKeyRecorder(t, &mu, &got)

	if ok, msg := verifyResult(t, h.postMultipart("/settings/verify/qdrant", url.Values{"qdrant_url": {h.cfg.Qdrant.URL}})); !ok {
		t.Errorf("verifying the saved server failed: %s", msg)
	}
	ok, msg := verifyResult(t, h.postMultipart("/settings/verify/qdrant", url.Values{"qdrant_url": {other}}))
	if ok || !strings.Contains(msg, "API key") {
		t.Errorf("another server: ok = %v, message = %q, want a request for its key", ok, msg)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 0 {
		t.Errorf("the other server was called with keys %q", got)
	}
}

func TestRemoveQdrantKey(t *testing.T) {
	h := withSavedKey(t)
	before := h.cfg.Qdrant.URL
	resp := h.postForm("/settings/qdrant/remove-key", nil)
	if loc := resp.Header.Get("Location"); loc != "/settings?notice=qdrant_key_removed" {
		t.Errorf("Location = %q", loc)
	}
	if h.cfg.Qdrant != (config.QdrantConfig{URL: before}) {
		t.Errorf("cfg.Qdrant = %+v, want the URL kept and no key", h.cfg.Qdrant)
	}
	if reloaded, err := config.Load(); err != nil || reloaded.Qdrant.APIKey != "" {
		t.Errorf("the key is still in config.json (err %v)", err)
	}
	if body := bodyString(t, h.get("/settings")); !strings.Contains(body, "qdrant_key_removed:") {
		t.Error("the Settings page has no message for qdrant_key_removed")
	}
}

// ── Settings changes while services read them ───────────────────────────────

// Run with -race, as CI does: a settings change must not race the services
// that read the settings.
func TestSettingsCanChangeWhileServicesReadThem(t *testing.T) {
	h := newHarness(t)
	vectors := rag.NewVectorStore(h.cfg)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
					_, _ = vectors.ListCollections(context.Background())
					h.health.Embedding()
				}
			}
		}()
	}
	ec := h.cfg.Embedding
	for range 5 {
		h.postForm("/settings/qdrant", url.Values{"qdrant_url": {"http://127.0.0.1:1"}})
		h.postForm("/settings/search", url.Values{"pattern_scan_limit": {"10"}})
		h.postForm("/settings/embedding", url.Values{"model": {ec.Model}, "base_url": {ec.BaseURL}, "dimensions": {"3"}, "max_input_tokens": {"8192"}})
	}
	close(done)
	wg.Wait()
}

func TestFailedSaveLeavesTheSettingsInUse(t *testing.T) {
	h := newHarness(t)
	before := h.cfg.Qdrant
	scan := h.cfg.Search.PatternScanLimit
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "no-such-dir", "config.json"))
	h.postForm("/settings/qdrant", url.Values{"qdrant_url": {"http://elsewhere.example:6333"}})
	h.postForm("/settings/search", url.Values{"pattern_scan_limit": {"77"}})
	if h.cfg.Qdrant != before || h.cfg.Search.PatternScanLimit != scan {
		t.Error("settings that could not be saved are in use anyway")
	}
}

// ── Errors on pages ─────────────────────────────────────────────────────────

func TestFailedActionsExplainTheProblemOnAPage(t *testing.T) {
	h := newHarness(t)
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Stuck", Type: "backlog", SyncStatus: "completed",
		Config: map[string]string{"Provider": "api"}})
	h.qd.mu.Lock()
	h.qd.failDeletes = true
	h.qd.mu.Unlock()
	for _, path := range []string{"/sources/s1/delete", "/settings/delete-all-sources"} {
		resp := h.postForm(path, nil)
		body := bodyString(t, resp)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", path, resp.StatusCode)
		}
		for _, want := range []string{"could not be deleted", "Qdrant had an internal error", "<nav"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the page doesn't contain %q", path, want)
			}
		}
	}
}

func TestFailedSourceSaveKeepsTheForm(t *testing.T) {
	h := newHarness(t)
	if err := os.Mkdir(h.cfg.SourcesFilePath, 0o700); err != nil {
		t.Fatal(err)
	}
	resp := h.postForm("/sources/create", url.Values{"name": {"My backlog"}, "type": {"backlog"}, "provider": {"api"},
		"Url": {"https://a.example/x"}})
	body := bodyString(t, resp)
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", resp.StatusCode)
	}
	for _, want := range []string{`value="My backlog"`, "could not be saved", "data folder", "Create source"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page doesn't contain %q", want)
		}
	}
}

// ── Navigation on narrow screens ────────────────────────────────────────────

func TestEveryPageHasAMenuButtonForNarrowScreens(t *testing.T) {
	h := newHarness(t)
	body := bodyString(t, h.get("/sources"))
	for _, want := range []string{`id="menu-button"`, `aria-controls="site-menu"`, `id="site-menu"`, `aria-current="page"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page doesn't contain %s", want)
		}
	}
}

// fakeKeyRecorder is a Qdrant that records the API keys it is sent.
func fakeKeyRecorder(t *testing.T, mu *sync.Mutex, got *[]string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*got = append(*got, r.Header.Get("api-key"))
		mu.Unlock()
		writeJSON(w, map[string]any{"result": map[string]any{"collections": []any{}}})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
