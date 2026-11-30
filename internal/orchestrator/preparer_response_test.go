package orchestrator

import (
	"context"
	"testing"

	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

// A content preparer plugin answers a turn in one of three ways: the message
// goes to the model, as written or rewritten; the preparer's message is the
// reply and the model is not asked; or its invoke steps run
// (TestPreparerReturnsInvokeSingle, TestPreparerReturnsInvokeArray). The
// preparer gets the user's message as its only argument, also when the session
// has history.
func TestRun_ContentPreparerResults(t *testing.T) {
	const asked = "how many drills are lent out?"
	cases := []struct {
		name      string
		prepared  string // what the preparer returns
		wantModel string // the user message the model gets; "" = the model is not asked
		wantReply string
	}{
		{"sent to the model as written", asked, asked, "model reply"},
		{"rewritten as text", "how many drills are lent out right now?", "how many drills are lent out right now?", "model reply"},
		{"rewritten as JSON", `{"send_to_llm": true, "message": "drills lent out"}`, "drills lent out", "model reply"},
		{"rewritten as JSON with fields no longer read",
			`{"send_to_llm": true, "message": "drills lent out", "relevant_tools": ["depot__list-items"],` +
				` "knowledge_candidates": [{"article_id": "kb_a", "content": "body", "score": 0.7}]}`,
			"drills lent out", "model reply"},
		{"message", `{"send_to_llm": false, "message": "Unknown command: /drills. Try /commands."}`,
			"", "Unknown command: /drills. Try /commands."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var args map[string]string
			registry := NewToolRegistry()
			_ = registry.Register(PluginCapability{Name: "commands", Actions: []Action{{Name: "prepare"}}},
				&capturingExecutor{fn: func(call ToolCall) ToolResult {
					args = call.Args
					return ToolResult{CallID: call.ID, Content: tc.prepared}
				}})
			sessions := state.NewSessionStore("")
			sessions.Create(state.SessionParams{ID: "s1"})
			_ = sessions.AddMessage("s1", provider.Message{Role: provider.RoleUser, Content: "list the drills"})
			_ = sessions.AddMessage("s1", provider.Message{Role: provider.RoleAssistant, Content: "There are 12 drills."})
			llm := &capturingLLM{responses: []string{"model reply"}}
			orch := NewWithRules(llm, registry, state.NewMemoryStore(""), sessions, OrchestratorOpts{
				ContentPreparers: []ContentPreparerEntry{{Plugin: "commands", Action: "prepare"}},
			})

			result, err := orch.Run(context.Background(), "s1", asked)
			if err != nil {
				t.Fatal(err)
			}
			if result.Response != tc.wantReply {
				t.Errorf("reply = %q, want %q", result.Response, tc.wantReply)
			}
			if len(args) != 1 || args["text"] != asked {
				t.Errorf("preparer arguments = %v, want only text = %q", args, asked)
			}
			if tc.wantModel == "" {
				if len(llm.requests) != 0 {
					t.Errorf("model asked %d times, want not at all", len(llm.requests))
				}
				return
			}
			if len(llm.requests) != 1 {
				t.Fatalf("model asked %d times, want once", len(llm.requests))
			}
			msgs := llm.requests[0].Messages
			if last := msgs[len(msgs)-1]; last.Role != provider.RoleUser || last.Content != tc.wantModel {
				t.Errorf("model got %+v last, want the user message %q", last, tc.wantModel)
			}
		})
	}
}
