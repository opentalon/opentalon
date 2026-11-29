package orchestrator

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

func historyLine(m provider.Message) string {
	var b strings.Builder
	b.WriteString(string(m.Role) + ": " + m.Content)
	for _, c := range m.ToolCalls {
		args := make([]string, 0, len(c.Arguments))
		for k, v := range c.Arguments {
			args = append(args, k+"="+v)
		}
		sort.Strings(args)
		fmt.Fprintf(&b, " [call %s %s(%s)]", c.ID, c.Name, strings.Join(args, ", "))
	}
	if m.ToolCallID != "" {
		b.WriteString(" [answers " + m.ToolCallID + "]")
	}
	return b.String()
}

func requestHistory(req *provider.CompletionRequest) []string {
	var lines []string
	for _, m := range req.Messages {
		if m.Role != provider.RoleSystem {
			lines = append(lines, historyLine(m))
		}
	}
	return lines
}

func TestRun_RequestHistoryOnEveryLoopPath(t *testing.T) {
	read := callOf("c1", "p__read", map[string]string{"q": "x"})
	loadWrite := callOf("c1", "_meta__load_tools", map[string]string{"names": "p__write"})
	write := callOf("c9", "p__gated", map[string]string{"name": "A"})
	loaded := `{"loaded":["p__write"],"ready":true,"instruction":` + fmt.Sprintf("%q", prompts.LoadToolsContinue) + `}`
	for _, tc := range []struct {
		name    string
		rounds  []provider.CompletionResponse
		approve bool
		want    [][]string
	}{
		{
			name:   "tool rounds",
			rounds: []provider.CompletionResponse{read, {Content: "Found one."}},
			want: [][]string{
				{"user: find x"},
				{"user: find x", "assistant:  [call c1 p__read(q=x)]", "tool: executed p.read [answers c1]"},
			},
		},
		{
			name:   "empty reply retried",
			rounds: []provider.CompletionResponse{{}, {Content: "Found one."}},
			want: [][]string{
				{"user: find x"},
				{"user: find x", "user: " + prompts.OrchestratorEmptyReply},
			},
		},
		{
			name:   "phantom completion nudged",
			rounds: []provider.CompletionResponse{loadWrite, {Content: "Done, it is written."}, {Content: "Nothing was written yet."}},
			want: [][]string{
				{"user: find x"},
				{"user: find x", "assistant:  [call c1 _meta__load_tools(names=p__write)]", "tool: " + loaded + " [answers c1]"},
				{"user: find x", "assistant:  [call c1 _meta__load_tools(names=p__write)]", "tool: " + loaded + " [answers c1]",
					"assistant: Done, it is written.", "user: " + prompts.OrchestratorPhantomCompletion},
			},
		},
		{
			name:   "repeated call stopped",
			rounds: []provider.CompletionResponse{read, read, {Content: "Found one."}},
			want: [][]string{
				{"user: find x"},
				{"user: find x", "assistant:  [call c1 p__read(q=x)]", "tool: executed p.read [answers c1]"},
				{"user: find x", "assistant:  [call c1 p__read(q=x)]", "tool: executed p.read [answers c1]",
					"user: " + prompts.OrchestratorRepeatedCall},
			},
		},
		{
			name:    "approved call",
			rounds:  []provider.CompletionResponse{write, {Content: "Written."}},
			approve: true,
			want: [][]string{
				{"user: find x"},
				{"user: find x", "assistant:  [call c9 p__gated(name=A)]", "tool: executed p.gated [answers c9]"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry := NewToolRegistry()
			if err := registry.Register(PluginCapability{
				Name: "p", Description: "history fixtures",
				Actions: []Action{
					alwaysIncluded(Action{Name: "read", Description: "Read.", ReadOnly: true, Parameters: []Parameter{{Name: "q", Description: "Query."}}}),
					alwaysIncluded(Action{Name: "gated", Description: "Write, after approval.", Parameters: []Parameter{{Name: "name", Description: "Name."}}}),
					{Name: "write", Description: "Write."},
				},
			}, &echoExecutor{}); err != nil {
				t.Fatalf("register: %v", err)
			}
			if err := registry.Register(PluginCapability{Name: "conf", Actions: []Action{{Name: "check"}}}, confirmOnly("gated")); err != nil {
				t.Fatalf("register: %v", err)
			}
			sessions := state.NewSessionStore("")
			sessions.Create(state.SessionParams{ID: "s1"})
			llm := &scriptedLLM{rounds: tc.rounds}
			orch := NewWithRules(llm, registry, state.NewMemoryStore(""), sessions, OrchestratorOpts{
				Confirmation: ConfirmationConfig{Plugin: "conf", Action: "check"},
			})
			ctx := actor.WithSessionID(context.Background(), "s1")
			if _, err := orch.Run(ctx, "s1", "find x"); err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tc.approve {
				if _, err := orch.Run(actor.WithConfirmationDecision(ctx, "approve"), "s1", "approve"); err != nil {
					t.Fatalf("Run approve: %v", err)
				}
			}
			var got [][]string
			for _, req := range llm.requests {
				if callKind(req) == callChat {
					got = append(got, requestHistory(req))
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("request histories:\n%s\nwant:\n%s", renderHistories(got), renderHistories(tc.want))
			}
		})
	}
}

func renderHistories(hs [][]string) string {
	var b strings.Builder
	for i, h := range hs {
		fmt.Fprintf(&b, "request %d:\n", i+1)
		for _, l := range h {
			b.WriteString("  " + l + "\n")
		}
	}
	return b.String()
}
