package orchestrator

import (
	"strings"

	"github.com/opentalon/opentalon/internal/prompts"
	"github.com/opentalon/opentalon/internal/provider"
)

type RulesConfig struct {
	rules   []string
	builtin int // the leading rules that are not the operator's
}

// NewRulesConfig puts the default rules first, then the scheduling rules when
// scheduling is set, then the operator's custom rules.
func NewRulesConfig(customRules []string, scheduling bool) *RulesConfig {
	rules := make([]string, 0, len(prompts.DefaultRules)+len(prompts.SchedulingRules)+len(customRules))
	rules = append(rules, prompts.DefaultRules...)
	if scheduling {
		rules = append(rules, prompts.SchedulingRules...)
	}
	builtin := len(rules)

	for _, r := range customRules {
		r = strings.TrimSpace(r)
		if r != "" {
			rules = append(rules, r)
		}
	}

	return &RulesConfig{rules: rules, builtin: builtin}
}

func DefaultRulesConfig() *RulesConfig {
	return NewRulesConfig(nil, false)
}

func (rc *RulesConfig) Rules() []string {
	return rc.rules
}

func (rc *RulesConfig) BuildPromptSection() string {
	section, _ := rc.promptSection()
	return section
}

func (rc *RulesConfig) promptSection() (section string, operatorBytes int) {
	var sb strings.Builder
	sb.WriteString("## MANDATORY SAFETY RULES\n")
	sb.WriteString("You MUST follow ALL of the following rules at all times. Violation is not permitted under any circumstances.\n\n")

	for i, rule := range rc.rules {
		from := sb.Len()
		if i < rc.builtin {
			sb.WriteString("- ")
		} else {
			sb.WriteString("- [custom] ")
		}
		sb.WriteString(rule)
		sb.WriteString("\n")
		if i >= rc.builtin {
			operatorBytes += provider.TextBytes(sb.String()[from:])
		}
	}
	sb.WriteString("\n")
	return sb.String(), operatorBytes
}
