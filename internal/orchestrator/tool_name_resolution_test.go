package orchestrator

import "testing"

// A bridged MCP server registers each tool as action "<server>__<tool>", so readAction repeats readServer.

const (
	readServer  = "depot"
	readAction  = "depot__list-persons" // registered read-only action
	writeAction = "depot__assign-item"  // registered mutating action
)

func toolNameRegistry(t *testing.T) *ToolRegistry {
	t.Helper()
	reg := NewToolRegistry()
	cap := PluginCapability{
		Name: readServer,
		Actions: []Action{
			{Name: readAction, ReadOnly: true},
			{Name: writeAction, ReadOnly: false},
		},
	}
	if err := reg.Register(cap, &mockExecutor{}); err != nil {
		t.Fatalf("register: %v", err)
	}
	return reg
}

func TestIsActionReadOnly_MangledReadToolNotFound(t *testing.T) {
	reg := toolNameRegistry(t)
	if !reg.IsActionReadOnly(readServer, readAction) {
		t.Errorf("IsActionReadOnly(%q, %q) = false; want true (canonical read tool)", readServer, readAction)
	}
	for _, action := range []string{
		"depot__list_persons",
		"list-persons",
		"list_persons",
	} {
		if reg.HasAction(readServer, action) {
			t.Errorf("HasAction(%q, %q) = true; want false (lookups are exact)", readServer, action)
		}
		if reg.IsActionReadOnly(readServer, action) {
			t.Errorf("IsActionReadOnly(%q, %q) = true; want false (an unknown name fails closed)",
				readServer, action)
		}
	}
}

// Read-only actions run without confirmation, so no spelling of a write may resolve to read-only.
func TestIsActionReadOnly_WriteToolNeverReadOnly(t *testing.T) {
	reg := toolNameRegistry(t)
	for _, action := range []string{
		"depot__assign-item",
		"depot__assign_item",
		"assign-item",
		"assign_item",
	} {
		if reg.IsActionReadOnly(readServer, action) {
			t.Errorf("IsActionReadOnly(%q, %q) = true; want false (write tool must not be read-only)",
				readServer, action)
		}
	}
}

// TestIsActionReadOnly_UnknownFailsClosed keeps the fail-safe: an unknown action
// or plugin is treated as a potential write (false), never optimistically
// read-only.
func TestIsActionReadOnly_UnknownFailsClosed(t *testing.T) {
	reg := toolNameRegistry(t)
	cases := []struct{ plugin, action string }{
		{readServer, "totally-unknown"},
		{readServer, "depot__does-not-exist"},
		{"no-such-plugin", "list-persons"},
	}
	for _, tc := range cases {
		if reg.IsActionReadOnly(tc.plugin, tc.action) {
			t.Errorf("IsActionReadOnly(%q, %q) = true; want false (unknown must fail closed)",
				tc.plugin, tc.action)
		}
	}
}
