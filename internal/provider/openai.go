package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/state/store/events/emit"
)

const (
	openAIDefaultBaseURL  = "https://api.openai.com/v1"
	openAICompletionsPath = "/chat/completions"
)

// OpenAIProvider implements the Provider interface for any
// OpenAI-compatible API (OpenAI, Azure, Ollama, vLLM, Groq,
// Together, OVH, etc.).
type OpenAIProvider struct {
	id            string
	baseURL       string
	apiKey        string
	models        []ModelInfo
	currency      string // ISO 4217 code of the models' prices; "" names none
	client        *http.Client
	debugSink     DebugEventSink       // optional; nil disables persistent debug capture
	debugResolve  DebugContextResolver // optional; returns (sessionID, traceID, enabled?) for this ctx
	eventSink     emit.Sink            // structured session event sink; always non-nil (NoOpSink default)
	retry         RetryPolicy          // transient-failure retry policy (DefaultRetryPolicy unless configured)
	headers       map[string]string    // extra request headers from config; never logged or captured
	sessionHeader string
	secrets       []string // header values to redact from responses and errors
}

// OpenAIOption configures an OpenAIProvider.
type OpenAIOption func(*OpenAIProvider)

// WithOpenAIHTTPClient sets a custom HTTP client.
func WithOpenAIHTTPClient(c *http.Client) OpenAIOption {
	return func(p *OpenAIProvider) { p.client = c }
}

// WithOpenAIDebugSink wires a DebugEventSink so request/response/error
// exchanges are persisted whenever the resolver (see WithOpenAIDebugResolver)
// reports enabled=true. Both options are required to actually capture: a nil
// sink or a missing resolver disables the path entirely.
func WithOpenAIDebugSink(s DebugEventSink) OpenAIOption {
	return func(p *OpenAIProvider) { p.debugSink = s }
}

// WithOpenAIDebugResolver wires the per-request resolver that returns
// (sessionID, traceID, enabled?). In production this is fed by
// actor.SessionID + logger.TraceID + logger.IsSessionDebug from main.go.
func WithOpenAIDebugResolver(r DebugContextResolver) OpenAIOption {
	return func(p *OpenAIProvider) { p.debugResolve = r }
}

// WithOpenAISessionEventSink wires a structured session-event sink so
// every LLM HTTP exchange emits llm_request / llm_response (or
// llm_refused when finish_reason indicates a content-safety block) /
// llm_error events. Unlike the debug sink, capture is always-on — no
// per-session opt-in — because structured events are the canonical audit
// trail for analytics, score worker, and the review UI. A nil sink is
// permitted: it is replaced with an emit.NoOpSink so every emission path
// stays nil-safe without per-call checks.
func WithOpenAISessionEventSink(s emit.Sink) OpenAIOption {
	return func(p *OpenAIProvider) {
		if s == nil {
			p.eventSink = emit.NoOpSink{}
			return
		}
		p.eventSink = s
	}
}

// WithOpenAIHeaders adds extra HTTP headers to every request this provider
// sends. They are applied after the default headers, so a configured
// Authorization replaces the "Bearer <api_key>" one. Entries with an empty
// value are dropped. The map is copied.
func WithOpenAIHeaders(h map[string]string) OpenAIOption {
	return func(p *OpenAIProvider) { p.headers = copyExtraHeaders(h) }
}

func WithOpenAISessionHeader(name string) OpenAIOption {
	return func(p *OpenAIProvider) { p.sessionHeader = name }
}

// WithOpenAICurrency names the currency of the provider's model prices.
func WithOpenAICurrency(currency string) OpenAIOption {
	return func(p *OpenAIProvider) { p.currency = currency }
}

// WithOpenAIRetryPolicy sets the transient-failure retry policy. Zero-valued
// fields fall back to DefaultRetryPolicy, so a partial config is safe.
func WithOpenAIRetryPolicy(rp RetryPolicy) OpenAIOption {
	return func(p *OpenAIProvider) { p.retry = rp.withDefaults() }
}

// resolveDebug returns capture metadata for ctx. When any wiring is missing
// or the session has not opted in, ok is false and the caller skips capture
// before any body work — keeping the LLM hot path zero-cost for non-debug
// sessions.
func (p *OpenAIProvider) resolveDebug(ctx context.Context) (sessionID, traceID string, ok bool) {
	if p.debugSink == nil || p.debugResolve == nil {
		return "", "", false
	}
	return p.debugResolve(ctx)
}

// NewOpenAIProvider creates a provider for any OpenAI-compatible endpoint.
func NewOpenAIProvider(id, baseURL, apiKey string, models []ModelInfo, opts ...OpenAIOption) *OpenAIProvider {
	if baseURL == "" {
		baseURL = openAIDefaultBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")

	p := &OpenAIProvider{
		id:        id,
		baseURL:   baseURL,
		apiKey:    apiKey,
		models:    models,
		client:    &http.Client{Timeout: 120 * time.Second},
		eventSink: emit.NoOpSink{},
		retry:     DefaultRetryPolicy(),
	}
	for _, o := range opts {
		o(p)
	}
	// Retry lives in the transport, so it is transparent to Complete and
	// applies to whatever client the options ended up setting.
	p.secrets = redactionSecrets(p.headers)
	p.client = withRetry(guardClient(p.client, p.headers), p.retry, p.eventSink)
	return p
}

func (p *OpenAIProvider) ID() string { return p.id }

func (p *OpenAIProvider) Models() []ModelInfo { return p.models }

// usage prices tokensIn/tokensOut at this provider's configured
// per-million-token rate for modelID. The cost is 0 when modelID is not in
// p.models — emit helpers stamp LLMResponsePayload with omitempty so a zero
// cost simply leaves the fields out rather than recording a misleading
// "free call".
func (p *OpenAIProvider) usage(ctx context.Context, modelID string, tokensIn, tokensOut int) Usage {
	m := findModel(p.models, modelID)
	u := Usage{
		InputTokens:  tokensIn,
		OutputTokens: tokensOut,
		InputCost:    float64(tokensIn) * m.Cost.Input / 1_000_000,
		OutputCost:   float64(tokensOut) * m.Cost.Output / 1_000_000,
	}
	u.Price = Price(ctx, modelID, p.currency, u)
	return u
}

func (p *OpenAIProvider) SupportsFeature(f Feature) bool {
	for _, m := range p.models {
		if m.SupportsFeature(f) {
			return true
		}
	}
	return false
}

// -- OpenAI wire types --

type oaiRequest struct {
	Model           string       `json:"model"`
	Messages        []oaiMessage `json:"messages"`
	Tools           []oaiTool    `json:"tools,omitempty"`
	MaxTokens       int          `json:"max_tokens,omitempty"`
	Temperature     *float64     `json:"temperature,omitempty"`
	ReasoningEffort string       `json:"reasoning_effort,omitempty"` // "low", "medium", "high" for reasoning models (gpt-oss-120b, o1, etc.)
}

type oaiTool struct {
	Type     string          `json:"type"` // "function"
	Function oaiToolFunction `json:"function"`
}

type oaiToolFunction struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
}

type oaiMessage struct {
	Role             string        `json:"role"`
	Content          oaiContent    `json:"content"`
	ReasoningContent oaiContent    `json:"reasoning_content,omitempty"` // reasoning models return thinking here (string or array-of-parts)
	ToolCalls        []oaiToolCall `json:"tool_calls,omitempty"`        // native tool calls from LLM
	ToolCallID       string        `json:"tool_call_id,omitempty"`      // for role=tool messages
}

// oaiContent is a message content field that tolerates both content shapes the
// OpenAI-compatible providers return. gpt-oss/OVH and OpenAI send a plain JSON
// string; Mistral (with reasoning on) sends an ARRAY of content-part blocks,
// e.g. [{"type":"thinking",...},{"type":"text","text":"..."}]. A plain
// `string` field fails to unmarshal the array form ("cannot unmarshal array
// into Go struct field ... content of type string"). This type unmarshals
// either shape into a plain string — concatenating the "text" parts and
// dropping "thinking" parts (chain-of-thought we neither replay nor surface
// here) — and always marshals back to a JSON string so request bodies stay in
// the canonical string form the whole codebase assumes.
type oaiContent string

func (c oaiContent) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(c))
}

func (c *oaiContent) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		*c = ""
		return nil
	}
	switch trimmed[0] {
	case '"': // plain string form
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*c = oaiContent(s)
	case '[': // array-of-parts form (Mistral with reasoning)
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(trimmed, &parts); err != nil {
			return err
		}
		var sb strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				sb.WriteString(p.Text)
			}
		}
		*c = oaiContent(sb.String())
	default:
		return fmt.Errorf("oaiContent: unexpected JSON token %q", trimmed[0])
	}
	return nil
}

type oaiToolCall struct {
	ID       string              `json:"id"`
	Type     string              `json:"type"` // "function"
	Function oaiToolCallFunction `json:"function"`
}

type oaiToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON string
}

type oaiResponse struct {
	ID      string      `json:"id"`
	Model   string      `json:"model"`
	Choices []oaiChoice `json:"choices"`
	Usage   oaiUsage    `json:"usage"`
	Error   *oaiError   `json:"error,omitempty"`
}

type oaiChoice struct {
	Index        int        `json:"index"`
	Message      oaiMessage `json:"message"`
	FinishReason string     `json:"finish_reason,omitempty"`
}

type oaiUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type oaiError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code"`
}

// Complete sends a completion request.
func (p *OpenAIProvider) Complete(ctx context.Context, req *CompletionRequest) (*CompletionResponse, error) {
	oaiReq, err := p.toOAIRequest(req)
	if err != nil {
		return nil, err
	}

	if oaiReq.ReasoningEffort != "" {
		slog.DebugContext(ctx, "openai reasoning enabled",
			"model", oaiReq.Model,
			"reasoning_effort", oaiReq.ReasoningEffort,
		)
	}

	body, err := json.Marshal(oaiReq)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	slog.DebugContext(ctx, "openai request",
		"model", oaiReq.Model,
		"messages", len(oaiReq.Messages),
		"tools", len(oaiReq.Tools),
		"body_bytes", len(body),
	)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.baseURL+openAICompletionsPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	p.setHeaders(ctx, httpReq)

	// Raw HTTP capture: emitted as a slog event for live tailing and (when
	// /debug capture is wired + this session opted in) persisted to the
	// ai_debug_events table. Tagged "openai raw http" + direction so a
	// single `kubectl logs -f | jq 'select(.msg=="openai raw http")'`
	// covers both request and response.
	p.captureRawHTTP(ctx, "request", 0, body, nil)
	// Structured session-event capture: always-on metadata about the
	// outbound LLM call (no full body — bloat). Paired with EmitLLMResponse
	// / EmitLLMError below so analytics get one request row per turn even
	// when the response path fails.
	emit.EmitLLMRequest(ctx, p.eventSink, emit.LLMRequestArgs{
		ModelID:         oaiReq.Model,
		MessageCount:    len(oaiReq.Messages),
		HasTools:        len(oaiReq.Tools) > 0,
		MaxTokens:       oaiReq.MaxTokens,
		Reasoning:       req.Reasoning,
		ReasoningEffort: oaiReq.ReasoningEffort,
	})

	start := time.Now()
	httpResp, err := p.client.Do(httpReq)
	if err != nil {
		err = cleanClientError(err, p.secrets)
		p.captureRawHTTP(ctx, "error", 0, nil, err)
		emit.EmitLLMError(ctx, p.eventSink, emit.LLMErrorArgs{
			Phase:            phaseChatTransport,
			ResponseBodyText: err.Error(),
		})
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer func() { _ = httpResp.Body.Close() }()

	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		p.captureRawHTTP(ctx, "error", 0, nil, err)
		emit.EmitLLMError(ctx, p.eventSink, emit.LLMErrorArgs{
			Phase:            phaseChatReadResponse,
			StatusCode:       httpResp.StatusCode,
			ResponseBodyText: err.Error(),
		})
		return nil, fmt.Errorf("read response: %w", err)
	}

	p.captureRawHTTP(ctx, "response", httpResp.StatusCode, respBody, nil)
	// Capture latency here — the network/server side of the call is
	// over. Unmarshal cost below is CPU on this host and would skew the
	// "LLM latency" measurement consumed by analytics dashboards.
	latencyMS := time.Since(start).Milliseconds()

	if httpResp.StatusCode != http.StatusOK {
		emit.EmitLLMError(ctx, p.eventSink, emit.LLMErrorArgs{
			Phase:            phaseChatHTTPStatus,
			StatusCode:       httpResp.StatusCode,
			ResponseBodyText: string(respBody),
		})
		return nil, &StatusError{api: "openai", StatusCode: httpResp.StatusCode, Body: string(respBody)}
	}

	var oaiResp oaiResponse
	if err := json.Unmarshal(respBody, &oaiResp); err != nil {
		emit.EmitLLMError(ctx, p.eventSink, emit.LLMErrorArgs{
			Phase:            phaseChatUnmarshal,
			StatusCode:       httpResp.StatusCode,
			ResponseBodyText: string(respBody),
		})
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}
	if oaiResp.Error != nil {
		emit.EmitLLMError(ctx, p.eventSink, emit.LLMErrorArgs{
			Phase:            phaseChatAPIError,
			StatusCode:       httpResp.StatusCode,
			ResponseBodyText: oaiResp.Error.Message,
		})
		return nil, fmt.Errorf("openai error [%s]: %s", oaiResp.Error.Type, oaiResp.Error.Message)
	}

	content := ""
	var toolCalls []ToolCall
	if len(oaiResp.Choices) > 0 {
		msg := oaiResp.Choices[0].Message
		content = string(msg.Content)

		// Log reasoning content when present.
		if msg.ReasoningContent != "" {
			slog.DebugContext(ctx, "openai reasoning response",
				"model", oaiResp.Model,
				"reasoning_len", len(msg.ReasoningContent),
				"reasoning", string(msg.ReasoningContent),
				"content_len", len(content),
			)
		}

		// Log native tool calls when present.
		if len(msg.ToolCalls) > 0 {
			tcNames := make([]string, 0, len(msg.ToolCalls))
			for _, tc := range msg.ToolCalls {
				tcNames = append(tcNames, tc.Function.Name)
			}
			slog.DebugContext(ctx, "openai native tool calls",
				"model", oaiResp.Model,
				"count", len(msg.ToolCalls),
				"tools", tcNames,
			)
		}

		// Parse native tool calls from the response.
		for _, tc := range msg.ToolCalls {
			if tc.Type != "function" {
				continue
			}
			args := make(map[string]string)
			var rawArgs map[string]interface{}
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &rawArgs); err == nil {
				for k, v := range rawArgs {
					// Drop null values and empty keys — LLMs sometimes
					// emit {"page": null} for optional params or {"": ...}
					// for zero-arg tools. Passing null as the string "null"
					// causes schema validation failures downstream.
					if k == "" || v == nil {
						continue
					}
					args[k] = argToString(v)
				}
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: args,
			})
		}
	}

	// Capture the provider-emitted ToolCalls JSON verbatim so the
	// downstream llm_response event preserves the on-the-wire shape even
	// if the parser above evolves (drops nulls, normalizes keys, etc).
	var nativeToolCallsRaw json.RawMessage
	finishReason := ""
	if len(oaiResp.Choices) > 0 {
		finishReason = oaiResp.Choices[0].FinishReason
		if len(oaiResp.Choices[0].Message.ToolCalls) > 0 {
			nativeToolCallsRaw, _ = json.Marshal(oaiResp.Choices[0].Message.ToolCalls)
		}
	}

	// A refusal is billed too, so its usage carries the cost as well.
	usage := p.usage(ctx, oaiReq.Model, oaiResp.Usage.PromptTokens, oaiResp.Usage.CompletionTokens)

	// Refusal detection: OpenAI signals content-safety blocks via
	// finish_reason="content_filter" (no separate refusal field). Emit
	// llm_refused so analytics keeps refusals distinct from successful
	// generations — they have different remediation paths (prompt tuning
	// vs model swap vs user education).
	var eventID string
	if finishReason == openAIFinishReasonContentFilter {
		emit.EmitLLMRefused(ctx, p.eventSink, emit.LLMRefusedArgs{
			RefusalText:      content,
			ContentSafetyHit: openAIFinishReasonContentFilter,
		})
		// Refusal path: leave EventID empty so a downstream consumer can
		// distinguish "no event captured" from "captured under llm_response".
		// Refusals don't lead to tool dispatch, so a parent_id link from
		// tool_call_extracted is not meaningful here anyway.
	} else {
		limits, _ := findModel(p.models, req.Model).Limits()
		eventID = emit.EmitLLMResponse(ctx, p.eventSink, emit.LLMResponseArgs{
			RawContent:         content,
			NativeToolCallsRaw: nativeToolCallsRaw,
			FinishReason:       finishReason,
			TokensIn:           usage.InputTokens,
			TokensOut:          usage.OutputTokens,
			CostInput:          usage.InputCost,
			CostOutput:         usage.OutputCost,
			CostCurrency:       p.currency,
			Price:              usage.Price,
			LatencyMS:          latencyMS,
			ProviderResponseID: oaiResp.ID,
			ChatLoop:           req.chatLoop(),
			Request:            oaiRequestSize(req, oaiReq, len(body)),
			ContextWindow:      limits.ContextWindow,
			InputBudget:        limits.InputBudget,
			TriggerTokens:      limits.Trigger,
		})
	}

	return &CompletionResponse{
		ID:        oaiResp.ID,
		Model:     oaiResp.Model,
		Content:   content,
		ToolCalls: toolCalls,
		Usage:     usage,
		EventID:   eventID,
		ModelRef:  NewModelRef(p.id, req.Model),
	}, nil
}

// openAIFinishReasonContentFilter is the wire-level finish_reason that
// OpenAI returns when the response was suppressed by content moderation.
const openAIFinishReasonContentFilter = "content_filter"

// Phase labels for emit.LLMErrorArgs. Hoisted into named constants so
// the spelling is asserted by the compiler at every emission and test
// site — a typo in a string literal would otherwise silently fragment
// analytics dashboards that group by Phase.
//
// Naming convention: <call_type>.<failure_mode>, dot-separated, all
// lowercase. <call_type> is "chat" for the Complete path.
//
// VALUES ARE WIRE-STABLE. Once persisted into session_events.payload as
// the Phase field, the literal strings here become part of the analytics
// surface that downstream tooling (api-plugin, score worker, Rails UI)
// groups by. Renaming a constant's *value* (the right-hand side) silently
// rotates analytics dashboards — historical rows keep the old spelling
// while new rows get the new one. Add new phases here, never rewrite
// existing ones. The Go identifier (left-hand side) can be renamed
// freely since it's an internal symbol.
const (
	phaseChatTransport    = "chat.transport"
	phaseChatReadResponse = "chat.read_response"
	phaseChatHTTPStatus   = "chat.http_status"
	phaseChatUnmarshal    = "chat.unmarshal"
	phaseChatAPIError     = "chat.api_error"
)

func (p *OpenAIProvider) toOAIRequest(req *CompletionRequest) (oaiRequest, error) {
	msgs := make([]oaiMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		if len(m.Files) > 0 {
			return oaiRequest{}, fmt.Errorf("provider %s does not support file attachments", p.id)
		}
		// Skip malformed messages from old sessions:
		// - role=tool without tool_call_id (OpenAI API rejects these)
		// - role=assistant with empty content and no tool calls (orphans)
		if m.Role == RoleTool && m.ToolCallID == "" {
			continue
		}
		if m.Role == RoleAssistant && m.Content == "" && len(m.ToolCalls) == 0 {
			continue
		}
		oMsg := oaiMessage{Role: string(m.Role), Content: oaiContent(m.Content)}
		// Native tool calling: pass tool_call_id for tool result messages.
		if m.Role == RoleTool && m.ToolCallID != "" {
			oMsg.ToolCallID = m.ToolCallID
		}
		// Native tool calling: pass tool_calls for assistant messages.
		for _, tc := range m.ToolCalls {
			// A call without arguments goes out as "{}", never "null": a nil map
			// marshals to null, and Anthropic's OpenAI-compatible endpoint rejects
			// the replayed call ("tool_use.input: Input should be an object"),
			// which breaks every later turn of the session. Same guard as the
			// native Anthropic provider.
			callArgs := tc.Arguments
			if callArgs == nil {
				callArgs = map[string]string{}
			}
			args, _ := json.Marshal(callArgs)
			oMsg.ToolCalls = append(oMsg.ToolCalls, oaiToolCall{
				ID:   tc.ID,
				Type: "function",
				Function: oaiToolCallFunction{
					Name:      tc.Name,
					Arguments: string(args),
				},
			})
		}
		msgs = append(msgs, oMsg)
	}
	oai := oaiRequest{
		Model:       req.Model,
		Messages:    msgs,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
	}
	if m := findModel(p.models, req.Model).MaxTokens; oai.MaxTokens == 0 && m > 0 {
		oai.MaxTokens = m
	}
	if req.Reasoning {
		oai.ReasoningEffort = req.ReasoningEffort
		if oai.ReasoningEffort == "" {
			oai.ReasoningEffort = findModel(p.models, req.Model).ReasoningEffort
		}
		if oai.ReasoningEffort == "" {
			oai.ReasoningEffort = "medium" // default effort
		}
	}
	for _, t := range req.Tools {
		oai.Tools = append(oai.Tools, oaiTool{
			Type:     "function",
			Function: oaiToolFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters},
		})
	}
	return oai, nil
}

func (p *OpenAIProvider) setHeaders(ctx context.Context, req *http.Request) {
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	applyExtraHeaders(req, p.headers)
	applySessionHeader(req, p.sessionHeader, actor.SessionID(ctx))
}

// rawJSONOrString returns body as json.RawMessage when the bytes are valid
// JSON (so the JSON log handler embeds it inline), or as the literal
// string otherwise (so an HTTP error page or a truncated chunk still
// surfaces in the log instead of vanishing). Used by the raw HTTP
// capture path on the response side, where upstream surprises are most
// likely.
func rawJSONOrString(body []byte) any {
	var probe json.RawMessage
	if json.Unmarshal(body, &probe) == nil {
		return json.RawMessage(body)
	}
	return string(body)
}

// captureRawHTTP is the single point where raw OpenAI HTTP exchanges are
// surfaced — both as a slog event (for live tailing on stderr) and, when
// /debug capture is wired and the session opted in, as a row in the
// ai_debug_events table.
//
// The slog call is unconditional at DebugContext level — the global handler
// chain decides what to emit: the session-debug wrapper promotes it to Info
// for sessions that toggled /debug, the underlying JSON handler still gates
// non-debug sessions at the configured LOG_LEVEL.
//
// Persistence is gated on resolveDebug() reporting enabled=true so non-debug
// sessions cost nothing beyond the slog call (which itself short-circuits
// when the level filters it out).
//
// captureErr is non-nil for transport / read failures (DNS, dial, body
// read aborts); in that case direction is forced to "error" and body is
// ignored — the failure class+message become the captured Body so /debug
// histories show the failure inline with successful exchanges.
func (p *OpenAIProvider) captureRawHTTP(ctx context.Context, direction string, status int, body []byte, captureErr error) {
	url := p.baseURL + openAICompletionsPath
	if captureErr == nil {
		slog.DebugContext(ctx, "openai raw http",
			"direction", direction,
			"url", url,
			"status", status,
			"body", rawJSONOrString(body),
		)
	}
	sessionID, traceID, ok := p.resolveDebug(ctx)
	if !ok {
		return
	}
	rec := DebugEvent{
		SessionID: sessionID,
		TraceID:   traceID,
		Direction: direction,
		Status:    status,
		URL:       url,
		Timestamp: time.Now().UTC(),
	}
	if captureErr != nil {
		rec.Direction = "error"
		rec.Body = fmt.Sprintf("%T: %s", captureErr, captureErr.Error())
	} else {
		rec.Body = string(body)
	}
	p.debugSink.Submit(ctx, rec)
}

func argToString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Sprintf("%v", x)
		}
		if x == math.Trunc(x) && math.Abs(x) < 1e18 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return string(x)
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprintf("%v", x)
		}
		return string(b)
	}
}
