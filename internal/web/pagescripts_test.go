package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/models"
)

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// Every page's inline scripts parse. One syntax error stops a page's whole
// script (as a string literal broken across lines once did on Sources:
// Sync, Disable and live status all went dead), and the Go tests can't
// otherwise see it. Needs Node, which CI's runners have; skipped without.
func TestPageScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	h := newHarness(t)
	synced := time.Now()
	syncErr, phase := "HTTP 401 from the server", "fetch"
	mustSave(t, h, models.SourceDefinition{ID: "s1", Name: "One", Type: "documentation", SyncStatus: "failed",
		LastSyncedAt: &synced, SyncError: &syncErr, SyncErrorPhase: &phase})

	dir := t.TempDir()
	for _, page := range []string{
		"/sources", "/sources/s1/items", "/sources/s1/edit", "/sources/create",
		"/experience", "/experience/create", "/credentials", "/credentials/create",
		"/map", "/map?kind=experience", "/stats", "/settings",
	} {
		body := bodyString(t, h.get(page))
		for i, m := range inlineScript.FindAllStringSubmatch(body, -1) {
			file := filepath.Join(dir, "page.js")
			if err := os.WriteFile(file, []byte(m[1]), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(node, "--check", file).CombinedOutput(); err != nil {
				t.Errorf("%s, script %d doesn't parse:\n%s", page, i, firstLines(string(out), 4))
			}
		}
	}
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	return strings.Join(lines[:min(n, len(lines))], "\n")
}
