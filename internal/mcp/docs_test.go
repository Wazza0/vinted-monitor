package mcp

import (
	"os"
	"strings"
	"testing"
)

// TestDocsListEveryTool keeps docs/mcp.md in step with the tools and resources.
func TestDocsListEveryTool(t *testing.T) {
	data, err := os.ReadFile("../../docs/mcp.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(data)
	for _, tool := range tools {
		if !strings.Contains(doc, "| `"+tool.name+"` |") {
			t.Errorf("docs/mcp.md does not list the tool %s", tool.name)
		}
	}
	for _, r := range resources {
		if !strings.Contains(doc, "| `"+r.uri+"` |") {
			t.Errorf("docs/mcp.md does not list the resource %s", r.uri)
		}
	}
	for _, version := range append([]string{modernVersion}, legacyVersions...) {
		if !strings.Contains(doc, "`"+version+"`") {
			t.Errorf("docs/mcp.md does not mention protocol %s", version)
		}
	}
}
