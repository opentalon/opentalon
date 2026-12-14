package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Models          ModelsConfig             `yaml:"models"`
	Routing         RoutingConfig            `yaml:"routing"`
	State           StateConfig              `yaml:"state"`
	Log             LogConfig                `yaml:"log"`
	Metrics         MetricsConfig            `yaml:"metrics,omitempty"`
	Orchestrator    OrchestratorConfig       `yaml:"orchestrator"`
	Plugins         map[string]PluginConfig  `yaml:"plugins"`
	Channels        map[string]ChannelConfig `yaml:"channels"`
	Scheduler       SchedulerConfig          `yaml:"scheduler"`
	RequestPackages RequestPackagesConfig    `yaml:"request_packages"`
	Lua             *LuaConfig               `yaml:"lua,omitempty"`
	Profiles        ProfilesConfig           `yaml:"profiles,omitempty"`
	Bootstrap       BootstrapConfig          `yaml:"bootstrap,omitempty"`
	Redis           RedisConfig              `yaml:"redis,omitempty"`
	Cluster         ClusterConfig            `yaml:"cluster,omitempty"`
	PluginExec      PluginExecConfig         `yaml:"plugin_exec,omitempty"`
	Health          HealthConfig             `yaml:"health,omitempty"`
	EventWebhook    *EventWebhookConfig      `yaml:"event_webhook,omitempty"`
}

// EventWebhookConfig forwards persisted session-event types to an
// out-of-process consumer over HTTP. Absent (nil) disables it. This is the
// generic push counterpart to the api-plugin's since_seq pull: a consumer
// that wants low-latency notifications (e.g. a UI activity indicator that
// must survive a page reload) subscribes to the event types it cares about
// instead of polling.
//
// Delivery is best-effort and at-least-once; events carry the producer-
// generated event id (stable across this push and the pull endpoint) so a
// consumer dedups on it, and a dropped push never corrupts consumer state
// because the pull endpoint stays the source of truth. Header values
// support ${ENV_VAR} expansion so the shared secret is an env reference,
// not a literal in the config file. EventTypes is validated against the
// known event types at startup, so a typo fails the boot instead of
// silently forwarding nothing.
type EventWebhookConfig struct {
	URL        string            `yaml:"url"`
	EventTypes []string          `yaml:"event_types"`
	Headers    map[string]string `yaml:"headers,omitempty"`
	TimeoutMS  int               `yaml:"timeout_ms,omitempty"`
	BufferSize int               `yaml:"buffer_size,omitempty"`
	MaxRetries int               `yaml:"max_retries,omitempty"`
}

// MetricsConfig enables a Prometheus /metrics HTTP endpoint.
type MetricsConfig struct {
	Enabled bool   `yaml:"enabled"`
	Addr    string `yaml:"addr"` // e.g. ":2112"; defaults to ":2112" when enabled
}

// HealthConfig configures the gRPC health probe server.
type HealthConfig struct {
	Addr string `yaml:"addr"` // e.g. ":8086"; defaults to ":8086"
}

// RedisConfig holds the connection details for the shared Redis instance used by
// cluster deduplication and the plugin exec dispatcher. Having one block avoids
// operators who want only one subsystem having to fill in a section named after
// the other.
//
// Standalone mode: set redis_url only.
// Sentinel mode:   set master_name + sentinels (redis_url is ignored).
type RedisConfig struct {
	RedisURL         string   `yaml:"redis_url"`         // standalone: redis://[:pass@]host:port/db
	MasterName       string   `yaml:"master_name"`       // sentinel: name of the master
	Sentinels        []string `yaml:"sentinels"`         // sentinel: list of host:port addresses
	Password         string   `yaml:"password"`          // Redis master password (sentinel mode; standalone uses URL)
	SentinelPassword string   `yaml:"sentinel_password"` // optional: Sentinel ACL password
}

// PluginExecConfig enables trusted plugins to execute ToolRegistry actions via a Redis stream.
// Requires redis.redis_url (or sentinel config) to be set.
// See docs/workflows.md for details.
type PluginExecConfig struct {
	Enabled       bool   `yaml:"enabled"`
	ActionTimeout string `yaml:"action_timeout,omitempty"` // e.g. "30s"; max time per RunAction call (default 60s)
}

// ClusterConfig enables Redis-backed message deduplication for multi-pod deployments.
// When enabled: every inbound message acquires a Redis lock before processing, so only
// one pod handles each unique message even when multiple pods receive it simultaneously.
// Requires redis.redis_url (or sentinel config) to be set.
type ClusterConfig struct {
	Enabled  bool   `yaml:"enabled"`
	DedupTTL string `yaml:"dedup_ttl"` // Go duration for dedup lock TTL; default "5m"
}

// BootstrapConfig configures a remote HTTP endpoint that is called once at startup
// to fetch additional channels, plugins, and group_plugins. Remote entries are merged
// into the static config (static wins on key conflicts).
type BootstrapConfig struct {
	URL         string `yaml:"url"`          // required to enable bootstrap
	Token       string `yaml:"token"`        // bearer token; supports ${ENV_VAR}
	TokenHeader string `yaml:"token_header"` // default "Authorization"
	TokenPrefix string `yaml:"token_prefix"` // default "Bearer "
	Timeout     string `yaml:"timeout"`      // Go duration; default "30s"
	Retries     int    `yaml:"retries"`      // retries on transient error; default 3
	Required    bool   `yaml:"required"`     // if true, fail startup when fetch fails
}

// ProfilesConfig enables profile-based multi-tenancy.
// When who_am_i.url is set, every inbound message must carry a profile token in
// InboundMessage.Metadata["profile_token"]. The token is verified against the WhoAmI
// server; on failure the request is blocked.
type ProfilesConfig struct {
	WhoAmI WhoAmIConfig           `yaml:"who_am_i"`
	Groups map[string]GroupConfig `yaml:"groups,omitempty"` // optional static baseline seeded to DB on startup
}

// WhoAmIConfig configures the external identity-verification server.
type WhoAmIConfig struct {
	URL               string            `yaml:"url"`                     // required to enable profile verification
	Method            string            `yaml:"method"`                  // GET or POST; default POST
	TokenHeader       string            `yaml:"token_header"`            // header sent to server; default "Authorization"
	TokenPrefix       string            `yaml:"token_prefix"`            // value prefix; default "Bearer "
	Timeout           string            `yaml:"timeout"`                 // Go duration; default "5s"
	CacheTTL          string            `yaml:"cache_ttl"`               // Go duration; default "60s"
	EntityIDField     string            `yaml:"entity_id_field"`         // JSON field in response; default "entity_id"
	GroupField        string            `yaml:"group_field"`             // JSON field in response; default "group"
	PluginsField      string            `yaml:"plugins_field"`           // optional JSON field for plugin list; default "plugins"
	ModelField        string            `yaml:"model_field"`             // optional JSON field for model override; default "model"
	ChannelTypeField  string            `yaml:"channel_type_field"`      // optional JSON field for channel type in response; default "channel_type"
	ChannelTypeHeader string            `yaml:"channel_type_header"`     // optional header name to send channel type to WhoAmI server (e.g. "X-Channel-Type")
	LimitField        string            `yaml:"limit_field"`             // optional JSON field for token spend limit; default "limit"
	LimitTimeField    string            `yaml:"limit_time_field"`        // optional JSON field for limit window duration (e.g. "1h"); default "limit_time"
	CredentialsField  string            `yaml:"credentials_field"`       // optional JSON field for per-MCP-server tokens map; default "credentials"
	LanguageField     string            `yaml:"language_field"`          // optional JSON field for the user's language (ISO 639-1 code); default "language"
	NameField         string            `yaml:"name_field"`              // optional JSON field for user display name; default "name"
	TariffsField      string            `yaml:"tariffs_field"`           // optional JSON field for customer prices per model; default "tariffs"
	ExtraHeaders      map[string]string `yaml:"extra_headers,omitempty"` // static headers added to every WhoAmI call; values support ${ENV_VAR}
	// MetadataHeaders maps an inbound message metadata key to an outbound HTTP
	// header name. For each entry, the verifier reads msg.Metadata[key] and
	// sends its value under the configured header on every WhoAmI request.
	// Example: {"channel_id": "X-Channel-ID"} forwards the per-bot identifier a
	// channel adapter writes into msg.Metadata["channel_id"]. Values are part
	// of the verifier cache key, so two different bot identities never share a
	// cached profile even when the bearer token matches.
	MetadataHeaders map[string]string `yaml:"metadata_headers,omitempty"`
}

// GroupConfig is a static baseline of plugin IDs for a group.
// Seeded to group_plugins on startup with source="config"; never overwrites "whoami" or "admin" rows.
type GroupConfig struct {
	Plugins []string `yaml:"plugins"`
}

// LuaConfig configures embedded Lua plugins (content preparers). Use scripts_dir for local .lua files,
// or plugins + default_github/ref to download by name from GitHub (one repo, one subdir per plugin).
type LuaConfig struct {
	ScriptsDir    string           `yaml:"scripts_dir"`    // local dir of .lua files (e.g. scripts/hello-world.lua)
	Plugins       []LuaPluginEntry `yaml:"plugins"`        // plugin names to download (use default repo or per-plugin github/ref)
	DefaultGitHub string           `yaml:"default_github"` // default repo for plugins (e.g. opentalon/lua-plugins)
	DefaultRef    string           `yaml:"default_ref"`    // default ref (e.g. master)
}

// LuaPluginEntry is one Lua plugin: either a name (string) or { name, github?, ref? }.
type LuaPluginEntry struct {
	Name   string `yaml:"name"`
	GitHub string `yaml:"github"`
	Ref    string `yaml:"ref"`
}

// UnmarshalYAML allows Lua plugin to be a string (name only) or a map (name, github, ref).
func (e *LuaPluginEntry) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		e.Name = n.Value
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("lua plugin must be a string (name) or object { name, github?, ref? }")
	}
	type plain LuaPluginEntry
	return n.Decode((*plain)(e))
}

// RequestPackagesConfig configures skill-style request packages (no compiled plugin).
type RequestPackagesConfig struct {
	Path               string          `yaml:"path"`                 // directory containing .yaml files (each file = one plugin set)
	SkillsPath         string          `yaml:"skills_path"`          // directory of OpenClaw-style skills (each subdir: SKILL.md or request.yaml)
	Skills             []SkillEntry    `yaml:"skills"`               // skill names to download (use default repo or per-skill github/ref)
	DefaultSkillGitHub string          `yaml:"default_skill_github"` // default repo for skills (e.g. openclaw/skills)
	DefaultSkillRef    string          `yaml:"default_skill_ref"`    // default ref (e.g. main)
	Inline             []RequestSetInl `yaml:"inline"`               // inline plugin sets
}

// SkillEntry is one skill to download: either a name (string in YAML) or { name, github?, ref? }.
type SkillEntry struct {
	Name   string `yaml:"name"`
	GitHub string `yaml:"github"`
	Ref    string `yaml:"ref"`
}

// UnmarshalYAML allows skill to be a string (name only) or a map (name, github, ref).
func (s *SkillEntry) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		s.Name = n.Value
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("skill must be a string (name) or object { name, github?, ref? }")
	}
	type plain SkillEntry
	return n.Decode((*plain)(s))
}

// MCPServerConfigInl is the inline config shape for one MCP server.
type MCPServerConfigInl struct {
	Server         string            `yaml:"server"`
	URL            string            `yaml:"url"`
	Headers        map[string]string `yaml:"headers,omitempty"`
	ContextHeaders map[string]string `yaml:"context_headers,omitempty"`
}

// RequestSetInl is an inline request package set (plugin name + packages).
// If MCP is set, Packages is ignored — the tools come from the MCP plugin binary.
type RequestSetInl struct {
	Plugin        string              `yaml:"plugin"`
	Description   string              `yaml:"description"`
	Packages      []RequestPackageInl `yaml:"packages"`
	MCP           *MCPServerConfigInl `yaml:"mcp,omitempty"`
	AllowedGroups []string            `yaml:"groups,omitempty"` // restrict to these profile groups
}

// RequestPackageInl is the config shape for one request package.
type RequestPackageInl struct {
	Action      string            `yaml:"action"`
	Description string            `yaml:"description"`
	Method      string            `yaml:"method"`
	URL         string            `yaml:"url"`
	Body        string            `yaml:"body"`
	Headers     map[string]string `yaml:"headers"`
	RequiredEnv []string          `yaml:"required_env"`
	Parameters  []RequestParamInl `yaml:"parameters"`
}

// RequestParamInl describes one parameter.
type RequestParamInl struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Required    bool   `yaml:"required"`
}

// LogConfig holds logging options. Level can be overridden by the LOG_LEVEL env var.
type LogConfig struct {
	Level string `yaml:"level"` // debug, info, warn, error; default info; overridden by LOG_LEVEL env var
}

type PluginConfig struct {
	Enabled     bool                   `yaml:"enabled"`
	Cache       bool                   `yaml:"cache,omitempty"`  // when true, reuse cached binary from plugins.lock (default false = always rebuild)
	Insecure    *bool                  `yaml:"insecure"`         // if true or omitted (default), preparer cannot run invoke; if false (trusted), can invoke
	Plugin      string                 `yaml:"plugin"`           // path to binary or grpc://... (optional if github is set)
	GitHub      string                 `yaml:"github"`           // e.g. "owner/repo" (bundler-style)
	Ref         string                 `yaml:"ref"`              // branch, tag, or commit; resolved and pinned in plugins.lock
	Bundle      []PluginBundleEntry    `yaml:"bundle,omitempty"` // in-process plugins to compile INTO this plugin (e.g. tln plugins into tln-plugin)
	Config      map[string]interface{} `yaml:"config,omitempty"`
	DBAccess    bool                   `yaml:"db_access,omitempty"`    // opt-in: inject state-store credentials into plugin config
	DialTimeout string                 `yaml:"dial_timeout,omitempty"` // e.g. "30s"; overrides the default 5s gRPC init timeout
	ExposeHTTP  bool                   `yaml:"expose_http,omitempty"`  // opt-in: reverse-proxy /{plugin-name}/* through the webhook server
	HTTPPort    int                    `yaml:"http_port,omitempty"`    // per-plugin OPENTALON_HTTP_PORT; lets multiple expose_http plugins bind distinct ports (see opentalon#331)
	GRPCPort    int                    `yaml:"grpc_port,omitempty"`    // opt-in: expose an external PluginService.Execute gateway on this port, forwarding to the plugin unchanged
	Metrics     PluginMetricsConfig    `yaml:"metrics,omitempty"`
}

type PluginMetricsConfig struct {
	Cost   bool   `yaml:"cost,omitempty"`
	Prefix string `yaml:"prefix,omitempty"`
}

// PluginBundleEntry is one in-process plugin compiled INTO a bundling host
// plugin (e.g. a tln plugin into tln-plugin). Same github/ref shape as a
// plugin; the host is cloned, these are written as its mod.tln, and its
// `make build` composes them in.
type PluginBundleEntry struct {
	Name   string `yaml:"name"`            // what a workflow references (e.g. `via asp`)
	GitHub string `yaml:"github"`          // "owner/repo"
	Ref    string `yaml:"ref"`             // branch, tag, or commit
	Store  bool   `yaml:"store,omitempty"` // a FactStore plugin rather than a tool/connector
}

type SchedulerConfig struct {
	// ChatTools offers the scheduler and reminder tools and the scheduling rules to the LLM; jobs run either way.
	ChatTools      bool        `yaml:"chat_tools,omitempty"`
	Jobs           []JobConfig `yaml:"jobs"`
	Approvers      []string    `yaml:"approvers,omitempty"`
	MaxJobsPerUser int         `yaml:"max_jobs_per_user,omitempty"`
}

type JobConfig struct {
	Name          string            `yaml:"name"`
	Interval      string            `yaml:"interval,omitempty"`
	Cron          string            `yaml:"cron,omitempty"`
	At            string            `yaml:"at,omitempty"`
	Action        string            `yaml:"action"`
	Args          map[string]string `yaml:"args,omitempty"`
	NotifyChannel string            `yaml:"notify_channel,omitempty"`
	Enabled       *bool             `yaml:"enabled,omitempty"`
}

type ChannelConfig struct {
	Enabled bool                   `yaml:"enabled"`
	Cache   bool                   `yaml:"cache,omitempty"` // when true, reuse cached binary from channels.lock (default false = always rebuild)
	Plugin  string                 `yaml:"plugin"`          // path to binary or grpc://... (optional if github is set)
	GitHub  string                 `yaml:"github"`          // e.g. "opentalon/slack-channel" (bundler-style)
	Ref     string                 `yaml:"ref"`             // branch, tag, or commit; pinned in channels.lock
	Config  map[string]interface{} `yaml:"config"`
}

// ContentPreparerEntry configures a plugin action to run before the first LLM call; its output becomes the user message (or can block the LLM via send_to_llm: false).
// If Guard is true, the plugin also runs before every subsequent LLM call (e.g. to sanitize tool results and prevent prompt injection).
// If STT is true, the preparer is an audio transcription step: audio/* files are passed as base64 args (file_data, file_mime) and the response is used as the transcript.
type ContentPreparerEntry struct {
	Plugin   string `yaml:"plugin"`
	Action   string `yaml:"action"`
	ArgKey   string `yaml:"arg_key"`             // optional, default "text" — key for passing current content as arg
	Guard    bool   `yaml:"guard"`               // if true, also runs before every LLM call to sanitize messages
	FailOpen bool   `yaml:"fail_open,omitempty"` // default false (fail-closed): block request if guard/preparer fails
	STT      bool   `yaml:"stt,omitempty"`       // if true, receives audio/* files as base64 args and returns transcript text
}

// ResponseFormatterEntry configures a plugin or Lua script that transforms the LLM
// response text before it reaches the channel (post-processing, symmetric with content preparers).
type ResponseFormatterEntry struct {
	Plugin   string `yaml:"plugin"`              // "my-plugin" for gRPC or "lua:my-script" for Lua
	Action   string `yaml:"action"`              // gRPC action name; ignored for Lua scripts
	FailOpen *bool  `yaml:"fail_open,omitempty"` // pointer; defaults to true when nil (don't block responses on formatter failure)
}

// KnowledgeConfig configures knowledge-augmented RAG: startup action sync and
// optional knowledge directory scanning.
type KnowledgeConfig struct {
	SyncPlugin      string `yaml:"sync_plugin"`                // plugin name for action sync (e.g. "weaviate")
	SyncAction      string `yaml:"sync_action"`                // action name for sync (e.g. "sync_actions")
	Plugin          string `yaml:"plugin"`                     // plugin name for knowledge ingestion (e.g. "weaviate")
	Action          string `yaml:"action"`                     // action name for single-article ingestion (e.g. "ingest")
	Dir             string `yaml:"dir"`                        // optional directory of .md files to ingest at startup
	RefreshInterval string `yaml:"refresh_interval,omitempty"` // Go duration (e.g. "15m"); periodically re-fetch each plugin's upstream capabilities and re-sync the corpus so description/instruction/knowledge changes propagate without a restart. "" = default 15m, "0" = disabled.
}

type OrchestratorConfig struct {
	Rules                 []string                     `yaml:"rules"`
	PromptOverrides       map[string]string            `yaml:"prompt_overrides,omitempty"` // override built-in prompts by canonical name (.txt filename without extension); omitted key = embedded default, empty value = blank it. See prompts.OverridableNames().
	ContentPreparers      []ContentPreparerEntry       `yaml:"content_preparers,omitempty"`
	ResponseFormatters    []ResponseFormatterEntry     `yaml:"response_formatters,omitempty"`
	PermissionPlugin      string                       `yaml:"permission_plugin,omitempty"`       // if set, core calls this plugin with action "check" (actor, plugin) before running a tool
	MaxConcurrentSessions int                          `yaml:"max_concurrent_sessions,omitempty"` // max sessions running in parallel (default 1 = sequential)
	DebounceWindow        string                       `yaml:"debounce_window,omitempty"`         // Go duration (e.g. "800ms"); merges rapid messages into one LLM call; default "0" = disabled
	CallbackTimeout       string                       `yaml:"callback_timeout,omitempty"`
	MaxResponseBytes      int                          `yaml:"max_response_bytes,omitempty"`
	Knowledge             KnowledgeConfig              `yaml:"knowledge,omitempty"`       // knowledge-augmented RAG configuration
	Subprocess            SubprocessOrchestratorConfig `yaml:"subprocess,omitempty"`      // subprocess (sub-agent) support
	Escalation            EscalationOrchestratorConfig `yaml:"escalation,omitempty"`      // background-trigger LLM turn entrypoint (_escalate)
	Notify                NotifyOrchestratorConfig     `yaml:"notify,omitempty"`          // background-trigger message push entrypoint (_notify)
	ShowToolCalls         string                       `yaml:"show_tool_calls,omitempty"` // "raw" = debug blocks, "friendly" = short labels, "" = hidden
	Confirmation          ConfirmationConfig           `yaml:"confirmation,omitempty"`
	Policy                PolicyConfig                 `yaml:"policy,omitempty"` // tln policy check on tool calls; default off
	ToolErrorHandling     ToolErrorHandlingConfig      `yaml:"tool_error_handling,omitempty"`
	Repair                RepairOrchestratorConfig     `yaml:"repair,omitempty"` // post-failure tool-call repair phase; default off
}

// ConfirmationConfig configures the confirmation check: before a call that is
// not read-only runs, the core asks Plugin's Action whether the user must
// approve it, and asks the user when it says so. Without Plugin and Action
// nothing is asked. ClassifierEnabled has a typed reply to the question read
// as approve, amend or reject by an LLM call; without it only the Approve and
// Reject buttons decide, and a typed reply rejects the call.
type ConfirmationConfig struct {
	Plugin            string `yaml:"plugin"`             // e.g. "planner"
	Action            string `yaml:"action"`             // e.g. "check_confirmation"
	ClassifierEnabled bool   `yaml:"classifier_enabled"` // default false
}

// PolicyConfig configures the policy check: before a tool call runs (pre)
// and after it returned (post), the core builds facts about the call, its
// caller and their spend (internal/policyfacts) and asks Plugin's Action for a
// verdict — allow, block, or requires (the user's approval). Without Plugin
// and Action nothing is checked. The rules themselves live with the plugin
// (tln-plugin: the *.tln files in its rules_dir).
type PolicyConfig struct {
	Plugin       string   `yaml:"plugin"`                   // e.g. "tln-plugin"
	Action       string   `yaml:"action"`                   // e.g. "check_call"
	On           []string `yaml:"on,omitempty"`             // stages to check: "pre", "post"; default ["pre"]
	FailOpen     bool     `yaml:"fail_open,omitempty"`      // default false: a check that cannot be answered blocks the call
	Timeout      string   `yaml:"timeout,omitempty"`        // Go duration for each check; default "2s"
	SkipReadOnly bool     `yaml:"skip_read_only,omitempty"` // don't check read-only actions
	SpendWindows []string `yaml:"spend_windows,omitempty"`  // Go durations (e.g. "24h") for spend.tokens_<w> / spend.price_<w> facts
}

// RepairOrchestratorConfig configures the post-failure tool-call repair
// phase: when a tool call fails the core's pre-dispatch argument validation
// (unknown argument names — the tool provably never ran), a one-shot
// corrector LLM side-call repairs the SHAPE of the call (never its values)
// and the corrected call re-executes under the same user approval instead of
// burning a fresh confirmation. Model is the recommended knob for
// cheap-session-model deployments: point it at a stronger tier that fires
// only on failures and sees a few-KB focused prompt; empty = the turn's model
// (the profile's, else the default). It must be a bare model id served by the
// same (primary) provider as the session model — not the "provider/model"
// routing form; unknown ids are warned about at startup.
type RepairOrchestratorConfig struct {
	Enabled     bool   `yaml:"enabled"`                // default false
	Model       string `yaml:"model,omitempty"`        // bare corrector model id on the primary provider; empty = the turn's model
	Prompt      string `yaml:"prompt,omitempty"`       // optional override of the built-in corrector instructions (must keep the JSON output contract)
	MaxAttempts int    `yaml:"max_attempts,omitempty"` // repair attempts per failed call; default 2
	Timeout     string `yaml:"timeout,omitempty"`      // Go duration for each corrector call; default "10s"
}

// ToolErrorHandlingConfig configures the runaway-tool-failure protection.
// LoopCapPerTurn bounds how many consecutive identical-tool errors the
// orchestrator tolerates in a single turn before injecting a nudge message
// steering the LLM toward a different approach. Opt-in: a zero/unset value
// turns it OFF — no default is substituted.
type ToolErrorHandlingConfig struct {
	LoopCapPerTurn int `yaml:"loop_cap_per_turn,omitempty"` // consecutive identical-tool errors per turn before nudge injection; <= 0 disables
}

// SubprocessOrchestratorConfig enables subprocess (sub-agent) forking from the main agent loop.
type SubprocessOrchestratorConfig struct {
	Enabled        bool   `yaml:"enabled"`                   // default false
	MaxDepth       int    `yaml:"max_depth,omitempty"`       // max nesting depth; default 2, hard cap 3
	MaxIterations  int    `yaml:"max_iterations,omitempty"`  // default iterations per child; default 5, hard cap 10
	DefaultTimeout string `yaml:"default_timeout,omitempty"` // Go duration; default "60s"
	MaxParallel    int    `yaml:"max_parallel,omitempty"`    // max concurrent children in _subprocess__parallel; default 4, hard cap 8
}

// EscalationOrchestratorConfig enables the background-trigger turn entrypoint
// (the built-in _escalate plugin). When enabled, a background source (a plugin
// tick via its HostCaller, or a scheduler job with action "_escalate__turn")
// can start a full assistant turn against a target session. Escalation turns
// cost tokens and are recorded as chat usage, so they consume the target
// entity's chat budget (Profile.Limit) and are pre-checked against it.
type EscalationOrchestratorConfig struct {
	Enabled bool `yaml:"enabled"` // default false
}

// NotifyOrchestratorConfig enables the background-trigger push entrypoint (the
// built-in _notify plugin). When enabled, a background source (a plugin tick
// via its HostCaller, or a scheduler job with action "_notify__send") can push
// a message to a user's conversation without starting an assistant turn.
// Notifications cost no tokens, but they do send unsolicited messages to users,
// so the entrypoint is opt-in like escalation and is never callable by the
// model.
type NotifyOrchestratorConfig struct {
	Enabled bool `yaml:"enabled"` // default false
}

type StateConfig struct {
	DataDir       string              `yaml:"data_dir"`
	DB            DBConfig            `yaml:"db,omitempty"`
	Session       SessionConfig       `yaml:"session,omitempty"`
	Debug         DebugConfig         `yaml:"debug,omitempty"`
	SessionEvents SessionEventsConfig `yaml:"session_events,omitempty"`
}

// DebugConfig configures deep raw-HTTP capture of every LLM exchange into the
// ai_debug_events table (the full request + response body that goes to / comes
// from the provider endpoint). Capture is gated two ways:
//   - per-session via the /debug command (opt-in, default), or
//   - AlwaysCapture: persist EVERY session's raw traffic unconditionally — the
//     "always see what really went to the API" mode. Pair it with a short
//     RetentionDays (e.g. 7) so the table stays bounded.
//
// Without /debug-active sessions AND AlwaysCapture off, this subsystem does
// nothing — the table stays empty and the writer goroutine is idle.
//
// Retention semantics, deliberately split into two fields rather than a
// sentinel value (e.g. "0 means disabled"):
//   - RetentionDays:    integer days; 0 or omitted means "use default 30"
//   - RetentionDisabled: explicit off-switch; takes precedence over
//     RetentionDays. Use this to turn pruning off,
//     not RetentionDays=0 — that path applies the
//     default and would surprise an operator who
//     meant "off".
//
// The async-writer buffer size is intentionally not configurable: 100 is
// adequate for any realistic load (drained at ~1k inserts/s by the worker),
// and a knob nobody will turn is just surface area.
type DebugConfig struct {
	RetentionDays     int  `yaml:"retention_days,omitempty"`     // default 30 when 0 or omitted
	RetentionDisabled bool `yaml:"retention_disabled,omitempty"` // when true, never prune (overrides RetentionDays)
	AlwaysCapture     bool `yaml:"always_capture,omitempty"`     // when true, persist raw HTTP for EVERY session, not only /debug-opted-in ones
}

// SessionEventsConfig configures the always-on structured session_events
// log. Unlike DebugConfig (opt-in per session), the event log is always
// populated by the orchestrator — retention is the only knob.
//
// Retention semantics mirror DebugConfig:
//   - RetentionDays:    integer days; 0 or omitted means "use default 90"
//   - RetentionDisabled: explicit off-switch; takes precedence over
//     RetentionDays. Use this to keep events forever (alpha-phase tuning),
//     not RetentionDays=0 — that path applies the default and would
//     surprise an operator who meant "off".
//
// Default 90 days (vs DebugConfig's 30) reflects the analytics use case:
// regression triage often needs weeks-old comparison points, and the
// table is small enough (TEXT JSON per event) that 90 days of alpha
// traffic stays well within a single Postgres tablespace.
type SessionEventsConfig struct {
	RetentionDays     int  `yaml:"retention_days,omitempty"`     // default 90 when 0 or omitted
	RetentionDisabled bool `yaml:"retention_disabled,omitempty"` // when true, never prune (overrides RetentionDays)
}

// DBConfig selects the database backend. Driver defaults to "sqlite".
// For postgres, set driver: "postgres" and provide a DSN.
type DBConfig struct {
	Driver          string `yaml:"driver"`             // "sqlite" (default) or "postgres"
	DSN             string `yaml:"dsn"`                // postgres only: e.g. "postgres://user:pass@host:5432/dbname?sslmode=require"
	MaxOpenConns    int    `yaml:"max_open_conns"`     // max open connections (postgres only; 0 = default 25)
	MaxIdleConns    int    `yaml:"max_idle_conns"`     // max idle connections (postgres only; 0 = default 10)
	ConnMaxLifetime string `yaml:"conn_max_lifetime"`  // max connection lifetime (postgres only; Go duration, e.g. "5m"; empty = default 5m)
	ConnMaxIdleTime string `yaml:"conn_max_idle_time"` // max idle time per connection (postgres only; Go duration; empty = default 5m)
}

// SessionConfig limits session size and optional idle pruning.
type SessionConfig struct {
	MaxMessages        int    `yaml:"max_messages"`         // cap messages per session (0 = no cap)
	MaxIdleDays        int    `yaml:"max_idle_days"`        // delete sessions not updated in N days (0 = don't prune)
	SessionTitlePrompt string `yaml:"session_title_prompt"` // system prompt for the background title-generation pass (any language); empty = default in internal/prompts/orchestrator_session_title.txt
}

type ModelsConfig struct {
	Providers map[string]ProviderConfig `yaml:"providers"`
	Catalog   map[string]struct{}       `yaml:"catalog"`
	// Deciders are external "System 1" typed-decision models, keyed by the name
	// a tln `decide "..." using model "<name>"` block references. Serviced by
	// internal/decideprovider; metered into profile_usage like every LLM call.
	Deciders map[string]DeciderConfig `yaml:"deciders"`
}

// DeciderConfig configures one typed-decision backend (issue #361). Backend is
// one of "laya", "jev", "subq", or "local-logits"; the remaining fields are the backend
// endpoint and auth. See internal/decideprovider.
type DeciderConfig struct {
	Backend string `yaml:"backend"`  // "laya" | "jev" | "subq" | "local-logits"
	BaseURL string `yaml:"base_url"` // backend endpoint (required)
	APIKey  string `yaml:"api_key"`  // optional bearer / auth token
	Model   string `yaml:"model"`    // served model id (local-logits, jev, subq)
	// Cost is the price per 1M tokens, like a provider model's; it prices the
	// decider's decide/<name> usage. Zero = unpriced.
	Cost CostConfig `yaml:"cost"`
}

type ProviderConfig struct {
	BaseURL string            `yaml:"base_url"`
	APIKey  string            `yaml:"api_key"`
	API     string            `yaml:"api"`
	Models  []ModelDefinition `yaml:"models"`
	Retry   RetryConfig       `yaml:"retry"` // optional; transient-failure (429/5xx) retry tuning
	// Headers are extra HTTP request headers sent with every request to this
	// provider, including the routing health probe. Values support ${VAR}.
	// They are applied after the provider's own headers, so a configured
	// Authorization (or x-api-key) replaces the default one. A header whose
	// value is empty is not sent. See validateProviderHeaders for the names
	// that are rejected.
	Headers ProviderHeaders `yaml:"headers,omitempty"`
	// SessionHeader names a request header that carries an opaque trace ID
	// derived from the conversation's session key. OpenCode Go needs
	// x-opencode-session on every request; a static headers entry would give
	// every conversation the same ID.
	SessionHeader string `yaml:"session_header,omitempty"`
	// PromptCache puts Anthropic cache markers on the chat loop's requests.
	// anthropic-messages only; see validatePromptCache.
	PromptCache StrictBool `yaml:"prompt_cache"`
	// CacheDiagnostics has Anthropic report where each chat-loop request first
	// differs from the session's previous one. Needs PromptCache; see
	// validatePromptCache.
	CacheDiagnostics StrictBool `yaml:"cache_diagnostics"`
	Timeout          string     `yaml:"timeout,omitempty"`
	timeoutLine      int
	Currency         string `yaml:"currency,omitempty"`
	currencyLine     int
}

// UnmarshalYAML decodes a provider. yaml.v3 never hands a null value to
// StrictBool.UnmarshalYAML, so a null prompt_cache or cache_diagnostics is
// recorded here, as is a timeout without a value, which would otherwise read
// as an absent one.
func (p *ProviderConfig) UnmarshalYAML(n *yaml.Node) error {
	type plain ProviderConfig
	if err := n.Decode((*plain)(p)); err != nil {
		return err
	}
	for key, b := range map[string]*StrictBool{"prompt_cache": &p.PromptCache, "cache_diagnostics": &p.CacheDiagnostics} {
		if v := mappingValue(n, key); v != nil && v.ShortTag() == "!!null" {
			*b = StrictBool{invalidLine: v.Line}
		}
	}
	if v := mappingValue(n, "timeout"); v != nil && (v.ShortTag() == "!!null" || v.Value == "") {
		p.timeoutLine = v.Line
	}
	if v := mappingValue(n, "currency"); v != nil && (v.ShortTag() == "!!null" || v.Value == "") {
		p.currencyLine = v.Line
	}
	return nil
}

func decodeConfig(data []byte, cfg *Config) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return fmt.Errorf("line %d: a second YAML document; the configuration is one document", extra.Line)
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	err := root.Decode(cfg)
	var typeErr *yaml.TypeError
	if err != nil && !errors.As(err, &typeErr) {
		return err
	}
	unknown := unknownKeys(&root, reflect.TypeOf(*cfg))
	if len(unknown) == 0 {
		return err
	}
	if typeErr != nil {
		unknown = append(unknown, typeErr.Errors...)
	}
	return &yaml.TypeError{Errors: unknown}
}

// yaml.v3's KnownFields does not reach yaml.Node.Decode, which every section
// that decodes itself calls, so the whole tree is walked instead.
func unknownKeys(root *yaml.Node, t reflect.Type) []string {
	w := keyWalk{active: map[walkStep]bool{}}
	if len(root.Content) == 1 {
		w.walk(root.Content[0], t)
	}
	return w.unknown
}

type keyWalk struct {
	unknown []string
	active  map[walkStep]bool
}

// A walkStep met again below itself is an anchor that contains itself.
type walkStep struct {
	node *yaml.Node
	typ  reflect.Type
}

// A StrictBool reads any node as its value and reports a wrong one itself.
var strictBoolType = reflect.TypeOf(StrictBool{})

func (w *keyWalk) walk(n *yaml.Node, t reflect.Type) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	step := walkStep{n, t}
	if t == strictBoolType || w.active[step] {
		return
	}
	w.active[step] = true
	defer delete(w.active, step)
	switch {
	case n.Kind == yaml.SequenceNode && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array):
		for _, item := range n.Content {
			w.walk(item, t.Elem())
		}
	case n.Kind == yaml.MappingNode && (t.Kind() == reflect.Struct || t.Kind() == reflect.Map) && !hasDuplicateKeys(n):
		w.mapping(n, t)
	}
}

// Unlike yaml.v3, a key a merge brings in is checked also where the mapping
// sets that key itself, so a misspelt merged key always stops the start.
func (w *keyWalk) mapping(n *yaml.Node, t reflect.Type) {
	var fields map[string]reflect.Type
	if t.Kind() == reflect.Struct {
		fields = yamlFields(t)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if isMergeKey(k) {
			w.merge(v, t)
		} else if name, ok := keyName(k); ok {
			w.entry(k, v, name, t, fields)
		}
	}
}

func (w *keyWalk) entry(k, v *yaml.Node, name string, t reflect.Type, fields map[string]reflect.Type) {
	if t.Kind() == reflect.Map {
		w.walk(v, t.Elem())
		return
	}
	ft, ok := fields[name]
	if !ok {
		w.unknown = append(w.unknown, fmt.Sprintf("line %d: field %s not found in type %s", k.Line, name, t))
		return
	}
	w.walk(v, ft)
}

func (w *keyWalk) merge(merge *yaml.Node, t reflect.Type) {
	sources := []*yaml.Node{merge}
	if merge.Kind == yaml.SequenceNode {
		sources = merge.Content
	}
	for _, m := range sources {
		w.walk(m, t)
	}
}

// keyName reads a mapping key as yaml.v3 reads a field name; a null or
// non-scalar key names nothing.
func keyName(k *yaml.Node) (string, bool) {
	var name string
	if k.ShortTag() == "!!null" || k.Decode(&name) != nil {
		return "", false
	}
	return name, true
}

func isMergeKey(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && (k.Tag == "" || k.Tag == "!" || k.ShortTag() == "!!merge")
}

// hasDuplicateKeys reports a mapping that yaml.v3 rejects before it reads
// any of its keys.
func hasDuplicateKeys(n *yaml.Node) bool {
	for i := 0; i < len(n.Content); i += 2 {
		for j := i + 2; j < len(n.Content); j += 2 {
			if n.Content[i].Kind == n.Content[j].Kind && n.Content[i].Value == n.Content[j].Value {
				return true
			}
		}
	}
	return false
}

// Key names follow yaml.v3: the tag's name, else the lower-cased field name.
func yamlFields(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("yaml")
		name, opts, _ := strings.Cut(tag, ",")
		if name == "-" {
			continue
		}
		if slices.Contains(strings.Split(opts, ","), "inline") && f.Type.Kind() == reflect.Struct {
			maps.Copy(fields, yamlFields(f.Type))
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		fields[name] = f.Type
	}
	return fields
}

// mappingValue returns the value of key in the mapping node n, or nil when n
// is not a mapping or lacks the key.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != key {
			continue
		}
		v := n.Content[i+1]
		if v.Kind == yaml.AliasNode && v.Alias != nil {
			v = v.Alias
		}
		return v
	}
	return nil
}

// StrictBool is a config switch that takes only the YAML booleans true and
// false, where yaml.v3 would also read yes, no, on and off into a bool. Any
// other value is recorded instead of returned, since yaml.v3's error names
// only the line; validation reports it under the key's path.
type StrictBool struct {
	Value       bool
	invalidLine int // line of a value other than true or false; 0 if none
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (b *StrictBool) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
		*b = StrictBool{invalidLine: n.Line}
		return nil
	}
	*b = StrictBool{}
	return n.Decode(&b.Value)
}

// MarshalYAML implements yaml.Marshaler, so the switch prints as true or false.
func (b StrictBool) MarshalYAML() (any, error) {
	return b.Value, nil
}

// ProviderHeaders maps a header name to its value. It is a plain
// map[string]string underneath; the named type only exists so that printing a
// config with fmt (%v, %+v, %#v, %s) shows the header names but never their
// values, which usually carry credentials.
type ProviderHeaders map[string]string

// UnmarshalYAML decodes a map of header names to string values. It exists so
// that a decoding error never quotes a value: the yaml package's own errors
// include the offending text (for example `X-Token: !!int <token>`), and
// header values usually carry credentials. Errors name only the header and
// its line.
//
// Known limit: syntax errors that the YAML parser reports before this method
// runs (for example an unquoted value starting with "*" read as an unknown
// alias) can still quote the text, as they can for api_key. Quoting values
// avoids that.
func (h *ProviderHeaders) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		*h = nil
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: headers must be a map of header names to values", n.Line)
	}
	out := make(ProviderHeaders, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		var name string
		if k.Kind != yaml.ScalarNode || k.Decode(&name) != nil {
			return fmt.Errorf("line %d: a header name in headers is not a string", k.Line)
		}
		if _, dup := out[name]; dup {
			return fmt.Errorf("line %d: header %q is listed twice in headers", k.Line, name)
		}
		var value string
		if v.Kind == yaml.AliasNode && v.Alias != nil {
			v = v.Alias
		}
		if v.Kind != yaml.ScalarNode || v.Decode(&value) != nil {
			return fmt.Errorf("line %d: the value of header %q must be a string", v.Line, name)
		}
		out[name] = value
	}
	*h = out
	return nil
}

// Format prints the header names with every value replaced by [redacted].
func (h ProviderHeaders) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, redactedHeaderString(h))
}

func redactedHeaderString(h map[string]string) string {
	if h == nil {
		return "map[]"
	}
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("map[")
	for i, k := range names {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(k)
		b.WriteString(":[redacted]")
	}
	b.WriteByte(']')
	return b.String()
}

// RetryConfig tunes per-provider retry on transient LLM failures (429 rate
// limits, transient 5xx, transport errors). All fields optional; zero/empty =
// built-in defaults (4 attempts, 1s base, 20s per-wait cap, 30s total cap).
// Delays are Go duration strings ("1s", "500ms", "20s").
type RetryConfig struct {
	MaxAttempts  int    `yaml:"max_attempts"`
	BaseDelay    string `yaml:"base_delay"`
	MaxDelay     string `yaml:"max_delay"`
	MaxTotalWait string `yaml:"max_total_wait"`
}

type ModelDefinition struct {
	ID              string     `yaml:"id"`
	Name            string     `yaml:"name"`
	Reasoning       bool       `yaml:"reasoning"`
	ReasoningEffort string     `yaml:"reasoning_effort"` // "low", "medium", "high", with Thinking also "xhigh", "max"; empty = provider default
	Thinking        string     `yaml:"thinking"`         // "adaptive" (anthropic-messages only); empty = thinking by budget_tokens; see validateThinking
	Features        []string   `yaml:"features"`
	InputTypes      []string   `yaml:"input"`
	ContextWindow   int        `yaml:"context_window"`
	MaxTokens       int        `yaml:"max_tokens"`
	Cost            CostConfig `yaml:"cost"`
}

type CostConfig struct {
	Input  float64 `yaml:"input"`
	Output float64 `yaml:"output"`
	// Prices per 1M tokens written to and read from the prompt cache; nil
	// when not configured, which validatePromptCache tells apart from 0.
	CacheWrite *float64 `yaml:"cache_write"`
	CacheRead  *float64 `yaml:"cache_read"`
	priced     bool     // the YAML block names a price, 0 included
}

// UnmarshalYAML decodes a cost block and records whether it names a price,
// which a decoded 0 cannot show.
func (c *CostConfig) UnmarshalYAML(n *yaml.Node) error {
	type plain CostConfig
	if err := n.Decode((*plain)(c)); err != nil {
		return err
	}
	for _, key := range []string{"input", "output", "cache_write", "cache_read"} {
		if mappingValue(n, key) != nil {
			c.priced = true
		}
	}
	return nil
}

type RoutingConfig struct {
	Primary   string            `yaml:"primary"`
	Fallbacks []string          `yaml:"fallbacks"`
	Health    HealthCheckConfig `yaml:"health"`
}

// HealthCheckConfig tunes the health-gated fallback that prefers routing.primary
// while its endpoint is reachable and switches to routing.fallbacks otherwise,
// and the probes of a provider a profile model selected.
// Path tunes the primary's probe, used when routing.fallbacks is non-empty.
// Interval, Timeout and RecoverAfter tune that probe and also the probe of a
// provider a profile model selected, which starts after a failure marks that
// provider unhealthy. All fields are optional; zero/empty values use the
// defaults: probe the provider's model list (base_url+"/v1/models" for
// anthropic-messages, base_url+"/models" otherwise) every 10s with a 3s
// timeout, and use the provider again after 3 consecutive healthy probes.
// A provider trips immediately on a failed probe or a live request error, but
// only recovers after RecoverAfter consecutive healthy probes (hysteresis, to
// avoid flapping when it is intermittently available).
type HealthCheckConfig struct {
	Path         string `yaml:"path"`          // primary's probe path relative to base_url; default its model list path
	Interval     string `yaml:"interval"`      // probe interval (Go duration); default "10s"
	Timeout      string `yaml:"timeout"`       // per-probe timeout (Go duration); default "3s"
	RecoverAfter int    `yaml:"recover_after"` // consecutive healthy probes before switching back; default 3
}

var envPattern = regexp.MustCompile(`\$\{([^}]+)}`)

// unresolvedEnv collects ${VAR} references seen during the most recent Parse
// that had no value in the environment. Parse resets it before expanding and
// reads it afterwards to warn once, with every name, instead of leaving the
// caller to discover the problem at request time.
var (
	unresolvedMu  sync.Mutex
	unresolvedEnv map[string]struct{}
)

func noteUnresolvedEnv(name string) {
	unresolvedMu.Lock()
	defer unresolvedMu.Unlock()
	if unresolvedEnv != nil {
		unresolvedEnv[name] = struct{}{}
	}
}

// takeUnresolvedEnv returns the collected names, sorted, and clears the set.
func takeUnresolvedEnv() []string {
	unresolvedMu.Lock()
	defer unresolvedMu.Unlock()
	names := make([]string, 0, len(unresolvedEnv))
	for n := range unresolvedEnv {
		names = append(names, n)
	}
	unresolvedEnv = nil
	sort.Strings(names)
	return names
}

// expandEnv replaces ${VAR} with the environment value. An unset variable is
// left as the literal ${VAR}, which TestEnvSubstitutionPreservesUnsetVars
// pins down.
//
// That literal is never a usable value, so every unset name is recorded and
// Parse reports them together. Without it a missing variable surfaces far from
// its cause: an unset URL fails on the first real request with `unsupported
// protocol scheme "${...}"`, long after a start-up that looked clean.
//
// Note for maintainers: internal/profile/verifier.go expands the same kind of
// field with os.ExpandEnv, where unset yields the empty string and a warning.
// The two halves of the codebase disagree. Reconciling them is a behaviour
// change and is left as a separate decision.
func expandEnv(s string) string {
	return envPattern.ReplaceAllStringFunc(s, func(match string) string {
		varName := envPattern.FindStringSubmatch(match)[1]
		if val, ok := os.LookupEnv(varName); ok {
			return val
		}
		noteUnresolvedEnv(varName)
		return match
	})
}

func expandTilde(s string) string {
	if strings.HasPrefix(s, "~") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(s, "~"), "/"))
	}
	return s
}

func expandEnvInRequestPackages(cfg *Config) {
	for i, inl := range cfg.RequestPackages.Inline {
		if inl.MCP != nil {
			inl.MCP.URL = expandEnv(inl.MCP.URL)
			for k, v := range inl.MCP.Headers {
				inl.MCP.Headers[k] = expandEnv(v)
			}
			cfg.RequestPackages.Inline[i] = inl
		}
		for j, p := range inl.Packages {
			p.URL = expandEnv(p.URL)
			for k, v := range p.Headers {
				p.Headers[k] = expandEnv(v)
			}
			cfg.RequestPackages.Inline[i].Packages[j] = p
		}
	}
}

func expandEnvInProviders(cfg *Config) {
	for name, p := range cfg.Models.Providers {
		p.BaseURL = expandEnv(p.BaseURL)
		p.APIKey = expandEnv(p.APIKey)
		p.SessionHeader = strings.TrimSpace(p.SessionHeader)
		for k, v := range p.Headers {
			p.Headers[k] = expandEnv(v)
		}
		cfg.Models.Providers[name] = p
	}
}

// clientOwnedHeaders are header names a provider's HTTP client must set
// itself. Content-Type describes the JSON body the provider builds; Host,
// Content-Length and Transfer-Encoding are written by Go's HTTP client from
// the request itself, so a configured value would be silently ignored.
// Rejecting them at load time is safer than sending a request that differs
// from what the config says.
var clientOwnedHeaders = []string{"Content-Type", "Content-Length", "Host", "Transfer-Encoding"}

// connectionHeaders are connection-level (hop-by-hop) names: they describe
// one network hop, not the request. Go's HTTP/2 client refuses them with an
// error that quotes the value, so they are rejected at load time with an
// error that does not.
var connectionHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Upgrade", "Te", "Trailer"}

// validateProviderHeaders checks models.providers.<id>.headers after ${VAR}
// expansion. Errors name the provider and the header, never the value.
func validateProviderHeaders(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Models.Providers[id]
		seen := make(map[string]string, len(p.Headers))
		names := make([]string, 0, len(p.Headers))
		for k := range p.Headers {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("models.providers.%s.headers: header name must not be empty", id)
			}
			if !validHeaderName(name) {
				return fmt.Errorf("models.providers.%s.headers: %q is not a valid HTTP header name", id, name)
			}
			canonical := http.CanonicalHeaderKey(name)
			if prev, dup := seen[canonical]; dup {
				return fmt.Errorf("models.providers.%s.headers: %q and %q name the same header (names are not case-sensitive)", id, prev, name)
			}
			seen[canonical] = name
			for _, owned := range clientOwnedHeaders {
				if canonical == owned {
					return fmt.Errorf("models.providers.%s.headers: %q is set by OpenTalon itself and cannot be configured", id, name)
				}
			}
			for _, hop := range connectionHeaders {
				if canonical == hop {
					return fmt.Errorf("models.providers.%s.headers: %q is a connection-level header and cannot be configured", id, name)
				}
			}
			if canonical == "Accept-Encoding" {
				// Setting it switches off Go's automatic decompression, so
				// replies would arrive compressed and fail to parse.
				return fmt.Errorf("models.providers.%s.headers: %q is managed by the HTTP client and cannot be configured", id, name)
			}
			if p.API == "anthropic-messages" && canonical == "Anthropic-Version" {
				return fmt.Errorf("models.providers.%s.headers: %q is set by OpenTalon for the anthropic-messages API and cannot be configured", id, name)
			}
			if !validHeaderValue(p.Headers[name]) {
				return fmt.Errorf("models.providers.%s.headers: the value of %q contains a control character such as a line break", id, name)
			}
		}
		if name := strings.TrimSpace(p.SessionHeader); name != "" {
			if !validHeaderName(name) {
				return fmt.Errorf("models.providers.%s.session_header: %q is not a valid HTTP header name", id, name)
			}
			canonical := http.CanonicalHeaderKey(name)
			if prev, dup := seen[canonical]; dup {
				return fmt.Errorf("models.providers.%s.session_header: %q and headers entry %q name the same header (names are not case-sensitive)", id, name, prev)
			}
			for _, owned := range clientOwnedHeaders {
				if canonical == owned {
					return fmt.Errorf("models.providers.%s.session_header: %q is set by OpenTalon itself and cannot be configured", id, name)
				}
			}
			for _, hop := range connectionHeaders {
				if canonical == hop {
					return fmt.Errorf("models.providers.%s.session_header: %q is a connection-level header and cannot be configured", id, name)
				}
			}
			if canonical == "Accept-Encoding" {
				return fmt.Errorf("models.providers.%s.session_header: %q is managed by the HTTP client and cannot be configured", id, name)
			}
			if p.API == "anthropic-messages" && canonical == "Anthropic-Version" {
				return fmt.Errorf("models.providers.%s.session_header: %q is set by OpenTalon for the anthropic-messages API and cannot be configured", id, name)
			}
		}
	}
	return nil
}

// validatePromptCache checks models.providers.<id>.prompt_cache: true or
// false, true only for the anthropic-messages api, and with it both cache
// prices on every model whose cost sets a price. cache_diagnostics is true or
// false, and true only with prompt_cache.
func validatePromptCache(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Models.Providers[id]
		if line := p.PromptCache.invalidLine; line != 0 {
			return fmt.Errorf("models.providers.%s.prompt_cache: line %d: must be true or false", id, line)
		}
		if line := p.CacheDiagnostics.invalidLine; line != 0 {
			return fmt.Errorf("models.providers.%s.cache_diagnostics: line %d: must be true or false", id, line)
		}
		if p.CacheDiagnostics.Value && !p.PromptCache.Value {
			return fmt.Errorf("models.providers.%s.cache_diagnostics: needs prompt_cache: true", id)
		}
		if !p.PromptCache.Value {
			continue
		}
		if p.API != "anthropic-messages" {
			return fmt.Errorf("models.providers.%s.prompt_cache: only the anthropic-messages api supports prompt caching", id)
		}
		for _, m := range p.Models {
			c := m.Cost
			if c.priced && (c.CacheWrite == nil || c.CacheRead == nil) {
				return fmt.Errorf("models.providers.%s: model %q: prompt_cache needs cost.cache_write and cost.cache_read", id, m.ID)
			}
		}
	}
	return nil
}

// validateThinking checks models.providers.<id>.models[].thinking: empty or
// adaptive, adaptive only for the anthropic-messages api, and with it a
// reasoning_effort that Anthropic takes.
func validateThinking(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Models.Providers[id]
		for _, m := range p.Models {
			switch {
			case m.Thinking == "":
			case m.Thinking != "adaptive":
				return fmt.Errorf("models.providers.%s: model %q: thinking must be adaptive, got %q", id, m.ID, m.Thinking)
			case p.API != "anthropic-messages":
				return fmt.Errorf("models.providers.%s: model %q: thinking: adaptive needs the anthropic-messages api", id, m.ID)
			case !slices.Contains([]string{"", "low", "medium", "high", "xhigh", "max"}, m.ReasoningEffort):
				return fmt.Errorf("models.providers.%s: model %q: reasoning_effort must be low, medium, high, xhigh or max, got %q",
					id, m.ID, m.ReasoningEffort)
			}
		}
	}
	return nil
}

func validateTimeouts(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Models.Providers[id]
		if p.timeoutLine != 0 {
			return fmt.Errorf("models.providers.%s.timeout: line %d: must be a duration above 0, such as 45s", id, p.timeoutLine)
		}
		if p.Timeout == "" {
			continue
		}
		if d, err := time.ParseDuration(p.Timeout); err != nil || d <= 0 {
			return fmt.Errorf("models.providers.%s.timeout: must be a duration above 0, such as 45s, got %q", id, p.Timeout)
		}
	}
	return nil
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func validateCurrencies(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := cfg.Models.Providers[id]
		if p.currencyLine != 0 {
			return fmt.Errorf("models.providers.%s.currency: line %d: must be an ISO 4217 code of three upper-case letters, such as USD", id, p.currencyLine)
		}
		if p.Currency != "" && !currencyCode.MatchString(p.Currency) {
			return fmt.Errorf("models.providers.%s.currency: must be an ISO 4217 code of three upper-case letters, such as USD, got %q", id, p.Currency)
		}
	}
	return nil
}

// Must stay equal to provider.FeatureTools.
const toolsFeature = "tools"

// Routing references resolve as buildProviderRef in cmd/opentalon resolves them; keep the two in step.
func validateToolCalling(cfg *Config) error {
	ids := make([]string, 0, len(cfg.Models.Providers))
	for id := range cfg.Models.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		for i, m := range cfg.Models.Providers[id].Models {
			if m.ID == "" {
				return fmt.Errorf("models.providers.%s.models[%d]: id is empty; every model entry needs one", id, i)
			}
		}
	}
	if err := validateRoutingRef(cfg, ids, "routing.primary", cfg.Routing.Primary); err != nil {
		return err
	}
	for i, ref := range cfg.Routing.Fallbacks {
		if err := validateRoutingRef(cfg, ids, fmt.Sprintf("routing.fallbacks[%d]", i), ref); err != nil {
			return err
		}
	}
	for _, id := range ids {
		for _, m := range cfg.Models.Providers[id].Models {
			if !slices.Contains(m.Features, toolsFeature) {
				return fmt.Errorf("models.providers.%s: model %q: features must include tools; OpenTalon calls tools natively only", id, m.ID)
			}
		}
	}
	return nil
}

func validateRoutingRef(cfg *Config, ids []string, field, ref string) error {
	if ref == "" {
		for _, id := range ids {
			if len(cfg.Models.Providers[id].Models) == 0 {
				return fmt.Errorf("%s %q: an empty reference may select provider %q, which declares no model entries", field, ref, id)
			}
		}
		return nil
	}
	providerID, modelID, _ := strings.Cut(ref, "/")
	p, ok := cfg.Models.Providers[providerID]
	if !ok {
		return fmt.Errorf("%s %q: provider %q is not configured in models.providers", field, ref, providerID)
	}
	if modelID == "" {
		if len(p.Models) == 0 {
			return fmt.Errorf("%s %q: models.providers.%s declares no model entries, so the reference resolves to no declared model",
				field, ref, providerID)
		}
		modelID = p.Models[0].ID
	}
	i := slices.IndexFunc(p.Models, func(m ModelDefinition) bool { return m.ID == modelID })
	if i < 0 {
		return fmt.Errorf("%s %q: model %q is not declared in models.providers.%s.models", field, ref, modelID, providerID)
	}
	if !slices.Contains(p.Models[i].Features, toolsFeature) {
		return fmt.Errorf("%s %q: model %q lacks the tools feature; OpenTalon calls tools natively only", field, ref, modelID)
	}
	return nil
}

// validHeaderName reports whether name is an HTTP field name (an RFC 9110
// token).
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validHeaderValue rejects control characters other than horizontal tab, which
// Go's HTTP client would refuse at send time on every request.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

func expandEnvInDeciders(cfg *Config) {
	for name, d := range cfg.Models.Deciders {
		d.BaseURL = expandEnv(d.BaseURL)
		d.APIKey = expandEnv(d.APIKey)
		cfg.Models.Deciders[name] = d
	}
}

func expandEnvInEventWebhook(cfg *Config) {
	if cfg.EventWebhook == nil {
		return
	}
	cfg.EventWebhook.URL = expandEnv(cfg.EventWebhook.URL)
	for k, v := range cfg.EventWebhook.Headers {
		cfg.EventWebhook.Headers[k] = expandEnv(v)
	}
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	return Parse(data)
}

// Parse reads a configuration strictly: a key that the configuration types do
// not declare stops it with an error naming the key and its line.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	if err := decodeConfig(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	unresolvedMu.Lock()
	unresolvedEnv = map[string]struct{}{}
	unresolvedMu.Unlock()

	expandEnvInProviders(&cfg)
	expandEnvInDeciders(&cfg)
	expandEnvInPlugins(&cfg)
	expandEnvInChannels(&cfg)
	expandEnvInBootstrap(&cfg)
	expandEnvInRedis(&cfg)
	expandEnvInRequestPackages(&cfg)
	expandEnvInEventWebhook(&cfg)
	expandEnvInProfiles(&cfg)
	cfg.Cluster.DedupTTL = expandEnv(cfg.Cluster.DedupTTL)
	cfg.Metrics.Addr = expandEnv(cfg.Metrics.Addr)
	if cfg.Metrics.Enabled && cfg.Metrics.Addr == "" {
		cfg.Metrics.Addr = ":2112"
	}
	cfg.Health.Addr = expandEnv(cfg.Health.Addr)
	if cfg.Health.Addr == "" {
		cfg.Health.Addr = ":8086"
	}
	if cfg.State.DB.DSN != "" {
		cfg.State.DB.DSN = expandEnv(cfg.State.DB.DSN)
	}
	if cfg.State.DataDir == "" {
		home, _ := os.UserHomeDir()
		cfg.State.DataDir = filepath.Join(home, ".opentalon")
	} else {
		cfg.State.DataDir = expandTilde(expandEnv(cfg.State.DataDir))
	}
	if cfg.Log.Level != "" {
		cfg.Log.Level = expandEnv(cfg.Log.Level)
	}
	if cfg.Orchestrator.Knowledge.Dir != "" {
		cfg.Orchestrator.Knowledge.Dir = expandTilde(expandEnv(cfg.Orchestrator.Knowledge.Dir))
	}
	if cfg.Lua != nil {
		if cfg.Lua.ScriptsDir != "" {
			cfg.Lua.ScriptsDir = expandTilde(expandEnv(cfg.Lua.ScriptsDir))
		}
		if cfg.Lua.DefaultGitHub != "" {
			cfg.Lua.DefaultGitHub = expandEnv(cfg.Lua.DefaultGitHub)
		}
		if cfg.Lua.DefaultRef != "" {
			cfg.Lua.DefaultRef = expandEnv(cfg.Lua.DefaultRef)
		}
	}

	if err := validateProviderHeaders(&cfg); err != nil {
		return nil, err
	}
	if err := validatePromptCache(&cfg); err != nil {
		return nil, err
	}
	if err := validateThinking(&cfg); err != nil {
		return nil, err
	}
	if err := validateTimeouts(&cfg); err != nil {
		return nil, err
	}
	if err := validateCurrencies(&cfg); err != nil {
		return nil, err
	}
	if err := validateToolCalling(&cfg); err != nil {
		return nil, err
	}

	// Report every ${VAR} that had no value, once, with all the names. This is
	// a warning rather than an error on purpose: a config may legitimately
	// reference a credential for a provider or channel it does not route to,
	// and failing to start would be worse than the missing value. But it is
	// never silent — a reference nothing supplies is at best dead weight and
	// at worst the cause of a failure that would otherwise appear much later
	// and somewhere else.
	if names := takeUnresolvedEnv(); len(names) > 0 {
		slog.Warn("config references environment variables that are not set; the literal ${VAR} is kept and will be used as the value",
			"variables", strings.Join(names, ", "), "count", len(names))
	}

	return &cfg, nil
}

// ResolveStateDataDir returns an absolute path for state data storage.
// If state.data_dir is relative, it is resolved against the directory
// containing configFile. configFile should be an absolute path; if it is not,
// its directory is absolutized when possible. Absolute data_dir values are
// returned cleaned.
func ResolveStateDataDir(cfg *Config, configFile string) string {
	d := cfg.State.DataDir
	if d == "" {
		return ""
	}
	if filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	if configFile == "" {
		abs, err := filepath.Abs(d)
		if err != nil {
			return filepath.Clean(d)
		}
		return abs
	}
	cfgDir := filepath.Dir(configFile)
	if !filepath.IsAbs(cfgDir) {
		var err error
		cfgDir, err = filepath.Abs(cfgDir)
		if err != nil {
			return filepath.Clean(filepath.Join(filepath.Dir(configFile), d))
		}
	}
	return filepath.Clean(filepath.Join(cfgDir, d))
}

func expandEnvInPlugins(cfg *Config) {
	for name, p := range cfg.Plugins {
		p.Plugin = expandEnv(p.Plugin)
		for k, v := range p.Config {
			if s, ok := v.(string); ok {
				p.Config[k] = expandEnv(s)
			}
		}
		cfg.Plugins[name] = p
	}
}

func expandEnvInBootstrap(cfg *Config) {
	cfg.Bootstrap.URL = expandEnv(cfg.Bootstrap.URL)
	cfg.Bootstrap.Token = expandEnv(cfg.Bootstrap.Token)
	cfg.Bootstrap.TokenHeader = expandEnv(cfg.Bootstrap.TokenHeader)
	cfg.Bootstrap.TokenPrefix = expandEnv(cfg.Bootstrap.TokenPrefix)
	cfg.Bootstrap.Timeout = expandEnv(cfg.Bootstrap.Timeout)
}

func expandEnvInRedis(cfg *Config) {
	cfg.Redis.RedisURL = expandEnv(cfg.Redis.RedisURL)
	cfg.Redis.MasterName = expandEnv(cfg.Redis.MasterName)
	cfg.Redis.Password = expandEnv(cfg.Redis.Password)
	cfg.Redis.SentinelPassword = expandEnv(cfg.Redis.SentinelPassword)
	for i, s := range cfg.Redis.Sentinels {
		cfg.Redis.Sentinels[i] = expandEnv(s)
	}
}

// expandEnvInProfiles expands the WhoAmI server address.
//
// ExtraHeaders are deliberately not touched here: the verifier expands them
// itself at construction (internal/profile/verifier.go), and doing it twice
// would be harmless but misleading about where that behaviour lives. The URL
// had no expansion anywhere, which is the gap this closes — headers in the
// same struct supported ${VAR} while the address beside them did not.
func expandEnvInProfiles(cfg *Config) {
	cfg.Profiles.WhoAmI.URL = expandEnv(cfg.Profiles.WhoAmI.URL)
}

func expandEnvInChannels(cfg *Config) {
	for name, ch := range cfg.Channels {
		ch.Plugin = expandEnv(ch.Plugin)
		ch.GitHub = expandEnv(ch.GitHub)
		ch.Ref = expandEnv(ch.Ref)
		for k, v := range ch.Config {
			if s, ok := v.(string); ok {
				ch.Config[k] = expandEnv(s)
			}
		}
		cfg.Channels[name] = ch
	}
}
