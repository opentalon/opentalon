package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opentalon/opentalon/internal/logger"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state/store/events"
	"github.com/opentalon/opentalon/internal/state/store/events/emit"
	pkgchannel "github.com/opentalon/opentalon/pkg/channel"
)

const (
	compactionTrigger = 0.95
	keptUserShare     = 0.25
	summaryShare      = 0.10
	// Provisional values, to be set from measured compactions.
	expectedDurationSamples = 8
	expectedDurationDecay   = 0.7
	shortenedResultMin      = 2000
)

const shortenedMarker = " […]"

const compactionKeptKey = "kept"

// The channels answer it with their context_length_exceeded notice
// (provider.IsContextOverflow).
var errContextLengthExceeded = errors.New("context_length_exceeded: the conversation does not fit the model's input budget")

type SessionEventReader interface {
	RecentPayloads(ctx context.Context, eventType string, limit int, accept func(json.RawMessage) bool) ([]json.RawMessage, error)
}

type ModelChainer interface {
	ModelChain(ref provider.ModelRef) []provider.ModelInfo
}

func (o *Orchestrator) modelChain(ref provider.ModelRef) []provider.ModelInfo {
	if c, ok := o.llm.(ModelChainer); ok {
		return c.ModelChain(ref)
	}
	return nil
}

type roundResult struct {
	req         *provider.CompletionRequest
	resp        *provider.CompletionResponse
	blocked     *RunResult
	compactions []provider.Usage
}

func (r *roundRequests) round(ctx context.Context, transient []provider.Message, stream bool) (roundResult, error) {
	r.spent = nil
	res, err := r.compactedRound(ctx, transient, stream)
	res.compactions = r.spent
	return res, err
}

func (r *roundRequests) compactedRound(ctx context.Context, transient []provider.Message, stream bool) (roundResult, error) {
	req, blocked, err := r.build(ctx, transient)
	if err != nil || blocked != nil {
		return roundResult{blocked: blocked}, err
	}
	limits := r.limits()
	raw := estimateRequestTokens(req)
	if reached, estimate, ok := reachedTrigger(limits, raw); ok {
		if req, blocked, err = r.compactAndRebuild(ctx, req, reached, estimate, transient); err != nil || blocked != nil {
			return roundResult{blocked: blocked}, err
		}
		raw = estimateRequestTokens(req)
	}

	resp, err := r.send(ctx, req, raw, stream)
	measured, refused := provider.ContextOverflow(err)
	if !refused {
		return r.answered(req, raw, resp, err)
	}
	r.o.calibrators.observeRejection(r.first(), raw, measured)
	logger.FromContext(ctx).Warn("prompt refused as too long; compacting and sending again",
		"provider_measured", measured, "calibration", r.o.calibrators.factor(r.first()))
	if limits = r.limits(); r.justCompacted() || len(limits) == 0 {
		return roundResult{}, fmt.Errorf("%w: %w", errContextLengthExceeded, err)
	}
	if err := r.compact(ctx, req, limits[0], limits[0].tokens(raw)); err != nil {
		return roundResult{}, fmt.Errorf("%w: %w", errContextLengthExceeded, err)
	}
	if req, blocked, err = r.rebuild(ctx, transient); err != nil || blocked != nil {
		return roundResult{blocked: blocked}, err
	}
	raw = estimateRequestTokens(req)
	resp, err = r.send(ctx, req, raw, stream)
	if provider.IsContextOverflow(err) {
		return roundResult{}, fmt.Errorf("%w: %w", errContextLengthExceeded, err)
	}
	return r.answered(req, raw, resp, err)
}

func (r *roundRequests) compactAndRebuild(ctx context.Context, req *provider.CompletionRequest, reached chainLimit,
	estimate int, transient []provider.Message) (*provider.CompletionRequest, *RunResult, error) {
	if !r.justCompacted() && room(r.limits(), fixedTokens(req)) > 0 {
		if err := r.compact(ctx, req, reached, estimate); err == nil {
			return r.rebuild(ctx, transient)
		}
	}
	if overBudget(r.limits(), estimateRequestTokens(req)) {
		return nil, nil, errContextLengthExceeded
	}
	return req, nil, nil
}

func (r *roundRequests) rebuild(ctx context.Context, transient []provider.Message) (*provider.CompletionRequest, *RunResult, error) {
	req, blocked, err := r.build(ctx, transient)
	if err != nil || blocked != nil {
		return nil, blocked, err
	}
	if overBudget(r.limits(), estimateRequestTokens(req)) {
		return nil, nil, errContextLengthExceeded
	}
	return req, nil, nil
}

func (r *roundRequests) answered(req *provider.CompletionRequest, raw int, resp *provider.CompletionResponse,
	err error) (roundResult, error) {
	if err != nil {
		return roundResult{}, fmt.Errorf("LLM completion: %w", err)
	}
	if resp.ModelRef != "" {
		r.o.calibrators.observe(string(resp.ModelRef), raw, resp.Usage.InputTokens)
	}
	return roundResult{req: req, resp: resp}, nil
}

func (r *roundRequests) first() string {
	if len(r.chain) == 0 {
		return string(r.ref)
	}
	return string(r.chain[0].Ref())
}

// No message was stored since, so compacting again would summarise the summary.
func (r *roundRequests) justCompacted() bool {
	sess, err := r.stored()
	if err != nil || len(sess.Messages) == 0 {
		return false
	}
	return sess.Messages[len(sess.Messages)-1].PromptType == provider.PromptTypeCompaction
}

func (r *roundRequests) compact(ctx context.Context, req *provider.CompletionRequest, reached chainLimit, estimate int) error {
	sess, err := r.stored()
	if err != nil {
		return err
	}
	limits := r.limits()
	roomTokens := room(limits, fixedTokens(req))
	expected := r.o.expectedCompactionMS(ctx, provider.ModelRef(r.first()))
	startedID := emit.EmitCompactionStarted(ctx, r.o.eventSink, emit.CompactionStartedArgs{
		Model:           string(reached.ref),
		EstimatedTokens: estimate,
		TriggerTokens:   reached.trigger,
		ExpectedMS:      expected,
	})
	ctx = emit.WithParent(ctx, startedID)
	r.o.sendCompactionFrame(ctx, r.sessionID, "started", expected)
	start := time.Now()

	summaryCap := int(float64(roomTokens) * summaryShare)
	tools := toolsLine(toolsCalled(sess.Messages))
	textLimit := int(float64(summaryCap)*charsPerTokenProse) - len(tools)
	if textLimit <= 0 {
		return r.compactionFailed(ctx, errors.New("the line naming the tools called fills the summary's share of the room"))
	}
	resp, err := r.o.llm.Complete(ctx, summaryRequest(req, limits, summaryCap))
	if resp != nil {
		r.spent = append(r.spent, resp.Usage)
	}
	if err == nil && strings.TrimSpace(resp.Content) == "" {
		err = errors.New("the model wrote no summary")
	}
	if err != nil {
		return r.compactionFailed(ctx, err)
	}
	summary := summaryText(resp.Content, tools, textLimit)
	kept := keptUserCount(sess.Messages, int(float64(roomTokens)*keptUserShare))
	metadata := map[string]string{
		"prompt_type":     provider.PromptTypeCompaction,
		compactionKeptKey: strconv.Itoa(kept),
	}
	row := provider.Message{Role: provider.RoleUser, Content: summary, PromptType: provider.PromptTypeCompaction, KeptUserMessages: kept}
	if err := r.sessions.AddMessageWithMetadata(r.sessionID, row, metadata); err != nil {
		return r.compactionFailed(ctx, fmt.Errorf("store the compaction: %w", err))
	}
	duration := time.Since(start).Milliseconds()
	emit.EmitCompactionFinished(ctx, r.o.eventSink, emit.CompactionFinishedArgs{
		SummaryModel:     string(resp.ModelRef),
		SummaryBytes:     len(summary),
		UserMessagesKept: kept,
		ToolsDropped:     slices.Sorted(maps.Keys(r.tools.loaded)),
		DurationMS:       duration,
		Fallback:         string(resp.ModelRef) != r.first(),
	})
	r.o.sendCompactionFrame(ctx, r.sessionID, "finished", 0)
	logger.FromContext(ctx).Info("conversation compacted", "model", resp.ModelRef, "duration_ms", duration,
		"summary_bytes", len(summary), "user_messages_kept", kept)
	return nil
}

func (r *roundRequests) compactionFailed(ctx context.Context, err error) error {
	emit.EmitCompactionFailed(ctx, r.o.eventSink, err)
	r.o.sendCompactionFrame(ctx, r.sessionID, "failed", 0)
	logger.FromContext(ctx).Warn("compaction failed; the turn goes on uncompacted", "error", err)
	return err
}

func (o *Orchestrator) sendCompactionFrame(ctx context.Context, sessionID, state string, expectedMS int64) {
	if o.channelSender == nil {
		return
	}
	metadata := map[string]string{"type": "session.compaction", "state": state}
	if expectedMS > 0 {
		metadata["expected_ms"] = strconv.FormatInt(expectedMS, 10)
	}
	// ConversationID left empty: the sender splits sessionID itself (see maybeGenerateTitle).
	if err := o.channelSender(ctx, sessionID, pkgchannel.OutboundMessage{Metadata: metadata}); err != nil {
		slog.Warn("session compaction channel push failed", "session_id", sessionID, "state", state, "error", err)
	}
}

// The same system text, tools and history as req, so it reads the prompt
// cache req built.
func summaryRequest(req *provider.CompletionRequest, limits []chainLimit, summaryCap int) *provider.CompletionRequest {
	cp := *req
	cp.Messages = append(slices.Clone(req.Messages), provider.Message{
		Role:    provider.RoleUser,
		Content: strings.ReplaceAll(prompts.Compaction, "{{words}}", strconv.Itoa(summaryWords(summaryCap))),
	})
	cp.Compaction = true
	shortenToolResults(&cp, limits)
	return &cp
}

func summaryWords(capTokens int) int {
	const charsPerWord = 6
	return max(100, int(float64(capTokens)*charsPerTokenProse/charsPerWord))
}

func shortenToolResults(req *provider.CompletionRequest, limits []chainLimit) {
	total := estimateRequestTokens(req)
	for {
		excess := excessTokens(limits, total)
		if excess <= 0 {
			return
		}
		longest := -1
		for i, m := range req.Messages {
			if provider.IsToolResult(m) && len(m.Content) > shortenedResultMin+len(shortenedMarker) &&
				(longest < 0 || len(m.Content) > len(req.Messages[longest].Content)) {
				longest = i
			}
		}
		if longest < 0 {
			return
		}
		m := &req.Messages[longest]
		before := estimateMessageTokens(*m)
		keep := max(shortenedResultMin, len(m.Content)-int(float64(excess)*charsPerTokenJSON)-len(shortenedMarker))
		m.Content = cutUTF8(m.Content, keep) + shortenedMarker
		total += estimateMessageTokens(*m) - before
	}
}

func toolsLine(tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	return "\n\n" + strings.ReplaceAll(prompts.CompactionTools, "{{tools}}", strings.Join(tools, ", "))
}

func summaryText(written, tools string, limit int) string {
	return strings.TrimSpace(cutUTF8(strings.TrimSpace(written), limit)) + tools
}

func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func toolsCalled(stored []provider.Message) []string {
	called := map[string]bool{}
	for _, m := range stored {
		for _, tc := range callsOf(m) {
			if !strings.HasPrefix(tc.Name, metaPluginName+"__") {
				called[tc.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(called))
}

func lastCompaction(stored []provider.Message) int {
	for i := len(stored) - 1; i >= 0; i-- {
		if stored[i].PromptType == provider.PromptTypeCompaction {
			return i
		}
	}
	return -1
}

func compactedConversation(stored []provider.Message) []provider.Message {
	at := lastCompaction(stored)
	if at < 0 {
		return stored
	}
	kept := keptUserMessages(stored[:at], stored[at].KeptUserMessages)
	out := make([]provider.Message, 0, 1+len(kept)+len(stored)-at-1)
	out = append(out, stored[at])
	for i := len(kept) - 1; i >= 0; i-- {
		out = append(out, stored[kept[i]])
	}
	return append(out, stored[at+1:]...)
}

func keptUserMessages(before []provider.Message, limit int) []int {
	var out []int
	for i := len(before) - 1; i >= 0 && len(out) < limit; i-- {
		m := before[i]
		if m.Role != provider.RoleUser || provider.IsToolResult(m) || m.PromptType != "" {
			continue
		}
		if len(out) > 0 && m.Visibility == provider.VisibilityHidden {
			continue
		}
		out = append(out, i)
	}
	return out
}

func keptUserCount(before []provider.Message, capTokens int) int {
	n, total := 0, 0
	for _, i := range keptUserMessages(before, len(before)) {
		cost := estimateMessageTokens(before[i])
		if n > 0 && total+cost > capTokens {
			break
		}
		total += cost
		n++
	}
	return n
}

type chainLimit struct {
	ref     provider.ModelRef
	factor  float64
	budget  int
	trigger int
}

func (l chainLimit) tokens(raw int) int { return int(float64(raw) * l.factor) }

func (r *roundRequests) limits() []chainLimit {
	var out []chainLimit
	for _, m := range r.chain {
		budget := inputTokenBudget(m.ContextWindow, m.MaxTokens)
		if budget <= 0 {
			continue
		}
		out = append(out, chainLimit{
			ref:     m.Ref(),
			factor:  r.o.calibrators.factor(string(m.Ref())),
			budget:  budget,
			trigger: int(float64(budget) * compactionTrigger),
		})
	}
	return out
}

func reachedTrigger(limits []chainLimit, raw int) (chainLimit, int, bool) {
	for _, l := range limits {
		if est := l.tokens(raw); est >= l.trigger {
			return l, est, true
		}
	}
	return chainLimit{}, 0, false
}

func overBudget(limits []chainLimit, raw int) bool {
	return excessTokens(limits, raw) > 0
}

func excessTokens(limits []chainLimit, raw int) int {
	excess := math.MinInt
	for _, l := range limits {
		excess = max(excess, raw-int(float64(l.budget)/l.factor))
	}
	if excess == math.MinInt {
		return 0
	}
	return excess
}

func room(limits []chainLimit, fixed int) int {
	least := math.MaxInt
	for _, l := range limits {
		least = min(least, int(float64(l.trigger)/l.factor)-fixed)
	}
	if least == math.MaxInt || least < 0 {
		return 0
	}
	return least
}

func fixedTokens(req *provider.CompletionRequest) int {
	n := estimateToolTokens(req.Tools)
	if len(req.Messages) > 0 && req.Messages[0].Role == provider.RoleSystem {
		n += estimateMessageTokens(req.Messages[0])
	}
	return n
}

func (o *Orchestrator) expectedCompactionMS(ctx context.Context, model provider.ModelRef) int64 {
	if o.sessionEvents == nil || model == "" {
		return 0
	}
	var durations []int64
	_, err := o.sessionEvents.RecentPayloads(ctx, events.TypeCompactionFinished, expectedDurationSamples, func(raw json.RawMessage) bool {
		var p events.CompactionFinishedPayload
		if json.Unmarshal(raw, &p) != nil || p.Fallback || p.SummaryModel != string(model) || p.DurationMS <= 0 {
			return false
		}
		durations = append(durations, p.DurationMS)
		return true
	})
	if err != nil {
		slog.Warn("compaction durations not read; no expected duration", "error", err)
		return 0
	}
	return weightedMean(durations)
}

func weightedMean(durations []int64) int64 {
	var sum, weights float64
	w := 1.0
	for _, d := range durations {
		sum += w * float64(d)
		weights += w
		w *= expectedDurationDecay
	}
	if weights == 0 {
		return 0
	}
	return int64(math.Round(sum / weights))
}

func estimateRequestTokens(req *provider.CompletionRequest) int {
	n := estimateToolTokens(req.Tools)
	for _, m := range req.Messages {
		n += estimateMessageTokens(m)
	}
	return n
}
