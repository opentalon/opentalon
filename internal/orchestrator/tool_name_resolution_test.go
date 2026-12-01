package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

// A bridged MCP server registers each tool as action "<server>__<tool>", so readAction repeats readServer.

const (
	readServer  = "depot"
	readAction  = "depot__list-persons" // registered read-only action
	writeAction = "depot__assign-item"  // registered mutating action
)

func toolNameRegistry(t *testing.T, exec PluginExecutor) *ToolRegistry {
	t.Helper()
	reg := NewToolRegistry()
	cap := PluginCapability{
		Name: readServer,
		Actions: []Action{
			{Name: readAction, ReadOnly: true},
			{Name: writeAction, ReadOnly: false},
		},
	}
	if err := reg.Register(cap, exec); err != nil {
		t.Fatalf("register: %v", err)
	}
	return reg
}

func TestIsActionReadOnly_MangledReadToolNotFound(t *testing.T) {
	reg := toolNameRegistry(t, &mockExecutor{})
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
	reg := toolNameRegistry(t, &mockExecutor{})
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
	reg := toolNameRegistry(t, &mockExecutor{})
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

const (
	restServer       = "rest"
	underscoreServer = "my_depot"
)

func hostCallOrchestrator(t *testing.T) (*Orchestrator, *recordingExecutor, context.Context) {
	t.Helper()
	exec := &recordingExecutor{}
	reg := toolNameRegistry(t, exec)
	for _, cap := range []PluginCapability{
		{Name: restServer, Actions: []Action{{Name: "assign_item"}}},
		{Name: underscoreServer, Actions: []Action{{Name: "my_depot__list-persons"}}},
	} {
		if err := reg.Register(cap, exec); err != nil {
			t.Fatalf("register %s: %v", cap.Name, err)
		}
	}
	sessions := state.NewSessionStore("")
	sessions.Create(state.SessionParams{ID: "s1"})
	orch := NewWithRules(&fakeLLM{}, reg, state.NewMemoryStore(""), sessions, OrchestratorOpts{})
	return orch, exec, actor.WithSessionID(context.Background(), "s1")
}

var otherSpellings = []struct{ plugin, action, registered string }{
	{readServer, "list-persons", readAction},
	{readServer, "list_persons", readAction},
	{readServer, "depot__list_persons", readAction},
	{restServer, "assign-item", "assign_item"},
	{underscoreServer, "my_depot__list_persons", "my_depot__list-persons"},
	{underscoreServer, "list_persons", "my_depot__list-persons"},
}

func TestRunAction_HostCallRunsTheRegisteredAction(t *testing.T) {
	exact := []struct{ plugin, action, registered string }{
		{readServer, readAction, readAction},
		{restServer, "assign_item", "assign_item"},
	}
	for _, tt := range append(exact, otherSpellings...) {
		t.Run(tt.plugin+"/"+tt.action, func(t *testing.T) {
			orch, exec, ctx := hostCallOrchestrator(t)
			if _, err := orch.RunAction(ctx, tt.plugin, tt.action, map[string]string{}); err != nil {
				t.Fatalf("RunAction(%q, %q) = %v; want it to run %q", tt.plugin, tt.action, err, tt.registered)
			}
			ran := exec.snapshot()
			if len(ran) != 1 || ran[0].Plugin != tt.plugin || ran[0].Action != tt.registered {
				t.Fatalf("RunAction(%q, %q) ran %+v; want one call of %q", tt.plugin, tt.action, ran, tt.registered)
			}
		})
	}
}

func TestRunAction_HostCallToAnUnregisteredActionIsNotFound(t *testing.T) {
	orch, exec, ctx := hostCallOrchestrator(t)
	_, err := orch.RunAction(ctx, readServer, "list-items", map[string]string{})
	if want := `action "list-items" not found in plugin "depot"`; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("RunAction of an unregistered action = %v; want an error containing %q", err, want)
	}
	if ran := exec.snapshot(); len(ran) != 0 {
		t.Errorf("an unregistered action must not run, ran %+v", ran)
	}
}

func TestExecuteCall_ModelCallRunsOnlyUnderTheRegisteredName(t *testing.T) {
	for _, tt := range otherSpellings {
		t.Run(tt.plugin+"/"+tt.action, func(t *testing.T) {
			orch, exec, ctx := hostCallOrchestrator(t)
			res := orch.executeCall(ctx, ToolCall{ID: "c1", Plugin: tt.plugin, Action: tt.action, FromLLM: true})
			if want := `action "` + tt.action + `" not found in plugin "` + tt.plugin + `"`; res.Error != want {
				t.Fatalf("a model call of %q got %q; want %q", tt.action, res.Error, want)
			}
			if ran := exec.snapshot(); len(ran) != 0 {
				t.Errorf("a model call under another spelling must not run, ran %+v", ran)
			}
		})
	}
}

func TestRun_ModelCallRunsUnderTheCanonicalNameOnly(t *testing.T) {
	for _, tt := range []struct {
		name       string
		wantResult string
	}{
		{readServer + "__" + readAction, "ok"},
		{readServer + "." + readAction, "error: " + prompts.OrchestratorWrongToolName},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exec := &recordingExecutor{}
			reg := NewToolRegistry()
			if err := reg.Register(PluginCapability{Name: readServer, Actions: []Action{
				alwaysIncluded(Action{Name: readAction, Description: "List persons.", ReadOnly: true}),
			}}, exec); err != nil {
				t.Fatal(err)
			}
			sessions := state.NewSessionStore("")
			sessions.Create(state.SessionParams{ID: "s1"})
			llm := &scriptedLLM{rounds: []provider.CompletionResponse{callOf("c1", tt.name, map[string]string{})}}
			orch := NewWithRules(llm, reg, state.NewMemoryStore(""), sessions, OrchestratorOpts{})
			if _, err := orch.Run(context.Background(), "s1", "list the persons"); err != nil {
				t.Fatal(err)
			}
			ran := exec.snapshot()
			if wantRuns := tt.wantResult == "ok"; wantRuns != (len(ran) == 1) || len(ran) > 1 {
				t.Errorf("a model call of %q ran %+v; want it to run: %v", tt.name, ran, wantRuns)
			}
			if len(llm.requests) != 2 {
				t.Fatalf("got %d LLM requests, want 2 (the call, then its result)", len(llm.requests))
			}
			msgs := llm.requests[1].Messages
			if result := msgs[len(msgs)-1]; result.Role != provider.RoleTool || result.Content != tt.wantResult {
				t.Errorf("a model call of %q got the %s message %q; want the tool result %q",
					tt.name, result.Role, result.Content, tt.wantResult)
			}
		})
	}
}
