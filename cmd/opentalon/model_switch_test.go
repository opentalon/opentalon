package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/config"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state/store/events"
)

func modelSwitches(t *testing.T, r *eventRecorder, sessionID string) []events.ModelSwitchPayload {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []events.ModelSwitchPayload
	for _, e := range r.evs {
		if e.EventType != events.TypeModelSwitch {
			continue
		}
		if e.SessionID != sessionID {
			t.Errorf("model_switch session = %q, want %q", e.SessionID, sessionID)
		}
		var p events.ModelSwitchPayload
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		p.Header = events.Header{}
		out = append(out, p)
	}
	return out
}

// Both endpoints serve the same model name, as a self-hosted primary and a
// public fallback do; the event tells them apart by provider.
func TestHealthGateFallbackEmitsModelSwitch(t *testing.T) {
	failed := events.ModelSwitchPayload{From: "dedicated/gpt-oss-120b", To: "shared/gpt-oss-120b", Reason: "primary_failed"}
	unhealthy := events.ModelSwitchPayload{From: "dedicated/gpt-oss-120b", To: "shared/gpt-oss-120b", Reason: "primary_unhealthy"}
	override := events.ModelSwitchPayload{From: "dedicated/gpt-oss-20b", To: "shared/gpt-oss-20b", Reason: "primary_failed"}
	cases := []struct {
		name          string
		model         string
		primaryStatus int
		requests      int
		want          []events.ModelSwitchPayload
	}{
		{"the primary serves", "", http.StatusOK, 2, nil},
		{"the primary fails during the request", "", http.StatusInternalServerError, 1, []events.ModelSwitchPayload{failed}},
		{"the primary is already marked unhealthy", "", http.StatusInternalServerError, 2, []events.ModelSwitchPayload{failed, unhealthy}},
		{"the request names another model both serve", "gpt-oss-20b", http.StatusInternalServerError, 1, []events.ModelSwitchPayload{override}},
	}
	calls := []struct {
		name   string
		answer string
		send   func(ctx context.Context, p provider.Provider, model string) error
	}{
		{"complete", defaultTextBody, func(ctx context.Context, p provider.Provider, model string) error {
			_, err := p.Complete(ctx, &provider.CompletionRequest{Model: model, Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
			return err
		}},
		{"stream", "data: [DONE]\n\n", func(ctx context.Context, p provider.Provider, model string) error {
			s, err := p.Stream(ctx, &provider.CompletionRequest{Model: model, Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
			if err != nil {
				return err
			}
			return s.Close()
		}},
	}
	for _, call := range calls {
		for _, tc := range cases {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				captureLogs(t)
				primaryAnswer := fakeAnswer{http.StatusOK, call.answer}
				if tc.primaryStatus != http.StatusOK {
					primaryAnswer = fakeAnswer{tc.primaryStatus, `{"error":{"message":"endpoint down"}}`}
				}
				primary := newFakeLLMServer(t, primaryAnswer)
				fallback := newFakeLLMServer(t, fakeAnswer{http.StatusOK, call.answer})
				cfg, err := config.Parse([]byte(`
models:
  providers:
    dedicated:
      api: openai-completions
      base_url: ` + primary.URL + `
      retry:
        max_attempts: 1
      models:
        - id: gpt-oss-120b
          features: [tools]
        - id: gpt-oss-20b
          features: [tools]
    shared:
      api: openai-completions
      base_url: ` + fallback.URL + `
      retry:
        max_attempts: 1
      models:
        - id: gpt-oss-120b
          features: [tools]
        - id: gpt-oss-20b
          features: [tools]
routing:
  primary: dedicated/gpt-oss-120b
  fallbacks: [shared/gpt-oss-120b]
`))
				if err != nil {
					t.Fatal(err)
				}
				sink := &eventRecorder{}
				prov, _, err := buildProvider(cfg, nil, nil, sink)
				if err != nil {
					t.Fatal(err)
				}
				ctx := actor.WithSessionID(context.Background(), "s1")
				for i := 0; i < tc.requests; i++ {
					if err := call.send(ctx, prov, tc.model); err != nil {
						t.Fatalf("request %d: %v", i+1, err)
					}
				}
				if got := modelSwitches(t, sink, "s1"); !slices.Equal(got, tc.want) {
					t.Errorf("model_switch events = %+v, want %+v", got, tc.want)
				}
			})
		}
	}
}
