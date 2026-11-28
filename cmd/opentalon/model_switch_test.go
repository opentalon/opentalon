package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opentalon/opentalon/internal/actor"
	"github.com/opentalon/opentalon/internal/config"
	"github.com/opentalon/opentalon/internal/provider"
	"github.com/opentalon/opentalon/internal/state/store/events"
)

type endpointServer struct {
	*httptest.Server
	mu     sync.Mutex
	status int
}

func newEndpointServer(t *testing.T, status int) *endpointServer {
	t.Helper()
	s := &endpointServer{status: status}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		s.mu.Lock()
		status := s.status
		s.mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"message":"endpoint down"}}`)
			return
		}
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","model":"gpt-oss-120b","choices":[{"message":{"role":"assistant","content":"ok"},`+
			`"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	t.Cleanup(s.Close)
	return s
}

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
		name string
		send func(ctx context.Context, p provider.Provider, model string) error
	}{
		{"complete", func(ctx context.Context, p provider.Provider, model string) error {
			_, err := p.Complete(ctx, &provider.CompletionRequest{Model: model, Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}}})
			return err
		}},
		{"stream", func(ctx context.Context, p provider.Provider, model string) error {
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
				primary := newEndpointServer(t, tc.primaryStatus)
				fallback := newEndpointServer(t, http.StatusOK)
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
        - id: gpt-oss-20b
    shared:
      api: openai-completions
      base_url: ` + fallback.URL + `
      retry:
        max_attempts: 1
      models:
        - id: gpt-oss-120b
        - id: gpt-oss-20b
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
