package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opentalon/opentalon/internal/state/store/events"
	"github.com/opentalon/opentalon/internal/state/store/events/emit"
)

// recordingEventSink captures every emit.Event in arrival order. Mirrors
// the recordingSink used for DebugEventSink tests. The mutex protects
// concurrent Emit calls from arbitrary callers.
type recordingEventSink struct {
	mu     sync.Mutex
	events []emit.Event
}

func (s *recordingEventSink) Emit(_ context.Context, e emit.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

func (s *recordingEventSink) snapshot() []emit.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]emit.Event, len(s.events))
	copy(out, s.events)
	return out
}

func (s *recordingEventSink) types() []string {
	got := s.snapshot()
	out := make([]string, len(got))
	for i, e := range got {
		out[i] = e.EventType
	}
	return out
}

// ----- Complete path -----

func TestOpenAIComplete_EmitsRequestAndResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// A small sleep makes the millisecond-resolution latency
		// measurement deterministic. httptest loopback completes in
		// <1 ms otherwise and the LatencyMS field rounds to 0 with
		// omitempty stripping it from the JSON.
		time.Sleep(2 * time.Millisecond)
		resp := oaiResponse{
			ID:    "chatcmpl-evt-1",
			Model: "gpt-4o",
			Choices: []oaiChoice{{
				Index:        0,
				Message:      oaiMessage{Role: "assistant", Content: "Hello!"},
				FinishReason: "stop",
			}},
			Usage: oaiUsage{PromptTokens: 11, CompletionTokens: 7},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "Hi"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 (llm_request + llm_response)", len(got))
	}
	if got[0].EventType != events.TypeLLMRequest {
		t.Errorf("events[0] = %q, want %q", got[0].EventType, events.TypeLLMRequest)
	}
	if got[1].EventType != events.TypeLLMResponse {
		t.Errorf("events[1] = %q, want %q", got[1].EventType, events.TypeLLMResponse)
	}

	var req events.LLMRequestPayload
	if err := json.Unmarshal(got[0].Payload, &req); err != nil {
		t.Fatalf("unmarshal request payload: %v", err)
	}
	if req.ModelID != "gpt-4o" || req.MessageCount != 1 {
		t.Errorf("request payload mismatch: %+v", req)
	}

	var resp events.LLMResponsePayload
	if err := json.Unmarshal(got[1].Payload, &resp); err != nil {
		t.Fatalf("unmarshal response payload: %v", err)
	}
	if resp.RawContentExcerpt != "Hello!" {
		t.Errorf("RawContentExcerpt = %q", resp.RawContentExcerpt)
	}
	if resp.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q (oaiChoice.FinishReason must propagate to event)", resp.FinishReason, "stop")
	}
	if resp.TokensIn != 11 || resp.TokensOut != 7 {
		t.Errorf("tokens = %d/%d", resp.TokensIn, resp.TokensOut)
	}
	if resp.ProviderResponseID != "chatcmpl-evt-1" {
		t.Errorf("ProviderResponseID = %q", resp.ProviderResponseID)
	}
	if got[1].DurationMS <= 0 {
		t.Errorf("row DurationMS = %d, want >0 (latency wraps the HTTP call)", got[1].DurationMS)
	}
}

func TestOpenAIComplete_EmitsRefusedOnContentFilter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := oaiResponse{
			ID:    "chatcmpl-refused",
			Model: "gpt-4o",
			Choices: []oaiChoice{{
				Index:        0,
				Message:      oaiMessage{Role: "assistant", Content: "I can't help with that."},
				FinishReason: "content_filter",
			}},
			Usage: oaiUsage{PromptTokens: 5, CompletionTokens: 6},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, _ = p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2", len(got))
	}
	if got[1].EventType != events.TypeLLMRefused {
		t.Errorf("events[1] = %q, want %q (content_filter must classify as refusal, not response)",
			got[1].EventType, events.TypeLLMRefused)
	}
	var p2 events.LLMRefusedPayload
	if err := json.Unmarshal(got[1].Payload, &p2); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if p2.ContentSafetyHit != "content_filter" {
		t.Errorf("ContentSafetyHit = %q", p2.ContentSafetyHit)
	}
	if p2.RefusalText != "I can't help with that." {
		t.Errorf("RefusalText = %q", p2.RefusalText)
	}
}

func TestOpenAIComplete_EmitsErrorOnNonOKStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 400 is a PERMANENT error (no retry) — asserts the immediate
		// request+error event pair. 5xx/429 are retried (see openai_retry_test.go).
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream timeout","type":"server_error"}}`))
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})
	if err == nil {
		t.Fatal("Complete must error on 400")
	}

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 (request + error)", len(got))
	}
	if got[1].EventType != events.TypeLLMError {
		t.Errorf("events[1] = %q, want %q", got[1].EventType, events.TypeLLMError)
	}
	var p2 events.LLMErrorPayload
	_ = json.Unmarshal(got[1].Payload, &p2)
	if p2.StatusCode != 400 {
		t.Errorf("StatusCode = %d, want 400", p2.StatusCode)
	}
	if !strings.Contains(p2.ResponseBodyExcerpt, "upstream timeout") {
		t.Errorf("ResponseBodyExcerpt = %q, want substring 'upstream timeout'", p2.ResponseBodyExcerpt)
	}
	if p2.Phase == "" {
		t.Error("Phase must be set on llm_error (helps analytics group errors by location)")
	}
}

func TestOpenAIComplete_EmitsErrorOnBodyReadFailure(t *testing.T) {
	// io.ReadAll failure path is hard to trigger over a real server
	// because httptest always lets the body finish. A custom transport
	// hands back a Response whose Body errors on Read — exercising the
	// "chat.read_response" phase that real upstreams hit when the wire
	// drops mid-body (proxy timeout, TLS hiccup).
	failingClient := &http.Client{Transport: roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(&erroringReader{err: errors.New("simulated body read failure")}),
			Header:     make(http.Header),
		}, nil
	})}

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", "http://example.invalid", "test-key", nil,
		WithOpenAIHTTPClient(failingClient),
		WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})
	if err == nil {
		t.Fatal("Complete must propagate body-read error")
	}

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 (request + body-read error); types=%v", len(got), sink.types())
	}
	var perr events.LLMErrorPayload
	_ = json.Unmarshal(got[1].Payload, &perr)
	if perr.Phase != phaseChatReadResponse {
		t.Errorf("Phase = %q, want %q", perr.Phase, phaseChatReadResponse)
	}
}

func TestOpenAIComplete_EmitsErrorOnMalformedJSON(t *testing.T) {
	// HTTP 200 with body that fails json.Unmarshal — the chat.unmarshal
	// phase. Real upstreams hit this when proxies inject HTML error
	// pages with 200 status, or when a buggy SDK serialises with NaN.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`not a valid json body`))
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})
	if err == nil {
		t.Fatal("Complete must error on unparseable body")
	}

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2; types=%v", len(got), sink.types())
	}
	var perr events.LLMErrorPayload
	_ = json.Unmarshal(got[1].Payload, &perr)
	if perr.Phase != phaseChatUnmarshal {
		t.Errorf("Phase = %q, want %q", perr.Phase, phaseChatUnmarshal)
	}
	if perr.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200 (unmarshal errors carry the original status)", perr.StatusCode)
	}
}

func TestOpenAIComplete_EmitsErrorOnAPIErrorIn200Body(t *testing.T) {
	// HTTP 200 with a {"error":{...}} payload — OpenAI sometimes does
	// this for quota / auth issues. The chat.api_error phase exists
	// specifically so analytics keeps these distinct from 4xx/5xx.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"message":"quota exceeded","type":"insufficient_quota","code":"q1"}}`))
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})
	if err == nil {
		t.Fatal("Complete must propagate embedded-error body")
	}

	got := sink.snapshot()
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2; types=%v", len(got), sink.types())
	}
	var perr events.LLMErrorPayload
	_ = json.Unmarshal(got[1].Payload, &perr)
	if perr.Phase != phaseChatAPIError {
		t.Errorf("Phase = %q, want %q (api_error must be distinct from http_status)", perr.Phase, phaseChatAPIError)
	}
	if !strings.Contains(perr.ResponseBodyExcerpt, "quota exceeded") {
		t.Errorf("ResponseBodyExcerpt = %q, want substring 'quota exceeded'", perr.ResponseBodyExcerpt)
	}
}

func TestOpenAIComplete_EmitsErrorOnTransportFailure(t *testing.T) {
	// Server is created and immediately closed: any subsequent request
	// hits a dead listener, triggering a transport-level error.
	// fastRetry: transport errors are retried; don't wait real backoff.
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink), fastRetry())
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "x"}},
	})
	if err == nil {
		t.Fatal("Complete must error on transport failure")
	}

	// Transport errors are retried: llm_request, a retry event per re-attempt,
	// then the terminal llm_error.
	got := sink.snapshot()
	if len(got) < 2 || got[0].EventType != events.TypeLLMRequest {
		t.Fatalf("events = %v, want llm_request first then a terminal error", sink.types())
	}
	last := got[len(got)-1]
	if last.EventType != events.TypeLLMError {
		t.Fatalf("last event = %q, want %q; all=%v", last.EventType, events.TypeLLMError, sink.types())
	}
	var p2 events.LLMErrorPayload
	_ = json.Unmarshal(last.Payload, &p2)
	if p2.Phase != phaseChatTransport {
		t.Errorf("Phase = %q, want %q (transport phase must be distinct from http_status phase)",
			p2.Phase, phaseChatTransport)
	}
}

func TestOpenAIComplete_NativeToolCallsRawInPayload(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := oaiResponse{
			ID:    "chatcmpl-tools",
			Model: "gpt-4o",
			Choices: []oaiChoice{{
				Index: 0,
				Message: oaiMessage{
					Role: "assistant", Content: "",
					ToolCalls: []oaiToolCall{{
						ID:   "call_1",
						Type: "function",
						Function: oaiToolCallFunction{
							Name:      "tickets.show",
							Arguments: `{"id":"42"}`,
						},
					}},
				},
				FinishReason: "tool_calls",
			}},
			Usage: oaiUsage{PromptTokens: 8, CompletionTokens: 4},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", nil, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "show 42"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	var resp events.LLMResponsePayload
	_ = json.Unmarshal(sink.snapshot()[1].Payload, &resp)
	if len(resp.NativeToolCallsRaw) == 0 {
		t.Fatal("NativeToolCallsRaw must be non-empty when provider returned tool_calls")
	}
	if !json.Valid(resp.NativeToolCallsRaw) {
		t.Errorf("NativeToolCallsRaw = %q, want valid inline JSON", string(resp.NativeToolCallsRaw))
	}
	// Inline-embedded, not escaped-string: the first byte must be '['
	// (array open) — string-encoded would be '"'.
	if resp.NativeToolCallsRaw[0] != '[' {
		t.Errorf("NativeToolCallsRaw[0] = %q, want '[' (inline JSON, not escaped string)", resp.NativeToolCallsRaw[0])
	}
	// Round-trip: the embedded JSON must decode back into the same
	// oaiToolCall shape the upstream sent. A regression that
	// double-encoded or lost call_id / arguments would slip past the
	// looser "starts with [" check but fail this assertion.
	var roundTrip []oaiToolCall
	if err := json.Unmarshal(resp.NativeToolCallsRaw, &roundTrip); err != nil {
		t.Fatalf("NativeToolCallsRaw round-trip unmarshal: %v", err)
	}
	if len(roundTrip) != 1 {
		t.Fatalf("round-trip tool calls = %d, want 1", len(roundTrip))
	}
	if roundTrip[0].ID != "call_1" {
		t.Errorf("round-trip call_id = %q, want %q", roundTrip[0].ID, "call_1")
	}
	if roundTrip[0].Function.Name != "tickets.show" {
		t.Errorf("round-trip function name = %q", roundTrip[0].Function.Name)
	}
	if roundTrip[0].Function.Arguments != `{"id":"42"}` {
		t.Errorf("round-trip arguments = %q (must preserve verbatim provider JSON)", roundTrip[0].Function.Arguments)
	}
}

func TestNewOpenAIProvider_NoSinkOptionDefaultsToNoOp(t *testing.T) {
	// Constructing without WithOpenAISessionEventSink must NOT panic at
	// emission time: the field defaults to emit.NoOpSink{}. Belt-and-
	// braces — also confirms no nil-Sink reaches the helpers.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := oaiResponse{
			ID: "x", Model: "gpt-4o",
			Choices: []oaiChoice{{Message: oaiMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop"}},
			Usage:   oaiUsage{PromptTokens: 1, CompletionTokens: 1},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	p := NewOpenAIProvider("openai", server.URL, "test-key", nil)
	if _, err := p.Complete(context.Background(), &CompletionRequest{
		Model: "gpt-4o", Messages: []Message{{Role: RoleUser, Content: "Hi"}},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
}

func TestWithOpenAISessionEventSink_NilArgReplacedByNoOp(t *testing.T) {
	// Defensive contract: WithOpenAISessionEventSink(nil) is valid and
	// replaces the field with NoOpSink rather than leaving it nil.
	p := NewOpenAIProvider("openai", "http://localhost", "key", nil, WithOpenAISessionEventSink(nil))
	if p.eventSink == nil {
		t.Error("eventSink must not be nil after WithOpenAISessionEventSink(nil); want NoOpSink")
	}
}

// ----- Cost computation -----

// TestOpenAIComplete_EmitsCostFromModelConfig verifies the Complete
// path computes per-call cost from the provider's per-million-token rates
// and stamps it on the llm_response payload at call time. Frozen-pricing
// is load-bearing: api-plugin /events/stats sums these fields directly so
// later config changes must not retroactively re-price historical rows.
func TestOpenAIComplete_EmitsCostFromModelConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := oaiResponse{
			ID:    "chatcmpl-cost",
			Model: "gpt-4o",
			Choices: []oaiChoice{{
				Index:        0,
				Message:      oaiMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
			Usage: oaiUsage{PromptTokens: 1_000_000, CompletionTokens: 2_000_000},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	// 2.50 EUR / 1M input, 10.00 EUR / 1M output. Round numbers across a
	// million-token call so the expectation reads as multiplied rates and
	// any drift to "per-thousand" / "per-token" math is loud.
	models := []ModelInfo{{ID: "gpt-4o", Cost: ModelCost{Input: 2.5, Output: 10}}}
	sink := &recordingEventSink{}
	p := NewOpenAIProvider("openai", server.URL, "test-key", models, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "gpt-4o",
		Messages: []Message{{Role: RoleUser, Content: "Hi"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	got := sink.snapshot()
	var resp events.LLMResponsePayload
	if err := json.Unmarshal(got[1].Payload, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.CostInput != 2.5 {
		t.Errorf("CostInput = %v, want 2.5 (1M tokens * 2.50/M)", resp.CostInput)
	}
	if resp.CostOutput != 20 {
		t.Errorf("CostOutput = %v, want 20 (2M tokens * 10/M)", resp.CostOutput)
	}
}

// TestOpenAIComplete_EmitsZeroCostForUnknownModel verifies that a model
// missing from the provider's catalogue leaves both cost fields at zero.
// omitempty then strips them from the JSON: consumers must treat absent
// fields as unpriced rather than as a free call.
func TestOpenAIComplete_EmitsZeroCostForUnknownModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := oaiResponse{
			ID:    "chatcmpl-uncatalogued",
			Model: "unknown-model",
			Choices: []oaiChoice{{
				Index:        0,
				Message:      oaiMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
			Usage: oaiUsage{PromptTokens: 100, CompletionTokens: 50},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	sink := &recordingEventSink{}
	// Provider built with a catalogue that does NOT contain "unknown-model".
	models := []ModelInfo{{ID: "gpt-4o", Cost: ModelCost{Input: 2.5, Output: 10}}}
	p := NewOpenAIProvider("openai", server.URL, "test-key", models, WithOpenAISessionEventSink(sink))
	_, err := p.Complete(context.Background(), &CompletionRequest{
		Model:    "unknown-model",
		Messages: []Message{{Role: RoleUser, Content: "Hi"}},
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	got := sink.snapshot()
	if resp := got[1].Payload; !strings.Contains(string(resp), `"tokens_in":100`) {
		t.Fatalf("sanity: tokens_in missing from payload %s", string(resp))
	}
	if strings.Contains(string(got[1].Payload), `"cost_input"`) || strings.Contains(string(got[1].Payload), `"cost_output"`) {
		t.Errorf("unknown model must omit cost fields, got payload: %s", string(got[1].Payload))
	}
}

// TestOpenAIReturnsRecordedCost covers R16: Complete's response returns the
// cost the llm_response event records. A content-filter refusal records no
// llm_response but returns its cost too, and a model without a cost block
// returns 0.
func TestOpenAIReturnsRecordedCost(t *testing.T) {
	priced := []ModelInfo{{ID: "gpt-4o", Cost: ModelCost{Input: 2.5, Output: 10}}}
	unpriced := []ModelInfo{{ID: "gpt-4o"}}
	// The server below reports 12 prompt and 9 completion tokens.
	in, out := 12*2.5/1_000_000, 9*10.0/1_000_000
	cases := []struct {
		name            string
		finish          string
		models          []ModelInfo
		wantIn, wantOut float64
	}{
		{"plain", "stop", priced, in, out},
		{"plain refusal", openAIFinishReasonContentFilter, priced, in, out},
		{"plain unpriced", "stop", unpriced, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(oaiResponse{
					ID:      "chatcmpl-cost",
					Model:   "gpt-4o",
					Choices: []oaiChoice{{Message: oaiMessage{Role: "assistant", Content: "ok"}, FinishReason: tc.finish}},
					Usage:   oaiUsage{PromptTokens: 12, CompletionTokens: 9},
				})
			}))
			defer server.Close()
			sink := &recordingEventSink{}
			p := NewOpenAIProvider("openai", server.URL, "test-key", tc.models, WithOpenAISessionEventSink(sink))
			req := &CompletionRequest{Model: "gpt-4o", Messages: []Message{{Role: RoleUser, Content: "Hi"}}}

			resp, err := p.Complete(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			usage := resp.Usage
			if usage.InputTokens != 12 || usage.OutputTokens != 9 || usage.InputCost != tc.wantIn || usage.OutputCost != tc.wantOut {
				t.Errorf("returned usage = %+v, want 12/9 tokens costing %v/%v", usage, tc.wantIn, tc.wantOut)
			}

			got := sink.snapshot()
			last := got[len(got)-1]
			if tc.finish == openAIFinishReasonContentFilter {
				if last.EventType != events.TypeLLMRefused {
					t.Errorf("last event = %q, want %q", last.EventType, events.TypeLLMRefused)
				}
				return
			}
			var recorded events.LLMResponsePayload
			if err := json.Unmarshal(last.Payload, &recorded); err != nil || last.EventType != events.TypeLLMResponse {
				t.Fatalf("last event = %q (%v), want a decodable llm_response", last.EventType, err)
			}
			if recorded.CostInput != usage.InputCost || recorded.CostOutput != usage.OutputCost {
				t.Errorf("returned cost %v/%v, llm_response records %v/%v",
					usage.InputCost, usage.OutputCost, recorded.CostInput, recorded.CostOutput)
			}
		})
	}
}

// ----- test helpers shared by the error-path tests above -----

// roundTripperFunc adapts a closure into an http.RoundTripper so the
// chat.read_response path can be exercised without a live server.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// erroringReader returns err on the first Read so io.ReadAll surfaces
// it to the provider's body-read path.
type erroringReader struct{ err error }

func (r *erroringReader) Read(_ []byte) (int, error) { return 0, r.err }
