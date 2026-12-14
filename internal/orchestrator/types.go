package orchestrator

// Parameter is one declared argument of an Action.
//
// Schema, when a plugin supplies one, is the parameter's full JSON Schema
// fragment as raw JSON text — the object that belongs under
// `properties.<name>`, carrying what Type alone cannot: enum values, array
// item types, nested object shapes, formats, defaults. Every keyword in it
// reaches the model; parameterSchema decides that, and states what "reaches"
// does and does not preserve.
//
// Type is the fallback for plugins that supply no fragment: a JSON Schema
// type name ("integer", "boolean", "array", …), normalised through
// jsonSchemaType so that a plugin declaring nothing, or declaring a name JSON
// Schema does not define, still yields a valid tool schema.
//
// Neither constrains what may travel on the wire. Tool-call arguments are
// map[string]string throughout; the provider layer flattens typed values on
// the way in and each plugin decodes them against its own schema on the way
// out. Both fields describe the argument, they do not carry it.
type Parameter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Type        string `yaml:"type,omitempty"`
	Schema      string `yaml:"schema,omitempty"`
	Required    bool   `yaml:"required"`
}

// AlwaysInclude never bypasses the profile, preparer or user-only filters.
type Action struct {
	Name              string      `yaml:"name"`
	Description       string      `yaml:"description"`
	Parameters        []Parameter `yaml:"parameters,omitempty"`
	InjectContextArgs []string    `yaml:"inject_context_args,omitempty"`
	AuditLog          bool        `yaml:"audit_log,omitempty"`         // if true, log invocation for audit
	UserOnly          bool        `yaml:"user_only,omitempty"`         // if true, hidden from LLM and blocked from LLM-sourced calls
	AlwaysInclude     bool        `yaml:"always_include,omitempty"`    // if true, always in the native tools array, never a catalog entry
	ReadOnly          bool        `yaml:"read_only,omitempty"`         // if true, skip per-call user-confirmation gate (pure query)
	ConfirmationHint  string      `yaml:"confirmation_hint,omitempty"` // how to word this action's confirmation question; see narrateConfirmation
	Companions        []string    `yaml:"companions,omitempty"`        // actions of the same plugin loaded together with this one
	Check             bool        `yaml:"check,omitempty"`             // if true, the plugin can check a call without executing it
}

type PluginCapability struct {
	Name                 string             `yaml:"name"`
	Description          string             `yaml:"description"`
	Actions              []Action           `yaml:"actions"`
	AllowedGroups        []string           `yaml:"allowed_groups,omitempty"`         // empty = unrestricted; when set, only listed groups can use this plugin
	SystemPromptAddition string             `yaml:"system_prompt_addition,omitempty"` // optional text appended to LLM system prompt when this plugin is loaded
	KnowledgeArticles    []KnowledgeArticle `yaml:"knowledge_articles,omitempty"`     // optional per-section knowledge for on-demand retrieval (mcp-knowledge:* in vector store)
	// SupportsCallbacks declares the plugin needs the host to dispatch
	// its actions over ExecuteBidi (bidirectional streaming) so it can
	// invoke other tools/actions through the host orchestrator
	// mid-execution. False (default) means the host uses the unary
	// Execute path — existing plugins unchanged.
	SupportsCallbacks bool `yaml:"supports_callbacks,omitempty"`
}

// KnowledgeArticle is one self-contained reference section a plugin
// contributes for on-demand retrieval (rather than always-on inclusion
// via SystemPromptAddition). The orchestrator forwards these to the vector
// store via sync_actions's knowledge_articles[] field; ask_knowledge then
// fetches just the relevant section.
type KnowledgeArticle struct {
	ID      string   `yaml:"id"`
	Title   string   `yaml:"title"`
	Content string   `yaml:"content"`
	Tags    []string `yaml:"tags,omitempty"`
}

type ToolCall struct {
	ID                 string            `yaml:"id"`
	Plugin             string            `yaml:"plugin"`
	Action             string            `yaml:"action"`
	Args               map[string]string `yaml:"args,omitempty"`
	FromLLM            bool              `yaml:"-"` // yaml:"-": must not be deserializable — prevents LLM from spoofing user-origin calls via YAML injection
	ConfirmationBypass bool              `yaml:"-"` // skip confirmation check (set after user approved a pending tool call)
	// policy is the confirmation gate's policy verdict for this call, carried
	// into executeCall so the call is checked once; nil = not asked yet.
	policy *policyVerdict
}

type ToolResult struct {
	CallID  string `yaml:"call_id"`
	Content string `yaml:"content"`
	// StructuredContent carries the schema-validated JSON payload from tools
	// that emit one alongside their text content (MCP `structuredContent`,
	// spec revision 2025-06+). Stored as raw JSON text; empty when the
	// underlying plugin doesn't produce one.
	StructuredContent string `yaml:"structured_content,omitempty"`
	Error             string `yaml:"error,omitempty"`
	// EventID is the session-event id of the tool_call_result (or
	// tool_call_args_invalid) event executeCall emitted for this result
	// (empty for internal calls or when no event sink is configured).
	// The repair phase stamps it as parent_id on tool_call_repair_invoked
	// so a repair span links back to the failed attempt — mirroring
	// provider.CompletionResponse.EventID for llm_response.
	EventID string `yaml:"-"`
	// ArgsInvalid marks a pre-dispatch argument-validation rejection
	// (executeCall's rejectUnknownArgs path): the tool provably never ran.
	// The repair phase keys on this typed flag — never on error-text
	// matching, which plugin-authored errors emitted after a partial
	// mutation could spoof — because a same-approval re-execution is only
	// safe when the failed attempt cannot have mutated anything.
	ArgsInvalid bool `yaml:"-"`
	// NotRun marks a call answered without running it: a call to a tool that
	// was not loaded, which loads it (answerUnloadedCall). Error carries the
	// answer the model reads, but the call did not fail, so no failed-call
	// count takes it.
	NotRun bool `yaml:"-"`
	// RefusedByCheck marks a call its plugin refused when the call was sent
	// for a check before the confirmation question (CheckExecutor): Error is
	// the refusal and the call was never executed. It is neither NotRun nor
	// ArgsInvalid, so the repair step leaves it alone and an identical repeat
	// is not run again. It counts as a failed call within the turn, not toward
	// the tool's demotion, and the plugin-call observer leaves it out.
	RefusedByCheck bool `yaml:"-"`
	// A field of its own, set while the call's sub-agent waits: ValidateResult and Sanitize truncate Content.
	Suspended *subprocessContinuation `yaml:"-"`
}

// CheckVerdict is a plugin's answer to a check of a call (CheckExecutor).
type CheckVerdict int

const (
	// CheckUnspecified is no verdict: the check could not be answered.
	CheckUnspecified CheckVerdict = iota
	// CheckPassed: the plugin would not refuse the call.
	CheckPassed
	// CheckRefused: the plugin refuses the call for the reason in Kind and
	// Message.
	CheckRefused
)

// CheckResult is a plugin's verdict on a call sent for a check. Kind and
// Message describe a refusal: the kind of error the execution would give
// (e.g. "forbidden", "invalid_argument") and the text its error would carry.
type CheckResult struct {
	Verdict CheckVerdict
	Kind    string
	Message string
}
