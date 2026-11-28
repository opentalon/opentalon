package provider

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opentalon/opentalon/internal/state/store/events/emit"
)

// ProviderEntry pairs a Provider with the model id used to address it. The
// health-gated wrapper overrides CompletionRequest.Model with this id before
// delegating, so each endpoint may serve the same logical model under its own
// id and record usage against its own configured cost (e.g. a self-hosted
// endpoint at cost 0 vs. a metered public endpoint).
type ProviderEntry struct {
	Prov  Provider
	Model string
}

// HealthProbe reports whether the preferred endpoint is reachable: nil means
// healthy, a non-nil error means unhealthy. It is a function so tests can fake
// it without real network I/O.
type HealthProbe func(context.Context) error

// HealthGateConfig tunes the health-gated fallback. Zero values fall back to
// the defaults below.
type HealthGateConfig struct {
	Interval     time.Duration // how often to probe the preferred endpoint
	Timeout      time.Duration // per-probe timeout
	RecoverAfter int           // consecutive healthy probes required to switch back to the preferred endpoint
}

const (
	defaultHealthInterval     = 10 * time.Second
	defaultHealthTimeout      = 3 * time.Second
	defaultHealthRecoverAfter = 3
)

// healthGatedProvider routes completions to a preferred provider while its
// endpoint is healthy, otherwise to ordered fallbacks. It applies hysteresis:
// it trips to the fallbacks immediately on a failed health probe or a live
// request error, but only switches back after RecoverAfter consecutive healthy
// probes. This prevents flapping when the preferred endpoint is intermittently
// available — e.g. a self-hosted GPU node that is warming up, being cycled on a
// schedule, or briefly unreachable.
type healthGatedProvider struct {
	entries []ProviderEntry // [0] preferred, [1:] fallbacks in priority order
	health  *endpointHealth
	sink    emit.Sink
	log     *slog.Logger
}

// NewHealthGatedProvider wraps entries[0] (preferred) with entries[1:] as
// ordered fallbacks. When probe is non-nil it starts a background goroutine
// that probes the preferred endpoint every cfg.Interval; the goroutine stops
// when ctx is done. A request a fallback serves emits a model_switch event
// into sink. It returns the Provider interface so the wrapper is a drop-in
// replacement for a bare provider.
func NewHealthGatedProvider(ctx context.Context, entries []ProviderEntry, probe HealthProbe, cfg HealthGateConfig, sink emit.Sink, log *slog.Logger) Provider {
	if log == nil {
		log = slog.Default()
	}
	h := newEndpointHealth("preferred llm endpoint", probe, cfg, log)
	hg := &healthGatedProvider{entries: entries, health: h, sink: sink, log: log}
	if probe != nil {
		go h.run(ctx)
	}
	return hg
}

func (h *healthGatedProvider) ID() string { return h.entries[0].Prov.ID() }

func (h *healthGatedProvider) SupportsFeature(f Feature) bool {
	return h.entries[0].Prov.SupportsFeature(f)
}

// Models returns the union of every backing provider's models so cost and
// usage lookups resolve each endpoint's own model id (and its own cost).
func (h *healthGatedProvider) Models() []ModelInfo {
	out := make([]ModelInfo, 0, len(h.entries))
	for _, e := range h.entries {
		out = append(out, e.Prov.Models()...)
	}
	return out
}

// modelFor picks the model id to send to entry e. The default model (empty, or
// the preferred entry's id) maps to each entry's own configured id, as before.
// An explicitly requested other model (a _subprocess `model`, repair.model, a
// profile override) is kept on an entry that serves it, so it does not
// silently run on the entry's default; an entry that does not serve it falls
// back to its own id, with a warning naming both.
func (h *healthGatedProvider) modelFor(e ProviderEntry, requested string) string {
	if m, ok := h.servedModel(e, requested); ok {
		return m
	}
	h.log.Warn("requested model not served by this endpoint; using its configured model",
		"provider", e.Prov.ID(), "requested", requested, "model", e.Model)
	return e.Model
}

// servedModel is modelFor without the warning; ok is false when e does not
// serve requested and falls back to its own id.
func (h *healthGatedProvider) servedModel(e ProviderEntry, requested string) (string, bool) {
	if requested == "" || requested == h.entries[0].Model || requested == e.Model {
		return e.Model, true
	}
	for _, m := range e.Prov.Models() {
		if m.ID == requested {
			return requested, true
		}
	}
	return e.Model, false
}

// PrimaryModels returns the models of the provider requests go to first: the
// preferred endpoint of a health-gated provider (Models there is the union of
// every endpoint, fallbacks included), otherwise p's own models.
func PrimaryModels(p Provider) []ModelInfo {
	if sp, ok := p.(*selectingProvider); ok {
		p = sp.def
	}
	if hg, ok := p.(*healthGatedProvider); ok {
		return hg.entries[0].Prov.Models()
	}
	return p.Models()
}

// order returns the indices of entries to try, in priority order: preferred
// first when healthy; otherwise fallbacks first with the preferred endpoint
// kept as a last resort (in case it recovered between probes).
func (h *healthGatedProvider) order() []int {
	n := len(h.entries)
	idx := make([]int, 0, n)
	if h.health.isHealthy() {
		for i := 0; i < n; i++ {
			idx = append(idx, i)
		}
		return idx
	}
	for i := 1; i < n; i++ {
		idx = append(idx, i)
	}
	idx = append(idx, 0)
	return idx
}

func (h *healthGatedProvider) Complete(ctx context.Context, req *CompletionRequest) (*CompletionResponse, error) {
	var lastErr error
	primaryFailed := false
	for _, idx := range h.order() {
		e := h.entries[idx]
		cp := *req
		cp.Model = h.modelFor(e, req.Model)
		resp, err := e.Prov.Complete(ctx, &cp)
		if err == nil {
			h.emitSwitch(ctx, req.Model, idx, primaryFailed)
			return resp, nil
		}
		// Our prompt is too long: every remaining endpoint runs the same model
		// behind the same window and will say the same thing. Stop here and
		// hand the caller the reason it can actually act on.
		if IsContextOverflow(err) {
			h.log.Warn("llm request rejected as too long; not probing further endpoints",
				"provider", e.Prov.ID(), "model", e.Model, "error", err)
			return nil, err
		}
		lastErr = err
		if idx == 0 {
			primaryFailed = true
			h.tripPreferred()
		}
		if len(h.entries) > 1 {
			h.log.Warn("llm provider failed; trying next endpoint",
				"provider", e.Prov.ID(), "model", e.Model, "error", err)
		}
	}
	return nil, lastErr
}

func (h *healthGatedProvider) Stream(ctx context.Context, req *CompletionRequest) (ResponseStream, error) {
	var lastErr error
	primaryFailed := false
	for _, idx := range h.order() {
		e := h.entries[idx]
		cp := *req
		cp.Model = h.modelFor(e, req.Model)
		cp.Stream = true
		stream, err := e.Prov.Stream(ctx, &cp)
		if err == nil {
			h.emitSwitch(ctx, req.Model, idx, primaryFailed)
			return stream, nil
		}
		// Same reasoning as Complete: an oversized prompt is ours, not the
		// endpoint's, and the next endpoint refuses it identically.
		if IsContextOverflow(err) {
			h.log.Warn("llm stream request rejected as too long; not probing further endpoints",
				"provider", e.Prov.ID(), "model", e.Model, "error", err)
			return nil, err
		}
		lastErr = err
		if idx == 0 {
			primaryFailed = true
			h.tripPreferred()
		}
		if len(h.entries) > 1 {
			h.log.Warn("llm provider stream failed; trying next endpoint",
				"provider", e.Prov.ID(), "model", e.Model, "error", err)
		}
	}
	return nil, lastErr
}

func (h *healthGatedProvider) emitSwitch(ctx context.Context, requested string, served int, primaryFailed bool) {
	if served == 0 {
		return
	}
	reason := "primary_unhealthy"
	if primaryFailed {
		reason = "primary_failed"
	}
	emit.EmitModelSwitch(ctx, h.sink, emit.ModelSwitchArgs{
		From:   h.endpointName(h.entries[0], requested),
		To:     h.endpointName(h.entries[served], requested),
		Reason: reason,
	})
}

func (h *healthGatedProvider) endpointName(e ProviderEntry, requested string) string {
	m, _ := h.servedModel(e, requested)
	return e.Prov.ID() + "/" + m
}

func (h *healthGatedProvider) tripPreferred() {
	if h.health.trip() {
		h.log.Warn("preferred llm endpoint tripped to unhealthy after a live failure")
	}
}

// endpointHealth tracks the reachability of one endpoint with hysteresis on
// recovery. name starts its log messages.
type endpointHealth struct {
	name         string
	healthy      atomic.Bool
	probe        HealthProbe
	interval     time.Duration
	timeout      time.Duration
	recoverAfter int

	mu            sync.Mutex
	consecutiveOK int

	log *slog.Logger
}

func newEndpointHealth(name string, probe HealthProbe, cfg HealthGateConfig, log *slog.Logger) *endpointHealth {
	interval := cfg.Interval
	if interval <= 0 {
		interval = defaultHealthInterval
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultHealthTimeout
	}
	recoverAfter := cfg.RecoverAfter
	if recoverAfter <= 0 {
		recoverAfter = defaultHealthRecoverAfter
	}
	h := &endpointHealth{
		name:         name,
		probe:        probe,
		interval:     interval,
		timeout:      timeout,
		recoverAfter: recoverAfter,
		log:          log,
	}
	// Optimistic start: prefer the preferred endpoint from the first request.
	// A failed probe or live error trips it; recovery then needs RecoverAfter
	// consecutive healthy probes.
	h.healthy.Store(true)
	h.consecutiveOK = recoverAfter
	return h
}

func (h *endpointHealth) isHealthy() bool { return h.healthy.Load() }

// trip marks the endpoint unhealthy immediately, called on a live request
// failure against it, and reports whether it was healthy until then.
// Recovery then requires recoverAfter consecutive healthy probes.
func (h *endpointHealth) trip() bool {
	h.mu.Lock()
	h.consecutiveOK = 0
	h.mu.Unlock()
	return h.healthy.Swap(false)
}

func (h *endpointHealth) run(ctx context.Context) {
	t := time.NewTicker(h.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.probeOnce(ctx)
		}
	}
}

func (h *endpointHealth) probeOnce(ctx context.Context) {
	pctx := ctx
	if h.timeout > 0 {
		var cancel context.CancelFunc
		pctx, cancel = context.WithTimeout(ctx, h.timeout)
		defer cancel()
	}
	err := h.probe(pctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		h.consecutiveOK = 0
		if h.healthy.Swap(false) {
			h.log.Warn(h.name+" probe failed; falling back", "error", err)
		}
		return
	}
	h.consecutiveOK++
	if !h.healthy.Load() && h.consecutiveOK >= h.recoverAfter {
		h.healthy.Store(true)
		h.log.Info(h.name+" healthy again; switching back", "consecutive_ok", h.consecutiveOK)
	}
}

// ProbeAuth selects the header scheme NewHTTPHealthProbeWithHeaders uses to send apiKey.
type ProbeAuth int

const (
	// ProbeAuthBearer sends "Authorization: Bearer <apiKey>". Correct for
	// OpenAI-compatible endpoints.
	ProbeAuthBearer ProbeAuth = iota
	// ProbeAuthAnthropicNative sends "x-api-key: <apiKey>" plus
	// "anthropic-version". Anthropic's native API requires this on every
	// path, including /v1/models — its OpenAI-compat layer accepts Bearer
	// on /v1/chat/completions but not on /v1/models, so probes against
	// api.anthropic.com must use this scheme regardless of which wire
	// format the provider is configured to use for completions.
	ProbeAuthAnthropicNative
)

func NewProviderProbe(cfg ProviderConfig, path string) (HealthProbe, string) {
	base, modelsPath, auth := cfg.BaseURL, "/models", ProbeAuthBearer
	if cfg.API == APIAnthropic {
		if base == "" {
			base = anthropicDefaultBaseURL
		}
		modelsPath, auth = "/v1/models", ProbeAuthAnthropicNative
	} else if base == "" {
		base = openAIDefaultBaseURL
	}
	if isAnthropicNativeHost(base) {
		// api.anthropic.com's OpenAI-compat layer accepts Bearer on
		// /chat/completions but not on /models. See issue #324.
		auth = ProbeAuthAnthropicNative
	}
	if path == "" {
		path = modelsPath
	}
	probeURL := strings.TrimRight(base, "/") + path
	return NewHTTPHealthProbeWithHeaders(probeURL, cfg.APIKey, auth, cfg.Headers, nil), probeURL
}

// isAnthropicNativeHost reports whether baseURL points at Anthropic's API
// (native or OpenAI-compat surface), where /v1/models only accepts
// x-api-key, never Bearer.
func isAnthropicNativeHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	return u.Hostname() == "api.anthropic.com"
}

// NewHTTPHealthProbeWithHeaders returns a HealthProbe that GETs probeURL with
// apiKey sent per auth, and treats any 2xx response as healthy. probeURL is
// typically the provider base_url joined with "/models" (liveness + auth
// check) or "/health" (liveness only). It also sends the provider's
// configured extra headers, after the auth headers, so the probe passes the
// same gateway as the provider's own requests. Entries with an empty value
// are not sent.
func NewHTTPHealthProbeWithHeaders(probeURL, apiKey string, auth ProbeAuth, headers map[string]string, client *http.Client) HealthProbe {
	extra := copyExtraHeaders(headers)
	if client == nil {
		client = &http.Client{Timeout: defaultHealthTimeout}
	}
	client = guardClient(client, extra)
	secrets := redactionSecrets(extra)
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
		if err != nil {
			return err
		}
		if apiKey != "" {
			switch auth {
			case ProbeAuthAnthropicNative:
				req.Header.Set("x-api-key", apiKey)
				req.Header.Set("anthropic-version", anthropicAPIVersion)
			default:
				req.Header.Set("Authorization", "Bearer "+apiKey)
			}
		}
		applyExtraHeaders(req, extra)
		resp, err := client.Do(req)
		if err != nil {
			return cleanClientError(err, secrets)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("health probe %s returned status %d", probeURL, resp.StatusCode)
		}
		return nil
	}
}
