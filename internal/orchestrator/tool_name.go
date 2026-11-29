package orchestrator

import "github.com/opentalon/opentalon/pkg/toolfqn"

// toolFQN composes a tool's fully-qualified name "<plugin><sep><action>" using
// the canonical separator. It is the single in-package compose site so the
// boundary character lives in exactly one place (pkg/toolfqn). It does not
// validate: callers must pass a non-empty plugin and action (toolfqn.Split
// rejects the degenerate forms Join would otherwise produce, e.g. "plugin__").
func toolFQN(plugin, action string) string {
	return toolfqn.Join(plugin, action)
}

// parseToolName decodes "plugin__action" (canonical) or the legacy "plugin.action"
// into ("plugin", "action"). It delegates to toolfqn.Split, the single decoder,
// which tries the legacy dot form first (split on the last '.') then the canonical
// double-underscore (split on the first "__"). Both separators stay accepted on
// input; only what the orchestrator emits is the canonical "__".
//
// The double-underscore is canonical because LLM providers (OpenAI, Anthropic)
// require a function name to match ^[a-zA-Z0-9_-]{1,64}$, which rejects the dot.
// The dot is tolerated only for backward compatibility: dot-trained LLM output,
// persisted scheduler jobs, and session-history rows composed before the switch.
// An action name may itself contain "__" (e.g. the MCP-bridged "depot__create-item"),
// so the first "__" is the unambiguous plugin/action boundary (no plugin contains "__").
func parseToolName(s string) (plugin, action string, err error) {
	return toolfqn.Split(s)
}
