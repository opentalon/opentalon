package provider

import (
	"fmt"
	"strings"
)

type ModelRef string

func NewModelRef(providerID, modelID string) ModelRef {
	return ModelRef(providerID + "/" + modelID)
}

func (r ModelRef) Provider() string {
	parts := strings.SplitN(string(r), "/", 2)
	if len(parts) < 2 {
		return ""
	}
	return parts[0]
}

func (r ModelRef) Model() string {
	parts := strings.SplitN(string(r), "/", 2)
	if len(parts) < 2 {
		return string(r)
	}
	return parts[1]
}

func (r ModelRef) String() string {
	return string(r)
}

func (r ModelRef) Valid() bool {
	return r.Provider() != "" && r.Model() != ""
}

func ParseModelRef(s string) (ModelRef, error) {
	ref := ModelRef(s)
	if !ref.Valid() {
		return "", fmt.Errorf("invalid model ref %q: expected format provider/model", s)
	}
	return ref, nil
}

type Feature string

const (
	FeatureStreaming      Feature = "streaming"
	FeatureReasoning      Feature = "reasoning"
	FeatureImages         Feature = "images"
	FeatureTools          Feature = "tools"
	FeatureRetryToolCalls Feature = "retry_tool_calls"
	FeatureInlineTools    Feature = "inline_tools"
)

type ModelCost struct {
	Input      float64 `json:"input" yaml:"input"`
	Output     float64 `json:"output" yaml:"output"`
	CacheWrite float64 `json:"cache_write" yaml:"cache_write"` // per 1M tokens written to the prompt cache
	CacheRead  float64 `json:"cache_read" yaml:"cache_read"`   // per 1M tokens read from the prompt cache
}

type ModelInfo struct {
	ID              string    `json:"id" yaml:"id"`
	Name            string    `json:"name" yaml:"name"`
	ProviderID      string    `json:"provider_id" yaml:"provider_id"`
	Reasoning       bool      `json:"reasoning" yaml:"reasoning"`
	ReasoningEffort string    `json:"reasoning_effort" yaml:"reasoning_effort"` // "low", "medium", "high", with Thinking also "xhigh", "max"
	Thinking        string    `json:"thinking" yaml:"thinking"`                 // "adaptive": Anthropic adaptive thinking; empty = thinking by budget_tokens
	InputTypes      []string  `json:"input" yaml:"input"`
	ContextWindow   int       `json:"context_window" yaml:"context_window"`
	MaxTokens       int       `json:"max_tokens" yaml:"max_tokens"`
	Cost            ModelCost `json:"cost" yaml:"cost"`
	Features        []Feature `json:"features" yaml:"features"`
}

func (m ModelInfo) Ref() ModelRef {
	return NewModelRef(m.ProviderID, m.ID)
}

func (m ModelInfo) SupportsFeature(f Feature) bool {
	for _, feat := range m.Features {
		if feat == f {
			return true
		}
	}
	return false
}

// findModel returns the entry of models with id modelID, or the zero
// ModelInfo when there is none.
func findModel(models []ModelInfo, modelID string) ModelInfo {
	for _, m := range models {
		if m.ID == modelID {
			return m
		}
	}
	return ModelInfo{}
}

// inputTokenBudget returns the maximum estimated input tokens a request may
// occupy, given the model's context window and its per-call output budget
// (max_tokens).
//
// The output budget is reserved in full rather than as a flat percentage.
// Measured on 2026-08-02, THIS endpoint does not enforce it — 126 983 input
// tokens went through with max_tokens=32768, a sum of 159 751 against a 131 072
// window — but other OpenAI-compatible endpoints do reject on the sum, and
// reasoning models such as gpt-oss can genuinely spend the whole output budget
// on chain-of-thought. Reserving it is the portable choice; the deployment
// controls the cost by setting max_tokens to what completions actually need.
//
// When maxOutputTokens is unknown (0) we fall back to a 10% reserve. When
// max_tokens (plus margin) alone fills the window — a misconfiguration, since
// max_tokens should be a fraction of the window — the budget clamps to 0
// rather than a positive floor: any positive floor plus that output budget
// would exceed the window and re-admit the very overflow this reserve exists
// to prevent.
func inputTokenBudget(contextWindow, maxOutputTokens int) int {
	if contextWindow <= 0 {
		return 0
	}
	if maxOutputTokens <= 0 {
		return contextWindow * 9 / 10
	}
	margin := contextWindow / 20 // 5% headroom for framing the estimate does not model
	budget := contextWindow - maxOutputTokens - margin
	if budget < 0 {
		return 0
	}
	return budget
}

// compactionTrigger is the share of a model's input budget at which a request
// is compacted first.
const compactionTrigger = 0.95

type Limits struct {
	ContextWindow int
	InputBudget   int
	Trigger       int
}

func (m ModelInfo) Limits() (Limits, bool) {
	budget := inputTokenBudget(m.ContextWindow, m.MaxTokens)
	if budget <= 0 {
		return Limits{}, false
	}
	return Limits{ContextWindow: m.ContextWindow, InputBudget: budget, Trigger: int(float64(budget) * compactionTrigger)}, true
}
