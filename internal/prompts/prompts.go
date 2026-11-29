package prompts

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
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

// OrchestratorOutputFormat is the per-round output-format reminder; its
// placeholder {{format}} takes the channel's format instruction.
//
//go:embed orchestrator_output_format.txt
var OrchestratorOutputFormat string

//go:embed orchestrator_subprocess.txt
var OrchestratorSubprocess string

//go:embed orchestrator_answer_latest.txt
var orchestratorAnswerLatestRaw string

// OrchestratorAnswerLatest joins the per-round system segment once the
// conversation has earlier turns: answer only the latest message.
var OrchestratorAnswerLatest = strings.TrimRight(orchestratorAnswerLatestRaw, "\n")

//go:embed orchestrator_empty_reply.txt
var orchestratorEmptyReplyRaw string

// OrchestratorEmptyReply is what the agent loop tells the model after a reply
// with neither text nor a tool call. It also allows a plain answer: a model
// whose task is already done must not be pushed into repeating a write.
var OrchestratorEmptyReply = strings.TrimRight(orchestratorEmptyReplyRaw, "\n")

//go:embed orchestrator_wrong_tool_name.txt
var orchestratorWrongToolNameRaw string

// OrchestratorWrongToolName answers a model's call whose tool name is not
// plugin__action.
var OrchestratorWrongToolName = strings.TrimRight(orchestratorWrongToolNameRaw, "\n")

//go:embed orchestrator_repeated_call.txt
var orchestratorRepeatedCallRaw string

// OrchestratorRepeatedCall stops a model that repeats a tool call it already
// made: it asks for an answer from what the turn already has.
var OrchestratorRepeatedCall = strings.TrimRight(orchestratorRepeatedCallRaw, "\n")

//go:embed orchestrator_phantom_completion.txt
var orchestratorPhantomCompletionRaw string

// OrchestratorPhantomCompletion is injected once per turn when the model
// loaded a write tool, never attempted any write, and tried to end the turn in
// plain text. Three legitimate ways out, one illegitimate: reporting the
// action as done — or announcing it as under way or imminent ("I will now run
// the deletion"), which is just as false because the plain-text answer ends
// the turn and nothing runs after it. The last sentence keeps an honest
// clarifying question cheap — the model just repeats it — but only when the
// answer neither claims nor announces an action.
var OrchestratorPhantomCompletion = strings.TrimRight(orchestratorPhantomCompletionRaw, "\n")

//go:embed orchestrator_tool_catalog.txt
var orchestratorToolCatalogRaw string

// OrchestratorToolCatalog heads the system prompt's catalog of tools that are
// not loaded yet; the placeholder {{load_tools}} takes the load tool's name.
var OrchestratorToolCatalog = strings.TrimRight(orchestratorToolCatalogRaw, "\n")

//go:embed load_tools_continue.txt
var loadToolsContinueRaw string

// LoadToolsContinue rides along in every successful load_tools result.
// Wording matters: "call the loaded tool next" alone only moved the premature
// stop one hop later (the model resolved an id via a lookup, then quit) — so
// it explicitly demands completion of the whole request.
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

// ConfirmationNarrate steers the pre-write confirmation: it must be in the
// user's language and make explicit WHAT will be affected.
//
// Rule 3 is the expensive lesson. The prompt used to ask only for the COUNT,
// which is the right question for a batch and the wrong one for a single record:
// a change to one machine was confirmed as "all the specified detail attributes"
// and went through, overwriting a serial number, an inventory number and a
// driver with a sister machine's. A count the user can check tells them nothing
// about values they cannot see, so the fields are now named one by one. A new
// record has no previous values: written in the change form, its fields read as
// "name: new -> Drill" under the tool's argument names, so a creation lists the
// values it gets, under the names the user sees in the application. The rules
// alone left the name as a field line under its argument name; the two examples
// show the form. They speak as the one who would act: copied from a passive
// ("would be created"), a German narration opened "Es würde ein neues Ticket …
// angelegt".
var ConfirmationNarrate = strings.TrimRight(confirmationNarrateRaw, "\n")

//go:embed confirmation_hint.txt
var confirmationHintRaw string

// ConfirmationHint frames a tool's own instruction for its confirmation
// question; the placeholder {{hint}} takes the instruction.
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

// ToolCallRepairRequest is the corrector's message: the placeholders {{tool}},
// {{args}} and {{error}} take the tool definition, the failed arguments and
// the error.
var ToolCallRepairRequest = strings.TrimRight(toolCallRepairRequestRaw, "\n")

//go:embed tool_call_repair_approved.txt
var toolCallRepairApprovedRaw string

// ToolCallRepairApproved follows ToolCallRepairRequest when the user approved
// the call; the placeholder {{prompt}} takes the approved question.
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
