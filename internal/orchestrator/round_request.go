package orchestrator

import (
	"context"
	"fmt"
	"maps"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/logger"
	"github.com/opentalon/opentalon/internal/profile"
	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state"
)

type roundRequests struct {
	o           *Orchestrator
	sessions    SessionStoreInterface
	sessionID   string
	sysPrompt   provider.SystemSegments
	ref         provider.ModelRef
	chain       []provider.ModelInfo
	pairingSeen pairingReported
	tools       toolSurface
	spent       []provider.Usage
}

type toolSurface struct {
	built              bool
	loaded             map[string]bool
	callable, loadable []provider.ToolDefinition
	catalog, inline    string
}

func (o *Orchestrator) newRoundRequests(ctx context.Context, sessions SessionStoreInterface, sessionID string,
	sysPrompt provider.SystemSegments, ref provider.ModelRef) (*roundRequests, error) {
	r := &roundRequests{
		o:         o,
		sessions:  sessions,
		sessionID: sessionID,
		sysPrompt: sysPrompt,
		ref:       ref,
		chain:     o.modelChain(ref),
	}
	sess, err := r.stored()
	if err != nil {
		return nil, err
	}
	r.tools.update(ctx, o, requestConversation(sess.Messages))
	return r, nil
}

func (t *toolSurface) update(ctx context.Context, o *Orchestrator, conv []provider.Message) {
	loaded := o.loadedTools(ctx, conv)
	if t.built && maps.Equal(loaded, t.loaded) {
		return
	}
	t.built, t.loaded = true, loaded
	t.callable, t.loadable = o.buildToolDefinitions(ctx, loaded)
	t.catalog = o.renderToolCatalog(toolArraySet(t.callable), o.resolveAllowedPlugins(ctx))
	t.inline = renderInlineToolCatalog(t.callable, t.loadable)
}

func (r *roundRequests) turnStartPrompt() string {
	return withToolCatalog(r.sysPrompt, r.tools.catalog, r.tools.inline).Join()
}

func (r *roundRequests) stored() (*state.Session, error) {
	sess, err := r.sessions.Get(r.sessionID)
	if err != nil {
		return nil, fmt.Errorf("session %q: %w", r.sessionID, err)
	}
	return sess, nil
}

func (r *roundRequests) build(ctx context.Context, transient []provider.Message) (*provider.CompletionRequest, *RunResult, error) {
	sess, err := r.stored()
	if err != nil {
		return nil, nil, err
	}
	conv := requestConversation(sess.Messages)
	conv = append(conv, transient...)
	conv, blocked, err := r.o.runGuardPlugins(ctx, conv)
	if err != nil || blocked != nil {
		return nil, blocked, err
	}
	conv, pairing := pairToolMessages(conv)
	if fresh := r.pairingSeen.fresh(pairing); !fresh.empty() {
		r.o.reportToolPairing(ctx, r.sessionID, fresh)
	}
	r.tools.update(ctx, r.o, conv)
	system := roundSystem(ctx, sess.Messages, withToolCatalog(r.sysPrompt, r.tools.catalog, r.tools.inline))
	messages := make([]provider.Message, 0, len(conv)+1)
	messages = append(messages, provider.Message{Role: provider.RoleSystem, Content: system.Join()})
	messages = append(messages, conv...)

	// The tools are built from the loaded set, which changes only with a load
	// or a compaction, so the prefix stays byte-identical between rounds and
	// the provider-side caches keep hitting.
	req := &provider.CompletionRequest{Messages: messages, Segments: &system, ModelRef: r.ref, Model: r.ref.Model(),
		Tools: r.tools.callable, LoadableTools: r.tools.loadable}
	// A per-turn override (channel metadata) wins over the model default,
	// which the provider serving the request would otherwise fill.
	if eff := actor.ReasoningEffort(ctx); eff != "" {
		req.ReasoningEffort = eff
	}
	// Reasoning on every round the model supports it, the tool-deciding ones
	// included: with it off gpt-oss-120b skipped and mis-routed tool calls.
	if r.o.supportsReasoning() {
		req.Reasoning = true
		if p := profile.FromContext(ctx); p != nil && p.BudgetTokens > 0 {
			req.BudgetTokens = p.BudgetTokens
		}
	}
	logger.FromContext(ctx).Debug("LLM request", "messages", len(req.Messages), "tools", len(req.Tools),
		"reasoning", req.Reasoning, "reasoning_effort", req.ReasoningEffort)
	return req, nil, nil
}

// This round's parts follow the stored history, not the request's
// conversation, so a compaction leaves the system text as it would be without it.
func roundSystem(ctx context.Context, stored []provider.Message, system provider.SystemSegments) provider.SystemSegments {
	// The per-round segment as built is the output-format reminder
	// (buildSystemPrompt), carried in every round.
	// Don't-repeat reminder, only with actual prior conversation.
	if len(stored) > 2 {
		system.Round += "\n\n" + prompts.OrchestratorAnswerLatest
	}
	// A spoken turn's instruction holds in every round, the first included
	// (spoken_reply.go); the per-round segment sits after the cached prefix.
	if actor.SpokenReply(ctx) {
		system.Round += "\n\n" + prompts.OrchestratorSpokenReply
	}
	return system
}

// requestConversation is the stored history as a request carries it: the
// compacted view, without the approved confirmation exchanges, and with past
// user messages stripped of their knowledge-context blocks.
func requestConversation(stored []provider.Message) []provider.Message {
	return stripPastKnowledgeContext(stripApprovedConfirmationExchanges(compactedConversation(stored)))
}

func (r *roundRequests) send(ctx context.Context, req *provider.CompletionRequest, raw int,
	stream bool) (*provider.CompletionResponse, error) {
	// Always logged: the figure to reconcile against the provider's own count
	// when a session nears a trigger.
	logger.FromContext(ctx).Info("llm request size",
		"messages_count", len(req.Messages),
		"tools_count", len(req.Tools),
		"estimated_tokens", raw)
	if stream {
		return r.o.streamComplete(ctx, req)
	}
	return r.o.llm.Complete(ctx, req)
}
