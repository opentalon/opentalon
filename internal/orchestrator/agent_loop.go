package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/logger"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state/store/events/emit"
)

type agentLoop struct {
	o           *Orchestrator
	sessions    SessionStoreInterface
	sessionID   string
	userMessage string
	requests    *roundRequests
	result      *RunResult
	usage       *turnUsage
	timing      *runTiming
	log         *logger.Logger

	emptyRetries int
	transient    []provider.Message
	lastCallSig  string
	repeatCount  int
	toolErrors   turnToolErrors
	lastUnrun    map[string]bool

	// Measured: 3 of 10 eval runs narrated a write without calling it; prompt rules did not stop it.
	writeToolLoaded bool
	writeToolCalled bool
	actionNudged    bool
}

type turnUsage struct {
	inputTokens, outputTokens, toolCalls int
	inputCost, outputCost                float64
	price                                *float64
	model                                string
}

func (u *turnUsage) spend(usage provider.Usage) {
	u.inputTokens += usage.InputTokens
	u.outputTokens += usage.OutputTokens
	u.inputCost += usage.InputCost
	u.outputCost += usage.OutputCost
	u.price = addPrice(u.price, usage.Price)
}

type roundReply struct {
	resp   *provider.CompletionResponse
	spoken string
	shown  string
}

func (l *agentLoop) run(ctx context.Context) (*RunResult, error) {
	for round := 1; round <= maxAgentLoopIterations; round++ {
		roundCtx, reply, done, err := l.requestRound(ctx, round)
		if err != nil || done != nil {
			return done, err
		}
		ctx = roundCtx
		calls := l.takeCalls(reply.resp)
		if len(calls) == 0 {
			if answer, err := l.answerWithoutCalls(ctx, round, reply); answer != nil || err != nil {
				return answer, err
			}
			continue
		}
		l.log.Info("tool calls received", "round", round, "count", len(calls))
		calls, stopped := l.stopRepeatedCall(round, calls, reply.resp)
		if stopped {
			continue
		}
		if question, err := l.runCalls(ctx, calls, reply.resp); question != nil || err != nil {
			return question, err
		}
	}
	return nil, fmt.Errorf("agent loop exceeded %d iterations", maxAgentLoopIterations)
}

func (l *agentLoop) requestRound(ctx context.Context, round int) (context.Context, roundReply, *RunResult, error) {
	if l.timing != nil {
		l.timing.begin(fmt.Sprintf("llm_round_%d", round))
	}
	llmStart := time.Now()
	streamCB := l.o.resolveStreamCallback(ctx)
	if actor.SpokenReply(ctx) {
		// The spoken version must be out before anything is shown (spoken_reply.go).
		streamCB = nil
	}
	res, err := l.requests.round(ctx, l.transient, streamCB != nil)
	l.transient = nil
	for _, usage := range res.compactions {
		l.usage.spend(usage)
	}
	if err != nil {
		return ctx, roundReply{}, nil, err
	}
	if res.blocked != nil {
		return ctx, roundReply{}, res.blocked, nil
	}
	resp := res.resp
	llmDuration := time.Since(llmStart)
	ctx = withSentNativeTools(ctx, toolArrayNames(res.req.Tools))
	spoken, rest, shown := takeSpoken(ctx, resp.Content)
	resp.Content = rest
	if resp.EventID != "" {
		ctx = emit.WithParent(ctx, resp.EventID)
	}
	l.log.Info("LLM response", "round", round, "duration", llmDuration.Round(time.Millisecond).String(), "input_tokens", resp.Usage.InputTokens, "output_tokens", resp.Usage.OutputTokens, "content", resp.Content)

	if l.usage.model == "" {
		l.usage.model = resp.Model
		if resp.Model != "" {
			_ = l.sessions.SetModel(l.sessionID, provider.ModelRef(resp.Model))
		}
	}
	l.usage.spend(resp.Usage)
	return ctx, roundReply{resp: resp, spoken: spoken, shown: shown}, nil, nil
}

func (l *agentLoop) takeCalls(resp *provider.CompletionResponse) []ToolCall {
	calls := structuredCalls(resp.ToolCalls)
	for idx, tc := range resp.ToolCalls {
		l.log.Debug("tool call", "id", calls[idx].ID, "name", tc.Name, "args", tc.Arguments)
	}
	return calls
}

func (l *agentLoop) answerWithoutCalls(ctx context.Context, round int, reply roundReply) (*RunResult, error) {
	resp := reply.resp
	resp.Content = reply.shown
	if strings.TrimSpace(resp.Content) == "" {
		if l.emptyRetries >= 5 {
			l.log.Debug("LLM repeatedly produced an empty response, giving up", "round", round)
			l.result.Response = "(no response)"
			storeReply(ctx, l.sessions, l.sessionID, l.result)
			return l.result, nil
		}
		l.emptyRetries++
		emit.EmitRetry(ctx, l.o.eventSink, emit.RetryArgs{
			Phase:     "llm_call",
			Attempt:   l.emptyRetries,
			LastError: "empty response",
		})
		l.transient = []provider.Message{{Role: provider.RoleUser, Content: prompts.OrchestratorEmptyReply}}
		l.log.Debug("LLM produced an empty response, retrying", "round", round)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(l.emptyRetries) * time.Second):
		}
		return nil, nil
	}

	// Some providers reject an empty assistant message, so the nudge comes after the empty-reply retry.
	if l.writeToolLoaded && !l.writeToolCalled && !l.actionNudged {
		l.actionNudged = true
		l.log.Warn("write tool loaded but never called before final answer, nudging", "round", round)
		emit.EmitRetry(ctx, l.o.eventSink, emit.RetryArgs{
			Phase:     "llm_call",
			Attempt:   1,
			LastError: "write tool loaded but never called before final answer",
		})
		l.transient = []provider.Message{
			{Role: provider.RoleAssistant, Content: resp.Content},
			{Role: provider.RoleUser, Content: prompts.OrchestratorPhantomCompletion},
		}
		return nil, nil
	}

	return l.answer(ctx, reply)
}

func (l *agentLoop) stopRepeatedCall(round int, calls []ToolCall, resp *provider.CompletionResponse) ([]ToolCall, bool) {
	callSig := toolCallSignature(calls)
	if callSig == l.lastCallSig {
		l.repeatCount++
	} else {
		l.lastCallSig = callSig
		l.repeatCount = 1
	}
	if retries := retriesOfUnrunCalls(calls, l.lastUnrun); l.repeatCount >= 2 && len(retries) > 0 {
		l.log.Info("identical response retries calls that did not run, running only those",
			"round", round, "calls", len(calls), "retries", len(retries))
		calls, l.repeatCount = retries, 1
	}
	if l.repeatCount >= 2 {
		l.log.Warn("repeated identical tool call detected, telling the model to answer without calling tools", "round", round, "repeat", l.repeatCount)
		stop := provider.Message{Role: provider.RoleUser, Content: prompts.OrchestratorRepeatedCall}
		l.transient = []provider.Message{stop}
		if strings.TrimSpace(resp.Content) != "" {
			l.transient = []provider.Message{{Role: provider.RoleAssistant, Content: resp.Content}, stop}
		}
		return calls, true
	}
	return calls, false
}

func (l *agentLoop) runCalls(ctx context.Context, calls []ToolCall, resp *provider.CompletionResponse) (*RunResult, error) {
	perCallInput := resp.Usage.InputTokens / max(len(calls), 1)
	perCallOutput := resp.Usage.OutputTokens / max(len(calls), 1)

	thinking := responseThinking{Blocks: resp.Thinking, Fingerprint: resp.ThinkingFingerprint}
	replyText := resp.Content

	unrun := make(map[string]bool)
	for i := range calls {
		calls[i].FromLLM = true

		if calls[i].Plugin != metaPluginName && !l.writeToolCalled {
			if a := l.o.resolveAction(calls[i].Plugin, calls[i].Action); a != nil && !a.ReadOnly {
				l.writeToolCalled = true
			}
		}

		decision, gateErr := l.o.maybeRequireConfirmation(ctx, l.sessions, l.sessionID, calls[i], l.userMessage, calls[i+1:], &thinking)
		if gateErr != nil {
			return nil, gateErr
		}
		if decision.outcome == gateAwaitApproval {
			return decision.question, nil
		}

		if l.timing != nil {
			l.timing.begin("tool_" + toolFQN(calls[i].Plugin, calls[i].Action))
		}
		pluginStart := time.Now()
		toolResult := decision.result
		if decision.outcome == gateExecute {
			toolResult = l.o.executeCall(withInteractiveTurn(ctx), calls[i])
		}
		if c := toolResult.Suspended; c != nil {
			c.Call, c.ReplyText, c.UserMessage = continuationCallOf(calls[i]), replyText, l.userMessage
			c.InputTokens, c.OutputTokens = perCallInput, perCallOutput
			question, stopped := l.o.pauseSubprocess(ctx, l.sessions, l.sessionID, c, calls[i+1:], &thinking, pluginStart)
			if question != nil {
				return question, nil
			}
			toolResult = stopped
		}
		if toolResult.NotRun {
			unrun[toolCallSignature(calls[i:i+1])] = true
		}
		// Before the repair, so the "plugin call" log times the plugin, not the corrector side-call.
		pluginDuration := time.Since(pluginStart)
		call := calls[i]
		repairedCall, repairedResult, repaired := l.o.maybeRepairToolCall(ctx, call, toolResult, "", false)
		if repaired {
			call, toolResult = repairedCall, repairedResult
		}
		l.result.ToolCalls = append(l.result.ToolCalls, call)
		l.result.Results = append(l.result.Results, toolResult)
		l.usage.toolCalls++

		failed := toolResult.Error != "" && !toolResult.NotRun
		l.log.Info("plugin call", "plugin", call.Plugin, "action", call.Action, "duration", pluginDuration.Round(time.Millisecond).String(), "error", failed)
		if failed {
			l.log.Warn("tool call error", "plugin", call.Plugin, "action", call.Action, "error", toolResult.Error)
		}

		if !l.writeToolLoaded && toolResult.Error == "" &&
			call.Plugin == metaPluginName && call.Action == metaLoadTools {
			l.writeToolLoaded = l.o.loadedAnyWriteTool(toolResult.Content)
		}
		if warning := l.o.recordToolOutcome(l.toolErrors, call, toolResult); warning != nil {
			l.transient = append(l.transient, *warning)
		}
		if l.o.pluginCallObserver != nil && !toolResult.NotRun && !toolResult.RefusedByCheck {
			l.o.pluginCallObserver.ObservePluginCall(call.Plugin, call.Action, failed, perCallInput, perCallOutput)
		}

		assistant, tool := callMessages(call, replyText, toolResult)
		replyText = ""
		_ = l.sessions.AddMessage(l.sessionID, takeThinking(&thinking).attach(assistant))
		_ = l.sessions.AddMessage(l.sessionID, tool)
	}
	l.lastUnrun = unrun
	return nil, nil
}

func (l *agentLoop) answer(ctx context.Context, reply roundReply) (*RunResult, error) {
	spokenMeta := spokenMetadata(ctx, reply.spoken)
	l.result.Response = strings.TrimSpace(reply.shown)
	mergeMetadata(l.result, spokenMeta)
	l.result.InputForDisplay = toolCallDebugView(l.result.ToolCalls, l.result.Results)
	_ = l.sessions.AddMessageWithMetadata(l.sessionID, provider.Message{
		Role:    provider.RoleAssistant,
		Content: reply.shown,
	}, spokenMeta)
	l.o.applyShowToolCalls(l.result)
	if l.timing != nil {
		l.timing.begin("format")
	}
	if err := l.o.formatResponse(ctx, l.result); err != nil {
		return nil, err
	}
	if l.timing != nil {
		l.timing.end()
	}
	return l.result, nil
}
