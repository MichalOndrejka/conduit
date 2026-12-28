package mcptools

import (
	"slices"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/server"

	"github.com/MichalOndrejka/conduit/internal/sourcemgmt"
)

// Every source type's label is its search tool's name in Title Case
// (Source Code ↔ search_source_code), so the UI and the MCP tools name a
// type the same way.
func TestTypeLabelsAreTheSearchToolNames(t *testing.T) {
	s := server.NewMCPServer("test", "0.0.0")
	RegisterTools(s, nil, nil)
	RegisterPipelineTool(s, nil, fakeCreds{})
	RegisterPullRequestTool(s, nil, fakeCreds{})
	tools := ToolNames(s)
	for _, ti := range sourcemgmt.Types {
		want := "search_" + strings.ReplaceAll(strings.ToLower(ti.Label), " ", "_")
		if !slices.Contains(tools, want) {
			t.Errorf("type %s is labelled %q, but there is no tool %s (tools: %v)", ti.Value, ti.Label, want, tools)
		}
	}
}
