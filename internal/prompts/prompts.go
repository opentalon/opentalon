package prompts

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// promptFS holds all .txt files for hashing. Individual vars use //go:embed for
// typed access; this FS is the authoritative source for Hash().
//
//go:embed *.txt
var promptFS embed.FS

// Hash returns the sha256 digest of all prompt files, sorted by filename.
// Cassette metadata stores this value; a mismatch means prompts changed since
// recording and the cassette must be re-recorded.
func Hash() string {
	entries, err := promptFS.ReadDir(".")
	if err != nil {
		panic(fmt.Sprintf("prompts: failed to read embedded FS: %v", err))
	}
	h := sha256.New()
	for _, e := range entries {
		data, err := promptFS.ReadFile(e.Name())
		if err != nil {
			panic(fmt.Sprintf("prompts: failed to read %s: %v", e.Name(), err))
		}
		_, _ = fmt.Fprintf(h, "%s\n", e.Name())
		h.Write(data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

//go:embed orchestrator_preamble.txt
var OrchestratorPreamble string

//go:embed orchestrator_output_format.txt
var OrchestratorOutputFormat string

//go:embed orchestrator_subprocess.txt
var OrchestratorSubprocess string

//go:embed orchestrator_answer_latest.txt
var orchestratorAnswerLatestRaw string

var OrchestratorAnswerLatest = strings.TrimRight(orchestratorAnswerLatestRaw, "\n")

//go:embed orchestrator_empty_reply.txt
var orchestratorEmptyReplyRaw string

var OrchestratorEmptyReply = strings.TrimRight(orchestratorEmptyReplyRaw, "\n")

//go:embed orchestrator_wrong_tool_name.txt
var orchestratorWrongToolNameRaw string

var OrchestratorWrongToolName = strings.TrimRight(orchestratorWrongToolNameRaw, "\n")

//go:embed orchestrator_repeated_call.txt
var orchestratorRepeatedCallRaw string

var OrchestratorRepeatedCall = strings.TrimRight(orchestratorRepeatedCallRaw, "\n")

//go:embed orchestrator_phantom_completion.txt
var orchestratorPhantomCompletionRaw string

var OrchestratorPhantomCompletion = strings.TrimRight(orchestratorPhantomCompletionRaw, "\n")

//go:embed orchestrator_tool_catalog.txt
var orchestratorToolCatalogRaw string

var OrchestratorToolCatalog = strings.TrimRight(orchestratorToolCatalogRaw, "\n")

//go:embed load_tools_continue.txt
var loadToolsContinueRaw string

var LoadToolsContinue = strings.TrimRight(loadToolsContinueRaw, "\n")

//go:embed orchestrator_knowledge_instructions.txt
var orchestratorKnowledgeInstructionsRaw string

// OrchestratorKnowledgeInstructions is the behavior anchor for the always-on
// knowledge catalog the orchestrator renders into the system prompt: it tells
// the model to consult the knowledge base (via ask_knowledge slug/query) before
// asking the user. Trailing newline trimmed so the caller controls spacing.
var OrchestratorKnowledgeInstructions = strings.TrimRight(orchestratorKnowledgeInstructionsRaw, "\n")

//go:embed orchestrator_compaction.txt
var compactionRaw string

var Compaction = strings.TrimRight(compactionRaw, "\n")

//go:embed orchestrator_compaction_tools.txt
var compactionToolsRaw string

var CompactionTools = strings.TrimRight(compactionToolsRaw, "\n")

//go:embed orchestrator_session_title.txt
var sessionTitleRaw string

// SessionTitle is the system prompt the title-generation pass sends to the
// LLM. Output contract: a short title (3–6 words), no quotes, in the
// user's language. Trailing newline trimmed so callers don't have to.
var SessionTitle = strings.TrimRight(sessionTitleRaw, "\n")

// OrchestratorSpokenReply is appended to the per-round system segment of a
// turn the user spoke: it asks for a spoken version of the answer between the
// <spoken> markers.
//
//go:embed orchestrator_spoken_reply.txt
var OrchestratorSpokenReply string

// ConfirmationSpokenQuestion is appended to the confirmation narrator's prompt
// in a spoken turn: it asks for the question as it is asked aloud, between the
// <spoken> markers.
//
//go:embed confirmation_spoken_question.txt
var ConfirmationSpokenQuestion string

//go:embed confirmation_narrate.txt
var confirmationNarrateRaw string

var ConfirmationNarrate = strings.TrimRight(confirmationNarrateRaw, "\n")

//go:embed confirmation_hint.txt
var confirmationHintRaw string

var ConfirmationHint = strings.TrimRight(confirmationHintRaw, "\n")

//go:embed confirmation_subagent_task.txt
var confirmationSubagentTaskRaw string

var ConfirmationSubagentTask = strings.TrimRight(confirmationSubagentTaskRaw, "\n")

//go:embed confirmation_classify.txt
var confirmationClassifyRaw string

// ConfirmationClassify has the placeholders {{action}}, {{args}} and {{reply}}.
var ConfirmationClassify = strings.TrimRight(confirmationClassifyRaw, "\n")

//go:embed tool_call_repair.txt
var toolCallRepairRaw string

var ToolCallRepair = strings.TrimRight(toolCallRepairRaw, "\n")

//go:embed tool_call_repair_request.txt
var toolCallRepairRequestRaw string

var ToolCallRepairRequest = strings.TrimRight(toolCallRepairRequestRaw, "\n")

//go:embed tool_call_repair_approved.txt
var toolCallRepairApprovedRaw string

var ToolCallRepairApproved = strings.TrimRight(toolCallRepairApprovedRaw, "\n")

//go:embed orchestrator_tool_catalog_inline.txt
var orchestratorToolCatalogInlineRaw string

var OrchestratorToolCatalogInline = strings.TrimRight(orchestratorToolCatalogInlineRaw, "\n")

//go:embed subprocess_preamble.txt
var SubprocessPreamble string

//go:embed rules_default.txt
var rulesDefaultRaw string

var DefaultRules = splitLines(rulesDefaultRaw)

//go:embed rules_scheduling.txt
var rulesSchedulingRaw string

var SchedulingRules = splitLines(rulesSchedulingRaw)

//go:embed format_slack.txt
var formatSlackRaw string

var FormatSlack = strings.TrimRight(formatSlackRaw, "\n")

//go:embed format_markdown.txt
var formatMarkdownRaw string

var FormatMarkdown = strings.TrimRight(formatMarkdownRaw, "\n")

//go:embed format_html.txt
var formatHTMLRaw string

var FormatHTML = strings.TrimRight(formatHTMLRaw, "\n")

//go:embed format_telegram.txt
var formatTelegramRaw string

var FormatTelegram = strings.TrimRight(formatTelegramRaw, "\n")

//go:embed format_teams.txt
var formatTeamsRaw string

var FormatTeams = strings.TrimRight(formatTeamsRaw, "\n")

//go:embed format_whatsapp.txt
var formatWhatsAppRaw string

var FormatWhatsApp = strings.TrimRight(formatWhatsAppRaw, "\n")

//go:embed format_discord.txt
var formatDiscordRaw string

var FormatDiscord = strings.TrimRight(formatDiscordRaw, "\n")

//go:embed format_text.txt
var formatTextRaw string

var FormatText = strings.TrimRight(formatTextRaw, "\n")

func splitLines(s string) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// promptSetters maps each built-in prompt's canonical name — its .txt filename
// without the extension — to a function that overrides the corresponding
// exported value, applying the same post-processing the embedded default gets
// (raw, trailing-newline-trimmed, or line-split). ApplyOverrides uses it so
// every built-in prompt is configurable without touching any call site.
var promptSetters = map[string]func(string){
	"orchestrator_preamble":      func(s string) { OrchestratorPreamble = s },
	"orchestrator_output_format": func(s string) { OrchestratorOutputFormat = s },
	"orchestrator_subprocess":    func(s string) { OrchestratorSubprocess = s },
	"orchestrator_answer_latest": func(s string) { OrchestratorAnswerLatest = strings.TrimRight(s, "\n") },
	"orchestrator_empty_reply":   func(s string) { OrchestratorEmptyReply = strings.TrimRight(s, "\n") },
	"orchestrator_wrong_tool_name": func(s string) {
		OrchestratorWrongToolName = strings.TrimRight(s, "\n")
	},
	"orchestrator_repeated_call": func(s string) { OrchestratorRepeatedCall = strings.TrimRight(s, "\n") },
	"orchestrator_phantom_completion": func(s string) {
		OrchestratorPhantomCompletion = strings.TrimRight(s, "\n")
	},
	"orchestrator_tool_catalog": func(s string) { OrchestratorToolCatalog = strings.TrimRight(s, "\n") },
	"load_tools_continue":       func(s string) { LoadToolsContinue = strings.TrimRight(s, "\n") },
	"confirmation_narrate":      func(s string) { ConfirmationNarrate = strings.TrimRight(s, "\n") },
	"confirmation_hint":         func(s string) { ConfirmationHint = strings.TrimRight(s, "\n") },
	"tool_call_repair_request":  func(s string) { ToolCallRepairRequest = strings.TrimRight(s, "\n") },
	"tool_call_repair_approved": func(s string) { ToolCallRepairApproved = strings.TrimRight(s, "\n") },
	"orchestrator_knowledge_instructions": func(s string) {
		OrchestratorKnowledgeInstructions = strings.TrimRight(s, "\n")
	},
	"orchestrator_tool_catalog_inline": func(s string) {
		OrchestratorToolCatalogInline = strings.TrimRight(s, "\n")
	},
	"subprocess_preamble":           func(s string) { SubprocessPreamble = s },
	"orchestrator_compaction":       func(s string) { Compaction = strings.TrimRight(s, "\n") },
	"orchestrator_compaction_tools": func(s string) { CompactionTools = strings.TrimRight(s, "\n") },
	"orchestrator_session_title":    func(s string) { SessionTitle = strings.TrimRight(s, "\n") },
	"orchestrator_spoken_reply":     func(s string) { OrchestratorSpokenReply = s },
	"confirmation_spoken_question":  func(s string) { ConfirmationSpokenQuestion = s },
	"confirmation_subagent_task":    func(s string) { ConfirmationSubagentTask = strings.TrimRight(s, "\n") },
	"confirmation_classify":         func(s string) { ConfirmationClassify = strings.TrimRight(s, "\n") },
	"tool_call_repair":              func(s string) { ToolCallRepair = strings.TrimRight(s, "\n") },
	"rules_default":                 func(s string) { DefaultRules = splitLines(s) },
	"rules_scheduling":              func(s string) { SchedulingRules = splitLines(s) },
	"format_slack":                  func(s string) { FormatSlack = strings.TrimRight(s, "\n") },
	"format_markdown":               func(s string) { FormatMarkdown = strings.TrimRight(s, "\n") },
	"format_html":                   func(s string) { FormatHTML = strings.TrimRight(s, "\n") },
	"format_telegram":               func(s string) { FormatTelegram = strings.TrimRight(s, "\n") },
	"format_teams":                  func(s string) { FormatTeams = strings.TrimRight(s, "\n") },
	"format_whatsapp":               func(s string) { FormatWhatsApp = strings.TrimRight(s, "\n") },
	"format_discord":                func(s string) { FormatDiscord = strings.TrimRight(s, "\n") },
	"format_text":                   func(s string) { FormatText = strings.TrimRight(s, "\n") },
}

// OverridableNames returns the sorted canonical names ApplyOverrides accepts —
// one per built-in prompt. Useful for config validation and documentation.
func OverridableNames() []string {
	names := make([]string, 0, len(promptSetters))
	for name := range promptSetters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ApplyOverrides replaces built-in prompt defaults with values supplied from
// config, keyed by canonical prompt name (the .txt filename without extension).
// Every key present is applied, including an empty value — that blanks the
// prompt, which is how a deployment removes a built-in block it does not want
// (e.g. set "rules_scheduling" to "" where no scheduler plugin is loaded). To
// keep a default, omit its key. Unknown keys are returned (sorted) so the caller
// can warn about typos; applied keys are returned for logging.
//
// It mutates package-level defaults, so call it once at startup before the
// orchestrator serves traffic — it is not safe to run concurrently with prompt
// reads. It does NOT change how plugin / MCP server instructions get appended to
// the system prompt; the orchestrator adds those separately at request time.
func ApplyOverrides(overrides map[string]string) (applied, unknown []string) {
	for name, text := range overrides {
		setter, ok := promptSetters[name]
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		setter(text)
		applied = append(applied, name)
	}
	sort.Strings(applied)
	sort.Strings(unknown)
	return applied, unknown
}

var placeholderPattern = regexp.MustCompile(`\{\{[a-z_]+\}\}`)

func MissingPlaceholders(overrides map[string]string) map[string][]string {
	missing := map[string][]string{}
	for name, text := range overrides {
		builtIn, err := promptFS.ReadFile(name + ".txt")
		if err != nil || text == "" {
			continue
		}
		placeholders := placeholderPattern.FindAllString(string(builtIn), -1)
		sort.Strings(placeholders)
		for _, placeholder := range slices.Compact(placeholders) {
			if !strings.Contains(text, placeholder) {
				missing[name] = append(missing[name], placeholder)
			}
		}
	}
	return missing
}
