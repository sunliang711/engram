package mcp

import (
	"strings"
	"testing"
)

func TestServerInstructionsAndToolDefinitions(t *testing.T) {
	for _, want := range []string{"space", "project_list", "project_link", "memory_move", "project_scope", "global"} {
		if !strings.Contains(serverInstructions, want) {
			t.Fatalf("expected serverInstructions to mention %q", want)
		}
	}

	defs := toolDefinitions()
	byName := make(map[string]map[string]any, len(defs))
	for _, d := range defs {
		name, _ := d["name"].(string)
		byName[name] = d
	}

	expectedTools := []string{
		"project_list",
		"project_register",
		"project_update",
		"project_link",
		"memory_discover",
		"memory_query",
		"memory_read",
		"memory_create",
		"memory_update",
		"memory_delete",
		"memory_changes",
		"memory_promote",
		"memory_move",
	}
	if len(defs) != len(expectedTools) {
		t.Fatalf("expected %d tool definitions, got %d", len(expectedTools), len(defs))
	}
	for _, name := range expectedTools {
		def, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool definition %q", name)
		}
		desc, _ := def["description"].(string)
		if strings.TrimSpace(desc) == "" {
			t.Fatalf("tool %q has empty description", name)
		}
	}

	if !isReadOnlyTool("project_list") {
		t.Fatalf("expected project_list to be read-only")
	}
	for _, writeTool := range []string{"project_update", "project_link", "memory_move"} {
		if isReadOnlyTool(writeTool) {
			t.Fatalf("expected %q not to be read-only", writeTool)
		}
	}
}
