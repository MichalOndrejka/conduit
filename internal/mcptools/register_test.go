package mcptools

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"

	"github.com/MichalOndrejka/conduit/internal/models"
)

// registerLive registers the live tools (pipelines, pull requests, source
// management) on a real MCP server.
func registerLive(srcs fakeSources, mgr *fakeManager) *server.MCPServer {
	s := server.NewMCPServer("test", "0.0.0")
	RegisterPipelineTool(s, srcs, fakeCreds{})
	RegisterPullRequestTool(s, srcs, fakeCreds{})
	RegisterSourcesTool(s, mgr, newFakeRunner())
	return s
}

func TestLiveToolsAreRegisteredWithRequestSchemas(t *testing.T) {
	s := registerLive(nil, newFakeManager())
	names := strings.Join(ToolNames(s), ",")
	for _, n := range []string{"search_pipeline_run", "search_pull_request", "source_manage"} {
		if !strings.Contains(names, n) {
			t.Errorf("tool %s missing from %s", n, names)
		}
	}
	for name, modes := range map[string]int{"pipeline": 6, "manage": 5} {
		var schema map[string]any
		if name == "pipeline" {
			schema = pipelineRequestSchema()
		} else {
			schema = manageRequestSchema()
		}
		if got := len(schema["oneOf"].([]any)); got != modes {
			t.Errorf("%s schema has %d modes, want %d", name, got, modes)
		}
	}
}

func TestPipelineToolReturnsJSONAndToolErrors(t *testing.T) {
	_, srcs := fakeAdoPipeline(t)
	s := registerLive(srcs, newFakeManager())
	ctx := t.Context()

	res := callTool(t, s, ctx, "search_pipeline_run", map[string]any{"request": map[string]any{"mode": "pipelines"}})
	if res.IsError {
		t.Fatalf("error: %s", resultText(t, res))
	}
	var body struct {
		Source    map[string]string `json:"source"`
		Pipelines []struct {
			ID int `json:"id"`
		} `json:"pipelines"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &body); err != nil {
		t.Fatal(err)
	}
	if body.Source["id"] != "ci" || len(body.Pipelines) != 1 || body.Pipelines[0].ID != 12 {
		t.Fatalf("body = %+v", body)
	}

	res = callTool(t, s, ctx, "search_pipeline_run", map[string]any{"request": map[string]any{"mode": "bogus"}})
	if !res.IsError {
		t.Error("an unknown mode should be a tool error")
	}
}

func TestPullRequestToolReportsErrorsAsToolErrors(t *testing.T) {
	s := registerLive(fakeSources{}, newFakeManager())
	res := callTool(t, s, t.Context(), "search_pull_request", map[string]any{"request": map[string]any{"mode": "get"}})
	if !res.IsError || !strings.Contains(resultText(t, res), "requires url") {
		t.Fatalf("result = %+v", res)
	}
}

func TestSourceManageToolListsAndReportsErrors(t *testing.T) {
	s := registerLive(nil, newFakeManager("ado-pat"))
	ctx := t.Context()

	res := callTool(t, s, ctx, "source_manage", map[string]any{"request": map[string]any{"mode": "list"}})
	if res.IsError || !strings.Contains(resultText(t, res), `"ado-pat"`) || !strings.Contains(resultText(t, res), `"Work items"`) {
		t.Fatalf("list = %s", resultText(t, res))
	}
	res = callTool(t, s, ctx, "source_manage", map[string]any{"request": map[string]any{"mode": "get", "source_id": "nope"}})
	if !res.IsError || !strings.Contains(resultText(t, res), "no source with id") {
		t.Fatalf("get missing = %s", resultText(t, res))
	}
}

func TestToolNamesIsNilWhenServerAnswersWithAnError(t *testing.T) {
	// A server without tool capabilities replies to tools/list with an error.
	s := server.NewMCPServer("test", "0.0.0")
	if got := ToolNames(s); len(got) != 0 {
		t.Errorf("ToolNames = %v", got)
	}
}

func TestNextStepForLiveSources(t *testing.T) {
	for typ, want := range map[string]string{
		models.SourcePipelineRun: "search_pipeline_run",
		models.SourcePullRequest: "search_pull_request",
		models.SourceCodeRepo:    "source_sync trigger",
	} {
		if got := nextStep(models.SourceDefinition{Type: typ}, "index"); !strings.Contains(got, want) {
			t.Errorf("%s: %q does not mention %q", typ, got, want)
		}
	}
}

func TestConfigValueAcceptsScalars(t *testing.T) {
	for in, want := range map[any]string{" x ": "x", 5.0: "5", 2.5: "2.5", true: "true"} {
		if got, err := configValue(in); err != nil || got != want {
			t.Errorf("configValue(%v) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := configValue([]any{}); err == nil {
		t.Error("an array must be rejected")
	}
}

func TestLookupErrors(t *testing.T) {
	m := newFakeManager()
	if _, err := lookup(m, map[string]any{}); err == nil || !strings.Contains(err.Error(), "source_id is required") {
		t.Errorf("no id: %v", err)
	}
	if _, err := lookup(m, map[string]any{"source_id": "zzz"}); err == nil || !strings.Contains(err.Error(), "no source with id") {
		t.Errorf("unknown id: %v", err)
	}
}

func TestPageSliceAndFilterStrings(t *testing.T) {
	all := []int{1, 2, 3, 4, 5}
	if got, more := pageSlice(all, 1, 2); len(got) != 2 || !more {
		t.Errorf("page 1 = %v %v", got, more)
	}
	if got, more := pageSlice(all, 3, 2); len(got) != 1 || more {
		t.Errorf("page 3 = %v %v", got, more)
	}
	if got, more := pageSlice(all, 0, 2); got[0] != 1 || !more {
		t.Errorf("page 0 clamps to 1: %v %v", got, more)
	}
	if got, more := pageSlice(all, 9, 2); len(got) != 0 || more {
		t.Errorf("past the end = %v %v", got, more)
	}
}
