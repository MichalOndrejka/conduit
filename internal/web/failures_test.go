package web

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/MichalOndrejka/conduit/internal/models"
)

// Each danger-zone action must say it failed when Qdrant refuses it, and
// leave the sources' status alone when nothing was dropped.
func TestDangerZoneReportsQdrantFailures(t *testing.T) {
	cases := []struct {
		path, wantNotice string
		fail             func(*fakeQdrant)
		wantStatus       string
	}{
		{"/settings/delete-all-experiences", "experiences_delete_failed", func(q *fakeQdrant) { q.failDropColl = true }, "completed"},
		{"/settings/clean-experience-embeddings", "experience_embeddings_clean_failed", func(q *fakeQdrant) { q.failDropColl = true }, "completed"},
		{"/settings/clean-source-embeddings", "source_embeddings_clean_failed", func(q *fakeQdrant) { q.failList = true }, "completed"},
		// A drop that fails part-way may have emptied some collections.
		{"/settings/clean-source-embeddings", "source_embeddings_clean_failed", func(q *fakeQdrant) { q.failDropColl = true }, "needs-reindex"},
	}
	for _, c := range cases {
		h := newHarness(t)
		mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "A", Type: "backlog", SyncStatus: "completed"})
		h.qd.mu.Lock()
		h.qd.collections[models.CollectionBacklog] = true
		h.qd.collections[models.CollectionExperience] = true
		c.fail(h.qd)
		h.qd.mu.Unlock()

		resp := h.postForm(c.path, nil)
		if loc := resp.Header.Get("Location"); loc != "/settings?notice="+c.wantNotice {
			t.Errorf("%s: Location = %q, want notice %s", c.path, loc, c.wantNotice)
		}
		if got, _ := h.sources.Get("s1"); got.SyncStatus != c.wantStatus {
			t.Errorf("%s: SyncStatus = %q, want %q", c.path, got.SyncStatus, c.wantStatus)
		}
		if body := bodyString(t, h.get("/settings")); !strings.Contains(body, c.wantNotice+":") {
			t.Errorf("the Settings page has no message for %s", c.wantNotice)
		}
	}
}

func TestExperienceDeleteFailureIsShown(t *testing.T) {
	h := newHarness(t)
	h.qd.mu.Lock()
	h.qd.failDeletes = true
	h.qd.mu.Unlock()
	resp := h.postForm("/experience/abc/delete", nil)
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc == "/experience" {
		t.Fatalf("status = %d, Location = %q, want a redirect that reports the failure", resp.StatusCode, loc)
	}
	if body := bodyString(t, h.get(loc)); !strings.Contains(body, "was not deleted") {
		t.Error("the Experience page does not say the delete failed")
	}
}

func TestExperienceAddFailureExplainsTheProblem(t *testing.T) {
	h := newHarnessNoHealthWait(t)
	body := bodyString(t, h.postForm("/experience/create", url.Values{"situation": {"s"}, "guidance": {"g"}}))
	if strings.Contains(body, "dial tcp") || strings.Contains(body, "connectex") {
		t.Error("the form shows the raw network error instead of an explanation")
	}
}

func TestCredentialsPageReportsUnreadableSources(t *testing.T) {
	h := newHarness(t)
	// A directory where the file should be can't be read as one.
	if err := os.Mkdir(h.cfg.SourcesFilePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if body := bodyString(t, h.get("/credentials")); !strings.Contains(body, "Could not read the sources") {
		t.Error("the page hides that it can't tell which sources use a credential")
	}
}

func TestShortenedTextStaysValidUTF8(t *testing.T) {
	long := strings.Repeat("ž", 40)
	if got := firstLine(long, 7); !utf8.ValidString(got) || got != "žžž…" {
		t.Errorf("firstLine = %q", got)
	}
	for name, svg := range map[string]string{
		"ranked":  string(rankedBars([]rankedBar{{Label: "a" + long, Value: 1, Text: "1"}}, "calls", 400)),
		"stacked": string(stackedBars([]stackedBar{{Label: "a" + long, Values: []float64{1}, Text: "1"}}, []stackSeries{{Name: "s", Color: "red"}}, 400)),
	} {
		if want := ">a" + strings.Repeat("ž", 22) + "…<"; !utf8.ValidString(svg) || !strings.Contains(svg, want) {
			t.Errorf("%s bars cut the label badly", name)
		}
	}
}
