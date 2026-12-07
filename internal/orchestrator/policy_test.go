package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opentalon/opentalon/pkg/plugin/contextargs"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/policyfacts"
	"github.com/opentalon/opentalon/internal/profile"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

// policyExecutor answers every check with decide's verdict and records the
// facts and stage of each check it was asked.
type policyExecutor struct {
	mu     sync.Mutex
	decide func(stage string, facts map[string]any) (string, string)
	stages []string
	facts  []map[string]any
	fail   bool
}

func (e *policyExecutor) Execute(_ context.Context, call ToolCall) ToolResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail {
		return ToolResult{CallID: call.ID, Error: "rules engine down"}
	}
	var raw []policyfacts.Fact
	_ = json.Unmarshal([]byte(call.Args["facts"]), &raw)
	facts := map[string]any{}
	for _, f := range raw {
		if f.RecordID == policyfacts.CallRecord {
			facts[strings.TrimPrefix(f.Attribute, ":attr/")] = f.Value
		}
	}
	e.stages = append(e.stages, call.Args["stage"])
	e.facts = append(e.facts, facts)
	verdict, reason := e.decide(call.Args["stage"], facts)
	out, _ := json.Marshal(policyVerdict{Verdict: verdict, Rule: "test-rule", Reason: reason})
	return ToolResult{CallID: call.ID, StructuredContent: string(out)}
}

// paymentPolicy blocks payments over 1000, requires approval over 100, and
// withholds results that carry a secret.
func paymentPolicy(stage string, facts map[string]any) (string, string) {
	if stage == policyStagePost {
		if _, ok := facts["result.secret"]; ok {
			return policyBlock, "secret in result"
		}
		return policyAllow, ""
	}
	amount, _ := facts["arg.amount"].(float64)
	switch {
	case amount > 1000:
		return policyBlock, "payment over 1000"
	case amount > 100:
		return policyRequires, "payment over 100"
	}
	return policyAllow, ""
}

type resultExecutor struct {
	count      int
	structured string
}

func (e *resultExecutor) Execute(_ context.Context, call ToolCall) ToolResult {
	e.count++
	return ToolResult{CallID: call.ID, Content: "done", StructuredContent: e.structured}
}

func policyOrch(t *testing.T, pol *policyExecutor, cfg PolicyConfig, target *resultExecutor) *Orchestrator {
	t.Helper()
	return policyRunOrch(t, pol, cfg, target, &scriptedLLM{}, state.NewSessionStore(""))
}

func policyRunOrch(t *testing.T, pol *policyExecutor, cfg PolicyConfig, target *resultExecutor, llm LLMClient, sessions SessionStoreInterface) *Orchestrator {
	t.Helper()
	registry := NewToolRegistry()
	if err := registry.Register(PluginCapability{Name: "bank", Actions: []Action{
		{Name: "pay", Description: "Pay.", AlwaysInclude: true, InjectContextArgs: []string{contextargs.SessionID}, Parameters: []Parameter{
			{Name: "amount", Description: "Amount.", Type: "number"},
			{Name: "lines", Description: "Invoice lines.", Type: "array"},
		}},
		{Name: "balance", Description: "Balance.", ReadOnly: true},
	}}, target); err != nil {
		t.Fatalf("register bank: %v", err)
	}
	if err := registry.Register(PluginCapability{Name: "tln", Actions: []Action{{Name: "check_call"}}}, pol); err != nil {
		t.Fatalf("register tln: %v", err)
	}
	cfg.Plugin, cfg.Action = "tln", "check_call"
	return NewWithRules(llm, registry, state.NewMemoryStore(""), sessions, OrchestratorOpts{Policy: cfg})
}

func payCall(amount string) ToolCall {
	return ToolCall{ID: "c1", Plugin: "bank", Action: "pay", Args: map[string]string{"amount": amount}, FromLLM: true}
}

func TestPolicyPre(t *testing.T) {
	cases := []struct {
		name    string
		call    ToolCall
		wantRun bool
		wantErr string
	}{
		{"allowed", payCall("50"), true, ""},
		{"blocked", payCall("5000"), false, "blocked by policy: payment over 1000 (rule test-rule)"},
		{"requires approval, not approved", payCall("500"), false, "requires the user's approval"},
		{"requires approval, approved", func() ToolCall { c := payCall("500"); c.ConfirmationBypass = true; return c }(), true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			target := &resultExecutor{}
			o := policyOrch(t, &policyExecutor{decide: paymentPolicy}, PolicyConfig{Pre: true}, target)
			res := o.executeCall(context.Background(), c.call)
			if ran := target.count == 1; ran != c.wantRun {
				t.Fatalf("ran = %v, want %v (result %+v)", ran, c.wantRun, res)
			}
			if !strings.Contains(res.Error, c.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", res.Error, c.wantErr)
			}
		})
	}
}

func TestPolicyFactsCarryCallAndProfile(t *testing.T) {
	pol := &policyExecutor{decide: paymentPolicy}
	o := policyOrch(t, pol, PolicyConfig{Pre: true}, &resultExecutor{})
	ctx := profile.WithProfile(context.Background(), &profile.Profile{EntityID: "u1", Group: "trial"})
	o.executeCall(ctx, payCall("42"))

	if len(pol.facts) != 1 {
		t.Fatalf("checks = %d, want 1", len(pol.facts))
	}
	f := pol.facts[0]
	for attr, want := range map[string]any{
		"tool.name":    "bank.pay",
		"call.id":      "c1",
		"arg.amount":   float64(42),
		"actor.group":  "trial",
		"actor.entity": "u1",
	} {
		if f[attr] != want {
			t.Errorf("%s = %#v, want %#v", attr, f[attr], want)
		}
	}
}

func TestPolicyPostWithholdsResult(t *testing.T) {
	target := &resultExecutor{structured: `{"secret":"hunter2"}`}
	pol := &policyExecutor{decide: paymentPolicy}
	o := policyOrch(t, pol, PolicyConfig{Pre: true, Post: true}, target)
	res := o.executeCall(context.Background(), payCall("10"))
	if res.Content != "" || res.StructuredContent != "" || !strings.Contains(res.Error, "withheld by policy: secret in result") {
		t.Fatalf("result must be withheld, got %+v", res)
	}
	if strings.Join(pol.stages, ",") != "pre,post" {
		t.Fatalf("stages = %v, want pre,post", pol.stages)
	}
}

func TestPolicyFailClosedAndOpen(t *testing.T) {
	for _, failOpen := range []bool{false, true} {
		target := &resultExecutor{}
		o := policyOrch(t, &policyExecutor{fail: true}, PolicyConfig{Pre: true, FailOpen: failOpen}, target)
		res := o.executeCall(context.Background(), payCall("10"))
		if ran := target.count == 1; ran != failOpen {
			t.Errorf("fail_open=%v: ran = %v (result %+v)", failOpen, ran, res)
		}
	}
}

func TestPolicySkips(t *testing.T) {
	pol := &policyExecutor{decide: func(string, map[string]any) (string, string) { return policyBlock, "no" }}
	o := policyOrch(t, pol, PolicyConfig{Pre: true, SkipReadOnly: true}, &resultExecutor{})

	// The host's own calls are not checked.
	internal := payCall("10")
	internal.FromLLM = false
	if res := o.executeCall(context.Background(), internal); res.Error != "" {
		t.Errorf("internal call must not be checked, got %q", res.Error)
	}
	// Read-only actions are skipped when configured.
	if res := o.executeCall(context.Background(), ToolCall{ID: "r", Plugin: "bank", Action: "balance", FromLLM: true}); res.Error != "" {
		t.Errorf("read-only call must be skipped, got %q", res.Error)
	}
	// A plugin callback is checked like a model call.
	cb := WithPluginCaller(context.Background(), "tln-workflows", "execute_workflow")
	if res := o.executeCall(cb, internal); !strings.Contains(res.Error, "blocked by policy") {
		t.Errorf("callback must be checked, got %+v", res)
	}
}

func TestPolicyRequiresApprovalAsksTheUser(t *testing.T) {
	o := policyOrch(t, &policyExecutor{decide: paymentPolicy}, PolicyConfig{Pre: true}, &resultExecutor{})
	for amount, want := range map[string]gateOutcome{"50": gateExecute, "500": gateAwaitApproval} {
		d, err := o.decideConfirmation(context.Background(), payCall(amount))
		if err != nil {
			t.Fatalf("decideConfirmation: %v", err)
		}
		if d.outcome != want {
			t.Errorf("amount %s: outcome = %v, want %v", amount, d.outcome, want)
		}
	}
}

func TestSpendWindowName(t *testing.T) {
	for d, want := range map[time.Duration]string{
		24 * time.Hour:   "24h",
		720 * time.Hour:  "720h",
		30 * time.Minute: "30m",
		90 * time.Minute: "1h30m",
		30 * time.Second: "30s",
		90 * time.Second: "1m30s",
		10 * time.Second: "10s",
		0:                "0s",
	} {
		if got := spendWindowName(d); got != want {
			t.Errorf("spendWindowName(%v) = %q, want %q", d, got, want)
		}
	}
}

// The whole requires path through Run: the call is asked about, does not
// run, and runs once after the user approves it — the policy is asked once
// when the gate decides and once more when the approved call executes.
func TestPolicyRequiresApprovalThenRuns(t *testing.T) {
	sessions := state.NewSessionStore("")
	sessions.Create(state.SessionParams{ID: "s1"})
	llm := &scriptedLLM{rounds: []provider.CompletionResponse{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "bank__pay", Arguments: map[string]string{"amount": "500"}}}},
		{Content: "paid"},
	}}
	target := &resultExecutor{}
	pol := &policyExecutor{decide: paymentPolicy}
	o := policyRunOrch(t, pol, PolicyConfig{Pre: true}, target, llm, sessions)
	ctx := actor.WithSessionID(context.Background(), "s1")

	res, err := o.Run(ctx, "s1", "pay 500")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Metadata["type"] != "confirmation" || target.count != 0 {
		t.Fatalf("want a confirmation and nothing run, got %+v, ran %d", res, target.count)
	}
	if _, err := o.Run(actor.WithConfirmationDecision(ctx, "approve"), "s1", "approve"); err != nil {
		t.Fatalf("approve Run: %v", err)
	}
	if target.count != 1 {
		t.Fatalf("approved call ran %d times, want 1", target.count)
	}
	if len(pol.stages) != 2 {
		t.Fatalf("policy asked %d times, want 2 (gate, approved execution)", len(pol.stages))
	}
}

// A call the gate cleared is not checked again by executeCall, and a call it
// blocks is refused without asking the user.
func TestPolicyAskedOncePerCall(t *testing.T) {
	for _, c := range []struct {
		amount  string
		wantRun int
	}{{"50", 1}, {"5000", 0}} {
		sessions := state.NewSessionStore("")
		sessions.Create(state.SessionParams{ID: "s1"})
		llm := &scriptedLLM{rounds: []provider.CompletionResponse{
			{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "bank__pay", Arguments: map[string]string{"amount": c.amount}}}},
			{Content: "done"},
		}}
		target := &resultExecutor{}
		pol := &policyExecutor{decide: paymentPolicy}
		o := policyRunOrch(t, pol, PolicyConfig{Pre: true}, target, llm, sessions)
		res, err := o.Run(actor.WithSessionID(context.Background(), "s1"), "s1", "pay")
		if err != nil {
			t.Fatalf("amount %s: Run: %v", c.amount, err)
		}
		if res.Metadata["type"] == "confirmation" {
			t.Fatalf("amount %s: the user must not be asked", c.amount)
		}
		if target.count != c.wantRun || len(pol.stages) != 1 {
			t.Fatalf("amount %s: ran %d (want %d), policy asked %d times (want 1)", c.amount, target.count, c.wantRun, len(pol.stages))
		}
	}
}

// A failed call's error reaches the model too, so post checks it, with
// result.failed true.
func TestPolicyPostChecksFailures(t *testing.T) {
	pol := &policyExecutor{decide: func(stage string, facts map[string]any) (string, string) {
		if stage == policyStagePost && facts["result.failed"] == true {
			return policyBlock, "error text withheld"
		}
		return policyAllow, ""
	}}
	o := policyOrch(t, pol, PolicyConfig{Pre: true, Post: true}, &resultExecutor{})
	o.registry.executors["bank"] = failingExecutor{}
	res := o.executeCall(context.Background(), payCall("10"))
	if !strings.Contains(res.Error, "withheld by policy: error text withheld") {
		t.Fatalf("failed result must be checked and withheld, got %+v", res)
	}
}

type failingExecutor struct{}

func (failingExecutor) Execute(_ context.Context, call ToolCall) ToolResult {
	return ToolResult{CallID: call.ID, Error: "db password is hunter2"}
}

// The gate's one check is about the call as it runs: with the args the
// host injects, and with the execution's session.interactive, the same
// before the call and after it.
func TestPolicyGateSeesTheCallThatRuns(t *testing.T) {
	sessions := state.NewSessionStore("")
	sessions.Create(state.SessionParams{ID: "s1"})
	llm := &scriptedLLM{rounds: []provider.CompletionResponse{
		{ToolCalls: []provider.ToolCall{{ID: "c1", Name: "bank__pay", Arguments: map[string]string{"amount": "50"}}}},
		{Content: "paid"},
	}}
	target := &resultExecutor{}
	pol := &policyExecutor{decide: paymentPolicy}
	o := policyRunOrch(t, pol, PolicyConfig{Pre: true, Post: true}, target, llm, sessions)
	if _, err := o.Run(actor.WithSessionID(context.Background(), "s1"), "s1", "pay 50"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if target.count != 1 || len(pol.facts) != 2 {
		t.Fatalf("ran %d, policy asked %d times; want 1 and 2 (pre, post)", target.count, len(pol.facts))
	}
	for i, f := range pol.facts {
		if f["arg.session_id"] != "s1" || f["session.interactive"] != true {
			t.Errorf("%s check: arg.session_id = %#v, session.interactive = %#v; want \"s1\", true",
				pol.stages[i], f["arg.session_id"], f["session.interactive"])
		}
	}
}

// A call whose payload is too large to turn into facts in full is not
// checked on the part that fit: it is a check that could not be answered.
func TestPolicyTruncatedFactsAreUnanswered(t *testing.T) {
	lines := make([]string, 3000)
	for i := range lines {
		lines[i] = `{"amount":1}`
	}
	call := payCall("5")
	call.Args["lines"] = "[" + strings.Join(lines, ",") + "]"
	for _, failOpen := range []bool{false, true} {
		target := &resultExecutor{}
		pol := &policyExecutor{decide: paymentPolicy}
		o := policyOrch(t, pol, PolicyConfig{Pre: true, FailOpen: failOpen}, target)
		res := o.executeCall(context.Background(), call)
		if len(pol.stages) != 0 {
			t.Errorf("fail_open=%v: the policy was asked about a cut payload", failOpen)
		}
		if failOpen && target.count != 1 {
			t.Errorf("fail_open: call ran %d times, want 1", target.count)
		}
		if !failOpen && (target.count != 0 || !strings.Contains(res.Error, "could not be completed")) {
			t.Errorf("fail closed: ran %d, error %q", target.count, res.Error)
		}
	}
}
