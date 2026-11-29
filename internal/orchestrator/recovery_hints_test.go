package orchestrator

import (
	"context"
	"strings"
	"testing"

	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

// A reply the agent loop cannot act on is answered with a recovery message the
// model reads in the next request: an empty reply gets
// prompts.OrchestratorEmptyReply as the last message, a call whose name has no
// plugin part gets prompts.OrchestratorWrongToolName as its tool result. Both
// tell the model to call the tool natively by its exact name.
func TestRecoveryHints(t *testing.T) {
	cases := []struct {
		name  string
		reply provider.CompletionResponse
		check func(t *testing.T, last provider.Message)
		want  []string
	}{
		{"empty reply", provider.CompletionResponse{},
			func(t *testing.T, last provider.Message) {
				if last.Role != provider.RoleUser || last.Content != prompts.OrchestratorEmptyReply {
					t.Errorf("last message = %s %q, want the empty-reply hint", last.Role, last.Content)
				}
			},
			[]string{"native tool call", "exact name", "plain language"}},
		{"tool name in the wrong form",
			provider.CompletionResponse{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "lookup", Arguments: map[string]string{"q": "x"}}}},
			func(t *testing.T, last provider.Message) {
				if last.Role != provider.RoleTool || last.ToolCallID != "c1" || !strings.Contains(last.Content, prompts.OrchestratorWrongToolName) {
					t.Errorf("last message = %s (call %q) %q, want the tool result of c1 carrying the wrong-name error",
						last.Role, last.ToolCallID, last.Content)
				}
			},
			[]string{"native tool call", "exact name", "plugin__action"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registry := NewToolRegistry()
			if err := registry.Register(PluginCapability{
				Name: "p", Description: "Test plugin",
				Actions: []Action{alwaysIncluded(Action{Name: "lookup", Description: "Look something up.", ReadOnly: true,
					Parameters: []Parameter{{Name: "q", Description: "Query."}}})},
			}, &echoExecutor{}); err != nil {
				t.Fatalf("register: %v", err)
			}
			sessions := state.NewSessionStore("")
			sessions.Create(state.SessionParams{ID: "s1"})
			llm := &scriptedLLM{rounds: []provider.CompletionResponse{tc.reply}}
			orch := NewWithRules(llm, registry, state.NewMemoryStore(""), sessions, OrchestratorOpts{})

			if _, err := orch.Run(context.Background(), "s1", "how many items are there?"); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if len(llm.requests) < 2 {
				t.Fatalf("expected a request after the first reply, got %d request(s)", len(llm.requests))
			}
			msgs := llm.requests[1].Messages
			if len(msgs) == 0 {
				t.Fatal("request after the first reply carries no messages")
			}
			last := msgs[len(msgs)-1]
			tc.check(t, last)
			for _, w := range tc.want {
				if !strings.Contains(last.Content, w) {
					t.Errorf("recovery message lacks %q:\n%s", w, last.Content)
				}
			}
		})
	}
}
