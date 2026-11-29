package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	anthropicReply = `{"id":"r1","model":"m","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":1}}`
	openAIReply    = `{"id":"c1","model":"m","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":10,"completion_tokens":1}}`
)

func replyServer(t *testing.T, body string, stream bool) *httptest.Server {
	t.Helper()
	if stream {
		body = streamResponse([]string{"ok"}, "stop", true)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func call(t *testing.T, p Provider, stream bool) {
	t.Helper()
	req := &CompletionRequest{Model: "m", Messages: []Message{{Role: RoleUser, Content: "Hi"}}}
	if !stream {
		if _, err := p.Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		return
	}
	s, err := p.Stream(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	drainStream(t, s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertLimits(t *testing.T, sink *recordingEventSink, want Limits) {
	t.Helper()
	payload, raw := responsePayload(t, sink)
	if payload.V != 5 {
		t.Errorf("v = %d, want 5", payload.V)
	}
	got := Limits{payload.ContextWindow, payload.InputBudget, payload.TriggerTokens}
	if got != want {
		t.Errorf("limits = %+v, want %+v: %s", got, want, raw)
	}
	if want == (Limits{}) {
		for _, key := range []string{`"context_window"`, `"input_budget"`, `"trigger_tokens"`} {
			if strings.Contains(raw, key) {
				t.Errorf("a model without a budget must leave %s out: %s", key, raw)
			}
		}
	}
}

func TestLLMResponseCarriesTheAnsweringModelsLimits(t *testing.T) {
	transports := []struct {
		name   string
		build  func(url string, sink *recordingEventSink, m ModelInfo) Provider
		reply  string
		stream bool
	}{
		{"anthropic", func(url string, sink *recordingEventSink, m ModelInfo) Provider {
			return NewAnthropicProvider("anthropic", url, "key", []ModelInfo{m}, WithAnthropicSessionEventSink(sink))
		}, anthropicReply, false},
		{"openai", func(url string, sink *recordingEventSink, m ModelInfo) Provider {
			return NewOpenAIProvider("openai", url, "key", []ModelInfo{m}, WithOpenAISessionEventSink(sink))
		}, openAIReply, false},
		{"openai stream", func(url string, sink *recordingEventSink, m ModelInfo) Provider {
			return NewOpenAIProvider("openai", url, "key", []ModelInfo{m}, WithOpenAISessionEventSink(sink))
		}, "", true},
	}
	models := []struct {
		name  string
		model ModelInfo
		want  Limits
	}{
		{"window and max output", ModelInfo{ID: "m", ContextWindow: 131072, MaxTokens: 16384}, Limits{131072, 108135, 102728}},
		{"max output of 0", ModelInfo{ID: "m", ContextWindow: 100000}, Limits{100000, 90000, 85500}},
		{"no window", ModelInfo{ID: "m", MaxTokens: 16384}, Limits{}},
	}
	for _, tr := range transports {
		for _, m := range models {
			t.Run(tr.name+"/"+m.name, func(t *testing.T) {
				sink := &recordingEventSink{}
				call(t, tr.build(replyServer(t, tr.reply, tr.stream).URL, sink, m.model), tr.stream)
				assertLimits(t, sink, m.want)
			})
		}
	}
}

func TestLLMResponseOfAFallbackCarriesTheFallbacksLimits(t *testing.T) {
	sink := &recordingEventSink{}
	primary := &fakeProvider{id: "primary", model: "m", failNext: true, window: 262144}
	fallback := NewAnthropicProvider("anthropic", replyServer(t, anthropicReply, false).URL, "key",
		[]ModelInfo{{ID: "claude-x", ContextWindow: 131072, MaxTokens: 16384}}, WithAnthropicSessionEventSink(sink))
	hg := NewHealthGatedProvider(context.Background(), []ProviderEntry{
		{Prov: primary, Model: "m"},
		{Prov: fallback, Model: "claude-x"},
	}, nil, HealthGateConfig{}, nil, nil)

	call(t, hg, false)

	assertLimits(t, sink, Limits{131072, 108135, 102728})
}
