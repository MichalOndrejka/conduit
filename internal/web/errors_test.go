package web

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

const contextLimitErr = `embedding API: HTTP 400: {"error":{"message":"the input length exceeds the context length"}}`

// A known sync error shows its friendly explanation on the card, with the
// raw error after it in the tooltip.
func TestHandleIndexExplainsAKnownSyncError(t *testing.T) {
	h := newHarness(t)
	msg, phase := contextLimitErr, "embed"
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Long", Type: "documentation",
		SyncStatus: "failed", SyncError: &msg, SyncErrorPhase: &phase})

	body := html.UnescapeString(bodyString(t, h.get("/sources")))
	if !strings.Contains(body, "Sync failed during embed: The text sent to the embedding model is longer") {
		t.Error("card does not show the friendly explanation")
	}
	if !strings.Contains(body, "Details: "+msg) {
		t.Error("tooltip does not carry the raw error")
	}
}

func TestStatusSendsTheSyncErrorHint(t *testing.T) {
	h := newHarness(t)
	msg, phase := contextLimitErr, "embed"
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "Long", Type: "documentation",
		SyncStatus: "failed", SyncError: &msg, SyncErrorPhase: &phase})
	mustSave(t, h, models.SourceDefinition{ID: "s2", Name: "Fine", Type: "documentation"})

	var out []sourceStatus
	if err := json.Unmarshal([]byte(bodyString(t, h.get("/status"))), &out); err != nil {
		t.Fatal(err)
	}
	for _, st := range out {
		switch st.ID {
		case "s1":
			if !strings.Contains(st.SyncErrorHint, "Max input tokens") {
				t.Errorf("hint = %q, want the Max input tokens advice", st.SyncErrorHint)
			}
		case "s2":
			if st.SyncErrorHint != "" {
				t.Errorf("hint for a source with no error = %q", st.SyncErrorHint)
			}
		}
	}
}

func TestSyncErrorHintWithoutAPhase(t *testing.T) {
	msg := "HTTP 401 from https://dev.azure.com/x: no"
	if got := syncErrorHint(nil, &msg, nil); got == "" {
		t.Error("an error with no phase should still be explained")
	}
}

func TestVerifyEmbeddingExplainsTheContextLimit(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"the input length exceeds the context length"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)

	out := decodeJSON(t, h.postMultipart("/settings/verify/embedding", url.Values{
		"model": {"m"}, "base_url": {srv.URL}, "dimensions": {"3"}, "max_input_tokens": {"512"},
	}))
	if out["ok"] != false || !strings.Contains(out["message"].(string), "Max input tokens") {
		t.Errorf("verify = %v, want the friendly context-limit message", out)
	}
	if !strings.Contains(out["detail"].(string), "HTTP 400") {
		t.Errorf("detail = %v, want the raw error", out["detail"])
	}
}

func TestSourcePreviewExplainsA401AndKeepsTheDetail(t *testing.T) {
	h := newHarness(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer api.Close()

	out := decodeJSON(t, h.postForm("/sources/preview", url.Values{
		"type": {"backlog"}, "provider": {"api"}, "Url": {api.URL},
	}))
	if !strings.Contains(out["error"].(string), "Credentials page") {
		t.Errorf("error = %v, want the credential advice", out["error"])
	}
	if !strings.Contains(out["detail"].(string), api.URL) {
		t.Errorf("detail = %v, want the raw error", out["detail"])
	}
}

func TestFriendlyErrorFallsBackToTheRawError(t *testing.T) {
	s := &Server{}
	if got := s.friendlyError("something odd", ""); got != "something odd" {
		t.Errorf("friendlyError = %q", got)
	}
}
