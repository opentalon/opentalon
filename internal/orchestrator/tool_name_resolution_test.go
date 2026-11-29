package orchestrator

import "testing"

// A bridged MCP server registers its tools under the "<server>__<tool>" action
// name (e.g. "depot__list-persons"), and the orchestrator prefixes the plugin,
// so the canonical FQN offered to the model is "depot__depot__list-persons".
// Tool names are looked up exactly as registered — by the read-only check
// (IsActionReadOnly), by dispatch, resolveAction and resolveVisibleTool alike.
// A spelling the model altered is not the tool it names:
//
//	depot__depot__list-persons  (canonical)
//	depot__depot__list_persons  (underscore for hyphen)
//	depot__list-persons         (one prefix dropped)
//	depot__list_persons
//	list-persons                (both prefixes dropped)
//	list_persons
//
// toolfqn.Split turns each prefixed spelling into (plugin="depot",
// action=<remainder>); a name with both prefixes dropped has no plugin part and
// is answered with the wrong-tool-name error before any lookup. Only the
// canonical action "depot__list-persons" is found; every other spelling is unknown and
// fails closed: never read-only, so it can never skip the confirmation gate.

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

// TestIsActionReadOnly_MangledReadToolNotFound: the read tool is read-only
// under its canonical name only; every altered spelling is not found and is
// treated as a potential write (false).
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

// TestIsActionReadOnly_WriteToolNeverReadOnly is the safety property: no
// spelling of a MUTATING tool may ever resolve to read-only, which would let a
// write skip the confirmation gate.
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
