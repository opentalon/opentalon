package orchestrator

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/logger"
	"github.com/opentalon/opentalon/internal/policyfacts"
	"github.com/opentalon/opentalon/internal/profile"
)

// PolicyConfig is the runtime form of the policy check: before a tool call
// runs (Pre) and after it returned (Post), Plugin's Action is handed the
// call's facts (internal/policyfacts) and answers with a verdict. Without
// Plugin and Action nothing is checked.
type PolicyConfig struct {
	Plugin       string
	Action       string
	Pre          bool
	Post         bool
	FailOpen     bool          // a check that cannot be answered allows the call instead of blocking it
	Timeout      time.Duration // per check; 0 = defaultPolicyTimeout
	SkipReadOnly bool
	SpendWindows []time.Duration
}

const defaultPolicyTimeout = 2 * time.Second

// Policy stages, sent to the policy action as its "stage" argument.
const (
	policyStagePre  = "pre"
	policyStagePost = "post"
)

// Policy verdicts the policy action answers with.
const (
	policyAllow    = "allow"
	policyBlock    = "block"
	policyRequires = "requires"
)

func (c PolicyConfig) enabled() bool {
	return c.Plugin != "" && c.Action != "" && (c.Pre || c.Post)
}

// policyVerdict is the policy action's answer: the verdict and, for block and
// requires, the rule that decided it and the reason shown to the model.
type policyVerdict struct {
	Verdict string `json:"verdict"`
	Rule    string `json:"rule,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (v policyVerdict) message() string {
	reason := v.Reason
	if reason == "" {
		reason = "no reason given"
	}
	if v.Rule != "" {
		reason += " (rule " + v.Rule + ")"
	}
	return reason
}

// policyApplies reports whether a call is checked at all: model calls and
// plugin callbacks are; the host's own calls (preparers, guards, formatters,
// the confirmation plugin) and the policy check itself are not.
func (o *Orchestrator) policyApplies(ctx context.Context, call ToolCall, action *Action) bool {
	if !o.policy.enabled() {
		return false
	}
	if call.Plugin == o.policy.Plugin && call.Action == o.policy.Action {
		return false
	}
	if _, callback := PluginCallerFrom(ctx); !call.FromLLM && !callback {
		return false
	}
	if o.policy.SkipReadOnly && action != nil && action.ReadOnly {
		return false
	}
	return true
}

// checkPolicyPre is the pre-dispatch check. A call the confirmation gate
// already asked about carries that verdict (ToolCall.policy) and is not asked
// again. A call the policy requires approval for runs only once the user
// approved it (ConfirmationBypass); a call that cannot be asked about — a
// plugin callback — is refused.
func (o *Orchestrator) checkPolicyPre(ctx context.Context, call ToolCall, action *Action) (string, bool) {
	if !o.policy.Pre || !o.policyApplies(ctx, call, action) {
		return "", true
	}
	v := call.policy
	if v == nil {
		asked := o.askPolicy(ctx, policyStagePre, call, action, nil)
		v = &asked
	}
	switch v.Verdict {
	case policyAllow:
		return "", true
	case policyRequires:
		if call.ConfirmationBypass {
			return "", true
		}
		return "blocked by policy: requires the user's approval: " + v.message(), false
	default:
		return "blocked by policy: " + v.message(), false
	}
}

// checkPolicyPost checks a call's result before the model sees it, a failed
// one included: its error text reaches the model too. A result cannot be
// approved after the fact, so requires withholds it like block.
func (o *Orchestrator) checkPolicyPost(ctx context.Context, call ToolCall, action *Action, result ToolResult) ToolResult {
	if !o.policy.Post || result.Suspended != nil || !o.policyApplies(ctx, call, action) {
		return result
	}
	v := o.askPolicy(ctx, policyStagePost, call, action, &result)
	if v.Verdict == policyAllow {
		return result
	}
	return ToolResult{CallID: result.CallID, Error: "result withheld by policy: " + v.message()}
}

// gatePolicy is the confirmation gate's one question to the policy, asked
// before the confirmation plugin's: the verdict decides whether the user is
// asked (requires), and rides on the call into executeCall so the call is not
// checked twice. It is asked about the call as executeCall will run it —
// admitted, with the host's context args injected — and under the ctx the
// call runs with. nil when the call is not checked, or not admitted:
// executeCall refuses that one before any policy check.
func (o *Orchestrator) gatePolicy(ctx context.Context, call ToolCall) *policyVerdict {
	if !o.policy.Pre || call.ConfirmationBypass {
		return nil
	}
	admitted, _, ok := o.admitCall(ctx, call, time.Now())
	if !ok || !o.policyApplies(ctx, admitted.call, admitted.action) {
		return nil
	}
	v := o.askPolicy(ctx, policyStagePre, admitted.call, admitted.action, nil)
	return &v
}

// askPolicy sends the call's facts to the policy action and returns its
// verdict. A check that cannot be answered — facts the cap cut, an error, a
// timeout, an unknown verdict — allows the call with FailOpen and blocks it
// otherwise.
func (o *Orchestrator) askPolicy(ctx context.Context, stage string, call ToolCall, action *Action, result *ToolResult) policyVerdict {
	log := logger.FromContext(ctx)
	var outcome *policyfacts.Result
	if result != nil {
		outcome = &policyfacts.Result{Structured: result.StructuredContent, Failed: result.Error != ""}
	}
	facts := policyfacts.Build(policyCall(call, action), o.policyContext(ctx), outcome)
	unanswered := func(why string, args ...any) policyVerdict {
		log.Warn("policy check unanswered: "+why, append([]any{"plugin", call.Plugin, "action", call.Action, "stage", stage, "fail_open", o.policy.FailOpen}, args...)...)
		if o.policy.FailOpen {
			return policyVerdict{Verdict: policyAllow}
		}
		return policyVerdict{Verdict: policyBlock, Reason: "the policy check could not be completed"}
	}
	if policyfacts.Truncated(facts) {
		return unanswered("payload too large to check in full")
	}
	factsJSON, err := json.Marshal(facts)
	if err != nil {
		return unanswered("marshal facts", "error", err)
	}
	timeout := o.policy.Timeout
	if timeout <= 0 {
		timeout = defaultPolicyTimeout
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := o.executeCall(checkCtx, ToolCall{
		ID:     "policy-check-" + stage,
		Plugin: o.policy.Plugin,
		Action: o.policy.Action,
		Args: map[string]string{
			"stage": stage,
			"facts": string(factsJSON),
		},
	})
	if res.Error != "" {
		return unanswered("plugin error", "error", res.Error)
	}
	content := res.StructuredContent
	if content == "" {
		content = res.Content
	}
	var v policyVerdict
	if err := json.Unmarshal([]byte(content), &v); err != nil {
		return unanswered("invalid response", "error", err)
	}
	switch v.Verdict {
	case policyAllow, policyBlock, policyRequires:
	default:
		return unanswered("unknown verdict", "verdict", v.Verdict)
	}
	if v.Verdict != policyAllow {
		log.Info("policy verdict", "plugin", call.Plugin, "action", call.Action, "stage", stage,
			"verdict", v.Verdict, "rule", v.Rule, "reason", v.Reason)
	}
	return v
}

func policyCall(call ToolCall, action *Action) policyfacts.Call {
	pc := policyfacts.Call{
		ID:      call.ID,
		Plugin:  call.Plugin,
		Action:  call.Action,
		Args:    call.Args,
		FromLLM: call.FromLLM,
	}
	if action != nil {
		pc.ReadOnly = action.ReadOnly
		for _, p := range action.Parameters {
			pc.Params = append(pc.Params, policyfacts.Param{Name: p.Name, Type: p.Type, Schema: p.Schema})
		}
	}
	return pc
}

// policyContext collects what the host knows about the caller. Spend that
// cannot be read is left out rather than reported as zero.
func (o *Orchestrator) policyContext(ctx context.Context) policyfacts.Context {
	cx := policyfacts.Context{
		SessionID:      actor.SessionID(ctx),
		ConversationID: actor.ConversationID(ctx),
		Depth:          subprocessDepth(ctx),
		Interactive:    isInteractiveTurn(ctx),
		Now:            time.Now(),
	}
	if c, ok := PluginCallerFrom(ctx); ok {
		cx.CallerPlugin = c.Plugin
	}
	p := profile.FromContext(ctx)
	if p == nil {
		return cx
	}
	cx.EntityID, cx.Group = p.EntityID, p.Group
	cx.ChannelID, cx.ChannelType = p.ChannelID, p.ChannelType
	cx.Kind, cx.SystemSource, cx.Language = p.Kind, p.SystemSource, p.Language
	for _, w := range o.policy.SpendWindows {
		since := time.Now().Add(-w)
		s := policyfacts.Spend{Window: spendWindowName(w)}
		if o.escalationLimit != nil && p.EntityID != "" {
			if n, err := o.escalationLimit.TotalTokensSince(ctx, p.EntityID, since); err == nil {
				tokens := int64(n)
				s.Tokens = &tokens
			}
		}
		if o.budget != nil && p.Group != "" {
			kinds := []string{profile.KindChat, profile.KindSystem}
			if price, err := o.budget.PriceSince(ctx, p.Group, p.EntityID, kinds, since); err == nil {
				s.Price = &price
			}
		}
		cx.Spend = append(cx.Spend, s)
	}
	return cx
}

// spendWindowName renders a window for an attribute name, without the zero
// units Duration.String writes: 24h, 30m, 1h30m, 30s, 1m30s.
func spendWindowName(d time.Duration) string {
	d = d.Round(time.Second)
	h, m, sec := int(d/time.Hour), int(d%time.Hour/time.Minute), int(d%time.Minute/time.Second)
	var b strings.Builder
	if h > 0 {
		b.WriteString(strconv.Itoa(h) + "h")
	}
	if m > 0 {
		b.WriteString(strconv.Itoa(m) + "m")
	}
	if sec > 0 || b.Len() == 0 {
		b.WriteString(strconv.Itoa(sec) + "s")
	}
	return b.String()
}
