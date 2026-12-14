package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const testYAML = `
models:
  providers:
    anthropic:
      api_key: "${ANTHROPIC_API_KEY}"
      api: anthropic-messages
      models:
        - id: claude-haiku-4
          features: [tools]
        - id: claude-sonnet-4
          features: [tools]
        - id: claude-opus-4-6
          features: [tools]
    openai:
      api_key: "${OPENAI_API_KEY}"
      api: openai-completions
      models:
        - id: gpt-5.2
          features: [tools]
    ovh:
      base_url: "${OVH_BASE_URL}"
      api_key: "${OVH_API_KEY}"
      api: openai-completions
      models:
        - id: gpt-oss-120b
          name: GPT OSS 120B
          reasoning: true
          features: [tools]
          input: [text]
          context_window: 131072
          max_tokens: 131072
          cost:
            input: 0.08
            output: 0.44
    ollama:
      base_url: "http://localhost:11434/v1"
      api: openai-completions
      models:
        - id: llama3
          name: Llama 3 8B
          features: [tools]
          input: [text]
          context_window: 8192
          cost:
            input: 0
            output: 0
  catalog:
    anthropic/claude-haiku-4: {}
    anthropic/claude-sonnet-4: {}
    anthropic/claude-opus-4-6: {}

routing:
  primary: anthropic/claude-haiku-4
  fallbacks:
    - anthropic/claude-sonnet-4
    - openai/gpt-5.2
    - anthropic/claude-opus-4-6

state:
  data_dir: /var/lib/opentalon
`

func TestParseConfig(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Models.Providers) != 4 {
		t.Errorf("expected 4 providers, got %d", len(cfg.Models.Providers))
	}

	ovh := cfg.Models.Providers["ovh"]
	if ovh.API != "openai-completions" {
		t.Errorf("ovh api = %q, want openai-completions", ovh.API)
	}
	if len(ovh.Models) != 1 {
		t.Fatalf("ovh models = %d, want 1", len(ovh.Models))
	}
	if ovh.Models[0].ID != "gpt-oss-120b" {
		t.Errorf("ovh model id = %q, want gpt-oss-120b", ovh.Models[0].ID)
	}
	if ovh.Models[0].Cost.Input != 0.08 {
		t.Errorf("ovh model cost.input = %f, want 0.08", ovh.Models[0].Cost.Input)
	}
	if ovh.Models[0].ContextWindow != 131072 {
		t.Errorf("ovh model context_window = %d, want 131072", ovh.Models[0].ContextWindow)
	}
}

// Guards the MCPServerConfigInl `context_headers` yaml tag end-to-end through
// Parse: a tag typo would leave ContextHeaders nil and silently break the
// inline-skill delivery path.
func TestParseConfig_InlineMCPContextHeaders(t *testing.T) {
	yamlDoc := `
request_packages:
  inline:
    - plugin: support
      mcp:
        server: example
        url: http://localhost:9000/mcp
        context_headers:
          session_id: X-Session-Id
`
	cfg, err := Parse([]byte(yamlDoc))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.RequestPackages.Inline) != 1 {
		t.Fatalf("inline sets = %d, want 1", len(cfg.RequestPackages.Inline))
	}
	mcp := cfg.RequestPackages.Inline[0].MCP
	if mcp == nil {
		t.Fatal("inline MCP is nil (context_headers yaml tag broken?)")
	}
	if mcp.ContextHeaders["session_id"] != "X-Session-Id" {
		t.Errorf("context_headers = %v, want session_id -> X-Session-Id", mcp.ContextHeaders)
	}
}

func TestParseCatalog(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if len(cfg.Models.Catalog) != 3 {
		t.Errorf("expected 3 catalog entries, got %d", len(cfg.Models.Catalog))
	}
	if _, ok := cfg.Models.Catalog["anthropic/claude-opus-4-6"]; !ok {
		t.Errorf("catalog = %v, want an entry for anthropic/claude-opus-4-6", cfg.Models.Catalog)
	}
}

func TestParseRouting(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Routing.Primary != "anthropic/claude-haiku-4" {
		t.Errorf("primary = %q, want anthropic/claude-haiku-4", cfg.Routing.Primary)
	}
	if len(cfg.Routing.Fallbacks) != 3 {
		t.Errorf("fallbacks = %d, want 3", len(cfg.Routing.Fallbacks))
	}
}

func TestEnvSubstitution(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test-123")
	t.Setenv("OVH_BASE_URL", "https://ovh.example.com/v1")
	t.Setenv("OVH_API_KEY", "ovh-key-456")

	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Models.Providers["anthropic"].APIKey != "sk-ant-test-123" {
		t.Errorf("anthropic api_key = %q, want sk-ant-test-123", cfg.Models.Providers["anthropic"].APIKey)
	}
	if cfg.Models.Providers["ovh"].BaseURL != "https://ovh.example.com/v1" {
		t.Errorf("ovh base_url = %q, want https://ovh.example.com/v1", cfg.Models.Providers["ovh"].BaseURL)
	}
	if cfg.Models.Providers["ovh"].APIKey != "ovh-key-456" {
		t.Errorf("ovh api_key = %q, want ovh-key-456", cfg.Models.Providers["ovh"].APIKey)
	}
}

func TestEnvSubstitutionPreservesUnsetVars(t *testing.T) {
	//nolint:errcheck // test cleanup of env var
	os.Unsetenv("OPENAI_API_KEY")
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Models.Providers["openai"].APIKey != "${OPENAI_API_KEY}" {
		t.Errorf("unset env var should be preserved, got %q", cfg.Models.Providers["openai"].APIKey)
	}
}

func TestEnvSubstitutionLiteralURLs(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Models.Providers["ollama"].BaseURL != "http://localhost:11434/v1" {
		t.Errorf("literal URL should not be modified, got %q", cfg.Models.Providers["ollama"].BaseURL)
	}
}

func TestParseInvalidYAML(t *testing.T) {
	_, err := Parse([]byte("{{invalid yaml"))
	if err == nil {
		t.Error("expected error for invalid YAML")
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("TEST_VAR", "hello")

	tests := []struct {
		input string
		want  string
	}{
		{"${TEST_VAR}", "hello"},
		{"prefix-${TEST_VAR}-suffix", "prefix-hello-suffix"},
		{"${NONEXISTENT}", "${NONEXISTENT}"},
		{"no vars here", "no vars here"},
		{"", ""},
	}
	for _, tt := range tests {
		got := expandEnv(tt.input)
		if got != tt.want {
			t.Errorf("expandEnv(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestStateDataDirExplicit(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.State.DataDir != "/var/lib/opentalon" {
		t.Errorf("data_dir = %q, want /var/lib/opentalon", cfg.State.DataDir)
	}
}

func TestStateDataDirDefault(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	want := home + "/.opentalon"
	if cfg.State.DataDir != want {
		t.Errorf("data_dir = %q, want %q", cfg.State.DataDir, want)
	}
}

func TestStateDataDirEnvSubstitution(t *testing.T) {
	t.Setenv("OPENTALON_DATA_DIR", "/custom/data")
	yaml := `
models:
  providers: {}
state:
  data_dir: "${OPENTALON_DATA_DIR}"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.State.DataDir != "/custom/data" {
		t.Errorf("data_dir = %q, want /custom/data", cfg.State.DataDir)
	}
}

func TestStateDBDSNEnvSubstitution(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:pass@host:5432/db")
	yaml := `
models:
  providers: {}
state:
  data_dir: ""
  db:
    driver: postgres
    dsn: "${DATABASE_URL}"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.State.DB.DSN != "postgres://user:pass@host:5432/db" {
		t.Errorf("db.dsn = %q, want expanded DSN", cfg.State.DB.DSN)
	}
}

func TestResolveStateDataDirAbsoluteUnchanged(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}
	got := ResolveStateDataDir(cfg, "/any/path/config.yaml")
	if got != "/var/lib/opentalon" {
		t.Errorf("ResolveStateDataDir = %q, want /var/lib/opentalon", got)
	}
}

func TestResolveStateDataDirRelativeToConfigDir(t *testing.T) {
	yaml := `
models:
  providers: {}
state:
  data_dir: opentalon-data
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join("/etc", "opentalon", "config.yaml")
	want := filepath.Clean(filepath.Join("/etc", "opentalon", "opentalon-data"))
	got := ResolveStateDataDir(cfg, configFile)
	if got != want {
		t.Errorf("ResolveStateDataDir = %q, want %q", got, want)
	}
}

func TestResolveStateDataDirDotMeansConfigDir(t *testing.T) {
	yaml := `
models:
  providers: {}
state:
  data_dir: .
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join("/data", "opentalon", "config.yaml")
	want := filepath.Clean(filepath.Join("/data", "opentalon"))
	got := ResolveStateDataDir(cfg, configFile)
	if got != want {
		t.Errorf("ResolveStateDataDir = %q, want %q", got, want)
	}
}

func TestLoadFromFile(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/config.yaml"
	if err := os.WriteFile(path, []byte(testYAML), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models.Providers) != 4 {
		t.Errorf("expected 4 providers, got %d", len(cfg.Models.Providers))
	}
}

func TestLoadFileNotFound(t *testing.T) {
	_, err := Load("/nonexistent/config.yaml")
	if err == nil {
		t.Error("expected error for missing file")
	}
}

func TestParseModelDefinitionFields(t *testing.T) {
	cfg, err := Parse([]byte(testYAML))
	if err != nil {
		t.Fatal(err)
	}
	ovh := cfg.Models.Providers["ovh"].Models[0]
	if ovh.Name != "GPT OSS 120B" {
		t.Errorf("name = %q, want GPT OSS 120B", ovh.Name)
	}
	if !ovh.Reasoning {
		t.Error("reasoning should be true")
	}
	if len(ovh.InputTypes) != 1 || ovh.InputTypes[0] != "text" {
		t.Errorf("input types = %v, want [text]", ovh.InputTypes)
	}
	if ovh.MaxTokens != 131072 {
		t.Errorf("max_tokens = %d, want 131072", ovh.MaxTokens)
	}
	if ovh.Cost.Output != 0.44 {
		t.Errorf("cost.output = %f, want 0.44", ovh.Cost.Output)
	}
}

func TestParseEmptyConfig(t *testing.T) {
	cfg, err := Parse([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models.Providers) != 0 {
		t.Errorf("expected empty providers")
	}
	home, _ := os.UserHomeDir()
	want := home + "/.opentalon"
	if cfg.State.DataDir != want {
		t.Errorf("default data_dir = %q, want %q", cfg.State.DataDir, want)
	}
}

func TestExpandEnvMultipleVars(t *testing.T) {
	t.Setenv("VAR_A", "aaa")
	t.Setenv("VAR_B", "bbb")
	got := expandEnv("${VAR_A}-${VAR_B}")
	if got != "aaa-bbb" {
		t.Errorf("expandEnv = %q, want aaa-bbb", got)
	}
}

func TestParseOrchestratorRules(t *testing.T) {
	yaml := `
models:
  providers: {}
orchestrator:
  rules:
    - "Never send PII to external plugins"
    - "All financial data must stay internal"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Orchestrator.Rules) != 2 {
		t.Errorf("expected 2 rules, got %d", len(cfg.Orchestrator.Rules))
	}
	if cfg.Orchestrator.Rules[0] != "Never send PII to external plugins" {
		t.Errorf("rule[0] = %q", cfg.Orchestrator.Rules[0])
	}
}

func TestParseOrchestratorNoRules(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Orchestrator.Rules) != 0 {
		t.Errorf("expected 0 rules when omitted, got %d", len(cfg.Orchestrator.Rules))
	}
}

func TestParseChannels(t *testing.T) {
	t.Setenv("SLACK_APP_TOKEN", "xapp-test")
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-test")

	yaml := `
models:
  providers: {}
channels:
  my-slack:
    enabled: true
    plugin: "./plugins/opentalon-slack"
    config:
      app_token: "${SLACK_APP_TOKEN}"
      bot_token: "${SLACK_BOT_TOKEN}"
  my-telegram:
    enabled: true
    plugin: "grpc://telegram.internal:9001"
    config:
      bot_token: "static-token"
  disabled-channel:
    enabled: false
    plugin: "docker://ghcr.io/opentalon/plugin-x:latest"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Channels) != 3 {
		t.Fatalf("expected 3 channels, got %d", len(cfg.Channels))
	}

	slack := cfg.Channels["my-slack"]
	if !slack.Enabled {
		t.Error("my-slack should be enabled")
	}
	if slack.Plugin != "./plugins/opentalon-slack" {
		t.Errorf("slack plugin = %q", slack.Plugin)
	}
	if slack.Config["app_token"] != "xapp-test" {
		t.Errorf("slack app_token = %q, want xapp-test", slack.Config["app_token"])
	}
	if slack.Config["bot_token"] != "xoxb-test" {
		t.Errorf("slack bot_token = %q, want xoxb-test", slack.Config["bot_token"])
	}

	tg := cfg.Channels["my-telegram"]
	if tg.Plugin != "grpc://telegram.internal:9001" {
		t.Errorf("telegram plugin = %q", tg.Plugin)
	}

	disabled := cfg.Channels["disabled-channel"]
	if disabled.Enabled {
		t.Error("disabled-channel should be disabled")
	}
}

func TestParseChannelsEnvInPlugin(t *testing.T) {
	t.Setenv("MY_PLUGIN_HOST", "myhost.internal")
	yaml := `
models:
  providers: {}
channels:
  dynamic:
    enabled: true
    plugin: "grpc://${MY_PLUGIN_HOST}:9001"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Channels["dynamic"].Plugin != "grpc://myhost.internal:9001" {
		t.Errorf("plugin = %q, want grpc://myhost.internal:9001", cfg.Channels["dynamic"].Plugin)
	}
}

func TestParseNoChannels(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Channels) != 0 {
		t.Errorf("expected 0 channels when omitted, got %d", len(cfg.Channels))
	}
}

func TestParseChannelAllModes(t *testing.T) {
	yaml := `
models:
  providers: {}
channels:
  binary:
    enabled: true
    plugin: "./plugins/my-plugin"
  grpc:
    enabled: true
    plugin: "grpc://host:9001"
  docker:
    enabled: true
    plugin: "docker://img:tag"
  webhook:
    enabled: true
    plugin: "https://example.com/hook"
  websocket:
    enabled: true
    plugin: "wss://ws.example.com/ch"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Channels) != 5 {
		t.Fatalf("expected 5 channels, got %d", len(cfg.Channels))
	}
}

func TestParsePlugins(t *testing.T) {
	t.Setenv("GITLAB_TOKEN", "glpat-test")
	yaml := `
models:
  providers: {}
plugins:
  gitlab:
    enabled: true
    plugin: "./plugins/opentalon-gitlab"
    config:
      token: "${GITLAB_TOKEN}"
      url: "https://gitlab.company.com"
  jira:
    enabled: true
    plugin: "grpc://jira-plugin.internal:9002"
  disabled-plug:
    enabled: false
    plugin: "./plugins/old-plugin"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Plugins) != 3 {
		t.Fatalf("expected 3 plugins, got %d", len(cfg.Plugins))
	}

	gl := cfg.Plugins["gitlab"]
	if !gl.Enabled {
		t.Error("gitlab should be enabled")
	}
	if gl.Plugin != "./plugins/opentalon-gitlab" {
		t.Errorf("gitlab plugin = %q", gl.Plugin)
	}
	if gl.Config["token"] != "glpat-test" {
		t.Errorf("gitlab token = %q, want glpat-test", gl.Config["token"])
	}
	if gl.Config["url"] != "https://gitlab.company.com" {
		t.Errorf("gitlab url = %q", gl.Config["url"])
	}

	jira := cfg.Plugins["jira"]
	if jira.Plugin != "grpc://jira-plugin.internal:9002" {
		t.Errorf("jira plugin = %q", jira.Plugin)
	}

	disabled := cfg.Plugins["disabled-plug"]
	if disabled.Enabled {
		t.Error("disabled-plug should be disabled")
	}
}

func TestParsePluginsWithGitHub(t *testing.T) {
	yaml := `
models:
  providers: {}
plugins:
  example-plugin:
    enabled: true
    github: "owner/example-repo"
    ref: "main"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Plugins["example-plugin"]
	if p.GitHub != "owner/example-repo" || p.Ref != "main" {
		t.Errorf("github = %q, ref = %q", p.GitHub, p.Ref)
	}
}

func TestParsePluginHTTPPort(t *testing.T) {
	yaml := `
models:
  providers: {}
plugins:
  agents:
    enabled: true
    plugin: "./agents"
    expose_http: true
    http_port: 8084
  legacy:
    enabled: true
    plugin: "./legacy"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Plugins["agents"]; !p.ExposeHTTP || p.HTTPPort != 8084 {
		t.Errorf("agents: expose_http = %v, http_port = %d; want true, 8084", p.ExposeHTTP, p.HTTPPort)
	}
	// Unset http_port defaults to 0 (inherit the host env, as before).
	if p := cfg.Plugins["legacy"]; p.HTTPPort != 0 {
		t.Errorf("legacy http_port = %d; want 0 when omitted", p.HTTPPort)
	}
}

func TestParseNoPlugins(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Plugins) != 0 {
		t.Errorf("expected 0 plugins when omitted, got %d", len(cfg.Plugins))
	}
}

func TestParseSchedulerJobs(t *testing.T) {
	yaml := `
models:
  providers: {}
scheduler:
  jobs:
    - name: "violation-check"
      interval: "1h"
      action: "content__check_violations"
      notify_channel: "whatsapp"
    - name: "daily-report"
      interval: "24h"
      action: "reports__generate"
      args:
        format: "summary"
      enabled: false
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Scheduler.Jobs) != 2 {
		t.Fatalf("expected 2 jobs, got %d", len(cfg.Scheduler.Jobs))
	}

	job := cfg.Scheduler.Jobs[0]
	if job.Name != "violation-check" {
		t.Errorf("job name = %q", job.Name)
	}
	if job.Interval != "1h" {
		t.Errorf("job interval = %q", job.Interval)
	}
	if job.Action != "content__check_violations" {
		t.Errorf("job action = %q", job.Action)
	}
	if job.NotifyChannel != "whatsapp" {
		t.Errorf("job notify_channel = %q", job.NotifyChannel)
	}
	if job.Enabled != nil {
		t.Error("enabled should be nil (defaults to true)")
	}

	job2 := cfg.Scheduler.Jobs[1]
	if job2.Enabled == nil || *job2.Enabled != false {
		t.Error("daily-report should be explicitly disabled")
	}
	if job2.Args["format"] != "summary" {
		t.Errorf("job2 args format = %q", job2.Args["format"])
	}
}

func TestParseSchedulerApprovers(t *testing.T) {
	yaml := `
models:
  providers: {}
scheduler:
  approvers: ["admin@company.com", "ops-lead@company.com"]
  max_jobs_per_user: 5
  jobs:
    - name: "check"
      interval: "1h"
      action: "a.b"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Scheduler.Approvers) != 2 {
		t.Fatalf("expected 2 approvers, got %d", len(cfg.Scheduler.Approvers))
	}
	if cfg.Scheduler.Approvers[0] != "admin@company.com" {
		t.Errorf("approver[0] = %q", cfg.Scheduler.Approvers[0])
	}
	if cfg.Scheduler.Approvers[1] != "ops-lead@company.com" {
		t.Errorf("approver[1] = %q", cfg.Scheduler.Approvers[1])
	}
	if cfg.Scheduler.MaxJobsPerUser != 5 {
		t.Errorf("max_jobs_per_user = %d", cfg.Scheduler.MaxJobsPerUser)
	}
}

func TestParseSchedulerNoApprovers(t *testing.T) {
	yaml := `
models:
  providers: {}
scheduler:
  jobs:
    - name: "check"
      interval: "1h"
      action: "a.b"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Scheduler.Approvers) != 0 {
		t.Errorf("expected no approvers, got %d", len(cfg.Scheduler.Approvers))
	}
	if cfg.Scheduler.MaxJobsPerUser != 0 {
		t.Errorf("max_jobs_per_user should default to 0, got %d", cfg.Scheduler.MaxJobsPerUser)
	}
}

func TestParseSchedulerNoJobs(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Scheduler.Jobs) != 0 {
		t.Errorf("expected 0 jobs when omitted, got %d", len(cfg.Scheduler.Jobs))
	}
}

func TestParseRequestPackagesSkills(t *testing.T) {
	yaml := `
models:
  providers: {}
request_packages:
  default_skill_github: openclaw/skills
  default_skill_ref: main
  skills:
    - jira-create-issue
    - slack-send
    - name: custom-skill
      github: myorg/my-skills
      ref: v1
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	rp := cfg.RequestPackages
	if rp.DefaultSkillGitHub != "openclaw/skills" || rp.DefaultSkillRef != "main" {
		t.Errorf("default_skill_github = %q, default_skill_ref = %q", rp.DefaultSkillGitHub, rp.DefaultSkillRef)
	}
	if len(rp.Skills) != 3 {
		t.Fatalf("expected 3 skills, got %d", len(rp.Skills))
	}
	if rp.Skills[0].Name != "jira-create-issue" || rp.Skills[0].GitHub != "" {
		t.Errorf("skill[0] = name %q github %q", rp.Skills[0].Name, rp.Skills[0].GitHub)
	}
	if rp.Skills[1].Name != "slack-send" {
		t.Errorf("skill[1].Name = %q", rp.Skills[1].Name)
	}
	if rp.Skills[2].Name != "custom-skill" || rp.Skills[2].GitHub != "myorg/my-skills" || rp.Skills[2].Ref != "v1" {
		t.Errorf("skill[2] = name %q github %q ref %q", rp.Skills[2].Name, rp.Skills[2].GitHub, rp.Skills[2].Ref)
	}
}

func TestParseLuaPlugins(t *testing.T) {
	yaml := `
models:
  providers: {}
lua:
  scripts_dir: ./scripts
  default_github: opentalon/lua-plugins
  default_ref: master
  plugins:
    - hello-world
    - name: custom-lua
      github: myorg/my-lua-plugins
      ref: main
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Lua == nil {
		t.Fatal("expected lua config")
	}
	if cfg.Lua.ScriptsDir != "./scripts" {
		t.Errorf("scripts_dir = %q", cfg.Lua.ScriptsDir)
	}
	if cfg.Lua.DefaultGitHub != "opentalon/lua-plugins" || cfg.Lua.DefaultRef != "master" {
		t.Errorf("default_github = %q, default_ref = %q", cfg.Lua.DefaultGitHub, cfg.Lua.DefaultRef)
	}
	if len(cfg.Lua.Plugins) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(cfg.Lua.Plugins))
	}
	if cfg.Lua.Plugins[0].Name != "hello-world" || cfg.Lua.Plugins[0].GitHub != "" {
		t.Errorf("plugin[0] = name %q github %q", cfg.Lua.Plugins[0].Name, cfg.Lua.Plugins[0].GitHub)
	}
	if cfg.Lua.Plugins[1].Name != "custom-lua" || cfg.Lua.Plugins[1].GitHub != "myorg/my-lua-plugins" || cfg.Lua.Plugins[1].Ref != "main" {
		t.Errorf("plugin[1] = name %q github %q ref %q", cfg.Lua.Plugins[1].Name, cfg.Lua.Plugins[1].GitHub, cfg.Lua.Plugins[1].Ref)
	}
}

func TestParseMetricsEnabled(t *testing.T) {
	yaml := `
models:
  providers: {}
metrics:
  enabled: true
  addr: ":9090"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Metrics.Enabled {
		t.Error("Metrics.Enabled = false, want true")
	}
	if cfg.Metrics.Addr != ":9090" {
		t.Errorf("Metrics.Addr = %q, want :9090", cfg.Metrics.Addr)
	}
}

func TestParseMetricsEnabledDefaultAddr(t *testing.T) {
	yaml := `
models:
  providers: {}
metrics:
  enabled: true
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Addr != ":2112" {
		t.Errorf("Metrics.Addr = %q, want :2112", cfg.Metrics.Addr)
	}
}

func TestParseMetricsDisabled(t *testing.T) {
	yaml := `
models:
  providers: {}
metrics:
  enabled: false
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Enabled {
		t.Error("Metrics.Enabled = true, want false")
	}
	if cfg.Metrics.Addr != "" {
		t.Errorf("Metrics.Addr = %q, want empty", cfg.Metrics.Addr)
	}
}

func TestParseMetricsOmitted(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Enabled {
		t.Error("Metrics.Enabled = true, want false (zero value)")
	}
	if cfg.Metrics.Addr != "" {
		t.Errorf("Metrics.Addr = %q, want empty (zero value)", cfg.Metrics.Addr)
	}
}

func TestParseMetricsAddrEnvSubstitution(t *testing.T) {
	t.Setenv("METRICS_ADDR", ":9091")
	yaml := `
models:
  providers: {}
metrics:
  enabled: true
  addr: "${METRICS_ADDR}"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics.Addr != ":9091" {
		t.Errorf("Metrics.Addr = %q, want :9091", cfg.Metrics.Addr)
	}
}

func TestParseHealthDefault(t *testing.T) {
	yaml := `
models:
  providers: {}
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Health.Addr != ":8086" {
		t.Errorf("Health.Addr = %q, want :8086", cfg.Health.Addr)
	}
}

func TestParseHealthCustomAddr(t *testing.T) {
	yaml := `
models:
  providers: {}
health:
  addr: ":9999"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Health.Addr != ":9999" {
		t.Errorf("Health.Addr = %q, want :9999", cfg.Health.Addr)
	}
}

func TestParseHealthAddrEnvSubstitution(t *testing.T) {
	t.Setenv("HEALTH_ADDR", ":7777")
	yaml := `
models:
  providers: {}
health:
  addr: "${HEALTH_ADDR}"
`
	cfg, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Health.Addr != ":7777" {
		t.Errorf("Health.Addr = %q, want :7777", cfg.Health.Addr)
	}
}

func TestParseToolErrorHandling(t *testing.T) {
	cfg, err := Parse([]byte(`
orchestrator:
  tool_error_handling:
    loop_cap_per_turn: 4
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Orchestrator.ToolErrorHandling.LoopCapPerTurn; got != 4 {
		t.Errorf("LoopCapPerTurn = %d, want 4", got)
	}
}

func TestParseConfirmation(t *testing.T) {
	cfg, err := Parse([]byte(`
orchestrator:
  confirmation:
    plugin: planner
    action: check_confirmation
    classifier_enabled: true
`))
	if err != nil {
		t.Fatal(err)
	}
	want := ConfirmationConfig{Plugin: "planner", Action: "check_confirmation", ClassifierEnabled: true}
	if got := cfg.Orchestrator.Confirmation; got != want {
		t.Errorf("Confirmation = %+v, want %+v", got, want)
	}
}

func TestParseRejectsUnknownKeys(t *testing.T) {
	cases := []struct {
		name, yaml, key string
		line            int
	}{
		{"top level", `routing:
  primary: a/b
extra: 1
`, "extra", 3},
		{"nested block", `orchestrator:
  subprocess:
    enabled: true
    max_dept: 2
`, "max_dept", 4},
		{"list entry", `orchestrator:
  content_preparers:
    - plugin: p
      action: prepare
      argkey: text
`, "argkey", 5},
		{"catalog entry", `models:
  catalog:
    a/b:
      weight: 2
`, "weight", 4},
		{"provider entry", `models:
  providers:
    p:
      api: openai-completions
      base: http://localhost
`, "base", 5},
		{"provider model", `models:
  providers:
    p:
      models:
        - id: m
          alias: fast
`, "alias", 6},
		{"provider retry", `models:
  providers:
    p:
      retry:
        attempts: 2
`, "attempts", 5},
		{"cost settings", `models:
  providers:
    p:
      models:
        - id: m
          cost:
            input: 1
            outptu: 2
`, "outptu", 8},
		{"decider cost settings", `models:
  deciders:
    d:
      backend: jev
      cost:
        cache: 1
`, "cache", 6},
		{"lua plugin entry", `lua:
  plugins:
    - name: a
      branch: main
`, "branch", 4},
		{"skill entry", `request_packages:
  skills:
    - name: a
      tag: v1
`, "tag", 4},
		{"confirmation under the pipeline block", `orchestrator:
  pipeline:
    confirmation_plugin: planner
`, "pipeline", 2},
		{"tool error handling under the preparer block", `orchestrator:
  preparer:
    tool_error_handling:
      loop_cap_per_turn: 1
`, "preparer", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if err == nil {
				t.Fatal("Parse accepted an unknown key")
			}
			if want := fmt.Sprintf("line %d: field %s not found", c.line, c.key); !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
		})
	}
}

func TestParseRejectsASecondDocument(t *testing.T) {
	for name, input := range map[string]string{
		"unknown key": "orchestrator: {}\n---\nextra: true\n",
		"retired key": "orchestrator: {}\n---\norchestrator:\n  confirmation_classifier_enabled: true\n",
		"known key":   "orchestrator: {}\n---\norchestrator: {}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(input))
			if err == nil || !strings.Contains(err.Error(), "line 2: a second YAML document") {
				t.Errorf("err = %v, want the second document named at line 2", err)
			}
		})
	}
}

func TestParseAcceptsADocumentStartMarker(t *testing.T) {
	cfg, err := Parse([]byte("---\norchestrator:\n  confirmation:\n    plugin: p\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.Orchestrator.Confirmation.Plugin != "p" {
		t.Errorf("confirmation plugin = %q, want p", cfg.Orchestrator.Confirmation.Plugin)
	}
}

func TestParseRejectsAnAnchorThatMergesItself(t *testing.T) {
	_, err := Parse([]byte(`models:
  providers:
    p: &p
      unexpected: true
      <<: *p
`))
	if err == nil || !strings.Contains(err.Error(), "anchor 'p' value contains itself") {
		t.Errorf("err = %v, want the anchor named as containing itself", err)
	}
}

// A duplicate key stops yaml.v3 before it reaches the alias, so the key check
// meets the anchor that merges itself on its own.
func TestParseRejectsADuplicateKeyBesideAnAnchorThatMergesItself(t *testing.T) {
	_, err := Parse([]byte(`models:
  providers:
    p: &p
      unexpected: true
      <<: *p
      unexpected: false
`))
	if err == nil || !strings.Contains(err.Error(), `line 6: mapping key "unexpected" already defined at line 4`) {
		t.Errorf("err = %v, want the duplicate key named", err)
	}
}

func TestParseChecksTheKeysAMergeBringsIn(t *testing.T) {
	for _, c := range []struct{ name, yaml, want string }{
		{"merge into a map", `plugins:
  <<: {p: {enabled: true}}
  q: {}
`, ""},
		{"setting merged into a map entry", `plugins:
  <<: {p: {enabld: true}}
`, "line 2: field enabld not found in type config.PluginConfig"},
		{"merge sequence", `orchestrator:
  <<: [{max_concurrent_sessions: 2}, {max_sessions: 3}]
`, "line 2: field max_sessions not found in type config.OrchestratorConfig"},
		{"merged map entry under a numeric name the map also sets", `plugins:
  1: {}
  <<: {1: {enabld: true}}
`, "line 3: field enabld not found in type config.PluginConfig"},
		{"merged provider setting the provider also sets", `models:
  providers:
    p:
      retry: {max_attempts: 3}
      <<: {retry: {max_attempt: 2}}
`, "line 5: field max_attempt not found in type config.RetryConfig"},
		{"merged setting the block also sets", `orchestrator:
  repair: {enabled: true}
  <<: {repair: {enabeld: true}}
`, "line 3: field enabeld not found in type config.RepairOrchestratorConfig"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse([]byte(c.yaml))
			if c.want == "" && err != nil {
				t.Fatalf("Parse rejected the merge: %v", err)
			}
			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}

// TestParseTakesAnyKeyInDataMaps: the keys of these maps are names, not
// settings.
func TestParseTakesAnyKeyInDataMaps(t *testing.T) {
	_, err := Parse([]byte(`
models:
  providers:
    any-provider:
      api: openai-completions
      headers:
        X-Any: v
      models:
        - id: any-model
          features: [tools]
  catalog:
    any-provider/any-model: {}
  deciders:
    any-decider:
      backend: jev
plugins:
  any-plugin:
    config:
      any_setting: v
      nested:
        any_key: v
channels:
  any-channel:
    config:
      any_setting: v
scheduler:
  jobs:
    - name: j
      action: a.b
      args:
        any_arg: v
request_packages:
  inline:
    - plugin: p
      mcp:
        server: s
        headers:
          X-Any: v
        context_headers:
          any_arg: X-Any
      packages:
        - action: a
          headers:
            X-Any: v
profiles:
  who_am_i:
    extra_headers:
      X-Any: v
    metadata_headers:
      any_key: X-Any
  groups:
    any-group:
      plugins: [p]
orchestrator:
  prompt_overrides:
    any_prompt: text
event_webhook:
  url: http://localhost
  headers:
    X-Any: v
`))
	if err != nil {
		t.Fatalf("Parse rejected a data key: %v", err)
	}
}

// TestParseTakesAMergeKeyInASectionThatDecodesItself: "<<" is YAML's merge
// key, not a setting.
func TestParseTakesAMergeKeyInASectionThatDecodesItself(t *testing.T) {
	cfg, err := Parse([]byte(`
models:
  providers:
    p:
      models:
        - id: a
          features: [tools]
          cost: &cost
            input: 1
        - id: b
          features: [tools]
          cost:
            <<: *cost
            output: 2
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Models.Providers["p"].Models[1].Cost; got.Input != 1 || got.Output != 2 {
		t.Errorf("merged cost = %+v, want input 1 and output 2", got)
	}
}

func TestExpandEnvInProfilesWhoAmIURL(t *testing.T) {
	t.Setenv("WHOAMI_BASE", "https://identity.example.com")

	cfg, err := Parse([]byte(`
profiles:
  who_am_i:
    url: "${WHOAMI_BASE}/whoami"
`))
	if err != nil {
		t.Fatal(err)
	}

	// Before this was wired up, profiles sat outside every expansion path: the
	// literal reached the HTTP client and failed on the first verification with
	// `unsupported protocol scheme ""`, while start-up looked healthy.
	if got, want := cfg.Profiles.WhoAmI.URL, "https://identity.example.com/whoami"; got != want {
		t.Errorf("who_am_i.url = %q, want %q", got, want)
	}
}

func TestUnresolvedEnvIsCollectedAndCleared(t *testing.T) {
	//nolint:errcheck // deliberately absent for this test
	os.Unsetenv("DEFINITELY_NOT_SET_A")
	//nolint:errcheck // deliberately absent for this test
	os.Unsetenv("DEFINITELY_NOT_SET_B")

	if _, err := Parse([]byte(`
redis:
  redis_url: "${DEFINITELY_NOT_SET_A}"
profiles:
  who_am_i:
    url: "${DEFINITELY_NOT_SET_B}"
`)); err != nil {
		t.Fatal(err)
	}

	// Parse reports and clears, so a second Parse does not inherit the first
	// one's names. Anything left here would mean the warning drifts across
	// loads and blames the wrong config.
	if names := takeUnresolvedEnv(); len(names) != 0 {
		t.Errorf("collector should be empty after Parse reported, got %v", names)
	}
}

func TestUnresolvedEnvNamesAreSortedAndDeduped(t *testing.T) {
	unresolvedMu.Lock()
	unresolvedEnv = map[string]struct{}{}
	unresolvedMu.Unlock()

	noteUnresolvedEnv("ZEBRA")
	noteUnresolvedEnv("ALPHA")
	noteUnresolvedEnv("ZEBRA")

	got := takeUnresolvedEnv()
	if len(got) != 2 || got[0] != "ALPHA" || got[1] != "ZEBRA" {
		t.Errorf("takeUnresolvedEnv() = %v, want [ALPHA ZEBRA]", got)
	}
}

func TestParseProviderHeaders(t *testing.T) {
	t.Setenv("LLM_ACCESS_TOKEN", "tok-123")
	t.Setenv("EMPTY_TOKEN", "")
	cfg, err := Parse([]byte(`
models:
  providers:
    gateway:
      base_url: "https://llm.example.com/v1"
      api: openai-completions
      models:
        - id: m
          features: [tools]
      headers:
        cf-access-token: "${LLM_ACCESS_TOKEN}"
        X-Prefix: "Token ${LLM_ACCESS_TOKEN}"
        X-Empty: "${EMPTY_TOKEN}"
        X-Literal: "plain"
    plain:
      api: openai-completions
      models:
        - id: m
          features: [tools]
`))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Models.Providers["gateway"].Headers
	want := ProviderHeaders{
		"cf-access-token": "tok-123",
		"X-Prefix":        "Token tok-123",
		"X-Empty":         "", // kept in config; the provider does not send it
		"X-Literal":       "plain",
	}
	if len(got) != len(want) {
		t.Fatalf("headers = %d entries, want %d", len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("headers[%q] = %q, want %q", k, got[k], v)
		}
	}
	if h := cfg.Models.Providers["plain"].Headers; h != nil {
		t.Errorf("provider without headers: Headers = %d entries, want nil", len(h))
	}
}

func TestParseProviderHeadersUnsetVarKeepsLiteral(t *testing.T) {
	//nolint:errcheck // test cleanup of env var
	os.Unsetenv("OPENTALON_TEST_UNSET_HEADER_VAR")
	cfg, err := Parse([]byte(`
models:
  providers:
    gateway:
      models:
        - id: m
          features: [tools]
      headers:
        cf-access-token: "${OPENTALON_TEST_UNSET_HEADER_VAR}"
`))
	if err != nil {
		t.Fatal(err)
	}
	// Same rule as every other ${VAR} in the config: the literal stays and
	// Parse warns about the unset name.
	if got := cfg.Models.Providers["gateway"].Headers["cf-access-token"]; got != "${OPENTALON_TEST_UNSET_HEADER_VAR}" {
		t.Errorf("unset var: got %q, want the literal kept", got)
	}
}

func TestParseProviderHeadersValidation(t *testing.T) {
	t.Setenv("HEADER_WITH_NEWLINE", "abc\r\nX-Injected: 1")
	cases := []struct {
		name    string
		api     string
		headers string
		wantErr string // "" = must parse
	}{
		{"empty name", "openai-completions", `"": "v"`, "header name must not be empty"},
		{"blank name", "openai-completions", `"  ": "v"`, "header name must not be empty"},
		{"name with space", "openai-completions", `"X Bad": "v"`, `"X Bad" is not a valid HTTP header name`},
		{"name with colon", "openai-completions", `"X-Bad:": "v"`, "is not a valid HTTP header name"},
		{"content-type", "openai-completions", `content-type: text/plain`, `"content-type" is set by OpenTalon itself`},
		{"content-type anthropic", "anthropic-messages", `Content-Type: text/plain`, "is set by OpenTalon itself"},
		{"host", "", `Host: other.example.com`, "is set by OpenTalon itself"},
		{"content-length", "", `Content-Length: "1"`, "is set by OpenTalon itself"},
		{"transfer-encoding", "", `Transfer-Encoding: chunked`, "is set by OpenTalon itself"},
		{"anthropic-version on anthropic", "anthropic-messages", `anthropic-version: "2020-01-01"`, "for the anthropic-messages API"},
		{"anthropic-version on openai is allowed", "openai-completions", `anthropic-version: "2023-06-01"`, ""},
		{"case duplicates", "", "X-Token: a\n        x-token: b", "name the same header"},
		{"control character in value", "", `X-Token: "${HEADER_WITH_NEWLINE}"`, "contains a control character"},
		{"tab in value is allowed", "", `X-Token: "a\tb"`, ""},
		{"authorization is allowed", "openai-completions", `Authorization: "Basic abc"`, ""},
		{"x-api-key is allowed", "anthropic-messages", `x-api-key: "k"`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n    gw:\n      api: \"" + tc.api + "\"\n" +
				"      models:\n        - id: m\n          features: [tools]\n" +
				"      headers:\n        " + tc.headers + "\n"
			_, err := Parse([]byte(yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "models.providers.gw.headers") {
				t.Errorf("error = %q, want it to name the provider and contain %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "X-Injected") || strings.Contains(err.Error(), "text/plain") {
				t.Errorf("error must not echo the header value: %q", err)
			}
		})
	}
}

func TestParseProviderSessionHeader(t *testing.T) {
	cases := []struct {
		name    string
		api     string
		header  string
		headers string
		want    string
		wantErr string // "" = must parse
	}{
		{"valid", "openai-completions", "x-opencode-session", "", "x-opencode-session", ""},
		{"padded is trimmed", "openai-completions", `" x-opencode-session "`, "", "x-opencode-session", ""},
		{"empty is absent", "openai-completions", `""`, "", "", ""},
		{"invalid name", "openai-completions", `"X Bad"`, "", "", "is not a valid HTTP header name"},
		{"content-type", "openai-completions", "content-type", "", "", "is set by OpenTalon itself"},
		{"connection header", "openai-completions", "connection", "", "", "is a connection-level header"},
		{"accept-encoding", "openai-completions", "Accept-Encoding", "", "", "managed by the HTTP client"},
		{"anthropic-version on anthropic", "anthropic-messages", "anthropic-version", "", "", "for the anthropic-messages API"},
		{"same name as a configured header", "openai-completions", "x-opencode-session", "x-opencode-session: abc", "", "name the same header"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n    gw:\n      api: \"" + tc.api + "\"\n" +
				"      models:\n        - id: m\n          features: [tools]\n" +
				"      session_header: " + tc.header + "\n"
			if tc.headers != "" {
				yaml += "      headers:\n        " + tc.headers + "\n"
			}
			cfg, err := Parse([]byte(yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got := cfg.Models.Providers["gw"].SessionHeader; got != tc.want {
					t.Errorf("session_header = %q, want %q", got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "models.providers.gw.session_header") {
				t.Errorf("error = %q, want it to name the provider and contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestProviderHeadersNeverPrinted(t *testing.T) {
	const secret = "s3cr3t-gateway-token-value"
	t.Setenv("LLM_ACCESS_TOKEN", secret)
	cfg, err := Parse([]byte(`
models:
  providers:
    gateway:
      models:
        - id: m
          features: [tools]
      headers:
        cf-access-token: "${LLM_ACCESS_TOKEN}"
`))
	if err != nil {
		t.Fatal(err)
	}
	pc := cfg.Models.Providers["gateway"]
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		for what, v := range map[string]any{"Config": *cfg, "*Config": cfg, "ProviderConfig": pc, "Headers": pc.Headers} {
			out := fmt.Sprintf(verb, v)
			if strings.Contains(out, secret) {
				t.Errorf("%s printed with %s leaks the header value: %s", what, verb, out)
			}
			if !strings.Contains(out, "cf-access-token:[redacted]") {
				t.Errorf("%s printed with %s should still name the header: %s", what, verb, out)
			}
		}
	}
	// The value itself is intact for the code that sends it.
	if pc.Headers["cf-access-token"] != secret {
		t.Errorf("header value = %q, want the expanded secret", pc.Headers["cf-access-token"])
	}
}

func TestParseProviderHeadersConnectionLevelNames(t *testing.T) {
	for _, name := range []string{"Connection", "keep-alive", "Proxy-Connection", "Upgrade", "TE", "Trailer"} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte("models:\n  providers:\n    gw:\n      headers:\n        " + name + ": hop-secret-value\n"))
			if err == nil || !strings.Contains(err.Error(), "is a connection-level header") {
				t.Fatalf("error = %v, want a connection-level rejection", err)
			}
			if strings.Contains(err.Error(), "hop-secret-value") {
				t.Errorf("error leaks the value: %v", err)
			}
		})
	}
}

func TestParseProviderHeadersYAMLErrorsHideValues(t *testing.T) {
	const secret = "yaml-secret-value"
	cases := []struct {
		name    string
		headers string // indented block under "headers:"
		wantErr string
	}{
		{"wrong tag", "\n        X-Token: !!int " + secret, `the value of header "X-Token" must be a string`},
		{"list value", "\n        X-Token: [" + secret + "]", `the value of header "X-Token" must be a string`},
		{"map value", "\n        X-Token: {a: " + secret + "}", `the value of header "X-Token" must be a string`},
		{"headers is a scalar", " " + secret, "headers must be a map"},
		{"headers is a list", "\n        - " + secret, "headers must be a map"},
		{"listed twice", "\n        X-Token: " + secret + "\n        X-Token: " + secret + "2", `header "X-Token" is listed twice`},
		{"name is not a string", "\n        [a, b]: " + secret, "a header name in headers is not a string"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte("models:\n  providers:\n    gw:\n      headers:" + tc.headers + "\n"))
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaks the value: %q", err)
			}
		})
	}
}

func TestParseProviderHeadersScalarKinds(t *testing.T) {
	cfg, err := Parse([]byte(`
models:
  providers:
    gw:
      models:
        - id: m
          features: [tools]
      headers:
        X-Num: 123
        X-Bool: true
        X-Null:
        X-A: &tok shared-value
        X-B: *tok
    none:
      models:
        - id: m
          features: [tools]
      headers:
`))
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.Models.Providers["gw"].Headers
	want := map[string]string{"X-Num": "123", "X-Bool": "true", "X-Null": "", "X-A": "shared-value", "X-B": "shared-value"}
	for k, v := range want {
		if got, ok := h[k]; !ok || got != v {
			t.Errorf("headers[%q] = %q (present %v), want %q", k, got, ok, v)
		}
	}
	if cfg.Models.Providers["none"].Headers != nil {
		t.Error("an empty headers key should decode to nil")
	}
}

func TestParseProviderHeadersRejectsAcceptEncoding(t *testing.T) {
	_, err := Parse([]byte("models:\n  providers:\n    gw:\n      headers:\n        accept-encoding: \"gzip-secret-value\"\n"))
	if err == nil || !strings.Contains(err.Error(), `"accept-encoding" is managed by the HTTP client`) {
		t.Fatalf("error = %v, want Accept-Encoding rejected", err)
	}
	if strings.Contains(err.Error(), "gzip-secret-value") {
		t.Errorf("error leaks the value: %v", err)
	}
}

func TestParseConfig_OrchestratorCallbackLimits(t *testing.T) {
	cfg, err := Parse([]byte("orchestrator:\n  callback_timeout: \"11m\"\n  max_response_bytes: 1048576\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Orchestrator.CallbackTimeout != "11m" {
		t.Errorf("callback_timeout = %q, want 11m", cfg.Orchestrator.CallbackTimeout)
	}
	if cfg.Orchestrator.MaxResponseBytes != 1048576 {
		t.Errorf("max_response_bytes = %d, want 1048576", cfg.Orchestrator.MaxResponseBytes)
	}
}

func TestParsePromptCache(t *testing.T) {
	const priced = "\n      models:\n        - id: claude-x\n          features: [tools]\n          cost: { input: 1, output: 5"
	cases := []struct {
		name    string
		api     string
		fields  string // lines under the provider, after api
		wantErr string // "" = must parse
	}{
		{"yes is not a boolean", "anthropic-messages", "prompt_cache: yes", "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"quoted true is not a boolean", "anthropic-messages", `prompt_cache: "true"`, "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"number is not a boolean", "anthropic-messages", "prompt_cache: 1", "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"null is not a boolean", "anthropic-messages", "prompt_cache: null", "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"~ is not a boolean", "anthropic-messages", "prompt_cache: ~", "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"an empty value is not a boolean", "anthropic-messages", "prompt_cache:", "models.providers.p.prompt_cache: line 5: must be true or false"},
		{"on an openai-completions provider", "openai-completions", "prompt_cache: true", "models.providers.p.prompt_cache: only the anthropic-messages api"},
		{"on a provider without api", "", "prompt_cache: true", "models.providers.p.prompt_cache: only the anthropic-messages api"},
		{"priced model without cache prices", "anthropic-messages", "prompt_cache: true" + priced + " }",
			`models.providers.p: model "claude-x": prompt_cache needs cost.cache_write and cost.cache_read`},
		{"priced model without cache_read", "anthropic-messages", "prompt_cache: true" + priced + ", cache_write: 1.25 }",
			`model "claude-x": prompt_cache needs`},
		{"prices of 0 without cache prices", "anthropic-messages",
			"prompt_cache: true\n      models:\n        - id: claude-x\n          features: [tools]\n          cost: { input: 0, output: 0 }",
			`model "claude-x": prompt_cache needs`},
		{"cache prices set, 0 included", "anthropic-messages", "prompt_cache: true" + priced + ", cache_write: 1.25, cache_read: 0 }", ""},
		{"model without a cost", "anthropic-messages", "prompt_cache: true\n      models:\n        - id: claude-x\n          features: [tools]", ""},
		{"off on an openai-completions provider", "openai-completions", "prompt_cache: false" + priced + " }", ""},
		{"off without cache prices", "anthropic-messages", "prompt_cache: false" + priced + " }", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n    p:\n      api: \"" + tc.api + "\"\n      " + tc.fields + "\n"
			cfg, err := Parse([]byte(yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if cfg != nil {
				t.Error("a failed parse returned a config")
			}
		})
	}
}

func TestParseThinking(t *testing.T) {
	cases := []struct {
		name    string
		api     string
		fields  string // lines under the model, after its id
		wantErr string // "" = must parse
	}{
		{"other value", "anthropic-messages", "thinking: budget",
			`models.providers.p: model "claude-x": thinking must be adaptive, got "budget"`},
		{"on an openai-completions provider", "openai-completions", "thinking: adaptive",
			`models.providers.p: model "claude-x": thinking: adaptive needs the anthropic-messages api`},
		{"on a provider without api", "", "thinking: adaptive",
			`models.providers.p: model "claude-x": thinking: adaptive needs the anthropic-messages api`},
		{"effort outside the five levels", "anthropic-messages", "thinking: adaptive\n          reasoning_effort: ultra",
			`models.providers.p: model "claude-x": reasoning_effort must be low, medium, high, xhigh or max, got "ultra"`},
		{"adaptive with effort max", "anthropic-messages", "thinking: adaptive\n          reasoning_effort: max", ""},
		{"adaptive without effort", "anthropic-messages", "thinking: adaptive", ""},
		{"any effort without thinking", "openai-completions", "reasoning_effort: ultra", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n    p:\n      api: \"" + tc.api + "\"\n      models:\n        - id: claude-x\n          features: [tools]\n          " +
				tc.fields + "\n"
			cfg, err := Parse([]byte(yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if cfg != nil {
				t.Error("a failed parse returned a config")
			}
		})
	}
}

func TestParseModelFeatures(t *testing.T) {
	const noTools = `models.providers.p: model "claude-x": features must include tools`
	cases := []struct {
		name    string
		api     string
		field   string
		want    string
		wantErr string
	}{
		{"absent", "anthropic-messages", "", "", noTools},
		{"null", "anthropic-messages", "features: null", "", noTools},
		{"empty", "anthropic-messages", "features: []", "", noTools},
		{"an unknown name", "anthropic-messages", "features: [tools, inline-tools]", `["tools" "inline-tools"]`, ""},
		{"inline_tools", "anthropic-messages", "features: [tools, inline_tools]", `["tools" "inline_tools"]`, ""},
		{"inline_tools on an openai-completions provider", "openai-completions", "features: [tools, inline_tools]", `["tools" "inline_tools"]`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n    p:\n      api: \"" + tc.api + "\"\n      models:\n        - id: claude-x\n          " + tc.field + "\n"
			cfg, err := Parse([]byte(yaml))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := fmt.Sprintf("%q", cfg.Models.Providers["p"].Models[0].Features); got != tc.want {
				t.Errorf("features = %s, want %s", got, tc.want)
			}
		})
	}
}

// features is a free list of which only tools is read, so an entry naming streaming or images loads.
func TestLoadModelFeaturesNamingStreamingOrImages(t *testing.T) {
	cases := []struct {
		name     string
		features string
		want     string
	}{
		{"streaming", "[streaming, tools]", `["streaming" "tools"]`},
		{"images", "[tools, images]", `["tools" "images"]`},
		{"streaming and images", "[streaming, tools, images]", `["streaming" "tools" "images"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			yaml := "models:\n  providers:\n    p:\n      api: openai-completions\n      models:\n        - id: m\n" +
				"          features: " + tc.features + "\nrouting:\n  primary: p/m\n"
			if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if got := fmt.Sprintf("%q", cfg.Models.Providers["p"].Models[0].Features); got != tc.want {
				t.Errorf("features = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestParsePromptCacheValues(t *testing.T) {
	cfg, err := Parse([]byte(`
models:
  providers:
    anthropic:
      api: anthropic-messages
      prompt_cache: true
      models:
        - id: claude-x
          features: [tools]
          cost: { input: 1, output: 5, cache_write: 1.25, cache_read: 0.1 }
    plain:
      api: anthropic-messages
      models:
        - id: m
          features: [tools]
`))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Models.Providers["anthropic"]
	if !p.PromptCache.Value {
		t.Error("prompt_cache: true was read as false")
	}
	if c := p.Models[0].Cost; c.CacheWrite == nil || *c.CacheWrite != 1.25 || c.CacheRead == nil || *c.CacheRead != 0.1 {
		t.Errorf("cache prices = %v, %v, want 1.25 and 0.1", c.CacheWrite, c.CacheRead)
	}
	if cfg.Models.Providers["plain"].PromptCache.Value {
		t.Error("prompt_cache defaults to true, want false")
	}
}

func TestPromptCacheMarshalsAsBoolean(t *testing.T) {
	const model = "      models:\n        - id: m\n          features: [tools]\n"
	cfg, err := Parse([]byte("models:\n  providers:\n    cached:\n      api: anthropic-messages\n      prompt_cache: true\n" + model +
		"    plain:\n      api: anthropic-messages\n" + model))
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"cached": "prompt_cache: true\n", "plain": "prompt_cache: false\n"} {
		out, err := yaml.Marshal(cfg.Models.Providers[id])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), want) {
			t.Errorf("provider %s marshals as\n%s\nwant a line %q", id, out, want)
		}
	}
}

func TestParseProviderTimeout(t *testing.T) {
	cases := []struct {
		name    string
		field   string
		wantErr string
	}{
		{"absent", "", ""},
		{"a duration", "timeout: 45s", ""},
		{"a quoted duration", `timeout: "1m30s"`, ""},
		{"null", "timeout: null", "models.providers.p.timeout: line 4: must be a duration above 0, such as 45s"},
		{"~", "timeout: ~", "models.providers.p.timeout: line 4: must be a duration above 0, such as 45s"},
		{"an empty value", "timeout:", "models.providers.p.timeout: line 4: must be a duration above 0, such as 45s"},
		{"an empty string", `timeout: ""`, "models.providers.p.timeout: line 4: must be a duration above 0, such as 45s"},
		{"0", "timeout: 0", `models.providers.p.timeout: must be a duration above 0, such as 45s, got "0"`},
		{"0s", "timeout: 0s", `models.providers.p.timeout: must be a duration above 0, such as 45s, got "0s"`},
		{"negative", "timeout: -5s", `models.providers.p.timeout: must be a duration above 0, such as 45s, got "-5s"`},
		{"a number without unit", "timeout: 45", `models.providers.p.timeout: must be a duration above 0, such as 45s, got "45"`},
		{"no duration", "timeout: soon", `models.providers.p.timeout: must be a duration above 0, such as 45s, got "soon"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("models:\n  providers:\n    p:\n      " + tc.field + "\n      api: anthropic-messages\n" +
				"      models:\n        - id: m\n          features: [tools]\n"))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				if cfg != nil {
					t.Error("a failed parse returned a config")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			out, err := yaml.Marshal(cfg.Models.Providers["p"])
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.ReplaceAll(tc.field, `"`, ""); tc.field == "" {
				if strings.Contains(string(out), "timeout") {
					t.Errorf("an absent timeout marshals as\n%s", out)
				}
			} else if !strings.Contains(string(out), want+"\n") {
				t.Errorf("provider marshals as\n%s\nwant a line %q", out, want)
			}
			again, err := Parse([]byte("models:\n  providers:\n    p:\n" + indentLines(string(out), "      ")))
			if err != nil {
				t.Fatalf("the marshalled provider does not parse again: %v\n%s", err, out)
			}
			out2, err := yaml.Marshal(again.Models.Providers["p"])
			if err != nil {
				t.Fatal(err)
			}
			if string(out2) != string(out) {
				t.Errorf("the round trip changed the provider from\n%s\nto\n%s", out, out2)
			}
		})
	}
}

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestParseProviderCurrency(t *testing.T) {
	const lineErr = "models.providers.p.currency: line 4: must be an ISO 4217 code of three upper-case letters, such as USD"
	cases := []struct {
		name    string
		field   string
		want    string
		wantErr string
	}{
		{"absent", "", "", ""},
		{"a code", "currency: USD", "USD", ""},
		{"a quoted code", `currency: "EUR"`, "EUR", ""},
		{"null", "currency: null", "", lineErr},
		{"~", "currency: ~", "", lineErr},
		{"an empty value", "currency:", "", lineErr},
		{"an empty string", `currency: ""`, "", lineErr},
		{"lower case", "currency: usd", "", `models.providers.p.currency: must be an ISO 4217 code of three upper-case letters, such as USD, got "usd"`},
		{"a number", "currency: 840", "", `models.providers.p.currency: must be an ISO 4217 code of three upper-case letters, such as USD, got "840"`},
		{"a sign", "currency: $", "", `models.providers.p.currency: must be an ISO 4217 code of three upper-case letters, such as USD, got "$"`},
		{"four letters", "currency: EURO", "", `models.providers.p.currency: must be an ISO 4217 code of three upper-case letters, such as USD, got "EURO"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("models:\n  providers:\n    p:\n      " + tc.field + "\n      api: anthropic-messages\n" +
				"      models:\n        - id: m\n          features: [tools]\n"))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := cfg.Models.Providers["p"].Currency; got != tc.want {
				t.Errorf("currency = %q, want %q", got, tc.want)
			}
			out, err := yaml.Marshal(cfg.Models.Providers["p"])
			if err != nil {
				t.Fatal(err)
			}
			again, err := Parse([]byte("models:\n  providers:\n    p:\n" + indentLines(string(out), "      ")))
			if err != nil || again.Models.Providers["p"].Currency != tc.want {
				t.Errorf("the marshalled provider parses again with currency %q (%v), want %q\n%s",
					again.Models.Providers["p"].Currency, err, tc.want, out)
			}
		})
	}
}

func TestParseRefusesModelsWithoutNativeToolCalling(t *testing.T) {
	const tools = "\n          features: [tools]"
	cases := []struct {
		name      string
		providers string
		routing   string
		wantErr   string
	}{
		{"an undeclared routing primary",
			"    p:\n      models:\n        - id: a" + tools,
			"  primary: p/b",
			`routing.primary "p/b": model "b" is not declared in models.providers.p.models`},
		{"a primary naming an unconfigured provider",
			"    p:\n      models:\n        - id: a" + tools,
			"  primary: nope/a",
			`routing.primary "nope/a": provider "nope" is not configured in models.providers`},
		{"a primary naming only a provider without model entries",
			"    p:\n      api: openai-completions\n    q:\n      models:\n        - id: a" + tools,
			"  primary: p",
			`routing.primary "p": models.providers.p declares no model entries`},
		{"a fallback without tools next to a valid primary",
			"    p:\n      models:\n        - id: a" + tools + "\n    q:\n      models:\n        - id: b\n          features: [reasoning]",
			"  primary: p/a\n  fallbacks: [q/b]",
			`routing.fallbacks[0] "q/b": model "b" lacks the tools feature`},
		{"a model entry without tools that no reference names",
			"    p:\n      models:\n        - id: a" + tools + "\n        - id: c",
			"  primary: p/a",
			`models.providers.p: model "c": features must include tools`},
		{"an empty primary with a provider without model entries",
			"    p:\n      models:\n        - id: a" + tools + "\n    q:\n      api: openai-completions",
			"",
			`routing.primary "": an empty reference may select provider "q", which declares no model entries`},
		{"a primary and a provider-only fallback resolving to entries with tools",
			"    p:\n      models:\n        - id: a" + tools + "\n    q:\n      models:\n        - id: b\n          features: [reasoning, tools]\n        - id: c" + tools,
			"  primary: p/a\n  fallbacks: [q]",
			""},
	}
	for _, entry := range []struct{ name, yaml string }{
		{"an omitted id", "- features: [tools]"},
		{`id: ""`, `- id: ""` + tools},
	} {
		noID := "\n    q:\n      models:\n        " + entry.yaml
		cases = append(cases,
			struct{ name, providers, routing, wantErr string }{
				"a provider-only primary over an entry with " + entry.name, strings.TrimPrefix(noID, "\n"), "  primary: q",
				`models.providers.q.models[0]: id is empty`},
			struct{ name, providers, routing, wantErr string }{
				"an empty primary over an entry with " + entry.name, strings.TrimPrefix(noID, "\n"), "",
				`models.providers.q.models[0]: id is empty`},
			struct{ name, providers, routing, wantErr string }{
				"a provider-only fallback over an entry with " + entry.name, "    p:\n      models:\n        - id: a" + tools + noID,
				"  primary: p/a\n  fallbacks: [q]",
				`models.providers.q.models[0]: id is empty`},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			yaml := "models:\n  providers:\n" + tc.providers + "\n"
			if tc.routing != "" {
				yaml += "routing:\n" + tc.routing + "\n"
			}
			cfg, err := Parse([]byte(yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			if cfg != nil {
				t.Error("a failed parse returned a config")
			}
		})
	}
}
