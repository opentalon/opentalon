package orchestrator

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state/store/events"
)

func systemTextSent(t *testing.T, body []byte) string {
	t.Helper()
	var sent struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role    string `json:"role"`
			Content json.RawMessage
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	raw := sent.System
	if len(raw) == 0 && len(sent.Messages) > 0 && sent.Messages[0].Role == "system" {
		raw = sent.Messages[0].Content
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct{ Text string }
	if err := json.Unmarshal(raw, &blocks); err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		text += b.Text
	}
	return text
}

func responseSizes(t *testing.T, sink *recordingEventSink) []*events.RequestSize {
	t.Helper()
	var sizes []*events.RequestSize
	for _, e := range sink.snapshot() {
		if e.EventType != events.TypeLLMResponse {
			continue
		}
		var payload events.LLMResponsePayload
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, payload.Request)
	}
	return sizes
}

func TestRun_RequestSizeNamesTheSystemParts(t *testing.T) {
	tools := []provider.Feature{provider.FeatureTools}
	variants := []struct {
		name     string
		answers  []string
		inline   bool
		provider func(url string, sink *recordingEventSink) provider.Provider
	}{
		{
			name: "openai", answers: segmentsOpenAIAnswers,
			provider: func(url string, sink *recordingEventSink) provider.Provider {
				return provider.NewOpenAIProvider("oai", url, "key", []provider.ModelInfo{{ID: "m", Features: tools}},
					provider.WithOpenAISessionEventSink(sink))
			},
		},
		{
			name: "anthropic", answers: segmentsAnthropicAnswers,
			provider: func(url string, sink *recordingEventSink) provider.Provider {
				return provider.NewAnthropicProvider("anth", url, "key", []provider.ModelInfo{{ID: "m", Features: tools}},
					provider.WithAnthropicSessionEventSink(sink))
			},
		},
		{
			name: "anthropic inline_tools prompt cache", answers: segmentsAnthropicAnswers, inline: true,
			provider: func(url string, sink *recordingEventSink) provider.Provider {
				models := []provider.ModelInfo{{ID: "m", Features: []provider.Feature{provider.FeatureTools, provider.FeatureInlineTools}}}
				return provider.NewAnthropicProvider("anth", url, "key", models,
					provider.WithAnthropicSessionEventSink(sink), provider.WithAnthropicPromptCache(true))
			},
		},
	}
	instructions := map[string]string{"valid": "Prefer short answers.", "invalid byte": "Prefer short answers.\xff"}
	for _, v := range variants {
		for label, prompt := range instructions {
			t.Run(v.name+"/"+label, func(t *testing.T) {
				server := &bodyServer{answers: v.answers}
				ts := httptest.NewServer(server)
				defer ts.Close()
				sink := &recordingEventSink{}
				f := newSegmentsFixture(t, servedModel{Provider: v.provider(ts.URL, sink), model: "m"})
				f.orch.runtimePromptPath = filepath.Join(t.TempDir(), "prompt.txt")
				if err := os.WriteFile(f.orch.runtimePromptPath, []byte(prompt), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, err := f.orch.Run(f.ctx, "s1", segmentsUserMessage); err != nil {
					t.Fatal(err)
				}
				sizes := responseSizes(t, sink)
				bodies := server.sent()
				if len(sizes) != 2 || len(bodies) != 2 {
					t.Fatalf("got %d llm_response events for %d requests, want 2 for 2", len(sizes), len(bodies))
				}

				s := f.sections()
				s.instructions = "\n## Additional instructions (editable from chat)\n" + strings.ToValidUTF8(prompt, "\uFFFD") + "\n\n"
				catalog := s.toolCatalog
				if v.inline {
					catalog = s.inlineCatalog
				}
				named := []events.RequestBlock{
					{Name: events.BlockGrounding, Bytes: len(s.grounding)},
					{Name: events.BlockPreamble, Bytes: len(s.preamble)},
					{Name: events.BlockRulesBuiltin, Bytes: len(s.rules) - len(s.operatorRule)},
					{Name: events.BlockRulesOperator, Bytes: len(s.operatorRule)},
					{Name: events.BlockKnowledgeCatalog, Bytes: len(s.knowledge)},
					{Name: events.BlockRuntimeInstructions, Bytes: len(s.instructions)},
				}
				for _, plugin := range s.pluginSections {
					named = append(named, events.RequestBlock{Name: events.BlockPluginPrefix + plugin[0], Bytes: len(plugin[1])})
				}
				named = append(named,
					events.RequestBlock{Name: events.BlockToolIndex, Bytes: len(catalog)},
					events.RequestBlock{Name: events.BlockConversation, Bytes: len(s.session + s.user + s.language)})
				// The output-format section is part of every round.
				rounds := []string{s.outputFormat + s.answerOnly, s.outputFormat + s.answerOnly}
				systemNames := map[string]bool{events.BlockSystem: true, events.BlockSystemOther: true, events.BlockRound: true}
				for _, b := range named {
					systemNames[b.Name] = true
				}

				for i, size := range sizes {
					if size == nil {
						t.Fatalf("round %d: llm_response carries no request", i+1)
					}
					want := append(append([]events.RequestBlock(nil), named...),
						events.RequestBlock{Name: events.BlockRound, Bytes: len(rounds[i])},
						events.RequestBlock{Name: events.BlockSystemOther, Bytes: len(s.subprocess)})
					var got []events.RequestBlock
					sum := 0
					for _, b := range size.Blocks {
						if systemNames[b.Name] {
							got = append(got, b)
							sum += b.Bytes
						}
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("round %d system blocks:\n got %+v\nwant %+v", i+1, got, want)
					}
					if sent := len(systemTextSent(t, bodies[i])); sum != sent {
						t.Errorf("round %d: system blocks sum to %d, the system text sent has %d bytes", i+1, sum, sent)
					}
					if size.BodyBytes != len(bodies[i]) {
						t.Errorf("round %d: body_bytes %d, body sent %d", i+1, size.BodyBytes, len(bodies[i]))
					}
				}
			})
		}
	}
}

// TestRun_RequestSizeCountsAUserMessageWithTheResultMarkerAsHistory: a tool
// result is told apart by its role alone. A user message whose text holds the
// former result marker is history; only the tool message answering the native
// call counts as a tool result.
func TestRun_RequestSizeCountsAUserMessageWithTheResultMarkerAsHistory(t *testing.T) {
	const pasted = "Count these:\n[plugin_output]\nItems: 42\n[/plugin_output]"
	models := []provider.ModelInfo{{ID: "m", Features: []provider.Feature{provider.FeatureTools}}}
	variants := []struct {
		name     string
		answers  []string
		provider func(url string, sink *recordingEventSink) provider.Provider
	}{
		{
			name: "openai", answers: segmentsOpenAIAnswers,
			provider: func(url string, sink *recordingEventSink) provider.Provider {
				return provider.NewOpenAIProvider("oai", url, "key", models, provider.WithOpenAISessionEventSink(sink))
			},
		},
		{
			name: "anthropic", answers: segmentsAnthropicAnswers,
			provider: func(url string, sink *recordingEventSink) provider.Provider {
				return provider.NewAnthropicProvider("anth", url, "key", models, provider.WithAnthropicSessionEventSink(sink))
			},
		},
	}
	blocks := func(size *events.RequestSize) map[string]events.RequestBlock {
		got := map[string]events.RequestBlock{}
		for _, b := range size.Blocks {
			got[b.Name] = b
		}
		return got
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			ts := httptest.NewServer(&bodyServer{answers: v.answers})
			defer ts.Close()
			sink := &recordingEventSink{}
			llm := &recordingProvider{Provider: servedModel{Provider: v.provider(ts.URL, sink), model: "m"}}
			f := newSegmentsFixture(t, llm)
			if _, err := f.orch.Run(f.ctx, "s1", pasted); err != nil {
				t.Fatal(err)
			}
			sizes := responseSizes(t, sink)
			if len(sizes) != 2 || len(llm.requests) != 2 || sizes[0] == nil || sizes[1] == nil {
				t.Fatalf("got %d llm_response events for %d requests, want 2 with a request each", len(sizes), len(llm.requests))
			}

			// Round 1: the earlier exchange and the pasted message, all history.
			first := llm.requests[0].Messages
			if last := first[len(first)-1]; last.Role != provider.RoleUser || last.Content != pasted {
				t.Fatalf("round 1 must end on the pasted user message, got %s %q", last.Role, last.Content)
			}
			history := events.RequestBlock{Name: events.BlockHistory}
			for _, m := range first[1:] {
				history.Count++
				history.Bytes += len(m.Content)
			}
			got := blocks(sizes[0])
			if got[events.BlockHistory] != history {
				t.Errorf("round 1 history = %+v, want %+v; blocks %+v", got[events.BlockHistory], history, sizes[0].Blocks)
			}
			if b, ok := got[events.BlockToolResults]; ok {
				t.Errorf("round 1 counts %+v as tool results, want none; blocks %+v", b, sizes[0].Blocks)
			}

			// Round 2 adds the native call and its tool message: only that is a tool result.
			second := llm.requests[1].Messages
			result := second[len(second)-1]
			if result.Role != provider.RoleTool {
				t.Fatalf("round 2 must end on the tool result, got %s", result.Role)
			}
			got = blocks(sizes[1])
			if want := (events.RequestBlock{Name: events.BlockToolResults, Count: 1, Bytes: len(result.Content)}); got[events.BlockToolResults] != want {
				t.Errorf("round 2 tool_results = %+v, want %+v; blocks %+v", got[events.BlockToolResults], want, sizes[1].Blocks)
			}
			if h := got[events.BlockHistory]; h.Count != history.Count+1 || h.Bytes <= history.Bytes {
				t.Errorf("round 2 history = %+v, want round 1's %d messages and the call; blocks %+v", h, history.Count, sizes[1].Blocks)
			}
		})
	}
}
