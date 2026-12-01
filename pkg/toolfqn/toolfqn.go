// Package toolfqn defines the canonical encoding of a tool's fully-qualified
// name (FQN) — the "<plugin><Separator><action>" string used as the function
// name when a tool is offered to an LLM and as the key under which tools are
// tracked across the orchestrator and its plugins.
//
// The separator is a DOUBLE UNDERSCORE. LLM providers (OpenAI, Anthropic) require
// a function name to match ^[a-zA-Z0-9_-]{1,64}$ (see the provider docs), so the
// separator MUST come from that character set. Split decodes this form only; a
// name with a dot is not a tool name.
package toolfqn

import (
	"fmt"
	"strings"
)

// Separator joins a plugin name and an action name into a tool FQN. It is a
// double underscore because that is the only namespacing character, besides the
// single hyphen/underscore already used inside plugin and action names, that
// satisfies the provider name charset ^[a-zA-Z0-9_-]{1,64}$.
const Separator = "__"

// Join builds the canonical FQN "<plugin><Separator><action>". It does not
// validate its inputs — Split is the validating decoder; callers must pass a
// non-empty plugin and action, since Join("","") would yield "__", which Split
// rejects (Join is therefore not a total inverse of Split for malformed input).
func Join(plugin, action string) string {
	return plugin + Separator + action
}

// Split decodes a tool FQN into its plugin and action parts. Both parts must be
// valid identifiers, which rejects natural-language fragments an LLM might emit.
//
// An action name may itself contain "__" (e.g. the MCP-bridged "depot__create-item",
// whose canonical FQN is "depot__depot__create-item"), so Split cuts at the FIRST
// "__": no plugin name contains "__", so the first occurrence is always the
// plugin/action boundary even when the action itself contains "__".
func Split(s string) (plugin, action string, err error) {
	if i := strings.Index(s, Separator); i > 0 && i < len(s)-len(Separator) {
		plugin, action = s[:i], s[i+len(Separator):]
		if isValidName(plugin) && isValidName(action) {
			return plugin, action, nil
		}
	}

	return "", "", fmt.Errorf("invalid tool name %q", s)
}

// isValidName reports whether s is a syntactically valid plugin or action name.
func isValidName(s string) bool {
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
