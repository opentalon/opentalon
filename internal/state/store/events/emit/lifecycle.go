package emit

import (
	"context"

	"github.com/opentalon/opentalon/internal/state/store/events"
)

// CompactionStartedArgs: see events.CompactionStartedPayload. ExpectedMS 0
// means no expected duration.
type CompactionStartedArgs struct {
	Model           string
	EstimatedTokens int
	TriggerTokens   int
	ExpectedMS      int64
}

// EmitCompactionStarted writes one compaction_started event and returns its
// id, the parent of the summary call's events.
func EmitCompactionStarted(ctx context.Context, sink Sink, args CompactionStartedArgs) string {
	return send(ctx, sink, events.TypeCompactionStarted, events.CompactionStartedPayload{
		Header:          events.Header{V: events.CompactionStartedVersion},
		Model:           args.Model,
		EstimatedTokens: args.EstimatedTokens,
		TriggerTokens:   args.TriggerTokens,
		ExpectedMS:      args.ExpectedMS,
	}, 0)
}

// CompactionFinishedArgs: see events.CompactionFinishedPayload.
type CompactionFinishedArgs struct {
	SummaryModel     string
	SummaryBytes     int
	UserMessagesKept int
	ToolsDropped     []string
	DurationMS       int64
	Fallback         bool
}

// EmitCompactionFinished writes one compaction_finished event.
func EmitCompactionFinished(ctx context.Context, sink Sink, args CompactionFinishedArgs) string {
	return send(ctx, sink, events.TypeCompactionFinished, events.CompactionFinishedPayload{
		Header:           events.Header{V: events.CompactionFinishedVersion},
		SummaryModel:     args.SummaryModel,
		SummaryBytes:     args.SummaryBytes,
		UserMessagesKept: args.UserMessagesKept,
		ToolsDropped:     args.ToolsDropped,
		DurationMS:       args.DurationMS,
		Fallback:         args.Fallback,
	}, args.DurationMS)
}

// EmitCompactionFailed writes one compaction_failed event.
func EmitCompactionFailed(ctx context.Context, sink Sink, err error) string {
	return send(ctx, sink, events.TypeCompactionFailed, events.CompactionFailedPayload{
		Header: events.Header{V: events.CompactionFailedVersion},
		Error:  events.SanitizeUTF8(err.Error()),
	}, 0)
}

// SessionTitleInvokedArgs records the entry to the title-generation
// goroutine. MessageCount is the assistant-message count at trigger.
type SessionTitleInvokedArgs struct {
	MessageCount int
}

// EmitSessionTitleInvoked writes one session_title_invoked event and
// returns its event_id so the caller can wrap ctx with emit.WithParent
// to scope the inner LLM call's emits under this parent.
func EmitSessionTitleInvoked(ctx context.Context, sink Sink, args SessionTitleInvokedArgs) string {
	return send(ctx, sink, events.TypeSessionTitleInvoked, events.SessionTitleInvokedPayload{
		Header:       events.Header{V: events.SessionTitleInvokedVersion},
		MessageCount: args.MessageCount,
	}, 0)
}

// SessionTitleGeneratedArgs is the result of the background title-
// generation pass. Title is the final string the orchestrator persisted
// on the session row (already trimmed / length-capped). ModelID is the
// model that produced it. The token / cost figures are not duplicated
// here — they live on the nested llm_response event the provider auto-
// emits under the same parent (session_title_invoked) as part of the
// LLM call.
type SessionTitleGeneratedArgs struct {
	Title     string
	ModelID   string
	LatencyMS int64
}

// EmitSessionTitleGenerated writes one session_title_generated event.
func EmitSessionTitleGenerated(ctx context.Context, sink Sink, args SessionTitleGeneratedArgs) string {
	return send(ctx, sink, events.TypeSessionTitleGenerated, events.SessionTitleGeneratedPayload{
		Header:    events.Header{V: events.SessionTitleGeneratedVersion},
		Title:     events.SanitizeUTF8(args.Title),
		ModelID:   args.ModelID,
		LatencyMS: args.LatencyMS,
	}, args.LatencyMS)
}

// ModelSwitchArgs captures a runtime model swap inside a turn (e.g.
// fallback after refusal, escalation for hard requests).
type ModelSwitchArgs struct {
	From   string
	To     string
	Reason string
}

// EmitModelSwitch writes one model_switch event.
func EmitModelSwitch(ctx context.Context, sink Sink, args ModelSwitchArgs) string {
	return send(ctx, sink, events.TypeModelSwitch, events.ModelSwitchPayload{
		Header: events.Header{V: events.ModelSwitchVersion},
		From:   args.From,
		To:     args.To,
		Reason: args.Reason,
	}, 0)
}

// ConfirmationRequestedArgs records that the orchestrator is asking the
// frontend / user for an explicit yes-or-no on a privileged action.
// ToolCallID links to the proposed tool_call_extracted event.
type ConfirmationRequestedArgs struct {
	ID         string
	Prompt     string
	Choices    []string
	ToolCallID string
}

// EmitConfirmationRequested writes one confirmation_requested event.
// Returns the event id so the caller can persist it alongside the
// pending state and use it as parent_id on the matching resolved event
// once the user replies in a later turn.
func EmitConfirmationRequested(ctx context.Context, sink Sink, args ConfirmationRequestedArgs) string {
	return sendWithID(ctx, sink, args.ID, events.TypeConfirmationRequested, events.ConfirmationRequestedPayload{
		Header:     events.Header{V: events.ConfirmationRequestedVersion},
		Prompt:     events.SanitizeUTF8(args.Prompt),
		Choices:    args.Choices,
		ToolCallID: args.ToolCallID,
	}, 0)
}

// ConfirmationResolvedArgs records the user/frontend response. ResolvedBy and
// Reason are optional observability fields (see ConfirmationResolvedPayload).
type ConfirmationResolvedArgs struct {
	Choice     string
	ToolCallID string
	ResolvedBy string
	Reason     string
}

// EmitConfirmationResolved writes one confirmation_resolved event.
func EmitConfirmationResolved(ctx context.Context, sink Sink, args ConfirmationResolvedArgs) string {
	return send(ctx, sink, events.TypeConfirmationResolved, events.ConfirmationResolvedPayload{
		Header:     events.Header{V: events.ConfirmationResolvedVersion},
		Choice:     args.Choice,
		ToolCallID: args.ToolCallID,
		ResolvedBy: args.ResolvedBy,
		Reason:     events.SanitizeUTF8(args.Reason),
	}, 0)
}

// EmitConfirmationClassificationInvoked writes one
// confirmation_classification_invoked sentinel and returns its event id so the
// caller can wrap ctx with emit.WithParent — scoping the classifier's nested
// llm_request/llm_response under it (mirrors EmitSessionTitleInvoked).
func EmitConfirmationClassificationInvoked(ctx context.Context, sink Sink) string {
	return send(ctx, sink, events.TypeConfirmationClassificationInvoked, events.ConfirmationClassificationInvokedPayload{
		Header: events.Header{V: events.ConfirmationClassificationInvokedVersion},
	}, 0)
}

// RetryArgs describes one retry attempt inside a phase (LLM call,
// planner call, tool dispatch, …). LastError is sanitized free text.
type RetryArgs struct {
	Phase     string
	Attempt   int
	LastError string
}

// EmitRetry writes one retry event.
func EmitRetry(ctx context.Context, sink Sink, args RetryArgs) string {
	return send(ctx, sink, events.TypeRetry, events.RetryPayload{
		Header:    events.Header{V: events.RetryVersion},
		Phase:     args.Phase,
		Attempt:   args.Attempt,
		LastError: events.SanitizeUTF8(args.LastError),
	}, 0)
}
