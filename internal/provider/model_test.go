package provider

import "testing"

func TestModelRefParsing(t *testing.T) {
	tests := []struct {
		input    string
		provider string
		model    string
		valid    bool
	}{
		{"anthropic/claude-opus-4-6", "anthropic", "claude-opus-4-6", true},
		{"openai/gpt-5.2", "openai", "gpt-5.2", true},
		{"ovh/gpt-oss-120b", "ovh", "gpt-oss-120b", true},
		{"ollama/llama3", "ollama", "llama3", true},
		{"invalid", "", "invalid", false},
		{"", "", "", false},
		{"a/b/c", "a", "b/c", true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			ref := ModelRef(tt.input)
			if got := ref.Provider(); got != tt.provider {
				t.Errorf("Provider() = %q, want %q", got, tt.provider)
			}
			if got := ref.Model(); got != tt.model {
				t.Errorf("Model() = %q, want %q", got, tt.model)
			}
			if got := ref.Valid(); got != tt.valid {
				t.Errorf("Valid() = %v, want %v", got, tt.valid)
			}
		})
	}
}

func TestNewModelRef(t *testing.T) {
	ref := NewModelRef("anthropic", "claude-opus-4-6")
	if ref.String() != "anthropic/claude-opus-4-6" {
		t.Errorf("got %q, want %q", ref.String(), "anthropic/claude-opus-4-6")
	}
}

func TestParseModelRef(t *testing.T) {
	ref, err := ParseModelRef("anthropic/claude-opus-4-6")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Provider() != "anthropic" || ref.Model() != "claude-opus-4-6" {
		t.Errorf("unexpected ref: %s", ref)
	}

	_, err = ParseModelRef("invalid")
	if err == nil {
		t.Error("expected error for invalid ref")
	}
}

func TestModelInfoRef(t *testing.T) {
	info := ModelInfo{ID: "claude-opus-4-6", ProviderID: "anthropic"}
	if got := info.Ref().String(); got != "anthropic/claude-opus-4-6" {
		t.Errorf("Ref() = %q, want %q", got, "anthropic/claude-opus-4-6")
	}
}

func TestModelInfoSupportsFeature(t *testing.T) {
	info := ModelInfo{Features: []Feature{FeatureStreaming, FeatureReasoning}}
	if !info.SupportsFeature(FeatureStreaming) {
		t.Error("expected SupportsFeature(streaming) = true")
	}
	if info.SupportsFeature(FeatureImages) {
		t.Error("expected SupportsFeature(images) = false")
	}
}

func TestInputTokenBudget(t *testing.T) {
	// Unknown output budget (0) → historical flat 10% reserve.
	if got := inputTokenBudget(100000, 0); got != 90000 {
		t.Errorf("fallback budget = %d, want 90000", got)
	}
	// Known output budget → window - max_tokens - 5% margin.
	// 131072 - 32768 - 6553 = 91751.
	if got := inputTokenBudget(131072, 32768); got != 91751 {
		t.Errorf("budget = %d, want 91751", got)
	}
	// The core invariant: reserving the output budget must leave room for it —
	// trimmed input + full output can never exceed the window. The old flat-10%
	// reserve (117964) violated this for a 32768 output budget.
	if got := inputTokenBudget(131072, 32768); got+32768 > 131072 {
		t.Errorf("budget %d + output 32768 exceeds window 131072", got)
	}
	// Zero / negative window → no budget.
	if got := inputTokenBudget(0, 32768); got != 0 {
		t.Errorf("zero window budget = %d, want 0", got)
	}
	// A large-but-valid output budget (>70% of window) must still satisfy the
	// invariant: budget + output <= window.
	if got := inputTokenBudget(1000, 800); got != 150 {
		t.Errorf("budget(1000,800) = %d, want 150", got)
	}
	if got := inputTokenBudget(1000, 800); got+800 > 1000 {
		t.Errorf("budget %d + output 800 exceeds window 1000", got)
	}
	// Misconfig (max_tokens >= window): budget clamps to 0, never negative.
	if got := inputTokenBudget(1000, 2000); got != 0 {
		t.Errorf("misconfig budget = %d, want 0", got)
	}
}

func TestModelLimits(t *testing.T) {
	cases := []struct {
		name  string
		model ModelInfo
		want  Limits
		ok    bool
	}{
		{"window and max output", ModelInfo{ContextWindow: 131072, MaxTokens: 16384}, Limits{131072, 108135, 102728}, true},
		{"max output of 0", ModelInfo{ContextWindow: 100000}, Limits{100000, 90000, 85500}, true},
		{"no window", ModelInfo{MaxTokens: 16384}, Limits{}, false},
		{"max output filling the window", ModelInfo{ContextWindow: 1000, MaxTokens: 2000}, Limits{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.model.Limits()
			if got != tc.want || ok != tc.ok {
				t.Errorf("Limits() = %+v, %v, want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}
