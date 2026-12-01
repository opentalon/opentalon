package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opentalon/opentalon/internal/config"
	"github.com/opentalon/opentalon/internal/orchestrator"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

type schedulerScriptLLM struct {
	mu       sync.Mutex
	call     string
	rounds   int
	requests []*provider.CompletionRequest
}

func (l *schedulerScriptLLM) Complete(_ context.Context, req *provider.CompletionRequest) (*provider.CompletionResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests = append(l.requests, req)
	if n := len(l.requests); n <= l.rounds {
		return &provider.CompletionResponse{ToolCalls: []provider.ToolCall{{ID: fmt.Sprintf("c%d", n), Name: l.call, Arguments: map[string]string{}}}}, nil
	}
	return &provider.CompletionResponse{Content: "done"}, nil
}

type pingExecutor struct {
	mu    sync.Mutex
	calls int
}

func (e *pingExecutor) Execute(_ context.Context, call orchestrator.ToolCall) orchestrator.ToolResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	return orchestrator.ToolResult{CallID: call.ID, Content: "pong"}
}

func (e *pingExecutor) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type sentNotification struct{ channel, conversation, content string }

type recordingNotifier struct {
	mu   sync.Mutex
	sent []sentNotification
}

func (n *recordingNotifier) Notify(_ context.Context, channelID, conversationID, content string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, sentNotification{channelID, conversationID, content})
	return nil
}

func (n *recordingNotifier) snapshot() []sentNotification {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]sentNotification(nil), n.sent...)
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The orchestrator and the scheduler are wired from the configuration as main wires them.
func startSchedulerFromConfig(t *testing.T, yaml string, llm orchestrator.LLMClient, reg *orchestrator.ToolRegistry,
	notifier *recordingNotifier, dataDir string) (*orchestrator.Orchestrator, error) {
	t.Helper()
	cfg, err := config.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	sessions := state.NewSessionStore("")
	sessions.Create(state.SessionParams{ID: "s1"})
	orch := orchestrator.NewWithRules(llm, reg, state.NewMemoryStore(""), sessions, orchestrator.OrchestratorOpts{
		SchedulingRules: cfg.Scheduler.ChatTools,
	})
	sched, err := startScheduler(cfg.Scheduler, orch, notifier, dataDir, reg)
	if err == nil {
		t.Cleanup(sched.Stop)
	}
	return orch, err
}

func TestStartScheduler_SwitchOffersToolsAndRulesAndStaticJobsFireEitherWay(t *testing.T) {
	for _, tt := range []struct {
		name string
		key  string
		on   bool
	}{
		{"absent", "", false},
		{"off", "  chat_tools: false\n", false},
		{"on", "  chat_tools: true\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ping := &pingExecutor{}
			reg := orchestrator.NewToolRegistry()
			if err := reg.Register(orchestrator.PluginCapability{Name: "probe", Actions: []orchestrator.Action{{Name: "ping"}}}, ping); err != nil {
				t.Fatal(err)
			}
			// The second call runs a tool the first one loaded.
			llm := &schedulerScriptLLM{call: "scheduler__list_jobs", rounds: 2}
			yaml := "scheduler:\n" + tt.key + "  jobs:\n    - name: tick\n      interval: 20ms\n      action: probe__ping\n"
			orch, err := startSchedulerFromConfig(t, yaml, llm, reg, &recordingNotifier{}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the static job to fire", func() bool { return ping.count() > 0 })

			if _, err := orch.Run(context.Background(), "s1", "which jobs do I have?"); err != nil {
				t.Fatal(err)
			}
			if len(llm.requests) != 3 {
				t.Fatalf("got %d LLM requests, want 3", len(llm.requests))
			}
			first := llm.requests[0]
			var offered []string
			for _, tool := range append(append([]provider.ToolDefinition(nil), first.Tools...), first.LoadableTools...) {
				offered = append(offered, tool.Name)
			}
			for _, name := range []string{"scheduler__create_job", "scheduler__remind_me", "reminder__say"} {
				if got := strings.Contains(strings.Join(offered, " "), name); got != tt.on {
					t.Errorf("%s offered to the model: %v, want %v (offered: %v)", name, got, tt.on, offered)
				}
			}
			for _, rule := range prompts.SchedulingRules {
				if got := strings.Contains(first.Messages[0].Content, rule); got != tt.on {
					t.Errorf("scheduling rule %.40q in the system prompt: %v, want %v", rule, got, tt.on)
				}
			}
			result := func(request int) string {
				msgs := llm.requests[request].Messages
				return msgs[len(msgs)-1].Content
			}
			if got, want := result(2), "No scheduled jobs."; tt.on && got != want {
				t.Errorf("scheduler__list_jobs with the switch on got %q, want %q", got, want)
			}
			if got, want := result(1), `error: plugin "scheduler" not found`; !tt.on && got != want {
				t.Errorf("scheduler__list_jobs with the switch off got %q, want %q", got, want)
			}
		})
	}
}

// A stored reminder is delivered whatever the switch says; without the switch the model can neither see nor call the tool.
func TestStartScheduler_StoredReminderRunsAfterTheStartWhateverTheSwitch(t *testing.T) {
	for _, tt := range []struct {
		name string
		key  string
		on   bool
	}{
		{"switch on", "  chat_tools: true\n", true},
		{"switch off", "  chat_tools: false\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dataDir := t.TempDir()
			at := time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano)
			writeStore(t, dataDir, fmt.Sprintf(`- name: remind-u
  at: %q
  action: reminder__say
  args:
    message: stretch your legs
  notify_channel: chat
  notify_conversation_id: conv-1
  source: dynamic
  created_by: u
`, at))
			reg := orchestrator.NewToolRegistry()
			notifier := &recordingNotifier{}
			llm := &schedulerScriptLLM{call: "reminder__say", rounds: 1}
			orch, err := startSchedulerFromConfig(t, "scheduler:\n"+tt.key, llm, reg, notifier, dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if !reg.HasAction("reminder", "say") {
				t.Fatal("the reminder tool is not registered after the start")
			}
			if _, err := orch.Run(context.Background(), "s1", "remind me to stretch"); err != nil {
				t.Fatal(err)
			}
			first := llm.requests[0]
			var offered []string
			for _, tool := range append(append([]provider.ToolDefinition(nil), first.Tools...), first.LoadableTools...) {
				offered = append(offered, tool.Name)
			}
			if got := strings.Contains(strings.Join(offered, " "), "reminder__say"); got != tt.on {
				t.Errorf("reminder__say offered to the model: %v, want %v (offered: %v)", got, tt.on, offered)
			}
			if got := strings.Contains(first.Messages[0].Content, "## reminder"); got != tt.on {
				t.Errorf("the reminder tool in the system prompt: %v, want %v", got, tt.on)
			}
			msgs := llm.requests[1].Messages
			refusal := `action "say" can only be invoked by the user, not the LLM`
			if got := strings.Contains(msgs[len(msgs)-1].Content, refusal); got == tt.on {
				t.Errorf("the model's reminder__say call refused: %v, want %v (result: %q)", got, !tt.on, msgs[len(msgs)-1].Content)
			}
			waitFor(t, "the stored reminder to run", func() bool { return len(notifier.snapshot()) > 0 })
			if got, want := notifier.snapshot(), []sentNotification{{"chat", "conv-1", "stretch your legs"}}; fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("notified %v, want %v", got, want)
			}
		})
	}
}

func TestStartScheduler_StopsTheStart(t *testing.T) {
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for _, tt := range []struct {
		name      string
		jobs      string
		store     string
		storeMode os.FileMode
		wantErr   []string // {store} stands for the store's path
	}{
		{
			name:    "static job in dot form",
			jobs:    "  jobs:\n    - name: agents-tick\n      interval: 1m\n      action: agents.tick\n",
			wantErr: []string{`static job "agents-tick"`, `"agents.tick"`},
		},
		{
			name: "stored job in dot form",
			store: fmt.Sprintf(`- name: remind-u
  at: %q
  action: reminder.say
  source: dynamic
- name: keep
  interval: 1h
  action: reminder__say
  source: dynamic
`, future),
			storeMode: 0o600,
			wantErr:   []string{`stored job "remind-u"`, "{store}", `"reminder.say"`},
		},
		{
			name: "store not writable after dropping a past one-shot",
			store: fmt.Sprintf(`- name: ghost
  at: %q
  action: reminder__say
  source: dynamic
- name: keep
  at: %q
  action: reminder__say
  source: dynamic
`, past, future),
			storeMode: 0o400,
			wantErr:   []string{"{store}"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.storeMode == 0o400 && os.Geteuid() == 0 {
				t.Skip("root writes a read-only file")
			}
			dataDir := t.TempDir()
			store := filepath.Join(dataDir, "scheduler", "jobs.yaml")
			if tt.store != "" {
				writeStore(t, dataDir, tt.store)
				if err := os.Chmod(store, tt.storeMode); err != nil {
					t.Fatal(err)
				}
			}
			reg := orchestrator.NewToolRegistry()
			_, err := startSchedulerFromConfig(t, "scheduler:\n  chat_tools: true\n"+tt.jobs, &schedulerScriptLLM{}, reg, &recordingNotifier{}, dataDir)
			if err == nil {
				t.Fatal("the start went on")
			}
			for _, want := range tt.wantErr {
				if want = strings.ReplaceAll(want, "{store}", store); !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
			if _, ok := reg.GetCapability("scheduler"); ok {
				t.Error("the scheduler tool was registered on a start that stopped")
			}
			if tt.store == "" {
				return
			}
			got, readErr := os.ReadFile(store)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !bytes.Equal(got, []byte(tt.store)) {
				t.Errorf("the store changed:\n%s", got)
			}
		})
	}
}

func writeStore(t *testing.T, dataDir, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataDir, "scheduler"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "scheduler", "jobs.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
