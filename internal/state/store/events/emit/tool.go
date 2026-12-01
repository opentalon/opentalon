package emit

import (
	"context"

	"github.com/opentalon/opentalon/internal/state/store/events"
)

type ToolCallExtractedArgs struct {
	CallID    string
	Plugin    string
	Action    string
	Arguments map[string]string
}

// EmitToolCallExtracted writes one tool_call_extracted event. Returns the
// generated event id so the dispatcher can stamp it as the parent of the
// matching tool_call_result via WithParent.
func EmitToolCallExtracted(ctx context.Context, sink Sink, args ToolCallExtractedArgs) string {
	return send(ctx, sink, events.TypeToolCallExtracted, events.ToolCallExtractedPayload{
		Header:    events.Header{V: events.ToolCallExtractedVersion},
		CallID:    args.CallID,
		Plugin:    args.Plugin,
		Action:    args.Action,
		Arguments: args.Arguments,
	}, 0)
}

type ToolCallResultArgs struct {
	CallID     string
	Status     string
	Response   string
	Structured string
	LatencyMS  int64
}

// EmitToolCallResult writes one tool_call_result event.
func EmitToolCallResult(ctx context.Context, sink Sink, args ToolCallResultArgs) string {
	sanitizedResp := events.SanitizeUTF8(args.Response)
	respExcerpt, respTruncated := events.Excerpt(sanitizedResp)
	sanitizedStruct := events.SanitizeUTF8(args.Structured)
	structExcerpt, structTruncated := events.Excerpt(sanitizedStruct)
	return send(ctx, sink, events.TypeToolCallResult, events.ToolCallResultPayload{
		Header:              events.Header{V: events.ToolCallResultVersion},
		CallID:              args.CallID,
		Status:              args.Status,
		ResponseExcerpt:     respExcerpt,
		ResponseTruncated:   respTruncated,
		StructuredExcerpt:   structExcerpt,
		StructuredTruncated: structTruncated,
		LatencyMS:           args.LatencyMS,
	}, args.LatencyMS)
}

// ToolCallArgsInvalidArgs is emitted when a tool call passed parsing but
// failed plugin-side argument validation. CallID matches the extracted
// event so a consumer can link them.
type ToolCallArgsInvalidArgs struct {
	CallID          string
	Plugin          string
	Action          string
	ValidationError string
}

// EmitToolCallArgsInvalid writes one tool_call_args_invalid event.
func EmitToolCallArgsInvalid(ctx context.Context, sink Sink, args ToolCallArgsInvalidArgs) string {
	return send(ctx, sink, events.TypeToolCallArgsInvalid, events.ToolCallArgsInvalidPayload{
		Header:          events.Header{V: events.ToolCallArgsInvalidVersion},
		CallID:          args.CallID,
		Plugin:          args.Plugin,
		Action:          args.Action,
		ValidationError: args.ValidationError,
	}, 0)
}

// ToolCallRepairInvokedArgs marks one corrector side-call of the repair
// phase. Attempt is 1-based within the per-call repair budget;
// ValidationError is the failed attempt's error text (sanitized +
// excerpted here).
type ToolCallRepairInvokedArgs struct {
	CallID          string
	Plugin          string
	Action          string
	Attempt         int
	ValidationError string
}

// EmitToolCallRepairInvoked writes one tool_call_repair_invoked event.
// Returns the generated event id so the repair loop can stamp it as the
// parent of the corrector's llm_request/llm_response via WithParent.
func EmitToolCallRepairInvoked(ctx context.Context, sink Sink, args ToolCallRepairInvokedArgs) string {
	sanitized := events.SanitizeUTF8(args.ValidationError)
	excerpt, _ := events.Excerpt(sanitized)
	return send(ctx, sink, events.TypeToolCallRepairInvoked, events.ToolCallRepairInvokedPayload{
		Header:          events.Header{V: events.ToolCallRepairInvokedVersion},
		CallID:          args.CallID,
		Plugin:          args.Plugin,
		Action:          args.Action,
		Attempt:         args.Attempt,
		ValidationError: excerpt,
	}, 0)
}

// ToolCallRepairedArgs records the outcome of a repaired re-execution:
// Status "ok" when the corrected call succeeded, "error" when it was
// dispatched and failed. Arguments are the corrected args it ran with.
type ToolCallRepairedArgs struct {
	CallID    string
	Plugin    string
	Action    string
	Attempt   int
	Arguments map[string]string
	Status    string
}

// EmitToolCallRepaired writes one tool_call_repaired event.
func EmitToolCallRepaired(ctx context.Context, sink Sink, args ToolCallRepairedArgs) string {
	return send(ctx, sink, events.TypeToolCallRepaired, events.ToolCallRepairedPayload{
		Header:    events.Header{V: events.ToolCallRepairedVersion},
		CallID:    args.CallID,
		Plugin:    args.Plugin,
		Action:    args.Action,
		Attempt:   args.Attempt,
		Arguments: args.Arguments,
		Status:    args.Status,
	}, 0)
}

// EmitToolCallNotFound writes one tool_call_not_found event when the
// LLM names a plugin/action the dispatcher does not know about.
func EmitToolCallNotFound(ctx context.Context, sink Sink, requestedName string) string {
	return send(ctx, sink, events.TypeToolCallNotFound, events.ToolCallNotFoundPayload{
		Header:        events.Header{V: events.ToolCallNotFoundVersion},
		RequestedName: requestedName,
	}, 0)
}

// ToolMessagesRepairedArgs describes one repair of an LLM request whose
// native tool calls and results were not paired. See
// events.ToolMessagesRepairedPayload for the fields.
type ToolMessagesRepairedArgs struct {
	UnansweredCallIDs []string
	UnansweredTools   []string
	MovedResultIDs    []string
	OrphanResultIDs   []string
	DroppedCallCount  int
}

// EmitToolMessagesRepaired writes one tool_messages_repaired event. Callers
// emit only when something was repaired.
func EmitToolMessagesRepaired(ctx context.Context, sink Sink, args ToolMessagesRepairedArgs) string {
	return send(ctx, sink, events.TypeToolMessagesRepaired, events.ToolMessagesRepairedPayload{
		Header:            events.Header{V: events.ToolMessagesRepairedVersion},
		UnansweredCallIDs: args.UnansweredCallIDs,
		UnansweredTools:   args.UnansweredTools,
		MovedResultIDs:    args.MovedResultIDs,
		OrphanResultIDs:   args.OrphanResultIDs,
		DroppedCallCount:  args.DroppedCallCount,
	}, 0)
}
