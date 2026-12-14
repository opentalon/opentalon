package provider

import (
	"fmt"
	"net/http"
	"time"

	"github.com/opentalon/opentalon/internal/state/store/events/emit"
)

const (
	APIOpenAI    = "openai-completions"
	APIAnthropic = "anthropic-messages"
)

// ProviderConfig mirrors config.ProviderConfig to avoid circular imports.
//
// DebugSink and DebugResolve are optional and currently consumed only by the
// OpenAI-compatible provider (the Anthropic provider has no raw HTTP
// capture today). Wire both from main.go to enable per-session /debug
// capture; leaving either nil disables capture entirely.
//
// EventSink is the structured session-event sink consumed by both the
// OpenAI-compatible and the Anthropic provider. Always-on by design —
// there is no per-session resolver — so a non-nil sink enables capture
// for every LLM call. A nil sink disables it.
type ProviderConfig struct {
	ID            string
	BaseURL       string
	APIKey        string
	API           string
	Models        []ModelInfo
	Currency      string // ISO 4217 code of the models' prices; "" names none
	DebugSink     DebugEventSink
	DebugResolve  DebugContextResolver
	EventSink     emit.Sink
	Retry         RetryPolicy // transient-failure retry; zero fields -> DefaultRetryPolicy
	Headers       HeaderMap   // extra request headers; empty values are not sent
	SessionHeader string      // header that carries the conversation's session ID
	PromptCache   bool        // Anthropic only: cache markers on chat-loop requests
	// CacheDiagnostics is Anthropic only: cache diagnostics on chat-loop requests.
	CacheDiagnostics bool
	Timeout          time.Duration
}

// FromConfig creates a Provider from a config entry. The api field
// determines which wire format to use:
//   - "openai-completions"  -> OpenAI-compatible (OpenAI, OVH, Ollama, vLLM, etc.)
//   - "anthropic-messages"  -> Anthropic Messages API
func FromConfig(cfg ProviderConfig) (Provider, error) {
	switch cfg.API {
	case APIOpenAI, "":
		opts := []OpenAIOption{}
		if cfg.DebugSink != nil {
			opts = append(opts, WithOpenAIDebugSink(cfg.DebugSink))
		}
		if cfg.DebugResolve != nil {
			opts = append(opts, WithOpenAIDebugResolver(cfg.DebugResolve))
		}
		if cfg.EventSink != nil {
			opts = append(opts, WithOpenAISessionEventSink(cfg.EventSink))
		}
		if len(cfg.Headers) > 0 {
			opts = append(opts, WithOpenAIHeaders(cfg.Headers))
		}
		if cfg.SessionHeader != "" {
			opts = append(opts, WithOpenAISessionHeader(cfg.SessionHeader))
		}
		if cfg.Timeout > 0 {
			opts = append(opts, WithOpenAIHTTPClient(&http.Client{Timeout: cfg.Timeout}))
		}
		opts = append(opts, WithOpenAIRetryPolicy(cfg.Retry), WithOpenAICurrency(cfg.Currency))
		return NewOpenAIProvider(cfg.ID, cfg.BaseURL, cfg.APIKey, cfg.Models, opts...), nil
	case APIAnthropic:
		opts := []AnthropicOption{}
		if cfg.EventSink != nil {
			opts = append(opts, WithAnthropicSessionEventSink(cfg.EventSink))
		}
		if len(cfg.Headers) > 0 {
			opts = append(opts, WithAnthropicHeaders(cfg.Headers))
		}
		if cfg.SessionHeader != "" {
			opts = append(opts, WithAnthropicSessionHeader(cfg.SessionHeader))
		}
		if cfg.Timeout > 0 {
			opts = append(opts, WithAnthropicHTTPClient(&http.Client{Timeout: cfg.Timeout}))
		}
		opts = append(opts, WithAnthropicRetryPolicy(cfg.Retry), WithAnthropicPromptCache(cfg.PromptCache),
			WithAnthropicCacheDiagnostics(cfg.CacheDiagnostics), WithAnthropicCurrency(cfg.Currency))
		return NewAnthropicProvider(cfg.ID, cfg.BaseURL, cfg.APIKey, cfg.Models, opts...), nil
	default:
		return nil, fmt.Errorf("unknown api type %q for provider %q (supported: %s, %s)",
			cfg.API, cfg.ID, APIOpenAI, APIAnthropic)
	}
}
