package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
)

// Confirmation decision vocabulary, shared by the LLM classifier
// (classifyConfirmation) and the confirmation resolution in Run. These
// canonical strings also match the deterministic frontend button signal
// carried in inbound metadata["confirmation"].
//
//   - approve: the user consents to the pending action exactly as proposed.
//   - amend:   the reply is neither a yes nor a no: a correction, another
//     instruction or a question. The pending call is dropped and the reply is
//     answered as an ordinary message (a write it leads to raises a fresh
//     confirmation).
//   - reject:  the user declines or cancels, OR the reply says nothing that
//     can be acted on or answered.
//
// Neither amend nor reject executes anything; only an unambiguous approve does.
// There is deliberately no word-list / keyword matching: free-text replies are
// classified by the LLM (language-agnostic), and the button path is an explicit
// structured signal. Anything the classifier can't resolve falls to reject.
const (
	decisionApprove = "approve"
	decisionAmend   = "amend"
	decisionReject  = "reject"
)

// confirmationClassifierTimeout bounds the confirmation classifier's LLM call.
// A reply to a pending confirmation must resolve reasonably fast. Sized as a
// safety net above the expected sub-second/low-reasoning latency, with headroom
// for a slow reasoning model on a latency-variable shared endpoint so a
// transient blip doesn't fail a reply that could be classified.
const confirmationClassifierTimeout = 15 * time.Second

// confirmationClassifyMaxTokens caps the classifier's output. The reply itself is
// a tiny JSON object; the headroom exists for a reasoning model that emits
// reasoning tokens BEFORE the JSON (so do not shrink this to the JSON size) and
// so a misbehaving model can't run away and stall the call.
const confirmationClassifyMaxTokens = 1024

// confirmationClassification is the structured result of interpreting a
// free-text reply to a pending tool-call confirmation. Reason is a one-sentence
// explanation for the log.
type confirmationClassification struct {
	Decision string // decisionApprove | decisionAmend | decisionReject
	Reason   string
}

// classifyConfirmation interprets a free-text reply to a pending tool-call
// confirmation into approve / amend / reject. It is RESTRICTIVE: "approve" only
// for unambiguous consent with no requested change. An LLM error, an answer
// that does not parse, and a decision that is none of the three are errors,
// returned with "reject"; it never returns "approve" or "amend" on error.
func classifyConfirmation(
	ctx context.Context, llm LLMClient, timeout time.Duration,
	userReply, pendingAction string, pendingArgs map[string]string,
) (confirmationClassification, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	prompt := strings.NewReplacer(
		"{{action}}", strconv.Quote(pendingAction),
		"{{args}}", formatPendingArgs(pendingArgs),
		"{{reply}}", strconv.Quote(userReply),
	).Replace(prompts.ConfirmationClassify)
	// Keep this call FAST: it is a tiny 3-way classification, not a reasoning
	// task. Inheriting the agent loop's large max_tokens + full reasoning makes a
	// reasoning model think for many seconds and blow the short classifier
	// timeout. Cap output and dial reasoning to low.
	resp, err := llm.Complete(ctx, onSessionModel(ctx, &provider.CompletionRequest{
		Messages:        []provider.Message{{Role: provider.RoleUser, Content: prompt}},
		MaxTokens:       confirmationClassifyMaxTokens,
		ReasoningEffort: "low",
	}))
	if err != nil {
		return confirmationClassification{Decision: decisionReject, Reason: "classifier unavailable"}, err
	}
	return parseConfirmationClassification(resp.Content)
}

// parseConfirmationClassification reads the classifier's JSON verdict. An
// approve that also flags a requested change is an amend: the pending call
// never runs with frozen arguments when the user asked for something else.
func parseConfirmationClassification(content string) (confirmationClassification, error) {
	var result struct {
		Decision       string `json:"decision"`
		RequestsChange bool   `json:"requests_change"`
		Reason         string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(extractJSON(content)), &result); err != nil {
		return confirmationClassification{Decision: decisionReject, Reason: "could not understand the reply"},
			fmt.Errorf("classify confirmation parse: %w", err)
	}
	decision := strings.ToLower(strings.TrimSpace(result.Decision))
	switch decision {
	case decisionApprove, decisionAmend, decisionReject:
	default:
		return confirmationClassification{Decision: decisionReject, Reason: "could not classify the reply"},
			fmt.Errorf("classify confirmation: unusable decision %q", result.Decision)
	}
	if decision == decisionApprove && result.RequestsChange {
		decision = decisionAmend
	}
	return confirmationClassification{Decision: decision, Reason: result.Reason}, nil
}

// formatPendingArgs renders the pending action's arguments as a stable,
// human-readable list (sorted keys, one "- key: value" per line) for the
// classify and repair prompts. Using a sorted list instead of fmt's default map
// rendering keeps the prompt deterministic run-to-run (Go randomizes map
// iteration order) and free of Go-internal "map[...]" syntax that a small model
// would have to parse. Returns "(none)" when there are no arguments.
func formatPendingArgs(args map[string]string) string {
	if len(args) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- %s: %s", k, args[k])
	}
	return b.String()
}
