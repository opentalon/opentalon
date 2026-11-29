package orchestrator

import (
	"context"
	"encoding/json"

	"github.com/opentalon/opentalon/internal/logger"
)

// ConfirmationConfig is the runtime form of the confirmation check: before a
// call that is not read-only runs, Plugin's Action decides whether the user
// must approve it. ClassifierEnabled has an LLM read a typed reply to the
// question; without it only the Approve and Reject buttons decide.
type ConfirmationConfig struct {
	Plugin            string
	Action            string
	ClassifierEnabled bool
}

// enabled reports whether the confirmation check is configured.
func (c ConfirmationConfig) enabled() bool {
	return c.Plugin != "" && c.Action != ""
}

// classifiesReplies reports whether a typed reply is read by the classifier;
// without the check there is nothing to classify replies for.
func (c ConfirmationConfig) classifiesReplies() bool {
	return c.ClassifierEnabled && c.enabled()
}

// callRequiresConfirmation reports whether executing the call would
// require a user approval: the confirmation gate is configured, the
// action is not read-only, and the confirmation plugin requires
// confirmation for it. This is the shared head of the confirmation
// decision — maybeRequireConfirmation delegates here (after its own
// ConfirmationBypass check and the repair-gated unknown-args skip), and
// the repair phase's consent boundary asks it whether re-executing a
// failed call would need an approval that was never granted.
// checkConfirmationPlugin fails safe — a plugin error reads as "requires
// confirmation", which for repair means "do not repair".
func (o *Orchestrator) callRequiresConfirmation(ctx context.Context, call ToolCall) bool {
	if !o.confirmation.enabled() || o.registry.IsActionReadOnly(call.Plugin, call.Action) {
		return false
	}
	return o.checkConfirmationPlugin(ctx, call)
}

// checkConfirmationPlugin asks the configured confirmation plugin whether a
// call requires user confirmation. Returns true on any error (fail-safe).
func (o *Orchestrator) checkConfirmationPlugin(ctx context.Context, call ToolCall) bool {
	log := logger.FromContext(ctx)
	type stepInfo struct {
		Plugin string `json:"plugin"`
		Action string `json:"action"`
		Name   string `json:"name"`
	}
	stepsJSON, err := json.Marshal([]stepInfo{{Plugin: call.Plugin, Action: call.Action, Name: call.Action}})
	if err != nil {
		log.Warn("confirmation plugin: marshal error, requiring confirmation", "error", err)
		return true
	}
	result := o.executeCall(ctx, ToolCall{
		ID:     "confirmation-check",
		Plugin: o.confirmation.Plugin,
		Action: o.confirmation.Action,
		Args:   map[string]string{"steps": string(stepsJSON)},
	})
	if result.Error != "" {
		log.Warn("confirmation plugin error, requiring confirmation", "error", result.Error)
		return true
	}
	var resp struct {
		RequiresConfirmation bool `json:"requires_confirmation"`
	}
	content := result.StructuredContent
	if content == "" {
		content = result.Content
	}
	if err := json.Unmarshal([]byte(content), &resp); err != nil {
		log.Warn("confirmation plugin: invalid response, requiring confirmation", "error", err, "content", content)
		return true
	}
	log.Debug("confirmation plugin result", "requires_confirmation", resp.RequiresConfirmation)
	return resp.RequiresConfirmation
}
